/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	osv1 "github.com/NVIDIA/OpenShell/sdk/go/openshell/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/boards"
	"github.com/heddles/agent-orca/internal/openshell"
	"github.com/heddles/agent-orca/internal/podbuilder"
	"github.com/heddles/agent-orca/internal/router"
	"github.com/heddles/agent-orca/internal/security"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const (
	// routerTokenTTL is the lifetime of each router bearer the operator stores
	// in a run's provider. The sandbox never holds it: the supervisor resolves
	// the placeholder to the provider's current value on requests to the router.
	routerTokenTTL = time.Hour
	// routerTokenRefreshBefore is how long before expiry the operator replaces it.
	routerTokenRefreshBefore = 15 * time.Minute
	// conditionBoardWakeFinalized marks that board wake completion, member
	// continuity, incremental spend accounting and IdleReclaimer tracking have
	// already been recorded for a terminal board-bound AgentRun.
	conditionBoardWakeFinalized = "BoardWakeFinalized"
	boardIdleExitReason         = "the persistent board sandbox's idle main process exited"
)

// jwtShape matches a compact JWT, which must never be a sandbox env value.
var jwtShape = regexp.MustCompile(`^eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*$`)

// BoardMembership answers whether an agent currently belongs to a board. The
// wake dispatcher's store implements it; a nil value makes every board-bound
// run fail authorization (closed), since nothing can vouch for the binding.
type BoardMembership interface {
	IsActiveMember(ctx context.Context, boardID, namespace, agentName string) (bool, error)
}

// BoardLifecycle receives board-run lifecycle callbacks from AgentRunReconciler.
// *boards.WakeDispatcher implements both BoardMembership and BoardLifecycle.
type BoardLifecycle interface {
	OnRunCompleted(ctx context.Context, ev boards.RunCompletion) error
	OnSandboxWakeStarted(boardID, namespace, agentName string)
}

var _ BoardMembership = (*boards.WakeDispatcher)(nil)
var _ BoardLifecycle = (*boards.WakeDispatcher)(nil)

// boardSandboxDecision is the outcome of authorizeBoardSandbox.
type boardSandboxDecision struct {
	// Enabled: the agent may use boards, so the sandbox gets board endpoints
	// and (for harnesses) MCP wiring.
	Enabled bool
	// Denied: the agent's effective policy is isolated, so the board surfaces
	// are blocked at the sandbox proxy as well.
	Denied bool
	Reason string
}

// authorizeBoardSandbox decides what board access a run's sandbox gets, from
// the Agent's spec.boards, the tenant's defaultPolicy and (for a board-woken
// run) the board binding. Like authorizeWorkflowSandbox it stops an arbitrary
// AgentRun from using a sandbox it merely names: a run bound to a board must
// name exactly the sandbox derived from (board, agent) and the agent must be an
// active member. Boards are default-open within a tenant: an Agent with no
// spec.boards is enabled whenever its namespace belongs to a tenant.
func (r *AgentRunReconciler) authorizeBoardSandbox(ctx context.Context, run *agentorcav1alpha1.AgentRun, agent *agentorcav1alpha1.Agent) (boardSandboxDecision, error) {
	scope, found, err := boardTenantScope(ctx, r.Client, run.Namespace)
	if err != nil {
		return boardSandboxDecision{}, err
	}
	peer := boards.Peer{Namespace: run.Namespace, Name: agent.Name, Boards: agent.Spec.Boards}
	dec := boardSandboxDecision{}
	switch {
	case boards.EffectivePolicy(peer, scope.DefaultPolicy) == agentorcav1alpha1.BoardPolicyIsolated:
		dec.Denied, dec.Reason = true, "board policy is isolated"
	case !found:
		dec.Reason = "the namespace belongs to no tenant"
	default:
		if d := boards.CanCommunicate(scope, peer, peer); d.Allowed {
			dec.Enabled = true
		} else {
			dec.Reason = d.Reason
		}
	}

	ref := run.Spec.Board
	if ref == nil {
		return dec, nil
	}
	if !dec.Enabled {
		return dec, fmt.Errorf("AgentRun %s is bound to board %s but the agent may not use boards: %s", run.Name, ref.BoardID, dec.Reason)
	}
	if ref.SandboxName != "" && ref.SandboxName != openshell.BoardSandboxName(run.Namespace, ref.BoardID, agent.Name) {
		return dec, fmt.Errorf("AgentRun %s names sandbox %s, which is not board %s's sandbox for agent %s", run.Name, ref.SandboxName, ref.BoardID, agent.Name)
	}
	if r.BoardMembers == nil {
		return dec, errors.New("no board membership authorizer is configured; a board-bound run cannot be authorized")
	}
	member, err := r.BoardMembers.IsActiveMember(ctx, ref.BoardID, run.Namespace, agent.Name)
	if err != nil {
		return dec, fmt.Errorf("checking board membership: %w", err)
	}
	if !member {
		return dec, fmt.Errorf("agent %s is not an active member of board %s", agent.Name, ref.BoardID)
	}
	return dec, nil
}

// boardToolDefinitions returns the built-in _board_* / _artifact_* tools for an
// LLM-loop agent that may use boards, and nil for any other: an isolated or
// out-of-tenant agent is never offered them (the operator API refuses it too).
// A CLI harness gets the same tools over MCP instead (see WireHarnessCommand).
func boardToolDefinitions(ctx context.Context, c client.Reader, agent *agentorcav1alpha1.Agent) ([]router.ToolDefinition, error) {
	if agent.Spec.Runtime.Harness != "" {
		return nil, nil
	}
	scope, found, err := boardTenantScope(ctx, c, agent.Namespace)
	if err != nil || !found {
		return nil, err
	}
	peer := boards.Peer{Namespace: agent.Namespace, Name: agent.Name, Boards: agent.Spec.Boards}
	if !boards.CanCommunicate(scope, peer, peer).Allowed {
		return nil, nil
	}
	return router.BoardToolDefinitions(), nil
}

// boardTenantScope builds the policy's tenant input for a namespace. When
// several tenants share it, the strictest default wins and the allow lists are
// those of the first claimant; the operator API makes the final, per-caller
// resolution. found is false when no tenant claims the namespace.
func boardTenantScope(ctx context.Context, c client.Reader, namespace string) (boards.TenantScope, bool, error) {
	var tcs agentorcav1alpha1.TenantConfigList
	if err := c.List(ctx, &tcs); err != nil {
		return boards.TenantScope{}, false, fmt.Errorf("listing TenantConfigs: %w", err)
	}
	var scope boards.TenantScope
	found := false
	for i := range tcs.Items {
		tc := &tcs.Items[i]
		if !tc.DeletionTimestamp.IsZero() || !slices.Contains(tc.Spec.AllowedNamespaces, namespace) {
			continue
		}
		s := boards.TenantScopeFromConfig(tc)
		if !found {
			scope, found = s, true
			continue
		}
		if s.DefaultPolicy == agentorcav1alpha1.BoardPolicyRestricted {
			scope.DefaultPolicy = s.DefaultPolicy
		}
	}
	return scope, found, nil
}

// sandboxRouterAccess is what ensureSandboxRouterAccess tells BuildSpec.
type sandboxRouterAccess struct {
	// Provider holds the run's refreshed router bearer ("" when none).
	Provider   string
	Denied     bool
	Wire       bool
	MCPAllowed bool
}

// agentUsesRouterMCP reports whether the run's Agent configures router-hosted
// MCP tools (KnowledgeBases or Hindsight memory) that sandboxed harnesses
// reach over POST /mcp even when Agent Boards are disabled.
func agentUsesRouterMCP(agent *agentorcav1alpha1.Agent, run *agentorcav1alpha1.AgentRun, defaultHindsightURL string) bool {
	if agent == nil {
		return false
	}
	if len(agent.Spec.KnowledgeBases) > 0 {
		return true
	}
	if run != nil && run.Annotations[AnnotationSkipMemory] == annotationTrue {
		return false
	}
	h := hindsightConfig(agent, defaultHindsightURL, 0)
	return h.Enabled && h.URL != ""
}

// ensureSandboxRouterAccess gives the sandbox authenticated, token-free access
// to its router and to Agent Boards:
//   - the router bearer is stored in a per-run OpenShell provider, bound to the
//     router endpoint and refreshed by the operator, so a sandbox outlives the
//     15-minute token without ever seeing a ServiceAccount JWT;
//   - any raw JWT in env (the pod-style OPENAI_API_KEY) is removed; the
//     provider's stable placeholder of the same name replaces it;
//   - the board endpoints and, for a board-woken run, its ids are added to env.
//
// Private keys never come near this path: they live in the operator and the
// run's router, and no env var or file here can carry one.
func (r *AgentRunReconciler) ensureSandboxRouterAccess(
	ctx context.Context,
	run *agentorcav1alpha1.AgentRun,
	agent *agentorcav1alpha1.Agent,
	env map[string]string,
) (sandboxRouterAccess, error) {
	return r.ensureSandboxRouterAccessForHost(ctx, run, agent, env, r.sandboxRouterHost(run))
}

func (r *AgentRunReconciler) ensureSandboxRouterAccessForHost(
	ctx context.Context,
	run *agentorcav1alpha1.AgentRun,
	agent *agentorcav1alpha1.Agent,
	env map[string]string,
	routerHost string,
) (sandboxRouterAccess, error) {
	dec, err := r.authorizeBoardSandbox(ctx, run, agent)
	if err != nil {
		return sandboxRouterAccess{}, err
	}
	access := sandboxRouterAccess{Denied: dec.Denied}
	if r.K8s != nil {
		if err := r.storeRouterToken(ctx, run, agent); err != nil {
			return sandboxRouterAccess{}, err
		}
		access.Provider = openshell.RouterProviderName(run.Namespace, sandboxProviderOwner(run))
	}
	for k, v := range env {
		if jwtShape.MatchString(v) {
			delete(env, k)
		}
	}
	if access.Provider != "" {
		// The provider supplies these names as placeholders.
		delete(env, openshell.OpenAIAPIKeyEnvVar)
		delete(env, openshell.RouterTokenEnvVar)
	}
	if dec.Enabled && access.Provider != "" {
		maps.Copy(env, openshell.BoardEnv(routerHost))
		access.Wire = true
		access.MCPAllowed = true
		if ref := run.Spec.Board; ref != nil {
			env[openshell.EnvBoardID] = ref.BoardID
			if ref.TriggerMsgID != "" {
				env[openshell.EnvBoardTriggerID] = ref.TriggerMsgID
			}
			if ref.ResumeSessionID != "" {
				env[openshell.EnvResumeSession] = ref.ResumeSessionID
			}
		}
	} else if access.Provider != "" && agentUsesRouterMCP(agent, run, r.HindsightURL) {
		maps.Copy(env, openshell.MCPEnv(routerHost))
		access.MCPAllowed = true
	}
	return access, nil
}

// storeRouterToken mints a bound ServiceAccount token for the run's router,
// writes it to the run's provider (creating or updating it) and records its
// expiry. Updating the provider reaches a running sandbox: the supervisor
// resolves the placeholder to the provider's current value per request.
func (r *AgentRunReconciler) storeRouterToken(ctx context.Context, run *agentorcav1alpha1.AgentRun, agent *agentorcav1alpha1.Agent) error {
	ttl := int64(routerTokenTTL / time.Second)
	tr, err := r.K8s.CoreV1().ServiceAccounts(run.Namespace).CreateToken(ctx, security.AgentSAName(agent.Name), &authv1.TokenRequest{
		Spec: authv1.TokenRequestSpec{Audiences: []string{security.ModelRouterTokenAudience}, ExpirationSeconds: &ttl},
	}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("minting the router token for run %s: %w", run.Name, err)
	}
	if tr.Status.Token == "" {
		return fmt.Errorf("minting the router token for run %s: the API returned no token", run.Name)
	}
	if err := r.Sandboxes.EnsureProfile(ctx, openshell.RouterProfile(run.Namespace)); err != nil {
		return err
	}
	owner := sandboxProviderOwner(run)
	if err := r.Sandboxes.EnsureProvider(ctx, openshell.RouterProvider(run.Namespace, owner, tr.Status.Token, sandboxRunLabels(run))); err != nil {
		return err
	}
	expiry := tr.Status.ExpirationTimestamp
	if expiry.IsZero() {
		expiry = metav1.NewTime(time.Now().Add(routerTokenTTL))
	}
	patch := client.MergeFrom(run.DeepCopy())
	run.Status.SandboxRouterTokenExpiry = &expiry
	if err := r.Status().Patch(ctx, run, patch); err != nil {
		return fmt.Errorf("recording the router token expiry: %w", err)
	}
	return nil
}

// refreshSandboxRouterToken replaces the run's router bearer when it is close
// to expiry. A failure is logged and retried on the next poll: the current
// token stays valid until its expiry.
func (r *AgentRunReconciler) refreshSandboxRouterToken(ctx context.Context, run *agentorcav1alpha1.AgentRun, agent *agentorcav1alpha1.Agent) {
	exp := run.Status.SandboxRouterTokenExpiry
	if r.K8s == nil || exp == nil || time.Until(exp.Time) > routerTokenRefreshBefore {
		return
	}
	if err := r.storeRouterToken(ctx, run, agent); err != nil {
		log.FromContext(ctx).Error(err, "refreshing the sandbox's router token")
	}
}

// isPersistentBoardSandbox reports whether run executes inside a persistent
// per-(board, agent) idle OpenShell sandbox rather than a one-shot run sandbox
// or a workflow-owned repository sandbox.
func isPersistentBoardSandbox(run *agentorcav1alpha1.AgentRun) bool {
	return run != nil && run.Spec.Board != nil && run.Spec.Board.SandboxName != "" && run.Spec.WorkflowSandbox == nil
}

// boardSandboxRouterHost returns the stable cluster-DNS router hostname for a
// persistent per-(board, agent) sandbox so the sandbox's network policy and
// credential provider stay valid across wakes.
func (r *AgentRunReconciler) boardSandboxRouterHost(run *agentorcav1alpha1.AgentRun) string {
	domain := r.ClusterDomain
	if domain == "" {
		domain = defaultClusterDomain
	}
	return openshell.BoardRouterServiceName(run.Spec.Board.SandboxName) + "." + run.Namespace + ".svc." + domain
}

// ensureBoardRouterService creates or updates the stable ClusterIP Service for
// a persistent board sandbox so its selector points at the active wake run's
// model-router pod. It deliberately carries no single-run ownerReference: the
// Service outlives individual wakes and is deleted on idle TTL reclaim or
// board_close.
func (r *AgentRunReconciler) ensureBoardRouterService(ctx context.Context, run *agentorcav1alpha1.AgentRun) error {
	sbName := run.Spec.Board.SandboxName
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      openshell.BoardRouterServiceName(sbName),
			Namespace: run.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		if svc.Labels == nil {
			svc.Labels = map[string]string{}
		}
		svc.Labels[security.LabelManagedBy] = security.ManagedByValue
		svc.Labels[openshell.LabelBoardID] = run.Spec.Board.BoardID
		svc.Labels[openshell.LabelBoardAgent] = run.Spec.AgentRef
		svc.Spec.Type = corev1.ServiceTypeClusterIP
		svc.Spec.Selector = map[string]string{
			security.LabelAgentRunName: security.SafeLabelValue(run.Name),
			security.LabelComponent:    security.LabelComponentRouter,
		}
		svc.Spec.Ports = []corev1.ServicePort{
			{Name: "openai", Port: 8080, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt(8080)},
			{Name: "gemini", Port: 8082, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt(8082)},
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("ensuring board router service %s: %w", svc.Name, err)
	}
	return nil
}

// ensureBoardSandboxJob reuses the persistent idle OpenShell sandbox for
// (board, agent) when alive, or transparently creates/recreates it when
// missing (e.g. first wake or after IdleReclaimer reclaimed it). Once the
// sandbox is Ready, it launches this wake turn as a detached job via
// openshell.StartCommandJob with the agent's harness/board env and resume ID.
// ready=false means the sandbox is still provisioning and the caller should
// requeue.
func (r *AgentRunReconciler) ensureBoardSandboxJob(
	ctx context.Context,
	run *agentorcav1alpha1.AgentRun,
	agent *agentorcav1alpha1.Agent,
	tokenSecretName string,
	routerBaseURL string,
) (*osv1.Sandbox, bool, error) {
	class, err := r.sandboxClass(ctx, run, agent)
	if err != nil {
		return nil, false, err
	}
	agent, placement := openshell.ApplyClass(agent, class, r.SandboxPlacement)

	var tokenSecret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: tokenSecretName, Namespace: run.Namespace}, &tokenSecret); err != nil {
		return nil, false, fmt.Errorf("reading token secret: %w", err)
	}

	env := map[string]string{}
	for _, e := range agentRunEnv(run, agent) {
		env[e.Name] = e.Value
	}
	for _, e := range podbuilder.FrameworkEnvVars(agent.Spec.Runtime.Framework, routerBaseURL) {
		env[e.Name] = e.Value
	}
	for k, v := range tokenSecret.Data {
		env[k] = string(v)
	}
	maps.Copy(env, tokenSecret.StringData)

	tools, providers, err := r.ensureSandboxTools(ctx, run, agent, env)
	if err != nil {
		return nil, false, err
	}
	git, err := r.ensureSandboxGit(ctx, run, agent, env)
	if err != nil {
		return nil, false, err
	}
	if git != nil {
		providers = append(providers, git.Provider)
	}
	routerHost := r.boardSandboxRouterHost(run)
	routerAccess, err := r.ensureSandboxRouterAccessForHost(ctx, run, agent, env, routerHost)
	if err != nil {
		return nil, false, err
	}
	if routerAccess.Provider != "" {
		providers = append(providers, routerAccess.Provider)
	}
	classCreds, err := resolveClassCredentials(ctx, r.Client, run.Namespace, class)
	if err != nil {
		return nil, false, err
	}
	classProviders, err := ensureClassCredentials(ctx, r.Sandboxes, run.Namespace, sandboxProviderOwner(run), sandboxRunLabels(run), classCreds)
	if err != nil {
		return nil, false, err
	}
	providers = append(providers, classProviders...)

	ref := run.Spec.Board
	sbName := ref.SandboxName
	if r.BoardHooks != nil {
		r.BoardHooks.OnSandboxWakeStarted(ref.BoardID, run.Namespace, agent.Name)
	}

	createIdle := func() (*osv1.Sandbox, error) {
		idleAgent := agent.DeepCopy()
		idleAgent.Spec.Runtime.Command = []string{"sh", "-c", `while :; do sleep 3600; done`}
		idleAgent.Spec.Runtime.Args = nil
		// Keep the persistent sandbox's static environment clean of per-wake
		// inputs; each wake passes its own env to StartCommandJob.
		baseEnv := map[string]string{
			"OPENAI_BASE_URL": routerBaseURL + "/v1",
		}
		if git != nil {
			maps.Copy(baseEnv, openshell.GitEnv())
		}
		if desc, ok := env[openshell.CredentialsEnvVar]; ok {
			baseEnv[openshell.CredentialsEnvVar] = desc
		}
		spec := openshell.BuildSpec(openshell.SpecInput{
			Agent:            idleAgent,
			RouterHost:       routerHost,
			Env:              baseEnv,
			Tools:            tools,
			Providers:        providers,
			Placement:        placement,
			Git:              git,
			ClassCredentials: classCreds,
			RouterProvider:   routerAccess.Provider,
			BoardsDenied:     routerAccess.Denied,
			MCPAllowed:       routerAccess.MCPAllowed,
			WireBoards:       false,
		})
		return r.Sandboxes.Create(ctx, sbName, spec, openshell.BoardSandboxLabels(ref.BoardID, run.Namespace, agent.Name))
	}

	sb, err := r.Sandboxes.Get(ctx, sbName)
	if err != nil {
		if !osv1.IsNotFound(err) {
			return nil, false, fmt.Errorf("reading board sandbox %s: %w", sbName, err)
		}
		sb, err = createIdle()
		if err != nil {
			return nil, false, err
		}
	} else if outcome, _ := openshell.Observe(sb); outcome != openshell.OutcomeRunning {
		// The idle sandbox exited or errored: delete and recreate transparently.
		if derr := r.Sandboxes.Delete(ctx, sbName); derr != nil {
			return nil, false, fmt.Errorf("deleting unhealthy board sandbox %s: %w", sbName, derr)
		}
		sb, err = createIdle()
		if err != nil {
			return nil, false, err
		}
	}

	if sb.Status.Phase != osv1.SandboxReady {
		return sb, false, nil
	}
	if err := r.ensureRouterSandboxIngress(ctx, run, sb); err != nil {
		return nil, false, err
	}

	command := slices.Concat(agent.Spec.Runtime.Command, agent.Spec.Runtime.Args)
	if routerAccess.Wire && !routerAccess.Denied && agent.Spec.Runtime.Harness != "" {
		command = openshell.WireHarnessCommand(agent.Spec.Runtime.Harness, command)
	}
	jobID := openshell.WorkflowJobName(run.Namespace, run.Name)
	if err := openshell.StartCommandJob(ctx, r.Sandboxes, sbName, jobID, command, nil, env, ""); err != nil {
		return nil, false, fmt.Errorf("starting wake job in board sandbox %s: %w", sbName, err)
	}
	return sb, true, nil
}

// checkBoardSandboxProgress polls the detached wake job running inside a
// persistent per-(board, agent) OpenShell sandbox.
func (r *AgentRunReconciler) checkBoardSandboxProgress(ctx context.Context, run *agentorcav1alpha1.AgentRun, agent *agentorcav1alpha1.Agent) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	if r.Sandboxes == nil {
		return r.failRun(ctx, run, "sandbox runtime is no longer configured on the operator")
	}
	if _, err := r.authorizeBoardSandbox(ctx, run, agent); err != nil {
		return r.failRun(ctx, run, err.Error())
	}

	sbName := run.Status.SandboxName
	sb, err := r.Sandboxes.Get(ctx, sbName)
	if err != nil {
		if osv1.IsNotFound(err) {
			return r.handlePodFailure(ctx, run, agent, "board sandbox not found")
		}
		logger.Error(err, "reading board sandbox", "sandbox", sbName)
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	if err := r.ensureRouterSandboxIngress(ctx, run, sb); err != nil {
		return ctrl.Result{}, err
	}
	r.refreshSandboxGit(ctx, run, agent)
	r.refreshSandboxRouterToken(ctx, run, agent)
	r.recordSandboxDecisions(ctx, run, sb)
	r.reconcileEgressApprovals(ctx, run, agent, sb)

	if outcome, reason := openshell.Observe(sb); outcome != openshell.OutcomeRunning {
		if reason == "" {
			reason = boardIdleExitReason
		}
		return r.handlePodFailure(ctx, run, agent, reason)
	}

	jobID := openshell.WorkflowJobName(run.Namespace, run.Name)
	st, err := openshell.PollJob(ctx, r.Sandboxes, sbName, jobID)
	if err != nil {
		logger.Error(err, "polling board wake job", "sandbox", sbName)
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	r.recordHarnessJobEvents(ctx, run, agent, sbName, jobID, st.Phase != openshell.JobRunning)
	if h := agent.Spec.Runtime.Harness; h != "" && st.Output != "" {
		r.recordHarnessSession(ctx, run, h, st.Output)
	}
	switch st.Phase {
	case openshell.JobRunning:
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	case openshell.JobExited:
		if st.ExitCode == 0 {
			return r.handleRunSuccess(ctx, run, func(context.Context) string {
				if h := agent.Spec.Runtime.Harness; h != "" {
					if text, _, ok := openshell.HarnessAnswer(h, st.Output); ok {
						return text
					}
				}
				return st.Output
			})
		}
		out := st.Output
		if h := agent.Spec.Runtime.Harness; h != "" {
			if text, _, ok := openshell.HarnessAnswer(h, out); ok && text != "" {
				out = text
			}
		}
		reason := fmt.Sprintf("agent exited with code %d", st.ExitCode)
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			reason += "\n[agent] " + truncate(lastLines(trimmed, 10), 1024)
		}
		return r.handlePodFailure(ctx, run, agent, reason)
	case openshell.JobLost:
		return r.handlePodFailure(ctx, run, agent, "the agent process was lost before it reported an exit code")
	case openshell.JobMissing:
		return r.handlePodFailure(ctx, run, agent, "the agent job is missing from the board sandbox")
	default:
		return ctrl.Result{}, fmt.Errorf("unknown board job phase %q", st.Phase)
	}
}

// ensureBoardWakeFinalized notifies BoardHooks once when a board-bound AgentRun
// reaches a terminal phase, completing the wake, saving HarnessSessionID and
// continuity state, accounting incremental spend without double counting, and
// scheduling persistent board sandboxes for IdleReclaimer TTL expiry.
func (r *AgentRunReconciler) ensureBoardWakeFinalized(ctx context.Context, run *agentorcav1alpha1.AgentRun) error {
	if r.BoardHooks == nil || run.Spec.Board == nil || run.Spec.Board.BoardID == "" {
		return nil
	}
	if meta.IsStatusConditionTrue(run.Status.Conditions, conditionBoardWakeFinalized) {
		return nil
	}

	sbName := run.Spec.Board.SandboxName
	if sbName == "" {
		sbName = run.Status.SandboxName
	}
	ev := boards.RunCompletion{
		TenantID:         run.Labels[tenancy.LabelTenantID],
		BoardID:          run.Spec.Board.BoardID,
		WakeID:           run.Labels[boards.LabelBoardWake],
		Namespace:        run.Namespace,
		AgentName:        run.Spec.AgentRef,
		RunID:            run.Name,
		Succeeded:        run.Status.Phase == agentorcav1alpha1.AgentRunPhaseSucceeded,
		FailureReason:    run.Status.FailureReason,
		SpendDeltaUSD:    r.boardRunSpendDelta(ctx, run),
		HarnessSessionID: run.Status.HarnessSessionID,
		SandboxName:      sbName,
	}
	if err := r.BoardHooks.OnRunCompleted(ctx, ev); err != nil {
		return fmt.Errorf("finalizing board wake for run %s: %w", run.Name, err)
	}

	patch := client.MergeFrom(run.DeepCopy())
	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionBoardWakeFinalized,
		Status:             metav1.ConditionTrue,
		Reason:             "Finalized",
		Message:            "board wake completion and spend recorded",
		ObservedGeneration: run.Generation,
	})
	if err := r.Status().Patch(ctx, run, patch); err != nil {
		return fmt.Errorf("patching board wake finalized condition: %w", err)
	}
	return nil
}

// boardRunSpendDelta computes only the incremental USD spend accrued by run,
// subtracting any baseline spend carried over from PriorRunRef so repeated
// wakes on a board never O(N^2) double-count spend.
func (r *AgentRunReconciler) boardRunSpendDelta(ctx context.Context, run *agentorcav1alpha1.AgentRun) float64 {
	cur := parseFloatSafe(run.Status.SpendUSD)
	if cur <= 0 {
		return 0
	}
	if run.Spec.PriorRunRef == "" {
		return cur
	}
	prior := 0.0
	var priorRun agentorcav1alpha1.AgentRun
	if err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.PriorRunRef}, &priorRun); err == nil {
		prior = parseFloatSafe(priorRun.Status.SpendUSD)
	}
	if prior == 0 && r.StateStore != nil {
		if s, err := r.loadSpend(ctx, run.Spec.PriorRunRef, run.Labels[tenancy.LabelTenantID]); err == nil {
			prior = parseFloatSafe(s)
		}
	}
	if cur > prior {
		return cur - prior
	}
	return 0
}
