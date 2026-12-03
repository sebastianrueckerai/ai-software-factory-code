package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// runWriteOn runs tool on turn t with in as every run does: its check,
// then the tool (runWrite).
func runWriteOn(tool chatTool, t *turn, in toolInput) (string, *inverse, error) {
	return t.runWrite(tool, in)
}

// runEscalate runs the escalate tool with in on turn t (runWrite).
func (t *turn) runEscalate(in toolInput) (string, error) {
	tool, _ := t.c.chatTool("escalate")
	out, _, err := t.runWrite(tool, in)
	return out, err
}

// offered is call args as its offer stores them: with seen, the state the
// offer judged (pinSeen), in the order of toolInput's fields.
func offered(t *testing.T, args, seen string) string {
	t.Helper()
	var in toolInput
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		t.Fatal(err)
	}
	in.Seen = seen
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// heldRoutine is the state a routine change's offer holds of routine rt
// in the project file (routineSeen).
func heldRoutine(rt policy.Routine) string {
	return routineSeen(routineChange{old: rt, exists: true})
}

// checkTurn is a turn of sebastian's chat on sf/code, a wake's when wake
// is set, decided by decider.
func checkTurn(t *testing.T, r *rig, decider string, wake bool) *turn {
	t.Helper()
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	v, _ := r.c.inForce(req.Context())
	return &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: factoryd.ViaChat, decider: decider, wake: wake},
		p: factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, cfg: v.Document.ChatOf(v.Projects["ai-software-factory-code"])}
}

// refusalOf is err's status and words, or 0 and its text when it is no
// refusal.
func refusalOf(err error) (int, string) {
	var no *refusal
	if errors.As(err, &no) {
		return no.status, no.msg
	}
	if err == nil {
		return 0, ""
	}
	return 0, err.Error()
}

// A write is checked at its offer by its one check, the check its run
// runs again, so a proposal or an ask's choice that would be refused is
// refused before it is offered. One offer of each class: a tool whose
// check reads the factory's state alone (retry of a card that did not
// fail); a tool on the human's word alone, which the offer checks as the
// human who presses (hold_card in a wake passes its offer and is refused
// as the agent's own call, release_hold of a card on no hold is refused
// at its offer); and a tool with an outside system, whose offer checks
// what the factory knows (github_sync with no export, invite to a seed
// project) and names what only the press checks (request_image).
func TestAWriteIsCheckedAtItsOffer(t *testing.T) {
	r, _ := newWritesRig(t)
	offer := func(name string, in toolInput, wake bool) (string, error) {
		tool, _ := r.c.chatTool(name)
		return checkTurn(t, r, "", wake).describe(tool, &in)
	}

	_, err := offer("retry", toolInput{TaskID: "t-a"}, false)
	code, msg := refusalOf(err)
	equal(t, "retry of a queued card", []any{code, msg}, []any{http.StatusConflict, "Card #21 did not fail: it is queued."})

	hold := toolInput{TaskID: "t-a", Reason: "The API waits for the schema."}
	desc, err := offer("hold_card", hold, true)
	equal(t, "hold_card offered in a wake", []any{desc, err}, []any{`Hold a card, #21 t-a "Add the API.", reason The API waits for the schema.`, nil})
	tool, _ := r.c.chatTool("hold_card")
	_, _, err = runWriteOn(tool, checkTurn(t, r, "agent", true), hold)
	code, msg = refusalOf(err)
	equal(t, "hold_card run as the agent's own call in a wake", []any{code, msg}, []any{http.StatusConflict,
		"This turn runs on no line the human typed, so it sets no hold: a hold is the human's own. Give them the choice with ask, its press bound to hold_card, or let them press “Put on hold” on the opened card."})

	_, err = offer("release_hold", toolInput{TaskID: "t-a"}, true)
	code, msg = refusalOf(err)
	equal(t, "release_hold of a card on no hold", []any{code, msg}, []any{http.StatusConflict,
		"Card #21 is not on hold, so there is nothing to release: `hold_card` puts a queued or running card on hold."})

	_, err = offer("github_sync", toolInput{}, false)
	code, msg = refusalOf(err)
	equal(t, "github_sync with no export", []any{code, msg}, []any{http.StatusNotFound, "ai-software-factory-code has no GitHub export"})

	_, err = offer("invite", toolInput{Login: "ada"}, false)
	code, msg = refusalOf(err)
	equal(t, "invite to a seed project", []any{code, msg}, []any{http.StatusConflict,
		"Project ai-software-factory-code is a seed project, whose collaborators Forgejo keeps: invite ada there."})

	desc, err = offer("request_image", toolInput{Tool: "jq", Need: "The reports are JSON."}, false)
	equal(t, "request_image's offer", []any{desc, err}, []any{
		"Ask for a sandbox tool, tool jq, need The reports are JSON. The press reads the project's images file and its open tool card.", nil})
}

// A write whose offer judged a state the run could write over holds that
// state (Seen), and its run refuses once the state moved: set_autonomy
// holds the level and the queue cap it was offered on, set_accent the
// card's accent.
func TestAStalePressOverwritesNoNewerState(t *testing.T) {
	r, _ := newWritesRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", MergeRule: "human", QueueCap: 5}}
	tool, _ := r.c.chatTool("set_autonomy")
	in := toolInput{Autonomy: policy.AutonomyAssisted}
	if _, err := checkTurn(t, r, "", false).describe(tool, &in); err != nil {
		t.Fatalf("set_autonomy's offer: %v", err)
	}
	equal(t, "the state the offer holds", in.Seen, "manual 5")
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", MergeRule: "human", QueueCap: 5, Autonomy: policy.AutonomyAutonomous}
	_, _, err := runWriteOn(tool, checkTurn(t, r, "member", false), in)
	code, msg := refusalOf(err)
	equal(t, "the press after another level", []any{code, msg}, []any{http.StatusConflict,
		"The level of project ai-software-factory-code changed since the offer: it runs at autonomous with queue cap 5 now. Offer the change again from there."})

	tool, _ = r.c.chatTool("set_accent")
	in = toolInput{TaskID: "t-a", Accent: "red"}
	if _, err := checkTurn(t, r, "", false).describe(tool, &in); err != nil {
		t.Fatalf("set_accent's offer: %v", err)
	}
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == "t-a" {
			r.tasks.tasks[i].Accent = "blue"
		}
	}
	r.tasks.mu.Unlock()
	_, _, err = runWriteOn(tool, checkTurn(t, r, "member", false), in)
	code, msg = refusalOf(err)
	equal(t, "the press after another accent", []any{code, msg}, []any{http.StatusConflict,
		"Card #21's accent changed since the offer: it is blue now. Read the card, then offer the accent again."})
}

// watch_card and set_timer refuse a card that has ended and name its
// status: an ended card moves no more, and its end took the thread's
// watches and timers of it.
func TestAWatchOrATimerRefusesAnEndedCard(t *testing.T) {
	r, _ := newWritesRig(t)
	const ended = "Card #7 is done, so it moves no more and wakes no thread. Read it with `card`, or name a card that has not ended."
	for _, tc := range []struct {
		tool string
		in   toolInput
	}{
		{"watch_card", toolInput{TaskID: "t-done"}},
		{"set_timer", toolInput{TaskID: "t-done", Minutes: 30, Note: "Read the card again.", WaitsFor: factoryd.WaitsCard}},
	} {
		tool, _ := r.c.chatTool(tc.tool)
		_, _, err := runWriteOn(tool, checkTurn(t, r, "agent", false), tc.in)
		code, msg := refusalOf(err)
		equal(t, tc.tool+" of a done card", []any{code, msg}, []any{http.StatusConflict, ended})
	}
}
