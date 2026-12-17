package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// DelegationStore is what the delegate hand-over reads and writes.
type DelegationStore interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	CreateTask(ctx context.Context, t kernel.Task) error
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	AddTaskDeps(ctx context.Context, id string, dependsOn []string) error
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
	CountAdmitted(ctx context.Context, repository string) (int, error)
	CountQueue(ctx context.Context, repository string) (int, error)
}

// DelegationDeps is what DelegationHandler files a card with.
type DelegationDeps struct {
	Store     DelegationStore
	Forgejo   *forge.Forgejo
	Workflows Workflows
	Timeline  *Timeline
	Budget    func() policy.Budget
	// Policy reads the tree in force, for the ready check the delegated
	// card passes (roadmap 239).
	Policy func() policy.Tree
	// Tries counts the refused tries of each caller's delegate, which a
	// filed delegate and a new session of the caller start anew
	// (Runner.Briefs).
	Tries *brief.Tally
}

// DelegationHandler serves the gateway's hand-over of an agent's delegate
// call: the child card on the direct track with its dependency on the caller,
// filed before its workflow starts so the wait sees the dependency.
func DelegationHandler(d DelegationDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID  string `json:"task_id"`
			Title   string `json:"title"`
			Why     string `json:"why"`
			Summary string `json:"summary"`
			Brief   string `json:"brief"`
			// Acceptance is the items of the brief's closing section
			Acceptance []string `json:"acceptance"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		const required = "task_id, a title of 1 to 255 characters and a brief are required"
		in.Title, in.Brief = strings.TrimSpace(in.Title), strings.TrimSpace(in.Brief)
		if in.TaskID == "" || in.Title == "" || utf8.RuneCountInString(in.Title) > 255 || in.Brief == "" {
			http.Error(w, required, http.StatusBadRequest)
			return
		}
		var items []string
		for _, item := range in.Acceptance {
			if item = strings.Join(strings.Fields(item), " "); item != "" {
				items = append(items, item)
			}
		}
		switch {
		case len(items) == 0:
			http.Error(w, gateway.NoAcceptance, http.StatusBadRequest)
			return
		case len(items) > policy.MaxCardAcceptance:
			http.Error(w, gateway.TooMuchAcceptance(len(items)), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		parent, ok, err := d.Store.Task(ctx, in.TaskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
			return
		}
		// the agent's text as factoryd posts it on Forgejo
		var tree policy.Tree
		if d.Policy != nil {
			tree = d.Policy()
		}
		hosts := OutboundHosts(tree, d.Forgejo.PublicURL, parent.Repository)
		b := brief.Text{Title: sanitize.Outbound(in.Title, hosts), Why: sanitize.Outbound(in.Why, hosts), Summary: sanitize.Outbound(in.Summary, hosts),
			Body: sanitize.Outbound(withoutAcceptance(in.Brief)+"\n\nAcceptance:\n- "+strings.Join(items, "\n- "), hosts)}
		if n := utf8.RuneCountInString(b.Title); n > 255 {
			http.Error(w, fmt.Sprintf("the title is %d characters with its links defanged (hxxps://host[.]example), over the 255 a title takes: shorten it or drop the links", n),
				http.StatusBadRequest)
			return
		}
		if parent.Status != "running" {
			http.Error(w, "task "+in.TaskID+" is "+parent.Status, http.StatusConflict)
			return
		}
		p, ok, err := d.Store.ProjectByRepository(ctx, parent.Repository)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no project has the repository "+parent.Repository, http.StatusConflict)
			return
		}
		if d.Policy != nil {
			if line := FileRefusal(ctx, d.Store, d.Policy(), parent.Repository, b.Title, b.Title, b.Body); line != "" {
				http.Error(w, "the ready check refuses the filing: "+line, http.StatusConflict)
				return
			}
		}
		if ctx, err = WithBriefDocs(ctx, tree, parent.Repository); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		key := delegateBriefKey(parent.ID)
		child, ref, err := fileDelegation(brief.WithTry(ctx, d.Tries.Try(key)), d, p, parent, b)
		var no *brief.Refusal
		if errors.As(err, &no) {
			d.Tries.Refused(key)
			refuseBrief(w, no)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		d.Tries.Reset(key)
		log.Printf("task %s: delegated %q as task %s, issue #%d", parent.ID, b.Title, child.ID, ref.Number)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"issue": ref.Number, "task_id": child.ID}) // #nosec G104 -- the answer's encode error changes nothing
	}
}

// DelegationBody is the body of the card parent's agent delegates with
// brief.
func DelegationBody(parent kernel.Task, brief string) string {
	return alerts.CardText(fmt.Sprintf("Delegated by card #%d (%s): it starts when that card is done and builds on its merge.\n\n%s",
		parent.IssueNumber, parent.ID, brief), alerts.CardFields{Rung: alerts.RungCheap, RungReason: "delegated routine work"})
}

// fileDelegation files the child of brief b on the direct track: the
// issue and the row (FileTask), the dependency on the parent, then its
// workflow, which waits in waiting-deps until the parent is done.
func fileDelegation(ctx context.Context, d DelegationDeps, p kernel.Project, parent kernel.Task, b brief.Text) (kernel.Task, forge.IssueRef, error) {
	b.Body = DelegationBody(parent, b.Body)
	t, err := plans.FileEntry(p, kernel.Task{
		ID: kernel.NewTaskID(), Priority: parent.Priority, RiskClass: "standard", BudgetEUR: policy.CardBudget(d.Budget(), p.Budget, policy.TrackDirect, 0),
		Objective: alerts.IssueObjective(b.Title, b.Body), Repository: parent.Repository, Source: kernel.SourceDelegate, Parent: parent.ID,
		Rung: alerts.RungCheap, Author: parent.Author, AuthorWriter: true,
	})
	if err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	t, ref, err := FileTask(ctx, d.Store, d.Forgejo, p.Repo(), b, nil, t)
	if err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	if err := d.Store.AddTaskDeps(ctx, t.ID, []string{parent.ID}); err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	if parent.IssueNumber > 0 {
		if err := d.Forgejo.AddIssueDependency(ctx, p.Repo(), ref.Number, parent.IssueNumber); err != nil {
			log.Printf("task %s: issue dependency on #%d: %v", t.ID, parent.IssueNumber, err)
		}
	}
	d.Timeline.RecordEvent(ctx, t.ID, kernel.EventCardCreated, map[string]any{"by": d.Forgejo.BotUser, "issue": ref.Number, "parent": parent.ID, "track": t.Track, "budget_eur": t.BudgetEUR})
	if err := d.Workflows.Start(ctx, t.ID); err != nil {
		log.Printf("task %s: start workflow: %v", t.ID, err)
	}
	return t, ref, nil
}

// withoutAcceptance is brief without an "Acceptance:" section of its own,
// which the list the call carries replaces: the list alone counts.
func withoutAcceptance(brief string) string {
	var kept []string
	in := false
	for l := range strings.Lines(brief) {
		l = strings.TrimRight(l, "\n")
		switch {
		case strings.TrimSpace(l) == "Acceptance:":
			in = true
		case in && strings.HasPrefix(l, "- "):
		default:
			in = false
			kept = append(kept, l)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}
