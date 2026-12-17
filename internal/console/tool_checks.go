package console

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// checkWrite runs write tool's check on in: at an offer as the human who
// presses it (presser), at a run as the turn's actor.
func (t *turn) checkWrite(tool chatTool, in *toolInput, offer bool) error {
	if !tool.write {
		return nil
	}
	t.offering = offer
	defer func() { t.offering = false }()
	return tool.check(t, in)
}

// runWrite runs tool with in after its check (checkWrite): every run of
// a tool, a call's, a press's and an undo's, goes through it.
func (t *turn) runWrite(tool chatTool, in toolInput) (string, *inverse, error) {
	if err := t.checkWrite(tool, &in, false); err != nil {
		return "", nil, err
	}
	return tool.run(t, in)
}

// presser is the actor a write's check judges: at an offer the human who
// presses its choice, else the turn's own.
func (t *turn) presser() actor {
	a := t.a
	if t.offering {
		a.decider = "member"
	}
	return a
}

// planDecider is the actor a plan answer's check judges: at an offer the
// human who presses it, at a run the turn's (planActor).
func (t *turn) planDecider() (actor, error) {
	if t.offering {
		return t.presser(), nil
	}
	return t.planActor()
}

// wordDecider is the actor a write on the human's word alone is checked
// as: at an offer the human who presses it, at a run the turn's
// (humanWord), refused, naming the press that fits, on no human's word.
func (t *turn) wordDecider(refused, tool, button string) (actor, error) {
	if t.offering {
		return t.presser(), nil
	}
	return t.humanWord(refused, tool, button)
}

// pinSeen holds the state a write's check judged in in.Seen, a non-empty
// text: the offer's check sets it, and a run's check that finds another
// state refuses with moved, which names the change and the fitting action.
func pinSeen(in *toolInput, state, moved string) error {
	switch in.Seen {
	case "":
		in.Seen = state
	case state:
	default:
		return refuse(http.StatusConflict, moved)
	}
	return nil
}

// pressChecks name, for a write whose check needs an outside system, what
// only the press checks; the offer's line ends with it.
var pressChecks = map[string]string{
	"invite":        "Forgejo checks the account only at the press",
	"github_export": "GitHub checks the token and the repository only at the press",
	"github_sync":   "GitHub checks the export's branch only at the press",
	"request_image": "The press reads the project's images file and its open tool card",
}

// checkCard is the check of a write whose card in names: a card of the
// chat's project.
func (t *turn) checkCard(in *toolInput) error {
	_, err := t.card(*in)
	return err
}

// checkResource is the check of a write on resource in.ID: a resource the
// registry holds. Its state the write reads in its own transaction.
func (t *turn) checkResource(in *toolInput) error {
	_, ok, err := t.c.cfg.Resources.Commission(t.r.Context(), in.ID)
	switch {
	case err != nil:
		log.Printf("console: resource %d: %v", in.ID, err)
		return refuse(http.StatusInternalServerError, "cannot read the resource registry")
	case !ok:
		return refuse(http.StatusNotFound, fmt.Sprintf("There is no commissioned resource %d.", in.ID))
	}
	return nil
}

// checkNewCard is new_card's check: its track, its text with the thread's
// images it attaches, and the filing's fields and brief on the turn's try
// (fileCheck).
func (t *turn) checkNewCard(in *toolInput) error {
	if err := refuseTrack(*in); err != nil {
		return err
	}
	ups, err := t.images(in.Attachments, false)
	if err != nil {
		return err
	}
	body := withAssets(cardBody(*in), ups)
	if _, err := t.chatMemory(in.Memory); err != nil {
		return err
	}
	if err := t.refuseCard(*in, body); err != nil {
		return err
	}
	_, _, _, err = t.c.fileCheck(t.r.Context(), t.a, t.p.Name, brief.Text{Title: in.Title, Why: in.Why, Summary: in.Summary, Body: body},
		t.briefTry("new_card"), in.Track, in.TrackReason, "", in.Rung, in.RungReason, in.Image, in.CarryPR, in.RoadmapItem, in.RefileOf)
	t.briefDone("new_card", err)
	return err
}

// checkRequestImage is request_image's check of what the call alone
// decides (factoryd.ImageAskRefusal). The images file on main and the open
// tool card are read at the run.
func (t *turn) checkRequestImage(in *toolInput) error {
	if why := factoryd.ImageAskRefusal(in.Tool, in.Need, in.Image); why != "" {
		return refuse(http.StatusConflict, why)
	}
	return nil
}

// checkAnswer is answer's check: a file_card's filing (fileCheck); an
// offered Merge it of a human card holds the pull request's head, which
// the run merges, so the press merges what the human read. An answer to
// the card's open ask, one that names no case_id and no plan question,
// holds the ask its offer read (askSeen). The rest the run reads with
// the card's open ask.
func (t *turn) checkAnswer(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	if in.CaseID == 0 && in.Revision == 0 && in.Holdout == 0 && len(in.Answers) == 0 {
		c, err := t.askCase(k)
		if err != nil {
			return err
		}
		if err := pinSeen(in, strconv.FormatInt(c.ID, 10), askMoved(k, c)); err != nil {
			return err
		}
	}
	switch {
	case in.Action == cases.ActFileCard:
		var f toolInput
		json.Unmarshal(in.Args, &f) // #nosec G104 -- args that do not decode refuse at the run
		_, _, _, err := t.c.fileCheck(t.r.Context(), t.a, t.p.Name, brief.Text{Title: f.Title, Why: f.Why, Summary: f.Summary, Body: f.Body},
			t.briefTry(cases.ActFileCard), cmpOr(f.Track, policy.TrackDirect), f.TrackReason, "", f.Rung, f.RungReason, f.Image, f.CarryPR, f.RoadmapItem, f.RefileOf)
		t.briefDone(cases.ActFileCard, err)
		return err
	case t.offering && in.Action == cases.ActApproveMerge && k.Kind == "human" && k.PRNumber != 0:
		repo, err := kernel.SplitRepo(k.Repository)
		if err != nil {
			return err
		}
		head, err := t.c.pullHead(t.r.Context(), t.a.s, repo, k.PRNumber)
		if err != nil {
			return &forgejoRefusal{what: fmt.Sprintf("read the head of pull request #%d", k.PRNumber), err: err}
		}
		args := map[string]any{}
		json.Unmarshal(in.Args, &args) // #nosec G104 -- args that do not decode refuse at the run
		args["head"] = head
		in.Args, _ = json.Marshal(args)
	}
	return nil
}

// askCase is card k's open ask: its newest case (newestCase), the zero
// Case for none.
func (t *turn) askCase(k kernel.Task) (cases.Case, error) {
	return t.c.newestCase(t.r.Context(), k)
}

// askSeen is card k's open ask as a check holds it: its newest case's
// id (askCase).
func (t *turn) askSeen(k kernel.Task) (string, error) {
	c, err := t.askCase(k)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(c.ID, 10), nil
}

// askMoved is the refusal of an answer's press after card k's open ask
// changed. It names the ask the card holds now, the newest case c's face,
// so the agent offers the answer that fits it.
func askMoved(k kernel.Task, c cases.Case) string {
	if c.ID == 0 {
		return fmt.Sprintf("Card #%d asks nothing since the offer. Read the card, then offer the action its state needs.", k.IssueNumber)
	}
	ask := factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: k, Case: c}).Ask
	return fmt.Sprintf("Card #%d asks another question since the offer: “%s”. Read the card, then offer the answer again.", k.IssueNumber, ask)
}

// checkComment is comment's check (commentCheck) on its card.
func (t *turn) checkComment(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	return commentCheck(t.presser(), k, in.Text)
}

// checkTell is tell_card's check: the branch the card's state picks
// (tellRoute), the one its offer named, with the merge request it denies
// or the ask it answers.
func (t *turn) checkTell(in *toolInput) error {
	branch, k, q, err := t.tellRoute(*in)
	if err != nil {
		return err
	}
	seen := branch.event
	switch branch.event {
	case kernel.EventMergeDenied:
		seen += " " + strconv.FormatInt(q.ID, 10)
	case kernel.EventQuestionAnswered:
		ask, err := t.askSeen(k)
		if err != nil {
			return err
		}
		seen += " " + ask
	}
	return pinSeen(in, seen, fmt.Sprintf("Card #%d %s now, or waits on another request or question, so the text would go elsewhere than the offer said. Offer tell_card again.",
		k.IssueNumber, tellMeaning(tellState(k.Status, q.ID != 0))))
}

// checkRetry is retry's check of its card's row (retryCheck).
func (t *turn) checkRetry(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	return retryCheck(k)
}

// checkRequestChanges is request_changes's check: the plan's pending
// request, which the offer holds (planRequest), and the plan a change
// request reaches (requestChangesCheck).
func (t *turn) checkRequestChanges(in *toolInput) error {
	id, err := t.planRequest(*in)
	if err != nil {
		return err
	}
	in.Request = id
	a, err := t.planDecider()
	if err != nil {
		return err
	}
	_, err = t.c.requestChangesCheck(t.r.Context(), a, in.TaskID, in.Text)
	return err
}

// checkMerge is the check of a decision on a card's pending merge
// request: the request the offer holds (mergeRequest).
func (t *turn) checkMerge(in *toolInput) error {
	q, err := t.mergeRequest(*in)
	if err == nil {
		in.Request = q.ID
	}
	return err
}

// criteriaVerbs are answer_criteria's actions.
var criteriaVerbs = []string{"waive", "confirm", "met", "not_met"}

// checkCriteria is answer_criteria's check: the human's word, which a
// press is, else the line the human typed this turn; and the request it
// decides, the one the offer held: the plan's criteria request, or its
// integration card's merge, off its rungs, for a row's verdict.
func (t *turn) checkCriteria(in *toolInput) error {
	if !slices.Contains(criteriaVerbs, in.Action) {
		return refuse(http.StatusBadRequest, "The action must be `waive`, `confirm`, `met` or `not_met`; a grant answers the plan's criteria case with `answer` and `grant_criteria`.")
	}
	if a := t.presser(); a.decider != "member" {
		_, ok, err := t.humanAnswerLine()
		switch {
		case err != nil:
			return err
		case !ok && t.a.caseWake():
			return refuse(http.StatusConflict, t.criteriaWordRefusal(*in))
		case !ok:
			return refuse(http.StatusConflict, "This turn runs on no line the human typed, so their word decides no promise: give them choices with `ask`, or let them answer on the board's card, and `answer_criteria` runs on their word.")
		}
	}
	q, err := t.criteriaPending(*in)
	switch {
	case err != nil:
		return err
	case in.Request != 0 && in.Request != q.ID:
		k, _ := t.card(*in)
		return refuse(http.StatusConflict, fmt.Sprintf("Request %d of #%d was pending at the offer, and request %d is pending now. Read the plan, then offer the choice again.",
			in.Request, k.IssueNumber, q.ID))
	}
	in.Request = q.ID
	return nil
}

// criteriaPending is the request answer_criteria decides: a row's verdict
// the integration card's pending merge, off its rungs, when it has one,
// else the plan's criteria request.
func (t *turn) criteriaPending(in toolInput) (kernel.ApprovalRequest, error) {
	if in.Action == "confirm" {
		return t.criteriaRequest(in)
	}
	q, k, ok, err := t.pending(in, kernel.ApprovalMerge)
	switch {
	case err != nil:
		return q, err
	case !ok:
		return t.criteriaRequest(in)
	}
	return q, t.mergeOnRungs(k, q)
}

// checkAccent is set_accent's check: an accent (accentCheck), over the
// accent its offer read.
func (t *turn) checkAccent(in *toolInput) error {
	if err := accentCheck(in.Accent); err != nil {
		return err
	}
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	return pinSeen(in, strconv.Quote(k.Accent), fmt.Sprintf("Card #%d's accent changed since the offer: it is %s now. Read the card, then offer the accent again.",
		k.IssueNumber, cmpOr(k.Accent, "none")))
}

// checkInvite is invite's check (inviteCheck).
func (t *turn) checkInvite(in *toolInput) error {
	_, err := t.c.inviteCheck(t.r.Context(), t.a, in.Login)
	return err
}

// checkExport is github_export's check: the project's stored token
// (exportToken) and the export's fields (exportCheck), over the export its
// offer read, which the export replaces.
func (t *turn) checkExport(in *toolInput) error {
	m, err := t.exportToken()
	if err != nil {
		return err
	}
	if err := t.c.exportCheck(t.r.Context(), t.a, t.p, in.Remote, m.Username, m.Token, cmpOr(in.Mode, factoryd.ModeMirror)); err != nil {
		return err
	}
	old, ok, err := t.c.cfg.Mirrors.Mirror(t.r.Context(), t.p.Name, factoryd.MirrorExport)
	if err != nil {
		log.Printf("console: the export of %s: %v", t.p.Name, err)
		return refuse(http.StatusInternalServerError, "cannot read the project's export")
	}
	seen, now := "none", "it has none now"
	if ok {
		mode := cmpOr(old.Mode, factoryd.ModeMirror)
		seen, now = old.Remote+" "+mode, fmt.Sprintf("it exports to %s in mode %s now", old.Remote, mode)
	}
	return pinSeen(in, seen, fmt.Sprintf("The export of %s changed since the offer: %s. Read the projects page, then offer the export again.", t.p.Name, now))
}

// checkSync is github_sync's check (syncCheck).
func (t *turn) checkSync(*toolInput) error {
	return t.c.syncCheck(t.r.Context(), t.p)
}

// closeDecider is the actor of a close of card k: a held card's close and
// a plan's, which waives its open criteria, are the human's, whose typed
// line is their word (planDecider).
func (t *turn) closeDecider(k kernel.Task) (actor, error) {
	if k.Held() || plans.ClosablePlan(k) {
		return t.planDecider()
	}
	return t.presser(), nil
}

// checkClose is close's check (closeCheck) as its decider.
func (t *turn) checkClose(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	a, err := t.closeDecider(k)
	if err != nil {
		return err
	}
	return t.c.closeCheck(t.r.Context(), a, k, in.Note)
}

// checkEdit is edit's check (editCheck), over the brief its offer read
// (briefSeen).
func (t *turn) checkEdit(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	if _, _, _, err := t.c.editCheck(t.r.Context(), t.a, k, brief.Text{Title: in.Title, Why: in.Why, Summary: in.Summary, Body: in.Body}); err != nil {
		return err
	}
	return pinSeen(in, briefSeen(k), fmt.Sprintf("Card #%d's brief changed since the offer. Read the card, then offer the edit again.", k.IssueNumber))
}

// briefSeen is card k's brief as a check holds it: its objective, which
// holds its title and its body, its why line and its summary.
func briefSeen(k kernel.Task) string {
	return factoryd.ContentHash(k.Objective + "\n" + k.Why + "\n" + k.Summary)
}

// checkRoom is give_room's check: a live card (extendCheck) and the room
// asked for. At a run Act judges the room on the card's facts by its
// table; an offer judges it on the facts now as the human's press would
// (factoryd.HumanRefusal) and holds the room its line names (Shown), which
// the run compares (doExtend).
func (t *turn) checkRoom(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	res := cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": in.Sessions, "money": in.Money}}
	if err := t.c.extendCheck(t.r.Context(), k, cmp.Or(strings.TrimSpace(in.Text), res.Sentence())); err != nil {
		return err
	}
	if why := res.RoomRefusal(); why != "" {
		return refuse(http.StatusBadRequest, why)
	}
	if !t.offering {
		return nil
	}
	f, err := t.c.cfg.RoomFacts(t.r.Context(), k)
	if err != nil {
		log.Printf("console: the room facts of %s: %v", k.ID, err)
		return refuse(http.StatusServiceUnavailable, "The card's room could not be read, so nothing runs. Try again.")
	}
	if why := factoryd.HumanRefusal(f, res); why != "" {
		return refuseAgent(http.StatusConflict, why)
	}
	in.Shown = cases.RoomFor(f, in.Sessions, in.Money).Shown()
	return nil
}

// checkDependency is set_dependency's check (dependencyCheck).
func (t *turn) checkDependency(in *toolInput) error {
	_, _, err := t.c.dependencyCheck(t.r.Context(), t.a, in.TaskID, in.DependsOn, in.Remove)
	return err
}

// holdSeen is card k's hold as a check holds it: its reason, its release
// card and its time, or none.
func holdSeen(k kernel.Task) string {
	if !k.Held() {
		return "none"
	}
	return factoryd.ContentHash(k.Hold.Reason + "\n" + k.Hold.Release + "\n" + k.Hold.At.UTC().Format(time.RFC3339Nano))
}

// holdMoved is the refusal of a hold's press after card k's hold changed.
func holdMoved(k kernel.Task) string {
	now := "it holds none now"
	if k.Held() {
		now = fmt.Sprintf("it is held now for “%s”", k.Hold.Reason)
	}
	return fmt.Sprintf("Card #%d's hold changed since the offer: %s. Read the card, then offer the choice again.", k.IssueNumber, now)
}

// holdDecider is the actor of a hold, the human's own (wordDecider).
func (t *turn) holdDecider() (actor, error) {
	return t.wordDecider("sets no hold: a hold is the human's own", "hold_card", "Put on hold")
}

// releaseDecider is the actor of a hold's release, the human's own
// (wordDecider).
func (t *turn) releaseDecider() (actor, error) {
	return t.wordDecider("releases no hold: only the human ends one", "release_hold", "Release the hold")
}

// checkHold is hold_card's check on the human's word (holdCheck), over
// the hold its offer read.
func (t *turn) checkHold(in *toolInput) error {
	a, err := t.holdDecider()
	if err != nil {
		return err
	}
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	if _, err := t.c.holdCheck(t.r.Context(), a, k, in.ReleaseCard, in.Reason); err != nil {
		return err
	}
	return pinSeen(in, holdSeen(k), holdMoved(k))
}

// checkRelease is release_hold's check on the human's word
// (releaseCheck), of the hold its offer read.
func (t *turn) checkRelease(in *toolInput) error {
	if _, err := t.releaseDecider(); err != nil {
		return err
	}
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	if err := releaseCheck(k); err != nil {
		return err
	}
	return pinSeen(in, holdSeen(k), holdMoved(k))
}

// checkReplan is replan's check (replanCheck) as its decider.
func (t *turn) checkReplan(in *toolInput) error {
	k, err := t.card(*in)
	if err != nil {
		return err
	}
	a, err := t.planDecider()
	if err != nil {
		return err
	}
	return t.c.replanCheck(t.r.Context(), a, k, in.Note, in.OffMain)
}

// checkPool is set_pool's check: an offer captures the change against the
// project file (capturePool), and a run of a captured change finds the
// file as it was (stalePool).
func (t *turn) checkPool(in *toolInput) error {
	if t.pool != nil && !t.offering {
		return t.stalePool(t.pool.Source)
	}
	return t.capturePool(*in)
}

// checkDoc is write_doc's check (docWriteCheck).
func (t *turn) checkDoc(in *toolInput) error {
	return t.c.docWriteCheck(t.r.Context(), t.cfg.DocRepo, in.Path, docEdit{Old: in.Old, New: in.New, Content: in.Content, Base: in.BaseSHA256})
}

// checkAutonomy is set_autonomy's check (autonomyCheck), over the level
// and the queue cap its offer read.
func (t *turn) checkAutonomy(in *toolInput) error {
	from, _, queueCap, err := t.c.autonomyCheck(t.r.Context(), t.p.Name, in.Autonomy, in.QueueCap)
	if err != nil {
		return err
	}
	return pinSeen(in, fmt.Sprintf("%s %d", from, queueCap),
		fmt.Sprintf("The level of project %s changed since the offer: it runs at %s with queue cap %d now. Offer the change again from there.", t.p.Name, from, queueCap))
}

// checkRoutine is routine_write's or routine_delete's check, tool's
// (routineChange), over the routine its offer read (routineSeen).
func checkRoutine(tool string) func(t *turn, in *toolInput) error {
	return func(t *turn, in *toolInput) error {
		ch, err := t.routineChange(tool, *in)
		if err != nil {
			return err
		}
		return pinSeen(in, routineSeen(ch), fmt.Sprintf("Routine %s changed since the offer. Read the routines, then offer the change again.", in.Name))
	}
}

// routineSeen is the routine a change replaces as a check holds it: its
// entry in the project file, or none.
func routineSeen(ch routineChange) string {
	if !ch.exists {
		return "none"
	}
	y, _ := routineYAML(ch.old)
	return factoryd.ContentHash(y)
}

// checkRoutineRun is routine_run's check (routineCheck).
func (t *turn) checkRoutineRun(in *toolInput) error {
	return t.c.routineCheck(t.r.Context(), t.p.Name, in.Name, false)
}

// checkRoutineSkip is routine_skip's check (routineCheck).
func (t *turn) checkRoutineSkip(in *toolInput) error {
	return t.c.routineCheck(t.r.Context(), t.p.Name, in.Name, !in.SkipUndo)
}
