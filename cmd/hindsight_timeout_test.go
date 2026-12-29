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

package main

import (
	"testing"
	"time"
)

func TestParseHindsightRecallTimeout(t *testing.T) {
	tests := []struct {
		name string
		val  string
		want time.Duration
	}{
		{name: "unset returns 0", val: "", want: 0},
		{name: "valid seconds", val: "5s", want: 5 * time.Second},
		{name: "valid milliseconds with whitespace", val: " 2500ms ", want: 2500 * time.Millisecond},
		{name: "zero returns 0", val: "0s", want: 0},
		{name: "negative returns 0", val: "-2s", want: 0},
		{name: "invalid returns 0", val: "bogus", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HINDSIGHT_RECALL_TIMEOUT", tt.val)
			if got := parseHindsightRecallTimeout(); got != tt.want {
				t.Fatalf("parseHindsightRecallTimeout(%q) = %v, want %v", tt.val, got, tt.want)
			}
		})
	}
}
