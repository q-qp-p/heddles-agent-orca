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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/router"
)

func TestHindsightConfig(t *testing.T) {
	const defaultURL = "http://hindsight-api.hindsight.svc:8888"
	withMemory := func(h *agentorcav1alpha1.HindsightMemoryConfig) *agentorcav1alpha1.Agent {
		return &agentorcav1alpha1.Agent{Spec: agentorcav1alpha1.AgentSpec{
			Memory: &agentorcav1alpha1.AgentMemoryConfig{Hindsight: h},
		}}
	}
	tests := []struct {
		name                 string
		agent                *agentorcav1alpha1.Agent
		defaultRecallTimeout time.Duration
		want                 router.HindsightConfig
	}{
		{"no memory block is off", &agentorcav1alpha1.Agent{}, 5 * time.Second, router.HindsightConfig{}},
		{"memory without hindsight is off", withMemory(nil), 5 * time.Second, router.HindsightConfig{}},
		{"explicitly disabled is off", withMemory(&agentorcav1alpha1.HindsightMemoryConfig{Enabled: false}),
			5 * time.Second, router.HindsightConfig{}},
		{"enabled gets the defaults when operator timeout unset", withMemory(&agentorcav1alpha1.HindsightMemoryConfig{Enabled: true}),
			0, router.HindsightConfig{Enabled: true, URL: defaultURL, BankIDTemplate: "{namespace}--{agent-name}", RecallBudget: 5, RecallMaxTokens: 1024}},
		{"operator default recallTimeout applies when agent omits it", withMemory(&agentorcav1alpha1.HindsightMemoryConfig{Enabled: true}),
			5 * time.Second, router.HindsightConfig{Enabled: true, URL: defaultURL, BankIDTemplate: "{namespace}--{agent-name}", RecallBudget: 5, RecallMaxTokens: 1024, RecallTimeout: 5 * time.Second}},
		{"agent settings win including recallTimeout", withMemory(&agentorcav1alpha1.HindsightMemoryConfig{
			Enabled: true, URL: "http://h:1", BankIDTemplate: "{namespace}--{deployment}", RecallBudget: 9, RecallMaxTokens: 512,
			RecallTimeout: &metav1.Duration{Duration: 7 * time.Second}, RetainOnEveryTurn: true,
		}), 5 * time.Second, router.HindsightConfig{
			Enabled: true, URL: "http://h:1", BankIDTemplate: "{namespace}--{deployment}", RecallBudget: 9, RecallMaxTokens: 512,
			RecallTimeout: 7 * time.Second, RetainOnEveryTurn: true,
		}},
		{"non-positive agent recallTimeout falls back to operator default", withMemory(&agentorcav1alpha1.HindsightMemoryConfig{
			Enabled: true, RecallTimeout: &metav1.Duration{Duration: 0},
		}), 5 * time.Second, router.HindsightConfig{
			Enabled: true, URL: defaultURL, BankIDTemplate: "{namespace}--{agent-name}", RecallBudget: 5, RecallMaxTokens: 1024,
			RecallTimeout: 5 * time.Second,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hindsightConfig(tt.agent, defaultURL, tt.defaultRecallTimeout); got != tt.want {
				t.Errorf("config = %+v\nwant %+v", got, tt.want)
			}
		})
	}
}
