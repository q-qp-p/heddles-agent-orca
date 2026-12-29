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

package apiserver

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/tenancy"
)

// parseWorkflowProposalPath reads /api/workflows/{namespace}/{name}/approve-proposal.
func parseWorkflowProposalPath(path string) (ns, name string, ok bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/api/workflows/"), "/")
	if len(parts) != 3 || parts[2] != "approve-proposal" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// handleApproveWorkflowProposal approves or rejects a pending workflow step
// proposal. It is a UI/API decision: run pods have no route to it.
func (s *UIServer) handleApproveWorkflowProposal(w http.ResponseWriter, r *http.Request, namespace, workflowName string) {
	if !requireRole(w, r, tenancy.RoleAdmin) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ProposalIndex int  `json:"proposalIndex"`
		Approved      bool `json:"approved"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "reading body", http.StatusBadRequest)
		return
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, fmt.Sprintf("invalid JSON: %v", err), http.StatusBadRequest)
		return
	}

	var wf agentorcav1alpha1.AgentWorkflow
	if err := s.crdClient.Get(r.Context(), client.ObjectKey{Name: workflowName, Namespace: namespace}, &wf); err != nil || !canWrite(r.Context(), &wf, "AgentWorkflow") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	if req.ProposalIndex < 0 || req.ProposalIndex >= len(wf.Status.ProposalLog) {
		http.Error(w, "invalid proposalIndex", http.StatusBadRequest)
		return
	}
	proposal := &wf.Status.ProposalLog[req.ProposalIndex]
	if !proposal.PendingHumanApproval {
		http.Error(w, "proposal is not pending human approval", http.StatusBadRequest)
		return
	}

	proposal.PendingHumanApproval = false
	proposal.Approved = req.Approved
	if req.Approved {
		proposal.Reason = "approved by human"
		wf.Status.DynamicSteps = append(wf.Status.DynamicSteps, proposal.ProposedStep)
		wf.Status.DynamicStepStatuses = append(wf.Status.DynamicStepStatuses, agentorcav1alpha1.WorkflowStepStatus{
			Name:   proposal.ProposedStep.Name,
			Phase:  agentorcav1alpha1.WorkflowStepPhasePending,
			Source: "dynamic",
		})
	} else {
		proposal.Reason = "rejected by human"
	}

	if err := s.crdClient.Status().Update(r.Context(), &wf); err != nil {
		http.Error(w, fmt.Sprintf("updating workflow status: %v", err), http.StatusInternalServerError)
		return
	}

	slog.Info("workflow proposal human decision", "workflow", workflowName,
		"step", proposal.ProposedStep.Name, "approved", req.Approved)
	w.WriteHeader(http.StatusNoContent)
}
