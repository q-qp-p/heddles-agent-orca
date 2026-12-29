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

package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScrubSecrets_Patterns(t *testing.T) {
	jwt := "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyLTEyMzQ1Njc4OTAifQ.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	anthropicKey := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	openaiKey := "sk-proj-abcdefghijklmnopqrstuvwxyz0123456789"
	ghToken := "ghp_1234567890abcdefghij1234567890abcdef"
	ghPat := "github_pat_11AAAAAA0123456789abcdef_0123456789abcdef"
	googleKey := "AIzaSyD-0123456789abcdef0123456789abcde"
	awsKey := "AKIAIOSFODNN7EXAMPLE"
	slackKey := "xoxb-1234567890-1234567890-abcdef123456"
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAtestkey\n-----END RSA PRIVATE KEY-----"

	cases := []struct {
		name     string
		in       string
		mustHide string
		mustKeep string
	}{
		{
			name:     "authorization bearer header",
			in:       `curl -H "Authorization: Bearer supersecretvalue123" https://api.example.com`,
			mustHide: "supersecretvalue123",
			mustKeep: "Authorization: Bearer [REDACTED]",
		},
		{
			name:     "authorization basic header",
			in:       `Authorization: Basic dXNlcjpwYXNzMTIzNDU=`,
			mustHide: "dXNlcjpwYXNzMTIzNDU=",
			mustKeep: "Authorization: Basic [REDACTED]",
		},
		{
			name:     "jwt",
			in:       `token was ` + jwt + ` ok`,
			mustHide: "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			mustKeep: "[REDACTED]",
		},
		{
			name:     "anthropic api key",
			in:       `key=` + anthropicKey,
			mustHide: anthropicKey,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "openai api key",
			in:       `used ` + openaiKey,
			mustHide: openaiKey,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "github classic token",
			in:       `git clone https://` + ghToken + `@github.com/org/repo`,
			mustHide: ghToken,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "github fine-grained pat",
			in:       `pat ` + ghPat,
			mustHide: ghPat,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "google api key",
			in:       `AI key ` + googleKey,
			mustHide: googleKey,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "aws access key",
			in:       `aws ` + awsKey,
			mustHide: awsKey,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "slack token",
			in:       `slack ` + slackKey,
			mustHide: slackKey,
			mustKeep: "[REDACTED]",
		},
		{
			name:     "pem private key",
			in:       "key:\n" + pem + "\ndone",
			mustHide: "MIIEpAIBAAKCAQEAtestkey",
			mustKeep: "[REDACTED]",
		},
		{
			name:     "url credentials",
			in:       `postgres://alice:s3cr3tpass@db.internal:5432/app`,
			mustHide: "s3cr3tpass",
			mustKeep: "postgres://alice:[REDACTED]@db.internal:5432/app",
		},
		{
			name:     "json kv fields",
			in:       `{"api_key":"my-secret-api-key","password":"hunter2","client_secret":"cs_12345","token":"tok-9876"}`,
			mustHide: "hunter2",
			mustKeep: `"password":"[REDACTED]"`,
		},
		{
			name:     "nested escaped json kv inside harness tool input",
			in:       `{"type":"harness","kind":"tool_use","input":"{\"api_key\":\"nested-secret-999\",\"path\":\"/tmp/a\"}"}`,
			mustHide: "nested-secret-999",
			mustKeep: `\"api_key\":\"[REDACTED]\"`,
		},
		{
			name:     "env assignment in shell command",
			in:       `GIT_TOKEN=supersecrettok123 git push`,
			mustHide: "supersecrettok123",
			mustKeep: "GIT_TOKEN=[REDACTED] git push",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubSecrets(tc.in)
			if strings.Contains(got, tc.mustHide) {
				t.Errorf("secret leaked in %q", got)
			}
			if !strings.Contains(got, tc.mustKeep) {
				t.Errorf("got %q, want substring %q", got, tc.mustKeep)
			}
		})
	}
}

func TestScrubSecrets_PreservesHarmlessTraceJSON(t *testing.T) {
	ev := `{"type":"harness","kind":"result","turns":2,"usage":{"inputTokens":9363,"outputTokens":81,"thinkingTokens":55,"cacheReadTokens":7306},"text":"read https://example.com:443/docs and used $AGENTORCA_GIT_TOKEN"}`
	got := ScrubSecrets(ev)
	if got != ev {
		t.Fatalf("harmless trace JSON was altered:\ngot:  %s\nwant: %s", got, ev)
	}
	if !json.Valid([]byte(got)) {
		t.Fatalf("output is not valid JSON: %s", got)
	}
}

func TestTraceEvent_CombinesRegistryAndPatternsAndKeepsValidJSON(t *testing.T) {
	regSecret := "custom-unpatterned-secret-value-xyz"
	Register(regSecret)
	defer Forget(regSecret)

	raw, err := json.Marshal(map[string]any{
		"type":  "harness",
		"kind":  "tool_use",
		"tool":  "Bash",
		"input": `{"command":"curl -H 'Authorization: Bearer my-bearer-token-999' https://u:p4ssw0rd@host/api && echo ` + regSecret + `"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := TraceEvent(string(raw))
	if !json.Valid([]byte(got)) {
		t.Fatalf("scrubbed trace event is not valid JSON: %s", got)
	}
	for _, secret := range []string{regSecret, "my-bearer-token-999", "p4ssw0rd"} {
		if strings.Contains(got, secret) {
			t.Errorf("secret %q leaked in %s", secret, got)
		}
	}
	// Idempotent on second pass.
	if again := TraceEvent(got); again != got {
		t.Errorf("TraceEvent not idempotent:\nfirst:  %s\nsecond: %s", got, again)
	}
}
