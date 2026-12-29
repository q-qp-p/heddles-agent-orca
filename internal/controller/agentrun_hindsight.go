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
	"fmt"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/memory"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const (
	// conditionMemoryRetained records whether the operator's LLM-free terminal
	// digest for a finished AgentRun has been sent to Hindsight.
	conditionMemoryRetained  = "MemoryRetained"
	reasonMemoryRetained     = "Retained"
	reasonMemoryQueued       = "QueuedForRetry"
	reasonMemoryRetainFailed = "RetainFailed"

	// AnnotationSkipMemory, set to "true", opts a single run out of terminal
	// Hindsight digest retention.
	AnnotationSkipMemory = "agentorca.io/skip-memory"

	// AnnotationTrustTier overrides the inferred trust tier ("trusted",
	// "standard", "untrusted") recorded in Hindsight provenance metadata.
	AnnotationTrustTier = "agentorca.io/trust-tier"

	// AnnotationRepo identifies the primary git repository for a run (e.g.
	// "owner/repo"), used by Hindsight bank templates with {repo}.
	AnnotationRepo = "agentorca.io/repo"
)

// Operator-side Hindsight metrics reuse the same metric names and label schemas
// as model-router so shared PrometheusRules cover both router and operator paths.
var (
	operatorHindsightOps = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentorca_hindsight_ops_total",
		Help: "Hindsight memory operations by operation, boundary, and outcome.",
	}, []string{"op", "boundary", "outcome"})
	operatorHindsightDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "agentorca_hindsight_op_duration_seconds",
		Help:    "Duration of Hindsight memory operations in seconds, by operation and boundary.",
		Buckets: []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
	}, []string{"op", "boundary"})
	operatorHindsightErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentorca_hindsight_errors_total",
		Help: "Failed or timed-out Hindsight memory operations by operation, boundary, and reason.",
	}, []string{"op", "boundary", "reason"})
	operatorHindsightOutboxEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentorca_hindsight_outbox_total",
		Help: "Hindsight retry outbox lifecycle events (enqueued, delivered, retry_failed, dropped, full).",
	}, []string{"event"})
	operatorHindsightOutboxDepth = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "agentorca_hindsight_outbox_depth",
		Help: "Current number of pending Hindsight retain entries awaiting retry in the outbox.",
	})
)

func init() {
	ctrlmetrics.Registry.MustRegister(
		operatorHindsightOps,
		operatorHindsightDuration,
		operatorHindsightErrors,
		operatorHindsightOutboxEvents,
		operatorHindsightOutboxDepth,
	)
}

// NewHindsightOutbox constructs the operator's shared Hindsight retry outbox
// wired to operator Prometheus metrics. Returns nil when store is nil.
func NewHindsightOutbox(store memory.OutboxStore, defaultURL, apiKey string) *memory.Outbox {
	return memory.NewOutbox(store, memory.OutboxConfig{
		DefaultURL: defaultURL,
		APIKey:     apiKey,
		OnEvent: func(event string) {
			operatorHindsightOutboxEvents.WithLabelValues(event).Inc()
		},
		OnDepth: func(depth int) {
			operatorHindsightOutboxDepth.Set(float64(depth))
		},
	})
}

func recordOperatorHindsightOp(op, boundary, outcome string, duration time.Duration) {
	operatorHindsightOps.WithLabelValues(op, boundary, outcome).Inc()
	operatorHindsightDuration.WithLabelValues(op, boundary).Observe(duration.Seconds())
	if outcome != memory.OutcomeOK {
		operatorHindsightErrors.WithLabelValues(op, boundary, outcome).Inc()
	}
}

// ensureTerminalMemoryDigest emits a bounded, LLM-free structured terminal
// digest to Hindsight once a run reaches Succeeded or Failed, provided the
// run's Agent opts in via spec.memory.hindsight. It works identically for
// LLM-loop runs and direct-to-provider sandboxed harnesses.
//
// Terminal digest emission is advisory in Phase 1: failures are recorded via
// Prometheus metrics, a Warning Event, and MemoryRetained=False so they never
// block cleanup or PostgreSQL archival.
func (r *AgentRunReconciler) ensureTerminalMemoryDigest(ctx context.Context, run *agentorcav1alpha1.AgentRun) {
	if run.Status.Phase != agentorcav1alpha1.AgentRunPhaseSucceeded &&
		run.Status.Phase != agentorcav1alpha1.AgentRunPhaseFailed {
		return
	}
	if run.Annotations[AnnotationSkipMemory] == annotationTrue {
		return
	}
	if meta.FindStatusCondition(run.Status.Conditions, conditionMemoryRetained) != nil {
		return
	}

	logger := log.FromContext(ctx)

	var agent agentorcav1alpha1.Agent
	if err := r.Get(ctx, client.ObjectKey{Name: run.Spec.AgentRef, Namespace: run.Namespace}, &agent); err != nil {
		if !apierrors.IsNotFound(err) {
			logger.Error(err, "fetching agent for hindsight terminal digest", "run", run.Name, "agent", run.Spec.AgentRef)
		}
		return
	}

	cfg := hindsightConfig(&agent, r.HindsightURL, r.HindsightRecallTimeout)
	if !cfg.Enabled || cfg.URL == "" {
		return
	}

	trustTier := runTrustTier(run)
	bankID := memory.RetainBankID(cfg.BankIDTemplate, memory.BankTemplateVars{
		TenantID:       run.Labels[tenancy.LabelTenantID],
		Namespace:      run.Namespace,
		AgentName:      run.Spec.AgentRef,
		RunName:        run.Name,
		DeploymentName: run.Labels["agentorca.io/deployment"],
		SessionID:      runSessionID(run),
		Repo:           runRepo(run, &agent),
	}, trustTier)
	if !memory.ValidBankID(bankID) {
		logger.Info("skipping hindsight terminal digest due to invalid bank ID", "run", run.Name, "bankID", bankID)
		return
	}

	digest := memory.BuildTerminalDigest(r.buildTerminalDigestInput(ctx, run, trustTier))

	memClient := memory.NewClient(memory.ClientConfig{
		URL:           cfg.URL,
		APIKey:        r.HindsightAPIKey,
		RecallTimeout: cfg.RecallTimeout,
	})

	if bankElapsed, bankOutcome, bankErr := memClient.EnsureBank(ctx, bankID); bankErr != nil {
		recordOperatorHindsightOp(memory.OpBank, memory.BoundaryBank, bankOutcome, bankElapsed)
		logger.Info("hindsight bank ensure failed before terminal digest",
			"run", run.Name, "bankID", bankID, "outcome", bankOutcome, "err", bankErr.Error())
	} else {
		recordOperatorHindsightOp(memory.OpBank, memory.BoundaryBank, bankOutcome, bankElapsed)
	}

	retainReq := memory.RetainRequest{
		BankID:     bankID,
		RunName:    run.Name,
		Boundary:   memory.BoundaryTerminal,
		DocumentID: memory.TerminalDocumentID(run.Name),
		Content:    digest,
		Context:    "agent-run-" + run.Name,
		Async:      true,
		Provenance: memory.Provenance{
			Run:       run.Name,
			Agent:     run.Spec.AgentRef,
			Namespace: run.Namespace,
			Phase:     string(run.Status.Phase),
			Boundary:  memory.BoundaryTerminal,
			TrustTier: trustTier,
			TenantID:  run.Labels[tenancy.LabelTenantID],
		},
	}

	docID, elapsed, outcome, err := memClient.Retain(ctx, retainReq)
	recordOperatorHindsightOp(memory.OpRetain, memory.BoundaryTerminal, outcome, elapsed)

	if err != nil {
		logger.Error(err, "hindsight terminal digest retain failed",
			"run", run.Name, "bankID", bankID, "documentID", docID, "outcome", outcome)
		reason := reasonMemoryRetainFailed
		msg := memory.TruncateUTF8(err.Error(), 256)
		if ob := NewHindsightOutbox(r.StateStore, r.HindsightURL, r.HindsightAPIKey); ob != nil {
			if queued, qErr := ob.Enqueue(ctx, cfg.URL, retainReq, err); qErr != nil {
				logger.Error(qErr, "hindsight outbox enqueue failed", "run", run.Name, "bankID", bankID)
			} else if queued {
				reason = reasonMemoryQueued
				msg = memory.TruncateUTF8("queued in retry outbox: "+err.Error(), 256)
			}
		}
		if r.Recorder != nil {
			r.Recorder.Eventf(run, corev1.EventTypeWarning, "HindsightDigestFailed",
				"retaining terminal digest to Hindsight bank %s failed (%s): %v", bankID, reason, err)
		}
		r.markMemoryRetained(ctx, run, metav1.ConditionFalse, reason, msg)
		return
	}

	logger.Info("hindsight terminal digest retained",
		"run", run.Name, "bankID", bankID, "documentID", docID, "durationMs", elapsed.Milliseconds())
	r.markMemoryRetained(ctx, run, metav1.ConditionTrue, reasonMemoryRetained,
		fmt.Sprintf("terminal digest retained as %s in bank %s", docID, bankID))
}

func (r *AgentRunReconciler) buildTerminalDigestInput(ctx context.Context, run *agentorcav1alpha1.AgentRun, trustTier string) memory.TerminalDigestInput {
	in := memory.TerminalDigestInput{
		RunName:           run.Name,
		Namespace:         run.Namespace,
		AgentName:         run.Spec.AgentRef,
		Phase:             string(run.Status.Phase),
		TrustTier:         trustTier,
		DeploymentName:    run.Labels["agentorca.io/deployment"],
		WorkflowName:      run.Labels["agentorca.io/workflow"],
		SessionID:         runSessionID(run),
		ParentRunRef:      run.Spec.ParentRunRef,
		Task:              run.Spec.Input,
		Output:            r.outputOf(ctx, run),
		FailureReason:     run.Status.FailureReason,
		LastRestartReason: run.Status.LastRestartReason,
		SpendUSD:          run.Status.SpendUSD,
		ToolsUsed:         r.extractToolsUsedForDigest(ctx, run),
	}
	if run.Status.StartTime != nil {
		t := run.Status.StartTime.Time
		in.StartedAt = &t
	}
	if run.Status.CompletionTime != nil {
		t := run.Status.CompletionTime.Time
		in.CompletedAt = &t
	}
	if run.Status.LoopDetected != nil {
		in.LoopReason = run.Status.LoopDetected.Reason
		in.LoopTool = run.Status.LoopDetected.ToolName
		in.LoopTripCount = run.Status.LoopDetected.TripCount
	}
	return in
}

func (r *AgentRunReconciler) extractToolsUsedForDigest(ctx context.Context, run *agentorcav1alpha1.AgentRun) []string {
	if r.StateStore == nil {
		return nil
	}
	streamKey := "tokens:" + run.Namespace + ":" + run.Name
	entries, err := r.stateFor(run).ReadTraceEvents(ctx, streamKey)
	if err != nil || len(entries) == 0 {
		return nil
	}
	raw := make([]string, 0, len(entries))
	for _, entry := range entries {
		if len(entry.Event) > 0 {
			raw = append(raw, string(entry.Event))
		}
	}
	return memory.ExtractToolNamesFromTrace(raw)
}

func (r *AgentRunReconciler) markMemoryRetained(ctx context.Context, run *agentorcav1alpha1.AgentRun, status metav1.ConditionStatus, reason, message string) {
	base := run.DeepCopy()
	meta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type:               conditionMemoryRetained,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: run.Generation,
	})
	if err := r.Status().Patch(ctx, run, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		log.FromContext(ctx).Error(err, "recording hindsight terminal digest condition", "run", run.Name)
	}
}

// runRepo resolves the primary repository associated with run for {repo}
// Hindsight bank templates. Explicit run annotations/labels win; otherwise if
// the Agent's sandbox GitHub config scopes a single repository, that repo is
// used.
func runRepo(run *agentorcav1alpha1.AgentRun, agent *agentorcav1alpha1.Agent) string {
	if repo := strings.TrimSpace(run.Annotations[AnnotationRepo]); repo != "" {
		return repo
	}
	if repo := strings.TrimSpace(run.Labels[AnnotationRepo]); repo != "" {
		return repo
	}
	if agent != nil && agent.Spec.Runtime.Sandbox != nil &&
		agent.Spec.Runtime.Sandbox.GitHub != nil && len(agent.Spec.Runtime.Sandbox.GitHub.Repositories) == 1 {
		return strings.TrimSpace(agent.Spec.Runtime.Sandbox.GitHub.Repositories[0])
	}
	return ""
}

func runTrustTier(run *agentorcav1alpha1.AgentRun) string {
	for _, raw := range []string{run.Annotations[AnnotationTrustTier], run.Labels[AnnotationTrustTier]} {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case memory.TrustTierTrusted:
			return memory.TrustTierTrusted
		case memory.TrustTierStandard:
			return memory.TrustTierStandard
		case memory.TrustTierUntrusted:
			return memory.TrustTierUntrusted
		}
	}
	if run.Labels["agentorca.io/inbound-channel"] != "" {
		return memory.TrustTierUntrusted
	}
	switch strings.ToLower(run.Labels["agentorca.io/source"]) {
	case "inbound", "webhook", "external":
		return memory.TrustTierUntrusted
	}
	if run.Labels["agentorca.io/workflow"] != "" ||
		run.Labels["agentorca.io/deployment"] != "" ||
		run.Spec.Board != nil {
		return memory.TrustTierTrusted
	}
	return memory.TrustTierStandard
}
