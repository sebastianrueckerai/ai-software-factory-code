package alerts

import (
	"bytes"
	"encoding/json"
)

// LastStep is the timeline's last step named step, nil when none.
func LastStep(timeline []byte, step string) map[string]any {
	lines := bytes.Split(timeline, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var m map[string]any
		if json.Unmarshal(lines[i], &m) == nil && m["step"] == step {
			return m
		}
	}
	return nil
}
