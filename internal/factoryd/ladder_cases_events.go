package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// RequestRow is the approval_requested row of request a: its case's facts
// (RequestCase) and its kind.
func RequestRow(a kernel.ApprovalRequest) (map[string]any, error) {
	c, err := RequestCase(a)
	if err != nil {
		return nil, err
	}
	c.Facts["kind"] = a.Kind
	return c.Facts, nil
}
