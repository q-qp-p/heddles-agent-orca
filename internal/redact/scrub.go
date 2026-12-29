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
	"regexp"
	"strings"
)

// Pattern-based secret scrubbing complements the exact-match Registry.
// Exact-match redaction catches credentials registered by this process;
// ScrubSecrets catches credentials that originate outside the process (such as
// tokens echoed in a sandboxed CLI's tool arguments, stdout, or URLs) before
// trace events are persisted to Redis or PostgreSQL.
//
// Every replacement preserves JSON string framing (it never injects unescaped
// quotes or backslashes) so valid JSON trace payloads remain valid JSON.
var (
	// PEM private key blocks (handles both raw newlines and JSON-escaped \n).
	pemPrivateKeyRe = regexp.MustCompile(
		`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`,
	)

	// HTTP Authorization / Proxy-Authorization headers with Bearer or Basic credentials.
	authHeaderRe = regexp.MustCompile(
		`(?i)((?:proxy-)?authorization\s*[:=]\s*(?:bearer|basic)\s+)([A-Za-z0-9._~+/=-]{8,})`,
	)

	// Standalone Bearer tokens (e.g. `-H "Bearer <tok>"` or JSON `"Bearer <tok>"`).
	bearerTokenRe = regexp.MustCompile(
		`(?i)(\bbearer\s+)([A-Za-z0-9._~+/=-]{16,})`,
	)

	// Three-segment JWTs (eyJ... . eyJ... . sig).
	jwtRe = regexp.MustCompile(
		`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`,
	)

	// Well-known provider, SCM, and cloud credential prefixes.
	providerSecretRe = regexp.MustCompile(
		`\b(?:` +
			`sk-ant-[A-Za-z0-9_-]{16,}` +
			`|sk-(?:proj-|svcacct-|live-|test-)?[A-Za-z0-9_-]{20,}` +
			`|(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}` +
			`|github_pat_[A-Za-z0-9_]{22,}` +
			`|AIza[0-9A-Za-z_-]{35}` +
			`|(?:AKIA|ASIA)[0-9A-Z]{16}` +
			`|xox[baprs]-[0-9A-Za-z-]{10,}` +
			`)\b`,
	)

	// URLs with embedded user:password@ credentials.
	urlCredsRe = regexp.MustCompile(
		`((?:https?|rediss?|postgres(?:ql)?|mysql|mongodb(?:\+srv)?|amqps?|ftps?)://[^:@/\s"'\\]+:)([^@/\s"'\\]+)(@)`,
	)

	// Sensitive JSON string key-value pairs (keeps key name, masks value).
	// Specifically avoids token-count keys such as inputTokens/thinkingTokens/totalTokens.
	jsonSecretKVRe = regexp.MustCompile(
		`(?i)("` +
			`(?:[a-z0-9_.-]*(?:api[_-]?key|apikey|access[_-]?token|refresh[_-]?token|auth[_-]?token|bearer[_-]?token|id[_-]?token|session[_-]?token|router[_-]?token|git[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|passwd|password|authorization|cookie)` +
			`|(?:token|secret))` +
			`"\s*:\s*")((?:\\.|[^"\\]){4,})(")`,
	)

	// Escaped JSON key-value pairs inside a nested JSON string (e.g. harness tool input):
	// \"api_key\":\"secret\" -> \"api_key\":\"[REDACTED]\".
	escapedJSONSecretKVRe = regexp.MustCompile(
		`(?i)(\\"` +
			`(?:[a-z0-9_.-]*(?:api[_-]?key|apikey|access[_-]?token|refresh[_-]?token|auth[_-]?token|bearer[_-]?token|id[_-]?token|session[_-]?token|router[_-]?token|git[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|passwd|password|authorization|cookie)` +
			`|(?:token|secret))` +
			`\\"\s*:\s*\\")((?:\\\\.|[^"\\]){4,})(\\")`,
	)

	// Env / CLI assignments such as API_KEY=abcd1234, GIT_TOKEN=xyz, password=hunter2.
	envSecretKVRe = regexp.MustCompile(
		`(?i)\b([A-Z0-9_]*(?:API_KEY|APIKEY|ACCESS_TOKEN|REFRESH_TOKEN|AUTH_TOKEN|ROUTER_TOKEN|GIT_TOKEN|CLIENT_SECRET|PRIVATE_KEY|SECRET_KEY|PASSWORD|PASSWD|SECRET|TOKEN)=)([^\s'"&;,}{\\]{4,})`,
	)
)

// ScrubSecrets replaces common credential patterns in s with Mask while
// keeping surrounding structure (such as JSON framing and key names) intact.
func ScrubSecrets(s string) string {
	if s == "" {
		return s
	}
	s = pemPrivateKeyRe.ReplaceAllString(s, Mask)
	s = authHeaderRe.ReplaceAllString(s, "${1}"+Mask)
	s = bearerTokenRe.ReplaceAllString(s, "${1}"+Mask)
	s = jwtRe.ReplaceAllString(s, Mask)
	s = providerSecretRe.ReplaceAllString(s, Mask)
	s = urlCredsRe.ReplaceAllString(s, "${1}"+Mask+"${3}")
	s = jsonSecretKVRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := jsonSecretKVRe.FindStringSubmatch(match)
		if len(parts) != 4 || parts[2] == Mask {
			return match
		}
		return parts[1] + Mask + parts[3]
	})
	s = escapedJSONSecretKVRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := escapedJSONSecretKVRe.FindStringSubmatch(match)
		if len(parts) != 4 || parts[2] == Mask {
			return match
		}
		return parts[1] + Mask + parts[3]
	})
	s = envSecretKVRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := envSecretKVRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		val := parts[2]
		if val == Mask || isShellVarRef(val) {
			return match
		}
		return parts[1] + Mask
	})
	return s
}

// isShellVarRef reports whether val is a shell variable reference like $TOKEN or ${TOKEN}.
func isShellVarRef(val string) bool {
	if len(val) < 2 || val[0] != '$' {
		return false
	}
	c := val[1]
	return c == '{' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
}

// TraceEvent applies both the process's exact-match secret registry and
// pattern-based secret scrubbing to a serialized trace event before storage.
func TraceEvent(eventJSON string) string {
	return ScrubSecrets(String(eventJSON))
}

// ScrubField applies exact-match and pattern-based scrubbing to a single field.
// It is an alias for TraceEvent intended for callers scrubbing plain text fields.
func ScrubField(s string) string {
	return strings.Clone(ScrubSecrets(String(s)))
}
