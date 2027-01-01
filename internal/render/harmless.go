package render

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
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
			holds(h.When, was, is, l)
	})
}

// holds measures condition when on the two values of l.
func holds(when string, was, is object, l leaf) bool {
	both := func(good func(any) bool) bool { return good(l.before) && good(l.after) }
	switch when {
	case policy.WhenNew:
		return l.before == nil && l.after != nil
	case policy.WhenAmount:
		return both(isAmount)
	case policy.WhenNumber:
		return both(func(v any) bool { n, ok := whole(v); return v == nil || ok && n >= 0 })
	case policy.WhenDuration:
		return both(func(v any) bool {
			text, _ := v.(string)
			d, err := time.ParseDuration(text)
			return err == nil && d > 0
		})
	case policy.WhenCopies:
		return both(func(v any) bool { n, ok := whole(v); return ok && n >= 1 }) && !hasDisk(was) && !hasDisk(is)
	case policy.WhenWeekly:
		return both(func(v any) bool { text, _ := v.(string); return runsWeekly(text, time.Now().UTC()) })
	}
	return false
}

func isAmount(v any) bool {
	var s string
	switch v := v.(type) {
	case string:
		s = v
	case json.Number:
		s = v.String()
	}
	q, err := resource.ParseQuantity(s)
	return err == nil && q.Sign() > 0
}

func whole(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return i, err == nil
}

// hasDisk tells whether the copies of a program share a disk or hold one each.
func hasDisk(o object) bool {
	if o.kind() != "Deployment" {
		return true
	}
	keys := keysOf(child(o.body, "spec")["template"])
	return slices.Contains(keys, "persistentVolumeClaim") || slices.Contains(keys, "hostPath") || slices.Contains(keys, "volumeClaimTemplate")
}

// runsWeekly tells whether schedule runs at least once in each 7 days of the
// year after now.
func runsWeekly(schedule string, now time.Time) bool {
	if strings.Contains(schedule, "TZ=") {
		return false // Kubernetes refuses it
	}
	sched, err := cron.ParseStandard(schedule)
	if err != nil {
		return false
	}
	for last, end := now, now.AddDate(1, 0, 0); last.Before(end); {
		next := sched.Next(last)
		if next.IsZero() || next.Sub(last) > 7*24*time.Hour {
			return false
		}
		last = next
	}
	return true
}
