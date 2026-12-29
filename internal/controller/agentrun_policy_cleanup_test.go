package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/security"
)

func TestDeleteFinishedRunPolicies(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, networkingv1.AddToScheme, agentorcav1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	run := &agentorcav1alpha1.AgentRun{ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "ns", UID: types.UID("u1")}}
	labels := map[string]string{security.LabelAgentRunName: "r1"}
	policy := func(name string, owned bool) *networkingv1.NetworkPolicy {
		np := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: labels},
			Spec:       networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{MatchLabels: labels}},
		}
		if owned {
			if err := controllerutil.SetControllerReference(run, np, scheme); err != nil {
				t.Fatal(err)
			}
		}
		return np
	}
	pod := func(phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns", Labels: labels},
			Status:     corev1.PodStatus{Phase: phase},
		}
	}

	for _, tc := range []struct {
		name     string
		pod      *corev1.Pod
		wantKept bool
	}{
		{name: "no pod"},
		{name: "finished pod", pod: pod(corev1.PodSucceeded)},
		{name: "running pod", pod: pod(corev1.PodRunning), wantKept: true},
		{name: "pending pod", pod: pod(corev1.PodPending), wantKept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []client.Object{policy("owned", true), policy("not-owned", false)}
			if tc.pod != nil {
				objs = append(objs, tc.pod)
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
			r := &AgentRunReconciler{Client: c, Scheme: scheme}

			kept, err := r.deleteFinishedRunPolicies(context.Background(), run)
			if err != nil {
				t.Fatal(err)
			}
			if kept != tc.wantKept {
				t.Fatalf("kept = %v, want %v", kept, tc.wantKept)
			}
			exists := func(name string) bool {
				return c.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: name}, &networkingv1.NetworkPolicy{}) == nil
			}
			if exists("owned") != tc.wantKept {
				t.Errorf("owned policy exists = %v, want %v", exists("owned"), tc.wantKept)
			}
			if !exists("not-owned") {
				t.Error("a policy the run does not own was deleted")
			}
		})
	}
}
