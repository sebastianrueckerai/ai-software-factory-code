package console

import (
	"encoding/json"
	"errors"
)

func refusedWith(err error) *refusal {
	var no *refusal
	if errors.As(err, &no) {
		return no
	}
	return nil
}

// usage is a stream's final usage chunk with the call's own cost.
func usage(eur float64) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{}, "usage": map[string]any{"cost": eur}})
	return string(b)
}
