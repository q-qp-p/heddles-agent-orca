package state

import (
	"encoding/json"
	"strings"
	"time"
)

// stampTraceTime gives a trace event that carries no "time" the time it was
// stored, so a reader does not show the time it was read instead. An event's own
// time is kept, and anything that is not a JSON object is returned unchanged.
func stampTraceTime(eventJSON string, now time.Time) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(eventJSON), &fields); err != nil || fields == nil {
		return eventJSON
	}
	if _, ok := fields["time"]; ok {
		return eventJSON
	}
	rest := strings.TrimPrefix(strings.TrimSpace(eventJSON), "{")
	if len(fields) > 0 {
		rest = "," + rest
	}
	return `{"time":"` + now.UTC().Format(time.RFC3339Nano) + `"` + rest
}
