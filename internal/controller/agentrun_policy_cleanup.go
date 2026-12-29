package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/security"
)

// runPolicyRecheck is how soon a finished run is looked at again while one of
// its pods is still up.
const runPolicyRecheck = 30 * time.Second

// deleteFinishedRunPolicies deletes a finished run's NetworkPolicies. An AgentRun
// is kept long after it ends, so waiting for its ownerReferences to collect them
// leaves the CNI carrying policies that select nothing.
//
// A policy stays while a pod it selects can still be running: removing it then
// would widen what that pod may reach. kept reports that case.
func (r *AgentRunReconciler) deleteFinishedRunPolicies(ctx context.Context, run *agentorcav1alpha1.AgentRun) (kept bool, err error) {
	var policies networkingv1.NetworkPolicyList
	if err := r.List(ctx, &policies,
		client.InNamespace(run.Namespace),
		client.MatchingLabels{security.LabelAgentRunName: security.SafeLabelValue(run.Name)},
	); err != nil {
		return false, fmt.Errorf("listing the run's networkpolicies: %w", err)
	}
	for i := range policies.Items {
		np := &policies.Items[i]
		if !metav1.IsControlledBy(np, run) {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
		if err != nil {
			return false, fmt.Errorf("reading the selector of networkpolicy %s: %w", np.Name, err)
		}
		var pods corev1.PodList
		if err := r.List(ctx, &pods,
			client.InNamespace(run.Namespace),
			client.MatchingLabelsSelector{Selector: selector},
		); err != nil {
			return false, fmt.Errorf("listing pods selected by networkpolicy %s: %w", np.Name, err)
		}
		if anyPodLive(pods.Items) {
			kept = true
			continue
		}
		if err := r.Delete(ctx, np); client.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("deleting networkpolicy %s: %w", np.Name, err)
		}
	}
	return kept, nil
}

// anyPodLive reports whether any of the pods may still have a running container.
func anyPodLive(pods []corev1.Pod) bool {
	for i := range pods {
		if p := pods[i].Status.Phase; p != corev1.PodSucceeded && p != corev1.PodFailed {
			return true
		}
	}
	return false
}
