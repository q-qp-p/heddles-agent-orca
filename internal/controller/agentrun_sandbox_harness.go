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
	"encoding/json"
	"slices"
	"sync"

	osv1 "github.com/NVIDIA/OpenShell/sdk/go/openshell/v1"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/openshell"
	"github.com/heddles/agent-orca/internal/redact"
)

// traceEventTypeHarness is the trace event for something a coding-agent CLI did.
const traceEventTypeHarness = "harness"

// maxHarnessJobChunksPerPoll bounds how many incremental chunks one reconcile
// reads from a detached job's output file so a bursty job cannot stall the loop.
const maxHarnessJobChunksPerPoll = 8

type harnessJobProgress struct {
	mu         sync.Mutex
	nextOffset int64
	stream     openshell.HarnessStreamState
}

var (
	harnessToolCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentorca_harness_tool_calls_total",
		Help: "Tool calls made by coding-agent CLI harness runs, by harness and tool.",
	}, []string{"namespace", "harness", "tool"})
	harnessMCPCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentorca_harness_mcp_calls_total",
		Help: "MCP tool calls made by coding-agent CLI harness runs, by harness and server.",
	}, []string{"namespace", "harness", "server"})
	harnessTokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "agentorca_harness_tokens_total",
		Help: "Tokens used by coding-agent CLI harness runs, by harness and type (input, output, thinking, cache_read, cache_creation).",
	}, []string{"namespace", "harness", "type"})
	harnessUtilization = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "agentorca_harness_subscription_utilization",
		Help: "Share (0 to 1) of a subscription window a coding-agent CLI reported as used, by harness and window.",
	}, []string{"namespace", "harness", "window"})
)

func init() {
	ctrlmetrics.Registry.MustRegister(harnessToolCalls, harnessMCPCalls, harnessTokens, harnessUtilization)
}

func harnessParseOptions(agent *agentorcav1alpha1.Agent) openshell.HarnessParseOptions {
	opts := openshell.HarnessParseOptions{ThinkingMode: openshell.ThinkingTokensOnly}
	if agent != nil && agent.Spec.Runtime.Telemetry != nil && agent.Spec.Runtime.Telemetry.Thinking != "" {
		opts.ThinkingMode = openshell.NormalizeThinkingMode(agent.Spec.Runtime.Telemetry.Thinking)
	}
	return opts
}

func (r *AgentRunReconciler) getHarnessJobProgress(runKey string) *harnessJobProgress {
	if v, ok := r.harnessJobState.Load(runKey); ok {
		return v.(*harnessJobProgress)
	}
	actual, _ := r.harnessJobState.LoadOrStore(runKey, &harnessJobProgress{})
	return actual.(*harnessJobProgress)
}

// recordHarnessEvents copies what a coding-agent CLI did into the run's trace.
// The sandbox supervisor reports only network connections, so the CLI's own
// output stream is where tool calls, token usage and subscription use show up.
// It reads the workload's logs, not the run's stored output, which is capped.
// A failure is logged and retried on the next poll from the same line.
func (r *AgentRunReconciler) recordHarnessEvents(ctx context.Context, run *agentorcav1alpha1.AgentRun, agent *agentorcav1alpha1.Agent, sb *osv1.Sandbox) {
	if sb == nil || agent.Spec.Runtime.Harness == "" {
		return
	}
	logger := log.FromContext(ctx)
	logs, err := r.Sandboxes.MainProcessLogs(ctx, sb)
	if err != nil {
		logger.V(1).Info("reading harness output", "sandbox", sb.Name, "err", err.Error())
		return
	}
	r.recordHarnessSession(ctx, run, agent.Spec.Runtime.Harness, logs)
	if r.StateStore == nil {
		return
	}
	runKey := run.Namespace + "/" + run.Name + "/" + string(run.UID) // a recreated run has a new UID
	skip := run.Status.HarnessLinesSeen
	if n, ok := r.harnessRecorded.Load(runKey); ok && n.(int) > skip {
		skip = n.(int) // the cached run is behind a patch made moments ago
	}
	events, consumed := openshell.ParseHarnessStreamWithOptions(agent.Spec.Runtime.Harness, logs, skip, harnessParseOptions(agent))
	if consumed <= skip {
		return
	}
	resolved := openshell.ResolveHarness(agent.Spec.Runtime.Harness, logs)
	if resolved == "" {
		resolved = agent.Spec.Runtime.Harness
	}
	model, ok := r.persistHarnessEvents(ctx, run, sb.Name, resolved, events)
	if !ok {
		return // retry from the same line next poll
	}
	r.harnessRecorded.Store(runKey, consumed)
	patch := client.MergeFrom(run.DeepCopy())
	run.Status.HarnessLinesSeen = consumed
	appendHarnessRoutingDecision(run, resolved, model)
	if err := r.Status().Patch(ctx, run, patch); err != nil {
		logger.Error(err, "recording the harness output watermark")
	}
}

// recordHarnessJobEvents incrementally reads new output chunks from a detached
// board or workflow sandbox job (starting at run.Status.HarnessOutputOffset),
// parses harness events, scrubs secrets, and saves them to the run's trace.
// When includeTrailing is true (the job has exited), any final unterminated
// line is also flushed and the in-memory parser state is released.
func (r *AgentRunReconciler) recordHarnessJobEvents(
	ctx context.Context,
	run *agentorcav1alpha1.AgentRun,
	agent *agentorcav1alpha1.Agent,
	sandboxName, jobID string,
	includeTrailing bool,
) {
	if sandboxName == "" || jobID == "" || agent == nil || agent.Spec.Runtime.Harness == "" {
		return
	}
	logger := log.FromContext(ctx)
	runKey := run.Namespace + "/" + run.Name + "/" + string(run.UID)
	prog := r.getHarnessJobProgress(runKey)
	prog.mu.Lock()
	defer func() {
		prog.mu.Unlock()
		if includeTrailing {
			r.harnessJobState.Delete(runKey)
		}
	}()

	offset := max(run.Status.HarnessOutputOffset, prog.nextOffset)
	startOffset := offset
	opts := harnessParseOptions(agent)
	var model, resolvedHarness string

	for range maxHarnessJobChunksPerPoll {
		ch, err := openshell.ReadJobOutput(ctx, r.Sandboxes, sandboxName, jobID, offset, 0, includeTrailing)
		if err != nil {
			logger.V(1).Info("reading detached harness job output", "sandbox", sandboxName, "job", jobID, "err", err.Error())
			break
		}
		if ch.Data == "" {
			if ch.NextOffset > offset {
				offset = ch.NextOffset
				prog.nextOffset = offset
			}
			break
		}
		r.recordHarnessSession(ctx, run, agent.Spec.Runtime.Harness, ch.Data)
		if r.StateStore != nil {
			resolved, events := openshell.ParseHarnessChunk(agent.Spec.Runtime.Harness, ch.Data, &prog.stream, opts)
			if resolved != "" {
				resolvedHarness = resolved
			}
			if len(events) > 0 {
				effective := resolved
				if effective == "" {
					effective = agent.Spec.Runtime.Harness
				}
				m, ok := r.persistHarnessEvents(ctx, run, sandboxName, effective, events)
				if !ok {
					break // retry from the same byte offset next poll
				}
				if m != "" {
					model = m
				}
			}
		}
		if ch.NextOffset <= offset {
			break
		}
		offset = ch.NextOffset
		prog.nextOffset = offset
		if !ch.More {
			break
		}
	}

	if offset <= startOffset && model == "" {
		return
	}
	if resolvedHarness == "" {
		resolvedHarness = agent.Spec.Runtime.Harness
	}
	patch := client.MergeFrom(run.DeepCopy())
	if offset > run.Status.HarnessOutputOffset {
		run.Status.HarnessOutputOffset = offset
	}
	appendHarnessRoutingDecision(run, resolvedHarness, model)
	if err := r.Status().Patch(ctx, run, patch); err != nil {
		logger.Error(err, "recording the harness job output watermark")
	}
}

func (r *AgentRunReconciler) persistHarnessEvents(
	ctx context.Context,
	run *agentorcav1alpha1.AgentRun,
	sandboxName, defaultHarness string,
	events []openshell.HarnessEvent,
) (model string, ok bool) {
	logger := log.FromContext(ctx)
	key := "tokens:" + run.Namespace + ":" + run.Name
	ns := run.Namespace
	for _, e := range events {
		if e.Kind == openshell.HarnessInit && e.Model != "" {
			model = e.Model
		}
		if e.Harness == "" {
			e.Harness = defaultHarness
		}
		ev, err := json.Marshal(struct {
			Type string `json:"type"`
			openshell.HarnessEvent
		}{traceEventTypeHarness, e})
		if err != nil {
			continue
		}
		if err := r.stateFor(run).SaveTraceEvent(ctx, key, redact.TraceEvent(string(ev))); err != nil {
			logger.Error(err, "recording a harness event in the trace", "sandbox", sandboxName)
			return model, false
		}
		observeHarnessEvent(ns, e.Harness, e)
	}
	return model, true
}

func appendHarnessRoutingDecision(run *agentorcav1alpha1.AgentRun, harness, model string) {
	if model == "" || slices.ContainsFunc(run.Status.RoutingDecisions, func(d agentorcav1alpha1.RoutingDecision) bool { return d.Provider == harness }) {
		return
	}
	// The model-router is not in the path, so the model that answered is the one
	// the CLI reports. Recording it as the run's last decision makes it the run's
	// resolved model in the UI, ahead of the selector's unused candidates.
	now := metav1.Now()
	run.Status.RoutingDecisions = append(run.Status.RoutingDecisions, agentorcav1alpha1.RoutingDecision{
		Model: model, Provider: harness, Strategy: "harness", Reason: "model reported by the " + harness + " CLI", Timestamp: &now,
	})
}

func observeHarnessEvent(ns, harness string, e openshell.HarnessEvent) {
	switch e.Kind {
	case openshell.HarnessToolUse:
		harnessToolCalls.WithLabelValues(ns, harness, e.Tool).Inc()
		if e.Category == openshell.HarnessCategoryMCP && e.MCP != nil && e.MCP.Server != "" {
			harnessMCPCalls.WithLabelValues(ns, harness, e.MCP.Server).Inc()
		}
	case openshell.HarnessResult:
		if u := e.Usage; u != nil {
			harnessTokens.WithLabelValues(ns, harness, "input").Add(float64(u.InputTokens))
			harnessTokens.WithLabelValues(ns, harness, "output").Add(float64(u.OutputTokens))
			if u.ThinkingTokens > 0 {
				harnessTokens.WithLabelValues(ns, harness, "thinking").Add(float64(u.ThinkingTokens))
			}
			harnessTokens.WithLabelValues(ns, harness, "cache_read").Add(float64(u.CacheReadTokens))
			harnessTokens.WithLabelValues(ns, harness, "cache_creation").Add(float64(u.CacheCreationTokens))
		}
	case openshell.HarnessRateLimit:
		for window, used := range e.Utilization {
			harnessUtilization.WithLabelValues(ns, harness, window).Set(used)
		}
	}
}

// recordHarnessSession stores the CLI's session identifier in the run status so
// the next wake on a board can resume the same conversation. It needs no state
// store: board continuity must not depend on tracing being configured.
func (r *AgentRunReconciler) recordHarnessSession(ctx context.Context, run *agentorcav1alpha1.AgentRun, harness, logs string) {
	id := openshell.HarnessSessionID(harness, logs)
	if id == "" || id == run.Status.HarnessSessionID {
		return
	}
	patch := client.MergeFrom(run.DeepCopy())
	run.Status.HarnessSessionID = id
	if err := r.Status().Patch(ctx, run, patch); err != nil {
		log.FromContext(ctx).Error(err, "recording the harness session ID")
	}
}
