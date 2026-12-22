package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"

	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// SessionRecorder keeps the two session records: the full event history as
// one JSONL object per session under sessions/<task-id>/, re-PUT on every
// event so a killed session leaves its partial history durable in S3; and
// the compact restart state (findings + resume blob) in Postgres. Every
// event is scrubbed with scrub before it is kept.
type SessionRecorder struct {
	store   Store
	objects objects.ObjectStore
	scrub   *redact.Scrubber
	taskID  string
	id      string
	history bytes.Buffer
}

func NewSessionRecorder(ctx context.Context, store Store, objects objects.ObjectStore, scrub *redact.Scrubber, taskID, sessionID, parentSessionID, model string) (*SessionRecorder, error) {
	if err := store.InsertSession(ctx, kernel.Session{ID: sessionID, TaskID: taskID, ParentSessionID: parentSessionID, Model: policy.AliasOf(model)}); err != nil {
		return nil, err
	}
	return &SessionRecorder{store: store, objects: objects, scrub: scrub, taskID: taskID, id: sessionID}, nil
}

// ResumeSessionRecorder continues a session's record from its object: a
// reattached session appends to the same history.
func ResumeSessionRecorder(ctx context.Context, store Store, objects objects.ObjectStore, scrub *redact.Scrubber, taskID, sessionID string) (*SessionRecorder, error) {
	body, err := objects.Get(ctx, "sessions/"+taskID+"/"+sessionID+".jsonl")
	if err != nil {
		return nil, err
	}
	r := &SessionRecorder{store: store, objects: objects, scrub: scrub, taskID: taskID, id: sessionID}
	r.history.Write(body)
	return r, nil
}

// Record appends the event to the session history and ships the whole
// object, and returns the event as kept. Every string in the event's detail
// is scrubbed first. The reasoning so far (thinking) comes back scrubbed
// and is not kept: the model call's event keeps the whole reasoning.
func (r *SessionRecorder) Record(ctx context.Context, ev harness.Event) (harness.Event, error) {
	detail, err := scrubDetail(r.scrub, ev.Detail)
	if err != nil {
		return harness.Event{}, err
	}
	ev.Detail = detail
	if ev.Kind == harness.EventThinking {
		return ev, nil
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return harness.Event{}, err
	}
	r.history.Write(line)
	r.history.WriteByte('\n')
	return ev, r.objects.Put(ctx, "sessions/"+r.taskID+"/"+r.id+".jsonl", r.history.Bytes())
}

// scrubDetail is d as the JSON it is stored as, with every string value in
// it, nested and typed ones included, scrubbed; numbers stay exact.
// Digests under a key ending "sha256" are not secrets and stay.
func scrubDetail(scrub *redact.Scrubber, d map[string]any) (map[string]any, error) {
	if d == nil {
		return nil, nil
	}
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var plain map[string]any
	if err := dec.Decode(&plain); err != nil {
		return nil, err
	}
	scrubValue(scrub, plain)
	return plain, nil
}

// scrubValue scrubs v, a decoded JSON value, in place, and returns it.
func scrubValue(scrub *redact.Scrubber, v any) any {
	switch v := v.(type) {
	case string:
		return scrub.String(v)
	case map[string]any:
		for k, e := range v {
			if !strings.HasSuffix(k, "sha256") {
				v[k] = scrubValue(scrub, e)
			}
		}
	case []any:
		for i, e := range v {
			v[i] = scrubValue(scrub, e)
		}
	}
	return v
}

// Snapshot persists the compact restart state a resumed session continues from.
func (r *SessionRecorder) Snapshot(ctx context.Context, findings []string, restartState []byte) error {
	return r.store.UpdateSession(ctx, r.id, findings, restartState)
}

// Transcript is the live session's record so far: the in-session
// check-in reads it factoryd-side, where the pod's copy does not reach.
func (r *SessionRecorder) Transcript() []byte {
	return bytes.Clone(r.history.Bytes())
}

// trackSteps are the harness steps whose session pods a card on track can
// run: a direct card's coding (RunSession) and every path
// PlanStepsFor gives a plan's run. An unknown track names none, which
// TrackNeed takes for an unmeasured step.
func trackSteps(track string) []string {
	switch track {
	case policy.TrackDirect:
		return []string{"coding", "coding-card"}
	case policy.TrackPlan:
		round, offMain := plans.ReplanStep{Origin: kernel.ReplanStage}, plans.ReplanStep{OffMain: true}
		return slices.Concat(PlanStepsFor(nil, plans.ReplanStep{}, false), PlanStepsFor(&plans.Plan{}, round, true),
			PlanStepsFor(&plans.Plan{}, offMain, true), PlanStepsFor(&plans.Plan{}, plans.ReplanStep{}, false))
	}
	return nil
}

// sessionDeadline is the deadline of a session whose pod runs at running:
// left, the agent time it has (agentTimeLeft), from there, never past
// latest, the end of its own time in its activity's window.
func sessionDeadline(running time.Time, left time.Duration, latest time.Time) time.Time {
	return activityio.Earliest(running.Add(left), latest)
}

// PushTokenName names the session's write token on the fork at the ask's
// own ordinal: the first ask mints task-<id>-push-own-1, a push refused as
// a dead credential re-asks and mints task-<id>-push-own-2, and so on — a
// fresh name per ask, so a retry after a refusal always carries a live
// token even when a concurrent cleanup revoked the refused one (issue
// 1836), and reconcile still revokes every one of the card's tokens by its
// task-<id>- prefix.
func PushTokenName(taskID, owner string) string { return TokenName(taskID) + "-push-" + owner }

// ImageRepository is where the store holds project's image.
func ImageRepository(project, image string) string { return "sf/sandbox-" + project + "." + image }
