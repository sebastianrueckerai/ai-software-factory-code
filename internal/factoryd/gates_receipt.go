package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The receipt of a merged task (roadmap 66): the deterministic facts of
// one merge, which anyone can check again from the task's records, kept
// apart from the model's assessments, which carry their own label. One
// receipt per task, and the first write stands: a merge path that runs
// again changes nothing. The document is versioned, for the compliance
// evidence export (roadmap 328) reads it by that version.

// MergeReceiptVersion is the receipt document's format version. Version 2
// moved the task inside facts and named the diff's hash diff_sha256.
const MergeReceiptVersion = 2

// MergeReceipt is one merged task's receipt: its deterministic facts,
// every one derived from the task's records, and beside them, labelled
// by source, the model's assessments (evidence, never authority).
type MergeReceipt struct {
	Version int `json:"version"`
	// Facts are the deterministic facts of the merge, one nested
	// document of declared fields.
	Facts       ReceiptFacts        `json:"facts"`
	Assessments []ReceiptAssessment `json:"assessments,omitempty"`
}

// ReceiptFacts are the receipt's facts: every field derived again from
// the task's records.
type ReceiptFacts struct {
	TaskID     string `json:"task"`
	Repository string `json:"repository"`
	Issue      int64  `json:"issue"`
	PR         int64  `json:"pr"`
	// Base is the commit the branch was cut from (the task's base SHA),
	// Head the head the merge merged, and MergeCommit the commit the
	// merge made on the base.
	Base        string `json:"base"`
	Head        string `json:"head"`
	MergeCommit string `json:"merge_commit,omitempty"`
	// DiffSHA256 is sha256 over the pull request's unified diff; "" for
	// a diff past the most factoryd reads (PolicyGate.Unread).
	DiffSHA256 string `json:"diff_sha256,omitempty"`
	// PolicyVersion is the policy version the policy gate classified the
	// diff under, the newest of its runs.
	PolicyVersion int64 `json:"policy_version,omitempty"`
	// Gates holds every gate run the timeline recorded, oldest first:
	// the command it ran and that command's exit code where it ran one,
	// and its verdict.
	Gates []ReceiptGate `json:"gates,omitempty"`
	// CostEUR is the task's booked spend (the settled ledger sum) at the
	// merge.
	CostEUR float64 `json:"cost_eur"`
	// Decisions are the human decisions on the task's road to its merge,
	// oldest first.
	Decisions []ReceiptDecision `json:"decisions,omitempty"`
}

// ReceiptGate is one gate run's facts in the receipt.
type ReceiptGate struct {
	Gate string `json:"gate"`
	// Command is the command the gate ran (the reproduction's); "" when
	// it ran none.
	Command string `json:"command,omitempty"`
	// Exit is the command's exit code at the head; nil when the gate ran
	// no command.
	Exit *int `json:"exit,omitempty"`
	// Verdict is the gate's own outcome word.
	Verdict string `json:"verdict"`
}

// ReceiptDecision is one human decision on the task's road to its merge:
// an approval request a person decided, or a case the human (rung 3)
// answered.
type ReceiptDecision struct {
	Kind     string `json:"kind"`
	Decision string `json:"decision"`
	// Draw is what the answer's case drew, read off the rows the draw
	// wrote: the starts, the agent time and the money, and the spend
	// limit a raise set, in the factory's own words.
	Draw string     `json:"draw,omitempty"`
	By   string     `json:"by"`
	Note string     `json:"note,omitempty"`
	At   *time.Time `json:"at,omitempty"`
}

// ReceiptAssessment is one model assessment the receipt carries beside
// the facts, labelled by its source.
type ReceiptAssessment struct {
	Source string `json:"source"` // review, audit, judgement
	// Criterion is the criterion a judgement assessment judged; "" for a
	// review's or an audit's.
	Criterion string `json:"criterion,omitempty"`
	Verdict   string `json:"verdict"`
	// Note is the review's summary, or why a review gave no verdict;
	// Evidence a judgement's evidence.
	Note     string `json:"note,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// BuildMergeReceipt builds the task's receipt from its records: the task
// row (the base SHA, the cost), the pull request (the head, the merge
// commit, the diff), the timeline's gate steps (the policy version,
// every gate's command, exit code and verdict), the decided approval
// requests and the cases the human answered on rung 3 (every human
// decision) and the verdict rows (the judgement criteria's assessments).
// It reads, never writes: the merge path stores what it builds
// (PutMergeReceipt).
func (r *gates) BuildMergeReceipt(ctx context.Context, taskID string, pr int64) (MergeReceipt, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return MergeReceipt{}, err
	}
	st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return MergeReceipt{}, err
	}
	rec := MergeReceipt{Version: MergeReceiptVersion, Facts: ReceiptFacts{TaskID: t.ID, Repository: t.Repository,
		Issue: t.IssueNumber, PR: pr, Base: t.SHA, Head: st.HeadSHA, MergeCommit: st.MergeCommit, CostEUR: t.SpentEUR}}
	files, err := r.forgejo.PullRequestFileDiffs(ctx, repo.Owner, repo.Name, pr)
	switch {
	case errors.Is(err, forge.ErrDiffTooLong):
	case err != nil:
		return MergeReceipt{}, err
	default:
		rec.Facts.DiffSHA256 = diffHash(files)
	}
	receiptTimeline(ctx, r.timeline, taskID, &rec)
	// every human decision: the task's decided approval requests, a
	// person's, oldest first, and the cases the human answered on rung 3
	// (the typed action, what it drew, the note). A case the merge
	// approval ended is that approval's own record, so its row adds no
	// second decision, and a lower rung's answer — the factory's, the
	// agent's, the agent's for a member over the chat — is no human one,
	// whoever's name it carries.
	var decided []kernel.ApprovalRequest
	for _, status := range []string{"approved", "denied"} {
		as, err := r.store.ApprovalRequests(ctx, status)
		if err != nil {
			return MergeReceipt{}, err
		}
		for _, a := range as {
			if a.TaskID == taskID && isPerson(a.DecidedBy) {
				decided = append(decided, a)
			}
		}
	}
	slices.SortStableFunc(decided, func(a, b kernel.ApprovalRequest) int { return int(a.ID - b.ID) })
	for _, a := range decided {
		rec.Facts.Decisions = append(rec.Facts.Decisions, ReceiptDecision{Kind: a.Kind, Decision: a.Status, By: a.DecidedBy,
			Note: a.DecisionNote, At: a.DecidedAt})
	}
	cases, err := r.store.CasesOf(ctx, taskID)
	if err != nil {
		return MergeReceipt{}, err
	}
	drew, err := caseDrawWords(ctx, r.store, taskID)
	if err != nil {
		return MergeReceipt{}, err
	}
	for _, c := range cases {
		res := c.Resolution
		if res == nil || res.Rung != 3 || !isPerson(res.By) || c.Kind == casekinds.CaseMergeApproval {
			continue
		}
		rec.Facts.Decisions = append(rec.Facts.Decisions, ReceiptDecision{Kind: "case", Decision: res.Action, By: res.By,
			Draw: drew[c.ID], Note: res.Reason, At: c.ResolvedAt})
	}
	slices.SortStableFunc(rec.Facts.Decisions, func(a, b ReceiptDecision) int { return receiptWhen(a).Compare(receiptWhen(b)) })
	// the judgement criteria's verdicts: the model's assessments on the
	// rows the task reads (verdictHome: the integration key's card reads
	// the plan's, a card of a plan without them has none)
	home := taskID
	if kernel.IsPlanCard(t) {
		p, _, err := planOfStore(ctx, r.store, t.Parent, t.ID)
		if err != nil {
			return MergeReceipt{}, err
		}
		if home, err = verdictHome(ctx, r.store, t, p); err != nil {
			return MergeReceipt{}, err
		}
	}
	rows, err := r.store.CriteriaVerdicts(ctx, home)
	if err != nil {
		return MergeReceipt{}, err
	}
	for _, v := range rows {
		if v.Source != CriteriaSourceJudgement {
			continue
		}
		rec.Assessments = append(rec.Assessments, ReceiptAssessment{Source: v.Source, Criterion: v.Criterion,
			Verdict: v.Verdict, Evidence: v.Evidence})
	}
	return rec, nil
}

// receiptDraws is the most draw rows of a kind a receipt reads of a card.
const receiptDraws = 500

// caseDrawWords are the words of what each case of card taskID drew, by
// case id, read off the draw rows that name the case: the starts and the
// agent time of its extend rows, the money of its fund rows and the spend
// limit its ceiling row set. Rows from before the room read the same.
func caseDrawWords(ctx context.Context, events interface {
	TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]kernel.Event, error)
}, taskID string) (map[int64]string, error) {
	drawn, limit := map[int64]policy.Draw{}, map[int64]float64{}
	for _, kind := range []string{kernel.EventCardExtended, kernel.EventCardFunded} {
		rows, err := events.TaskEventsOfKind(ctx, taskID, kind, receiptDraws)
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			id, _ := sessionfacts.ToInt(e.Detail["case_id"])
			if id == 0 {
				continue
			}
			sessions, _ := sessionfacts.ToInt(e.Detail["sessions"])
			secs, _ := sessionfacts.ToInt(e.Detail["agent_time_s"])
			eur, _ := e.Detail["amount_eur"].(float64)
			drawn[int64(id)] = drawn[int64(id)].Plus(policy.Draw{Sessions: sessions, AgentTime: time.Duration(secs) * time.Second, EUR: eur})
			if ceiling, ok := e.Detail["ceiling_eur"].(float64); ok {
				limit[int64(id)] = max(limit[int64(id)], ceiling)
			}
		}
	}
	words := map[int64]string{}
	for id, d := range drawn {
		words[id] = drawWords(d)
		if l := limit[id]; l > 0 {
			words[id] = strings.TrimPrefix(words[id]+", with the spend limit raised to "+textutil.EUR(l)+" EUR", ", ")
		}
	}
	return words, nil
}

// storeMergeReceipt builds the task's receipt and stores it, reporting
// whether this call stored it: the first write stands, so a later call
// stores nothing and answers false.
func (r *gates) storeMergeReceipt(ctx context.Context, taskID string, pr int64) (bool, error) {
	rec, err := r.BuildMergeReceipt(ctx, taskID, pr)
	if err != nil {
		return false, err
	}
	return r.store.PutMergeReceipt(ctx, taskID, rec)
}

// RecordMergeReceiptAndComment builds the task's receipt from its records,
// stores it (PutMergeReceipt) and posts it as the pull request's one
// receipt comment on the run that first wrote it: Intake's MergeReceipt
// hook — a human-merged pull request whose webhook write wins the
// first-write race gets its comment there exactly like the merge gate's
// and the finish heal's recordReceipt. The first write stands, so a merge
// path that runs again — the merge queue, the merge webhook, the finish
// heal — writes nothing over the receipt it already wrote and posts
// nothing either; a post that fails is logged, never the merge path's own
// failure.
func (r *gates) RecordMergeReceiptAndComment(ctx context.Context, taskID string, pr int64) error {
	stored, err := r.storeMergeReceipt(ctx, taskID, pr)
	if err != nil {
		return err
	}
	if stored {
		if err := r.postReceiptComment(ctx, taskID, pr); err != nil {
			log.Printf("task %s: post the receipt comment: %v", taskID, err)
		}
	}
	return nil
}

// recordReceipt records the task's merge receipt, posts it as the pull
// request's one receipt comment on the run that first wrote it, and
// never fails its merge path: the merge stands whatever the receipt's
// build, write or post does.
func (r *gates) recordReceipt(ctx context.Context, taskID string, pr int64) {
	if err := r.RecordMergeReceiptAndComment(ctx, taskID, pr); err != nil {
		log.Printf("task %s: record the merge receipt: %v", taskID, err)
	}
}

// isPerson tells whether by is a person: the factory's own decisions
// (factoryd, the check-in, the project agent, the merge bot) and the merge
// rule's (the gate's, the chat's, the auto approver's) are facts of the
// gates, not decisions.
func isPerson(by string) bool {
	return by != "" && by != kernel.FactoryDecider && by != kernel.CheckinDecider && by != kernel.AgentDecider && by != AutoApprover && by != kernel.ChatUser && by != MergeUser
}

// receiptMarker marks the receipt's comment on the pull request.
func receiptMarker(taskID string) string {
	return fmt.Sprintf("<!-- factoryd receipt %s -->", taskID)
}

// receiptComment renders the receipt as its comment's body: the facts
// first, one plain line each — every fact anyone can check again from
// the task's records — and the model's assessments apart, in their own
// section, every line labelled by its source.
func receiptComment(rec MergeReceipt) string {
	f := rec.Facts
	var b strings.Builder
	fmt.Fprintf(&b, "Merge receipt of task %s in %s (issue #%d, pull request #%d), document version %d.",
		f.TaskID, f.Repository, f.Issue, f.PR, rec.Version)
	fmt.Fprintf(&b, "\nBase: %s", f.Base)
	fmt.Fprintf(&b, "\nHead: %s", f.Head)
	if f.MergeCommit != "" {
		fmt.Fprintf(&b, "\nMerge commit: %s", f.MergeCommit)
	}
	if f.DiffSHA256 != "" {
		fmt.Fprintf(&b, "\nDiff sha256: %s", f.DiffSHA256)
	}
	if f.PolicyVersion != 0 {
		fmt.Fprintf(&b, "\nPolicy version: %d", f.PolicyVersion)
	}
	for _, g := range f.Gates {
		switch {
		case g.Command == "":
			fmt.Fprintf(&b, "\nGate %s: %s", g.Gate, g.Verdict)
		case g.Exit == nil:
			fmt.Fprintf(&b, "\nGate %s: %s: %s", g.Gate, g.Command, g.Verdict)
		default:
			fmt.Fprintf(&b, "\nGate %s: %s (exit %d): %s", g.Gate, g.Command, *g.Exit, g.Verdict)
		}
	}
	fmt.Fprintf(&b, "\nCost: %s EUR", textutil.EUR(f.CostEUR))
	for _, d := range f.Decisions {
		fmt.Fprintf(&b, "\nDecision: %s %s by %s", d.Kind, d.Decision, d.By)
		if d.Draw != "" {
			fmt.Fprintf(&b, ", drew %s", d.Draw)
		}
		if d.Note != "" {
			fmt.Fprintf(&b, " — %s", d.Note)
		}
	}
	b.WriteString("\n\nAssessments, the model's own, apart from the facts above:")
	for _, a := range rec.Assessments {
		fmt.Fprintf(&b, "\n%s", a.Source)
		if a.Criterion != "" {
			fmt.Fprintf(&b, " (%s)", a.Criterion)
		}
		fmt.Fprintf(&b, ": %s", a.Verdict)
		if a.Note != "" {
			fmt.Fprintf(&b, " — %s", a.Note)
		}
		if a.Evidence != "" {
			fmt.Fprintf(&b, " — %s", a.Evidence)
		}
	}
	return b.String()
}

// postReceiptComment posts the task's stored receipt as its comment on
// the pull request, by the create-or-edit pattern: it edits the bot
// comment its marker finds, else it posts one — a retried post never
// makes two.
func (r *gates) postReceiptComment(ctx context.Context, taskID string, pr int64) error {
	rec, ok, err := r.store.MergeReceipt(ctx, taskID)
	if err != nil || !ok {
		return err
	}
	_, repo, err := r.task(ctx, taskID)
	if err != nil {
		return err
	}
	marker := receiptMarker(taskID)
	body := receiptComment(rec) + "\n" + marker
	have, err := r.forgejo.ListIssueComments(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return err
	}
	for _, c := range have {
		if c.Author == r.forgejo.BotUser && strings.Contains(c.Body, marker) {
			if c.Body == body {
				return nil
			}
			return r.forgejo.EditIssueComment(ctx, repo.Owner, repo.Name, c.ID, body)
		}
	}
	_, err = r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, pr, body)
	return err
}

// receiptWhen is decision d's time, the zero time while it names none.
func receiptWhen(d ReceiptDecision) time.Time {
	if d.At == nil {
		return time.Time{}
	}
	return *d.At
}

// receiptTimeline reads the task's timeline into the receipt: the policy
// gate's runs (the policy version, the verdict), every reproduction
// gate's (the command, the exit code, the verdict) and the review's
// verdict with its summary and the audit's verdict (assessments). A
// timeline that cannot be read reads as no steps, as hasEvent reads it.
func receiptTimeline(ctx context.Context, tl *Timeline, taskID string, rec *MergeReceipt) {
	if tl == nil || tl.Objects == nil {
		return
	}
	body, err := tl.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return
	}
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		var e map[string]any
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		switch e["step"] {
		case "gate_policy":
			if v, ok := receiptNumber(e, "policy_version"); ok {
				rec.Facts.PolicyVersion = int64(v)
			}
			rec.Facts.Gates = append(rec.Facts.Gates, ReceiptGate{Gate: GatePolicy, Verdict: receiptText(e, "outcome")})
		case "gate_reproduction":
			g := ReceiptGate{Gate: GateReproduction, Command: receiptText(e, "command"), Verdict: "not run"}
			if exit, ok := receiptNumber(e, "exit"); ok {
				g.Exit = new(int)
				*g.Exit = int(exit)
				if *g.Exit == 0 {
					g.Verdict = "passed"
				} else {
					g.Verdict = "failed"
				}
			}
			rec.Facts.Gates = append(rec.Facts.Gates, g)
		case "model_review":
			rec.Assessments = append(rec.Assessments, ReceiptAssessment{Source: CriteriaSourceReview,
				Verdict: receiptText(e, "verdict"), Note: cmp.Or(receiptText(e, "summary"), receiptText(e, "note"))})
		case "audit":
			rec.Assessments = append(rec.Assessments, ReceiptAssessment{Source: "audit", Verdict: receiptText(e, "verdict")})
		}
	}
}

// receiptText is entry's key as text, "" at any other type.
func receiptText(e map[string]any, key string) string {
	s, _ := e[key].(string)
	return s
}

// receiptNumber is entry's key as a number, false at any other type.
func receiptNumber(e map[string]any, key string) (float64, bool) {
	n, ok := e[key].(float64)
	return n, ok
}

// diffHash is sha256 over the pull request's unified diff, its files'
// texts in the order the diff carries them: byte for byte the diff the
// gate read, which anyone can read and hash again.
func diffHash(files []forge.FileDiff) string {
	h := sha256.New()
	for _, f := range files {
		h.Write([]byte(f.Text))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PutMergeReceipt stores the task's merge receipt; the first write
// stands (ON CONFLICT DO NOTHING), so a merge path that runs again — the
// merge queue, the merge webhook — writes nothing over the receipt it
// already wrote. It reports true only when this call stored the receipt.
func (s *gatesStore) PutMergeReceipt(ctx context.Context, taskID string, receipt MergeReceipt) (bool, error) {
	b, err := json.Marshal(receipt)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO merge_receipts (task_id, document) VALUES ($1, $2)
		ON CONFLICT (task_id) DO NOTHING`, taskID, string(b))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MergeReceipt is the task's stored receipt; false when it has none.
func (s *gatesStore) MergeReceipt(ctx context.Context, taskID string) (MergeReceipt, bool, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT document FROM merge_receipts WHERE task_id = $1`, taskID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return MergeReceipt{}, false, nil
	}
	if err != nil {
		return MergeReceipt{}, false, err
	}
	var r MergeReceipt
	if err := json.Unmarshal(b, &r); err != nil {
		return MergeReceipt{}, false, err
	}
	return r, true, nil
}
