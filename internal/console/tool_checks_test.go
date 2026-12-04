package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
		p: factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, cfg: v.Document.ChatOf(v.Projects["ai-software-factory-code"]), tree: v.Tree}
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

// Every other write whose offer holds a state refuses the press that
// finds it moved, naming the change and the fitting action: edit, over
// the card's brief; hold_card and release_hold, over the card's hold;
// tell_card, over the branch the card's state picks; routine_write and
// routine_delete, over the routine the project file holds; github_export,
// over the project's export; answer, over the card's open ask, whose new
// question the refusal names, or that the card asks nothing now.
func TestAStalePressOfEveryPinnedWriteNamesTheChange(t *testing.T) {
	change := func(r *rig, id string, f func(*factoryd.Task)) {
		r.tasks.mu.Lock()
		defer r.tasks.mu.Unlock()
		for i := range r.tasks.tasks {
			if r.tasks.tasks[i].ID == id {
				f(&r.tasks.tasks[i].Task)
			}
		}
	}
	ask := func(id factoryd.CaseKind) func(r *rig) {
		return func(r *rig) {
			r.openCases = map[string][]factoryd.Case{"t-e": {{ID: 5, TaskID: "t-e", Kind: id, Status: factoryd.CaseAtHuman}}}
		}
	}
	nightly := policy.Routine{Name: "nightly", Title: "Nightly check", Why: "The build breaks at night.", Files: policy.FilesReport,
		Schedule: []policy.Trigger{{Cron: "0 6 * * *"}}}
	withRoutine := func(r *rig) {
		r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Routines: []policy.Routine{nightly}}}
	}
	movedRoutine := func(r *rig) {
		later := nightly
		later.Title = "Nightly check, twice"
		withRoutine(r)
		r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", Routines: []policy.Routine{later}}
	}
	export := func(remote, mode string) func(r *rig) {
		return func(r *rig) {
			r.mirrors.rows["ai-software-factory-code export"] = factoryd.Mirror{Project: "ai-software-factory-code", Direction: factoryd.MirrorExport,
				Remote: remote, Username: "u", Token: ghToken, State: "synced", Mode: mode}
		}
	}
	const holdMoved = ". Read the card, then offer the choice again."
	for _, tc := range []struct {
		name    string
		arrange func(r *rig)
		tool    string
		in      toolInput
		seen    string
		move    func(r *rig)
		want    string
	}{
		{"edit", nil, "edit", toolInput{TaskID: "t-a", Summary: "The endpoints and their tests."}, "",
			func(r *rig) { change(r, "t-a", func(k *factoryd.Task) { k.Objective = "Add the API and its tests." }) },
			"Card #21's brief changed since the offer. Read the card, then offer the edit again."},
		{"hold_card after another hold", nil, "hold_card", toolInput{TaskID: "t-a", Reason: "The schema waits."}, "none",
			func(r *rig) {
				r.tasks.setHold("t-a", &factoryd.CardHold{Reason: "The schema is late.", By: "ada", At: time.Now()})
			},
			"Card #21's hold changed since the offer: it is held now for “The schema is late.”" + holdMoved},
		{"release_hold after another hold",
			func(r *rig) {
				r.tasks.setHold("t-a", &factoryd.CardHold{Reason: "The schema waits.", By: "ada", At: time.Now()})
			},
			"release_hold", toolInput{TaskID: "t-a"}, "",
			func(r *rig) {
				r.tasks.setHold("t-a", &factoryd.CardHold{Reason: "The schema is late.", By: "ada", At: time.Now()})
			},
			"Card #21's hold changed since the offer: it is held now for “The schema is late.”" + holdMoved},
		{"tell_card after the card ran", ask(factoryd.CaseAgentEscalate), "tell_card", toolInput{TaskID: "t-e", Text: "Use one replica."},
			factoryd.EventQuestionAnswered + " 5",
			func(r *rig) { change(r, "t-e", func(k *factoryd.Task) { k.Status = "running" }) },
			"Card #13 runs an agent session now, or waits on another request or question, so the text would go elsewhere than the offer said. Offer tell_card again."},
		{"routine_write after the file changed", withRoutine, "routine_write",
			toolInput{Name: nightly.Name, Title: nightly.Title, Why: nightly.Why, Files: nightly.Files, Schedule: nightly.Schedule}, heldRoutine(nightly),
			movedRoutine, "Routine nightly changed since the offer. Read the routines, then offer the change again."},
		{"routine_delete after the file changed", withRoutine, "routine_delete", toolInput{Name: nightly.Name}, heldRoutine(nightly),
			movedRoutine, "Routine nightly changed since the offer. Read the routines, then offer the change again."},
		{"github_export after another export", export("acme/old", factoryd.ModeMirror), "github_export", toolInput{Remote: "acme/app"}, "acme/old mirror",
			export("acme/new", factoryd.ModePullRequests),
			"The export of ai-software-factory-code changed since the offer: it exports to acme/new in mode pull_requests now. Read the projects page, then offer the export again."},
		{"answer after another ask", ask(factoryd.CaseAgentEscalate), "answer", toolInput{TaskID: "t-e", Text: "Use one replica."}, "5",
			func(r *rig) {
				r.openCases["t-e"] = append(r.openCases["t-e"], factoryd.Case{ID: 12, TaskID: "t-e", Kind: factoryd.CaseFindingsRepeated, Status: factoryd.CaseAtHuman})
			},
			"Card #13 asks another question since the offer: “The review keeps raising the same findings. How should the card go on?”. Read the card, then offer the answer again."},
		{"answer after the ask ended", ask(factoryd.CaseAgentEscalate), "answer", toolInput{TaskID: "t-e", Text: "Use one replica."}, "5",
			func(r *rig) { r.openCases["t-e"] = nil },
			"Card #13 asks nothing since the offer. Read the card, then offer the action its state needs."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newWritesRig(t)
			if tc.arrange != nil {
				tc.arrange(r)
			}
			// the project of a turn a request opened carries its objects
			sturn := func(decider string) *turn {
				tu := checkTurn(t, r, decider, false)
				tu.p.Objects = policy.ObjectsFactory
				return tu
			}
			tool, _ := r.c.chatTool(tc.tool)
			if _, err := sturn("").describe(tool, &tc.in); err != nil {
				t.Fatalf("%s's offer: %v", tc.tool, err)
			}
			if tc.seen != "" {
				equal(t, "the state the offer holds", tc.in.Seen, tc.seen)
			}
			tc.move(r)
			_, _, err := runWriteOn(tool, sturn("member"), tc.in)
			code, msg := refusalOf(err)
			equal(t, "the press after the move", []any{code, msg}, []any{http.StatusConflict, tc.want})
		})
	}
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
