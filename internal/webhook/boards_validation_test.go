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

package webhook

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
)

func TestAgentRunBoardOnlyOperatorMayWrite(t *testing.T) {
	const op = "system:serviceaccount:agent-orca-system:agent-orca-controller"
	withBoard := &agentorcav1alpha1.AgentRun{Spec: agentorcav1alpha1.AgentRunSpec{Board: &agentorcav1alpha1.AgentRunBoardRef{BoardID: "b1"}}}
	plain := &agentorcav1alpha1.AgentRun{}
	other := &agentorcav1alpha1.AgentRun{Spec: agentorcav1alpha1.AgentRunSpec{Board: &agentorcav1alpha1.AgentRunBoardRef{BoardID: "b2"}}}
	cases := []struct {
		name       string
		run, old   *agentorcav1alpha1.AgentRun
		isOperator bool
		wantErr    bool
	}{
		{"user creates plain run", plain, nil, false, false},
		{"user creates board run", withBoard, nil, false, true},
		{"operator creates board run", withBoard, nil, true, false},
		{"user rebinds board", other, withBoard, false, true},
		{"user clears board", plain, withBoard, false, true},
		{"user updates unrelated field of board run", withBoard, withBoard, false, false},
		{"operator rebinds", other, withBoard, true, false},
		{"operator empty boardID", &agentorcav1alpha1.AgentRun{Spec: agentorcav1alpha1.AgentRunSpec{Board: &agentorcav1alpha1.AgentRunBoardRef{}}}, nil, true, true},
	}
	for _, c := range cases {
		err := validateAgentRunBoard(c.run, c.old, "someone", c.isOperator)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err=%v wantErr=%v", c.name, err, c.wantErr)
		}
	}
	for _, c := range []struct {
		ns, sa, user string
		want         bool
	}{
		{"agent-orca-system", "agent-orca-controller", op, true},
		{"agent-orca-system", "agent-orca-controller", "system:serviceaccount:agent-orca-system:other", false},
		{"agent-orca-system", "", "system:serviceaccount:agent-orca-system:anything", true},
		{"", "", op, false}, // unconfigured operator identity fails closed
		{"agent-orca-system", "agent-orca-controller", "system:serviceaccount:evil:agent-orca-controller", false},
		{"agent-orca-system", "agent-orca-controller", "alice", false},
	} {
		if got := isOperatorUser(c.ns, c.sa, c.user); got != c.want {
			t.Errorf("isOperatorUser(%q,%q,%q)=%v", c.ns, c.sa, c.user, got)
		}
	}
}

func TestValidateAgentBoards(t *testing.T) {
	cases := []struct {
		name    string
		spec    *agentorcav1alpha1.AgentBoardsSpec
		wantErr string
	}{
		{"nil", nil, ""},
		{"restricted with peers", &agentorcav1alpha1.AgentBoardsSpec{Policy: "restricted", AllowPeers: []string{"a", "team-b/b"}}, ""},
		{"unset policy with peers (tenant default may be restricted)", &agentorcav1alpha1.AgentBoardsSpec{AllowPeers: []string{"a"}}, ""},
		{"isolated", &agentorcav1alpha1.AgentBoardsSpec{Policy: "isolated"}, ""},
		{"bad policy", &agentorcav1alpha1.AgentBoardsSpec{Policy: "open"}, "must be one of"},
		{"peers with tenant policy", &agentorcav1alpha1.AgentBoardsSpec{Policy: "tenant", AllowPeers: []string{"a"}}, "only applies when policy is restricted"},
		{"peers with isolated policy", &agentorcav1alpha1.AgentBoardsSpec{Policy: "isolated", AllowPeers: []string{"a"}}, "only applies"},
		{"bad peer name", &agentorcav1alpha1.AgentBoardsSpec{Policy: "restricted", AllowPeers: []string{"Bad_Name"}}, "agent name"},
		{"bad peer ns", &agentorcav1alpha1.AgentBoardsSpec{Policy: "restricted", AllowPeers: []string{"Bad NS/a"}}, "namespace"},
		{"empty peer", &agentorcav1alpha1.AgentBoardsSpec{Policy: "restricted", AllowPeers: []string{""}}, "agent name"},
		{"duplicate peer", &agentorcav1alpha1.AgentBoardsSpec{Policy: "restricted", AllowPeers: []string{"a", "a"}}, "twice"},
	}
	for _, c := range cases {
		err := validateAgentBoards(c.spec)
		if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: err=%v want %q", c.name, err, c.wantErr)
		}
	}
}

func TestValidateTenantBoards(t *testing.T) {
	neg := &metav1.Duration{Duration: -time.Second}
	ok := &metav1.Duration{Duration: 15 * time.Minute}
	cases := []struct {
		name    string
		spec    *agentorcav1alpha1.TenantBoardsSpec
		wantErr string
	}{
		{"nil", nil, ""},
		{"empty", &agentorcav1alpha1.TenantBoardsSpec{}, ""},
		{"full", &agentorcav1alpha1.TenantBoardsSpec{DefaultPolicy: "restricted", KEM: "mlkem1024", MaxWakesPerBoard: 2147483646, RetentionDays: 1, IdleSandboxTTL: ok}, ""},
		{"isolated default not allowed", &agentorcav1alpha1.TenantBoardsSpec{DefaultPolicy: "isolated"}, "tenant or restricted"},
		{"bad kem", &agentorcav1alpha1.TenantBoardsSpec{KEM: "x25519"}, "kem"},
		{"wakes too high", &agentorcav1alpha1.TenantBoardsSpec{MaxWakesPerBoard: 2147483647}, "maxWakesPerBoard"},
		{"wakes negative", &agentorcav1alpha1.TenantBoardsSpec{MaxWakesPerBoard: -1}, "maxWakesPerBoard"},
		{"retention negative", &agentorcav1alpha1.TenantBoardsSpec{RetentionDays: -1}, "retentionDays"},
		{"ttl negative", &agentorcav1alpha1.TenantBoardsSpec{IdleSandboxTTL: neg}, "idleSandboxTTL"},
	}
	for _, c := range cases {
		err := validateTenantBoards(c.spec)
		if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: err=%v want %q", c.name, err, c.wantErr)
		}
	}
}
