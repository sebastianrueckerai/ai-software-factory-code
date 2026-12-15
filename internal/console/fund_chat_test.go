package console

import (
	"testing"
)

// fundRig is a rig over the capped card t-e of 2 EUR, which its budget
// refusal holds; the policy's task maximum is 5 EUR.
func fundRig(t *testing.T) *rig {
	r := newRig(t)
	cappedCard(r, t)
	return r
}
