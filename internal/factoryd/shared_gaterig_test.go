package factoryd

import (
	"context"
	"strings"

	"github.com/stretchr/testify/mock"
)

// onDecideTrack answers DecideTrack with res and err and records each
// call, with the count screened points to (nil: none).
func (h *workflowHarness) onDecideTrack(screened *int, res TrackResult, err error) *[]trackCall {
	var calls []trackCall
	h.env.OnActivity(ActivityDecideTrack, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, info []string) (TrackResult, error) {
			c := trackCall{sessions: len(h.sessions), info: strings.Join(info, "|")}
			if screened != nil {
				c.screened = *screened
			}
			calls = append(calls, c)
			return res, err
		})
	return &calls
}

// onBecomePlan answers BecomePlan with res and counts its calls.

// onBecomePlan answers BecomePlan with res and counts its calls.
func (h *workflowHarness) onBecomePlan(res PlanSwitchResult) *int {
	n := 0
	h.env.OnActivity(ActivityBecomePlan, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, sw PlanSwitch) (PlanSwitchResult, error) {
			n++
			return res, nil
		})
	return &n
}

// onThinIssue answers ThinIssue with ask and counts its calls.
func (h *workflowHarness) onThinIssue(ask string) *int {
	n := 0
	h.env.OnActivity(ActivityThinIssue, mock.Anything, "t1").Return(
		func(ctx context.Context, taskID string) (string, error) {
			n++
			return ask, nil
		})
	return &n
}

// A thin issue (the label model's yes at 0.9) files the fixed question to
// its author and starts no session: no answer in 14 days closes it as not
// reproducible, unrouted.
// trackCall is a DecideTrack call: the sessions and the screenings that
// ran before it, and the answers it was given, joined by "|".
type trackCall struct {
	sessions, screened int
	info               string
}
