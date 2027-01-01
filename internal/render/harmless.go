package render

import (
	"encoding/json"
	"slices"
	"strconv"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// harmless tells whether an entry of the policy's list covers difference l. No
// entry covers the base layer, nor an object whose values code cannot see.
func (s sorter) harmless(was, is object, l leaf) bool {
	if s.isBase(was) || s.isBase(is) || was.opaque || is.opaque {
		return false
	}
	return slices.ContainsFunc(s.lists.Harmless, func(h policy.HarmlessChange) bool {
		return s.in(h.Objects, is.id) &&
			slices.ContainsFunc(h.Fields, func(g string) bool { return policy.MatchParts(g, l.path) }) &&
			holds(h.When, l)
	})
}

// The bounds of a harmless value: an amount up to maxGrowth times the old one,
// and a time up to maxSeconds.
const (
	maxGrowth  = 4
	maxSeconds = 60
)

// defaultSeconds are Kubernetes' values of the times that a health check leaves
// out.
var defaultSeconds = map[string]int64{"timeoutSeconds": 1, "periodSeconds": 10}

// holds measures condition when on the two values of l.
func holds(when string, l leaf) bool {
	switch when {
	case policy.WhenAmount:
		was, ok := amount(l.before)
		is, good := amount(l.after)
		if !ok || !good || was.Sign() <= 0 || is.Cmp(was) < 0 {
			return false
		}
		most := was.DeepCopy()
		for range maxGrowth - 1 {
			most.Add(was)
		}
		return is.Cmp(most) <= 0
	case policy.WhenSeconds:
		was, ok := whole(l.before)
		if l.before == nil {
			was, ok = defaultSeconds[l.path[len(l.path)-1]]
		}
		is, good := whole(l.after)
		return ok && good && is >= was && is <= maxSeconds
	}
	return false
}

func amount(v any) (resource.Quantity, bool) {
	s, ok := v.(string)
	if n, number := v.(json.Number); number {
		s, ok = n.String(), true
	}
	q, err := resource.ParseQuantity(s)
	return q, ok && err == nil
}

func whole(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return i, err == nil
}
