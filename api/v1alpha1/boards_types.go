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

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// BoardPolicy controls whether an Agent may join, read, write, or be woken by Agent Boards.
// +kubebuilder:validation:Enum=tenant;restricted;isolated
type BoardPolicy string

const (
	// BoardPolicyTenant permits collaboration with any non-isolated agent in the same tenant
	// (subject to TenantConfig allowedNamespaces / allowedAgents and bilateral consent).
	BoardPolicyTenant BoardPolicy = "tenant"
	// BoardPolicyRestricted permits collaboration only with agents listed in AllowPeers.
	BoardPolicyRestricted BoardPolicy = "restricted"
	// BoardPolicyIsolated prohibits all board participation and wakes.
	BoardPolicyIsolated BoardPolicy = "isolated"
)

// Board KEM names for TenantBoardsSpec.KEM.
const (
	BoardKEMHybrid = "mlkem1024-p384"
	BoardKEMPure   = "mlkem1024"
)

// Defaults applied by code when the optional TenantBoardsSpec fields are unset.
const (
	DefaultMaxWakesPerBoard int32 = 1000000
	MaxMaxWakesPerBoard     int32 = 2147483646 // one below math.MaxInt32
	DefaultBoardRetention   int32 = 90
)

// AgentBoardsSpec tunes how one Agent takes part in Agent Boards. An Agent with
// no spec.boards collaborates with any same-tenant peer by default.
// +kubebuilder:validation:XValidation:rule="!has(self.allowPeers) || size(self.allowPeers) == 0 || !has(self.policy) || self.policy == 'restricted'",message="allowPeers only applies when policy is restricted"
type AgentBoardsSpec struct {
	// Policy overrides TenantConfig.spec.boards.defaultPolicy for this Agent.
	// Unset inherits the tenant default ("tenant").
	// +optional
	Policy BoardPolicy `json:"policy,omitempty"`

	// AllowPeers lists peer agent names ("<name>" in the same namespace, or "<ns>/<name>")
	// permitted to collaborate with this Agent when its effective policy is "restricted".
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	AllowPeers []string `json:"allowPeers,omitempty"`

	// AllowWake controls whether posting to a board may automatically wake this Agent.
	// Defaults to true. Set false for agents that should only join when explicitly started.
	// +optional
	AllowWake *bool `json:"allowWake,omitempty"`
}

// TenantBoardsSpec configures Agent Boards for a tenant.
//
// There is deliberately no field to turn boards, human audit or human posting
// off: every board message and artifact is always wrapped to the tenant audit
// key, and authorized humans can always read and steer. Do not add one.
type TenantBoardsSpec struct {
	// DefaultPolicy sets the baseline policy for Agents in this tenant that omit spec.boards.policy.
	// "tenant" (default) lets same-tenant agents collaborate without extra YAML.
	// "restricted" puts the tenant in zero-trust mode requiring explicit allowPeers on each Agent.
	// +kubebuilder:validation:Enum=tenant;restricted
	// +kubebuilder:default=tenant
	// +optional
	DefaultPolicy BoardPolicy `json:"defaultPolicy,omitempty"`

	// KEM selects the HPKE Key Encapsulation Mechanism used for newly provisioned keys.
	// "mlkem1024-p384" (default) uses hybrid ML-KEM-1024 + P-384.
	// "mlkem1024" uses pure ML-KEM-1024 for strict CNSA 2.0-only environments.
	// +kubebuilder:validation:Enum=mlkem1024-p384;mlkem1024
	// +kubebuilder:default=mlkem1024-p384
	// +optional
	KEM string `json:"kem,omitempty"`

	// MaxWakesPerBoard bounds total automatic agent wakes across a single board's lifetime.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2147483646
	// +kubebuilder:default=1000000
	// +optional
	MaxWakesPerBoard int32 `json:"maxWakesPerBoard,omitempty"`

	// IdleSandboxTTL controls how long an idle per-(board, agent) OpenShell sandbox stays warm
	// between wakes before IdleReclaimer tears it down. Default 15m.
	// +optional
	IdleSandboxTTL *metav1.Duration `json:"idleSandboxTTL,omitempty"`

	// RetentionDays controls closed board message/artifact retention. Default 90.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=90
	// +optional
	RetentionDays int32 `json:"retentionDays,omitempty"`
}

// AgentRunBoardRef binds a board-woken AgentRun to its board and optional persistent sandbox.
// Set only by the operator's wake dispatcher or controller; the AgentRun admission
// webhook rejects any other writer.
type AgentRunBoardRef struct {
	// BoardID is the board that woke this run.
	// +kubebuilder:validation:MinLength=1
	BoardID string `json:"boardID"`
	// +optional
	TriggerMsgID string `json:"triggerMsgID,omitempty"`
	// +optional
	SandboxName string `json:"sandboxName,omitempty"`
	// +optional
	SandboxID string `json:"sandboxID,omitempty"`
	// +optional
	ResumeSessionID string `json:"resumeSessionID,omitempty"`
}
