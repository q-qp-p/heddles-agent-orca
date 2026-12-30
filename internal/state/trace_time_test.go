package state

import (
	"testing"
	"time"
)

func TestStampTraceTime(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const stamp = `"time":"2026-01-02T03:04:05Z"`
	for in, want := range map[string]string{
		`{"type":"done"}`:                  `{` + stamp + `,"type":"done"}`,
		`{}`:                               `{` + stamp + `}`,
		`{"type":"egress","time":"older"}`: `{"type":"egress","time":"older"}`,
		`not json`:                         `not json`,
		`null`:                             `null`,
	} {
		if got := stampTraceTime(in, now); got != want {
			t.Errorf("stampTraceTime(%q) = %q, want %q", in, got, want)
		}
	}
}
