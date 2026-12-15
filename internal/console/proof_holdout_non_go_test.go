package console

import (
	"encoding/json"
)

// specRedChecks is a red-checks merge request's spec on head abc123.
func specRedChecks() json.RawMessage {
	return json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["the checks are red"]}`)
}
