package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/tenancy"
)

func proposalWorkflow() *agentorcav1alpha1.AgentWorkflow {
	return &agentorcav1alpha1.AgentWorkflow{
		ObjectMeta: metav1.ObjectMeta{Name: "wf", Namespace: "default"},
		Status: agentorcav1alpha1.AgentWorkflowStatus{ProposalLog: []agentorcav1alpha1.StepProposal{
			{PendingHumanApproval: true, ProposedStep: agentorcav1alpha1.WorkflowStep{Name: "extra"}},
		}},
	}
}

func TestApproveWorkflowProposalNeedsAnAdminInTheUI(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(listCRDTestScheme(t)).WithObjects(proposalWorkflow()).WithStatusSubresource(&agentorcav1alpha1.AgentWorkflow{}).Build()
	s := &UIServer{crdClient: c}
	call := func(roles tenancy.Role, method string) int {
		req := httptest.NewRequest(method, "/api/workflows/default/wf/approve-proposal", strings.NewReader(`{"proposalIndex":0,"approved":true}`))
		req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, &TenantIdentity{TenantName: "t", Namespace: "default", Namespaces: []string{"default"}, Roles: roles.Expand()}))
		rec := httptest.NewRecorder()
		s.handleGetWorkflow(rec, req)
		return rec.Code
	}
	if code := call(tenancy.RoleBuilder, http.MethodPost); code != http.StatusForbidden {
		t.Fatalf("builder = %d, want 403", code)
	}
	if code := call(tenancy.RoleAdmin, http.MethodGet); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d, want 405", code)
	}
	var wf agentorcav1alpha1.AgentWorkflow
	_ = c.Get(context.Background(), client.ObjectKey{Name: "wf", Namespace: "default"}, &wf)
	if !wf.Status.ProposalLog[0].PendingHumanApproval {
		t.Fatal("a refused request decided the proposal")
	}
	if code := call(tenancy.RoleAdmin, http.MethodPost); code != http.StatusNoContent {
		t.Fatalf("admin = %d, want 204", code)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "wf", Namespace: "default"}, &wf)
	if wf.Status.ProposalLog[0].PendingHumanApproval || !wf.Status.ProposalLog[0].Approved || len(wf.Status.DynamicSteps) != 1 {
		t.Fatalf("proposal not approved: %+v", wf.Status)
	}
}

// Run pods have no route that decides a workflow proposal.
func TestInternalAPIHasNoWorkflowProposalApproval(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(listCRDTestScheme(t)).WithObjects(proposalWorkflow()).WithStatusSubresource(&agentorcav1alpha1.AgentWorkflow{}).Build()
	k := k8sfake.NewClientset()
	k.PrependReactor("create", "tokenreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.TokenReview{Status: authv1.TokenReviewStatus{
			Authenticated: true, User: authv1.UserInfo{Username: "system:serviceaccount:default:agent"},
		}}, nil
	})
	s := &Server{crdClient: c, k8s: k}
	req := httptest.NewRequest(http.MethodPost, "/workflow/default/wf/approve-proposal", strings.NewReader(`{"proposalIndex":0,"approved":true}`))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("pod approve-proposal = %d, want 404", rec.Code)
	}
	var wf agentorcav1alpha1.AgentWorkflow
	_ = c.Get(context.Background(), client.ObjectKey{Name: "wf", Namespace: "default"}, &wf)
	if !wf.Status.ProposalLog[0].PendingHumanApproval {
		t.Fatal("a pod decided the proposal")
	}
}
