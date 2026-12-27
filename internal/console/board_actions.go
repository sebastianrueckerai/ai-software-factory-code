package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// answerRequest answers approval request q's case with res through Act: a
// board action with its work, any other as Act runs it.
func (c *Console) answerRequest(ctx context.Context, a actor, q kernel.ApprovalRequest, res cases.Resolution) (string, error) {
	if len(res.Note) > activityio.MaxAnswer {
		return "", textFits("a note", res.Note)
	}
	t, _, err := c.cfg.Tasks.Task(ctx, q.TaskID)
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "cannot read the task")
	}
	t.ID, t.Repository = q.TaskID, cmpOr(t.Repository, q.Project)
	open, err := c.cfg.OpenCasesOf(ctx, t.ID)
	if err != nil {
		return "", refuse(http.StatusServiceUnavailable, "The card's asks could not be read, so nothing was answered. Try again.")
	}
	i := slices.IndexFunc(open, func(k cases.Case) bool { return cardfaces.RequestAnswers(q, k) })
	if i < 0 {
		return "", refuse(http.StatusConflict, fmt.Sprintf("Approval request %d has no live ask yet. Reload the board.", q.ID))
	}
	if !boardWorks(open[i], res) {
		out, err := c.actOn(ctx, a, t, open[i].ID, res, nil)
		return out.Text, err
	}
	return c.boardAct(ctx, a, t, open[i], res)
}

// boardWorks says the console's code does the work of answer res on case
// k: a board action, and the re-run of a merge case's checks, which
// decides the case's request.
func boardWorks(k cases.Case, res cases.Resolution) bool {
	return factoryd.IsBoardAction(res.Action) || res.Action == cases.ActRerunChecks && k.Kind == casekinds.CaseMergeApproval
}

// boardAct answers case k of card t with board action res through Act,
// which has the work done under the case's lock once every refusal has
// passed; what the work says is the answer, a failure of it masked.
func (c *Console) boardAct(ctx context.Context, a actor, t kernel.Task, k cases.Case, res cases.Resolution) (string, error) {
	var say string
	out, err := c.actOnWork(ctx, a, t, k.ID, res, nil, func(ctx context.Context) (int64, error) {
		var err error
		say, err = c.boardWork(ctx, a, t, k, res)
		return 0, maskedErr(err)
	})
	if err != nil {
		return "", err
	}
	return cmpOr(say, out.Text), nil
}

// maskedErr is err with the secrets of its words masked unless it is a
// refusal the console wrote, whose words are the human's already.
func maskedErr(err error) error {
	var no *refusal
	var fj *forgejoRefusal
	if err == nil || errors.As(err, &no) || errors.As(err, &fj) {
		return err
	}
	return &maskedError{text: errText(err), err: err}
}

type maskedError struct {
	text string
	err  error
}

func (e *maskedError) Error() string { return e.text }
func (e *maskedError) Unwrap() error { return e.err }

// approvalIDOf is the approval request case k names, 0 for none.
func approvalIDOf(k cases.Case) int64 {
	b, err := json.Marshal(k.Facts["approval"])
	if err != nil {
		return 0
	}
	id, _ := strconv.ParseInt(string(b), 10, 64)
	return id
}

func (c *Console) boardWork(ctx context.Context, a actor, t kernel.Task, k cases.Case, res cases.Resolution) (string, error) {
	arg := func(key string) string { s, _ := res.Args[key].(string); return s }
	switch res.Action {
	case cases.ActApproveMerge, cases.ActDenyMerge, cases.ActAnswerCriteria, cases.ActGrantCriteria, cases.ActConfirmCriteria, cases.ActRerunChecks:
		q, err := c.pendingRequest(ctx, a, approvalIDOf(k))
		if err != nil {
			return "", err
		}
		switch res.Action {
		case cases.ActRerunChecks:
			return c.rerunChecks(ctx, a, q)
		case cases.ActApproveMerge:
			return c.approveMerge(ctx, a, q, res.Note)
		case cases.ActDenyMerge:
			return c.denyMerge(ctx, a, q, arg("action"), res.Note)
		case cases.ActGrantCriteria:
			return c.grantCriteria(ctx, a, q)
		case cases.ActConfirmCriteria:
			return c.confirmCriteria(ctx, a, q, res.Note)
		}
		verb := arg("verdict")
		for from, to := range criteriaVerdicts {
			if to == verb {
				verb = from
			}
		}
		return c.criterionVerdict(ctx, a, q, arg("criterion"), verb, res.Note)
	case cases.ActSetDependency, cases.ActRemoveDependency:
		return c.setDependency(ctx, a, cmpOr(arg("task_id"), t.ID), arg("depends_on"), res.Action == cases.ActRemoveDependency)
	case cases.ActFileCard:
		return c.fileFromCase(ctx, a, t, k, res.Args)
	case cases.ActRestartPlan:
		return c.restartPlan(ctx, a, t, res.Note)
	}
	return "", refuse(http.StatusBadRequest, "there is no board action "+res.Action)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// uploadsKey carries the function that uploads a chat's images to the issue
// a file_card filed, which the thread knows and the work does not.
type uploadsKey struct{}

// fileFromCase files the card of a root cause outside card t, whose case k it
// names in the body, as the chat's new_card does: the args carry its title,
// why line, summary, body, track (direct unless named), the
// reasons, image, carried pull request and roadmap item. The chat's
// filing passes the door on the try ctx carries; a human's on its first,
// or with as_written ticked on the last, which files a refused brief
// marked unchecked, as the New task form's File as written does.
func (c *Console) fileFromCase(ctx context.Context, a actor, t kernel.Task, k cases.Case, args map[string]any) (string, error) {
	str := func(key string) string { s, _ := args[key].(string); return s }
	num := func(key string) int64 {
		b, _ := json.Marshal(args[key])
		n, _ := strconv.ParseInt(string(b), 10, 64)
		return n
	}
	from := "Filed from " + cases.ShownName(t)
	if k.ID != 0 {
		from += fmt.Sprintf(", case %d (%s)", k.ID, k.Kind)
	}
	try := 1
	switch {
	case a.via == kernel.ViaChat:
		try = brief.Try(ctx)
	case str(cases.AsWritten) == "yes":
		try = brief.Tries
	}
	b := brief.Text{Title: str("title"), Why: str("why"), Summary: str("summary"), Body: strings.TrimSpace(str("body") + "\n\n" + from + ".")}
	repo, issue, err := c.doFileCard(ctx, a, c.projectName(ctx, t.Repository), b, try,
		cmpOr(str("track"), policy.TrackDirect), str("track_reason"), "", str("rung"), str("rung_reason"), str("image"),
		num("carry_pr"), int(num("roadmap_item")), num("refile_of"))
	var no *briefRefusal
	if errors.As(err, &no) && a.via != kernel.ViaChat && try < brief.Tries {
		return "", &briefRefusal{refusal{no.status, no.msg + " Rewrite it, or tick file as written and press File card again: the card files marked unchecked."}}
	}
	if err != nil {
		return "", err
	}
	say := fmt.Sprintf("Filed %s#%d.", repo, issue)
	if up, ok := ctx.Value(uploadsKey{}).(func(context.Context, kernel.Repo, int64) string); ok {
		say += up(ctx, repo, issue)
	}
	return say, nil
}

// restartPlan ends the plan of card t as its Close does and files its
// brief anew as a plan that continues it, with note the shape to take:
// the old plan's text, which no writer corrects now, files as it stands.
// It is refused while the plan's stage ends, as a replan is.
func (c *Console) restartPlan(ctx context.Context, a actor, t kernel.Task, note string) (string, error) {
	plan := t
	if gateresults.InPlan(t) && t.Track != policy.TrackPlan {
		var err error
		if plan, err = c.cardIn(ctx, a, gateresults.GroupOf(t)); err != nil {
			return "", err
		}
	}
	end, err := c.cfg.StageEnd(ctx, plan)
	if err != nil {
		return "", err
	}
	if no := end.Refusal(); no != nil {
		return "", refuse(http.StatusConflict, no.Error())
	}
	if err := c.planCloseCheck(ctx, a, plan, note); err != nil {
		return "", err
	}
	closed, err := c.closePlan(factoryd.LeaveCaseToAct(ctx), a, plan, note)
	if err != nil {
		return "", err
	}
	b := brief.Text{Title: brief.CardTitle(plan), Why: plan.Why, Summary: plan.Summary,
		Body: cardfaces.ContinuesBody(plan) + "\n\nIt restarts the plan, which was closed. The shape to take:\n\n" + note}
	repo, issue, err := c.doFileCard(ctx, a, c.projectName(ctx, plan.Repository), b, brief.Tries,
		policy.TrackPlan, "", "", "", "", "", 0, 0, 0)
	if err != nil {
		return closed + " The new plan could not be filed: " + strings.TrimSuffix(errText(err), ".") + ". File it again with the shape in your note.", nil
	}
	return fmt.Sprintf("%s Filed %s#%d as the new plan.", closed, repo, issue), nil
}
