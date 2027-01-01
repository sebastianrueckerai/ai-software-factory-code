package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// runWriteOn runs tool on turn t with in as every run does: its check,
// then the tool (runWrite).
func runWriteOn(tool chatTool, t *turn, in toolInput) (string, *inverse, error) {
	return t.runWrite(tool, in)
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
	return &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: decider, wake: wake},
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, cfg: v.Document.ChatOf(v.Projects["ai-software-factory-code"]), tree: v.Tree}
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

// A write is checked at its offer by its one check, the check its run runs again, so a proposal
// or an ask's choice that would be refused is refused before it is offered. One offer of each
// class: factory state alone, the human's word alone, and an outside system.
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

// Every other write whose offer holds a state refuses the press that finds it moved, naming the
// change and the fitting action. The tools are edit, hold_card, release_hold, tell_card,
// routine_write, routine_delete, github_export and answer.
func TestAStalePressOfEveryPinnedWriteNamesTheChange(t *testing.T) {
	ask := func(id casekinds.CaseKind) func(r *rig) {
		return func(r *rig) { seatAsk(r.t, r, "t-e", id, nil) }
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
			func(r *rig) { r.patch(r.t, "t-a", `objective = $2`, "Add the API and its tests.") },
			"Card #21's brief changed since the offer. Read the card, then offer the edit again."},
		{"hold_card after another hold", nil, "hold_card", toolInput{TaskID: "t-a", Reason: "The schema waits."}, "none",
			func(r *rig) {
				r.hold(r.t, "t-a", kernel.CardHold{Reason: "The schema is late.", By: "ada"})
			},
			"Card #21's hold changed since the offer: it is held now for “The schema is late.”" + holdMoved},
		{"release_hold after another hold",
			func(r *rig) {
				r.hold(r.t, "t-a", kernel.CardHold{Reason: "The schema waits.", By: "ada"})
			},
			"release_hold", toolInput{TaskID: "t-a"}, "",
			func(r *rig) {
				r.hold(r.t, "t-a", kernel.CardHold{Reason: "The schema is late.", By: "ada"})
			},
			"Card #21's hold changed since the offer: it is held now for “The schema is late.”" + holdMoved},
		{"tell_card after the card ran", ask(casekinds.CaseAgentEscalate), "tell_card", toolInput{TaskID: "t-e", Text: "Use one replica."},
			kernel.EventQuestionAnswered + " {ask}",
			func(r *rig) { r.patch(r.t, "t-e", `status = $2`, "running") },
			"Card #13 runs an agent session now, or waits on another request or question, so the text would go elsewhere than the offer said. Offer tell_card again."},
		{"routine_write after the file changed", withRoutine, "routine_write",
			toolInput{Name: nightly.Name, Title: nightly.Title, Why: nightly.Why, Files: json.RawMessage(strconv.Quote(nightly.Files)), Schedule: nightly.Schedule}, heldRoutine(nightly),
			movedRoutine, "Routine nightly changed since the offer. Read the routines, then offer the change again."},
		{"routine_delete after the file changed", withRoutine, "routine_delete", toolInput{Name: nightly.Name}, heldRoutine(nightly),
			movedRoutine, "Routine nightly changed since the offer. Read the routines, then offer the change again."},
		{"github_export after another export", export("acme/old", factoryd.ModeMirror), "github_export", toolInput{Remote: "acme/app"}, "acme/old mirror",
			export("acme/new", factoryd.ModePullRequests),
			"The export of ai-software-factory-code changed since the offer: it exports to acme/new in mode pull_requests now. Read the projects page, then offer the export again."},
		{"answer after another ask", ask(casekinds.CaseAgentEscalate), "answer", toolInput{TaskID: "t-e", Text: "Use one replica."}, "{ask}",
			func(r *rig) { r.seat(r.t, cases.Case{TaskID: "t-e", Kind: casekinds.CaseFindingsRepeated}, true) },
			"Card #13 asks another question since the offer: “The review keeps raising the same findings. How should the card go on?”. Read the card, then offer the answer again."},
		{"answer after the ask ended", ask(casekinds.CaseAgentEscalate), "answer", toolInput{TaskID: "t-e", Text: "Use one replica."}, "{ask}",
			func(r *rig) { r.endCases(r.t, "t-e") },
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
				c, err := r.pg.NewestAskCase(t.Context(), "t-e")
				if err != nil {
					t.Fatal(err)
				}
				equal(t, "the state the offer holds", tc.in.Seen, strings.ReplaceAll(tc.seen, "{ask}", strconv.FormatInt(c.ID, 10)))
			}
			tc.move(r)
			_, _, err := runWriteOn(tool, sturn("member"), tc.in)
			code, msg := refusalOf(err)
			equal(t, "the press after the move", []any{code, msg}, []any{http.StatusConflict, tc.want})
		})
	}
}

// An answer that names no case acts on the card's open ask, so an ask on its rungs is held for
// its own wake as when the answer names it: another wake's answer is refused alike, naming the
// case that wake holds and how it ends.
func TestAnAnswerThatNamesNoCaseIsHeldForTheCasesWake(t *testing.T) {
	r, _, _ := newChatRig(t)
	ctx := t.Context()
	c, _, err := r.pg.OpenCase(ctx, cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseSessionCap, StateKey: "cap", Problem: "#5 is at its session cap."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'open', owner_rung = 2, next_wake_at = '2026-12-23 08:01:22+00' WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	held := fmt.Sprintf("Case %d of #5 is decided in its own wake, not in this turn: leave it, and decide it there with `answer` or `hand_up` and `case_id` %d. "+
		"Its wake comes again when an action it lacks comes on offer; at 08:01 UTC it goes to a human.", c.ID, c.ID)
	for _, in := range []toolInput{{TaskID: "t-m", Action: cases.ActExtend}, {TaskID: "t-m", CaseID: c.ID, Action: cases.ActExtend}} {
		trn := checkTurn(t, r, "agent", true)
		trn.a.birth = kernel.EventCaseClimbed
		trn.wakeCases = []int64{c.ID + 1}
		_, got := refusalOf(trn.checkAnswer(&in))
		equal(t, fmt.Sprintf("another case's wake, case_id %d", in.CaseID), got,
			held+fmt.Sprintf(" This turn holds case %d: end it with `answer` or `hand_up` and its `case_id`, as the wake says.", c.ID+1))
	}
}

// The turn that lands a case's wake row, queued behind it, reads that wake and holds its case:
// the case's own wake landed no turn of its own, so the case is this turn's to act on.
func TestATurnThatLandsACasesWakeHoldsItsCase(t *testing.T) {
	r, chat, _ := newChatRig(t)
	ctx := t.Context()
	c, _, err := r.pg.OpenCase(ctx, cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseSessionCap, StateKey: "cap", Problem: "#5 is at its session cap."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'open', owner_rung = 2 WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	trn := checkTurn(t, r, "agent", false)
	if trn.conv, err = chat.NewConversation(ctx, "sf/code", trn.a.s.user); err != nil {
		t.Fatal(err)
	}
	trn.owner = trn.a.s.user
	row, err := chat.AddChatMessage(ctx, "sf/code", trn.owner, messenger.ChatMessage{Role: "user", Content: "Wake: 1 case waits for the factory agent: #5.",
		Conversation: trn.conv, Queued: true, BirthKind: kernel.EventCaseClimbed})
	if err != nil {
		t.Fatal(err)
	}
	r.c.books.add(trn.key(), []int64{c.ID})
	r.c.books.note(trn.key(), row, []int64{c.ID})
	in := toolInput{TaskID: "t-m", CaseID: c.ID, Action: cases.ActExtend}
	if _, got := refusalOf(trn.checkAnswer(&in)); !strings.Contains(got, "decided in its own wake") {
		t.Fatalf("before the landing: %q, want the case held", got)
	}
	trn.land([]int64{row})
	if _, got := refusalOf(trn.checkAnswer(&in)); strings.Contains(got, "decided in its own wake") {
		t.Fatalf("after the landing: %q, want the case this turn's", got)
	}
}

// A refusal that points to other actions names them as its reader knows
// them: the agent by tool, the human by the button.
func TestRetryRefusalNamesActionsForItsReader(t *testing.T) {
	plan := kernel.Task{Track: policy.TrackPlan, Status: "done", IssueNumber: 12}
	_, got := refusalOf(retryCheck(plan, actor{via: kernel.ViaChat}))
	equal(t, "agent", got, "Plan #12 did not fail: it is done. Ask for changes to it (`request_changes`), or replan it (`replan`).")
	_, got = refusalOf(retryCheck(plan, actor{via: kernel.ViaButton}))
	equal(t, "human", got, "Plan #12 did not fail: it is done. Ask for changes to it (“Ask for changes”), or replan it (“Send back to the planner”).")
}

// An escalation about cards that only wait for room on the nodes is refused
// with the measured cause, whether task_id names a card, or their plan, or
// the ask names them by #N; a card that waits on one of them changes
// nothing. An ask about a card that runs, one that names a running card
// beside a waiting one, one that names no card, and one about a wait that
// does not end by itself are filed.
func TestAnEscalationAboutCardsThatOnlyWaitForRoomIsRefusedWithTheCause(t *testing.T) {
	r, _, _ := newChatRig(t)
	r.c.cfg.Escalate = func(context.Context, string, cases.HumanQuestion, string, string) (int64, error) { return 99, nil }
	const cause = "a session needs 4Gi of memory, and no node has it free. 3 checks and 2 sessions hold the nodes."
	card := func(id string, issue int64, status, reason string, change func(*kernel.Task)) {
		k := kernel.Task{ID: id, Kind: "agent", Repository: "sf/code", IssueNumber: issue, Status: status, Objective: "Build " + id + "."}
		if change != nil {
			change(&k)
		}
		r.cards(t, cardfaces.BoardTask{Task: k})
		r.patch(t, id, "queue_reason = $2, queue_factory = $2 <> ''", reason)
	}
	of := func(plan, key string) func(*kernel.Task) {
		return func(k *kernel.Task) { k.Source, k.Parent, k.PlanKey = kernel.SourcePlan, plan, key }
	}
	card("t-plan", 300, "done", "", func(k *kernel.Task) { k.Track = policy.TrackPlan })
	card("t-w1", 301, "queued", sessionfacts.NodeWaitReason+cause, of("t-plan", "a"))
	card("t-w2", 302, "queued", sessionfacts.NodeWaitReason+cause, of("t-plan", "b"))
	card("t-dep", 303, "waiting-deps", "", of("t-plan", "c"))
	card("t-run", 304, "running", "", nil)
	card("t-full", 305, "queued", sessionfacts.NodeWaitReason+"a session needs 4Gi of memory, and no node has it free. "+sessionfacts.RoomStaysFull, nil)

	refused := func(names, verb string) string {
		return names + " " + verb + " only for room on the nodes: " + cause +
			" The wait ends when a session or a check ends. A human has nothing to decide here, so the factory filed nothing. Do nothing: the factory starts the work then." +
			" `board_digest` shows each node's memory and what waits. If the human of this thread asked, tell them this cause in your reply."
	}
	for _, tc := range []struct{ name, taskID, ask, want string }{
		{"a waiting card", "t-w1", "Bind a work node?", refused("#301", "waits")},
		{"the plan of the waiting cards", "t-plan", "Bind a work node?", refused("#301 and #302", "wait")},
		{"the ask names them", "", "Bind a work node for #301 and #302?", refused("#301 and #302", "wait")},
		{"a running card", "t-run", "Which name does the flag take?", ""},
		{"a running card beside a waiting one", "", "Does #304 go before #301?", ""},
		{"no card", "", "Which logo does the page show?", ""},
		{"other pods hold the nodes", "t-full", "Add a node?", ""},
	} {
		in := toolInput{TaskID: tc.taskID, Ask: tc.ask, Why: "The work stands.", Info: "The board shows the cards.",
			Recommendation: "Bind a node, as the board digest shows no room.", Choices: []string{"Bind a node", "Hold the cards"}, Choice: "Bind a node"}
		_, got := refusalOf(checkTurn(t, r, "agent", false).checkEscalate(&in))
		equal(t, tc.name, got, tc.want)
	}
}
