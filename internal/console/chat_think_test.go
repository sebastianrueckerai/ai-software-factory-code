package console

import (
	"encoding/json"
)

// thinks is a reasoning delta of the chat's model (the thinking-fold
// plan): the reasoning_content premium and the GLM classes send beside
// their text.
func thinks(s string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"reasoning_content": s}}}})
	return string(b)
}
