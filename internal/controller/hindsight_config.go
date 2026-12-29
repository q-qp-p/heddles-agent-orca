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
	"time"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/memory"
	"github.com/heddles/agent-orca/internal/router"
)

// defaultHindsightBankTemplate gives each Agent one bank, shared by its runs
// and deployments.
const defaultHindsightBankTemplate = memory.DefaultBankIDTemplate

// hindsightConfig is the model-router's hindsight settings for an Agent.
// Hindsight is opt-in: it runs only when the Agent sets spec.memory.hindsight
// (enabled defaults to true there). Recall and retain on every turn add
// latency and spend to every LLM call, and retaining a one-shot run's turns
// would carry its untrusted input into later runs. defaultURL and
// defaultRecallTimeout are the operator's configured defaults, used when the
// Agent leaves those fields unset.
func hindsightConfig(agent *agentorcav1alpha1.Agent, defaultURL string, defaultRecallTimeout time.Duration) router.HindsightConfig {
	if agent.Spec.Memory == nil || agent.Spec.Memory.Hindsight == nil || !agent.Spec.Memory.Hindsight.Enabled {
		return router.HindsightConfig{}
	}
	h := agent.Spec.Memory.Hindsight
	cfg := router.HindsightConfig{
		Enabled:           true,
		URL:               h.URL,
		BankIDTemplate:    h.BankIDTemplate,
		RecallBudget:      h.RecallBudget,
		RecallMaxTokens:   h.RecallMaxTokens,
		RetainOnEveryTurn: h.RetainOnEveryTurn,
	}
	if h.RecallTimeout != nil && h.RecallTimeout.Duration > 0 {
		cfg.RecallTimeout = h.RecallTimeout.Duration
	} else if defaultRecallTimeout > 0 {
		cfg.RecallTimeout = defaultRecallTimeout
	}
	if cfg.URL == "" {
		cfg.URL = defaultURL
	}
	if cfg.BankIDTemplate == "" {
		cfg.BankIDTemplate = defaultHindsightBankTemplate
	}
	if cfg.RecallBudget <= 0 {
		cfg.RecallBudget = 5
	}
	if cfg.RecallMaxTokens <= 0 {
		cfg.RecallMaxTokens = 1024
	}
	return cfg
}
