package factoryd

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// routes are the intake API's filing of a task, its read of a task, and its
// reads of a task's records.
func (f *flow) routes() []Route {
	return []Route{
		{"POST /tasks", BearerIntake, http.HandlerFunc(f.createTask)},
		{"GET /tasks/{id}", BearerIntake, http.HandlerFunc(f.taskRow)},
		{"GET /tasks/{id}/timeline", BearerIntake, http.HandlerFunc(f.records)},
		{"GET /tasks/{id}/sessions/{session}", BearerIntake, http.HandlerFunc(f.records)},
	}
}

// createTask is the API task-filing path (task 42 brief item 3):
// every task is a Forgejo issue, whatever its source, so this files the
// issue — as the bot, title from the objective's first line, body the
// objective plus "Filed by the factory's intake.", the brief a human's issue's
// that the filing door refuses with 400 — and labels it agent and
// state/queued before the task row ever exists; a row is created only once
// the issue exists to back it. A repository no active project names, and a
// project on agents none, are refused with 422. The base is always the default branch's
// head: neither the branch nor the sha is a caller's choice.
func (f *flow) createTask(w http.ResponseWriter, r *http.Request) {
	store, forgejo, current := f.store, f.forgejo, func() policy.Tree { return f.cfg.Policy().Tree }
	var in struct {
		Objective  string  `json:"objective"`
		Repository string  `json:"repository"`
		Priority   int     `json:"priority"`
		BudgetEUR  float64 `json:"budget_eur"`
		// ReproCommand must pass against the pull request head
		// before it can be approved (GateReproduction)
		ReproCommand string `json:"repro_command"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if in.Objective == "" || in.Repository == "" {
		http.Error(w, "objective and repository are required", http.StatusBadRequest)
		return
	}
	repoParts, err := kernel.SplitRepo(in.Repository)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p, ok, err := store.ProjectByRepository(r.Context(), in.Repository)
	switch {
	case err != nil:
		http.Error(w, "project: "+err.Error(), http.StatusInternalServerError)
		return
	case !ok || !p.Active():
		http.Error(w, "no active project has the repository "+in.Repository, http.StatusUnprocessableEntity)
		return
	case p.Agents != policy.AgentsCoder:
		http.Error(w, "project "+p.Name+" accepts no agent tasks (agents: "+p.Agents+" in projects/"+p.Name+".yaml): file an issue for a human",
			http.StatusUnprocessableEntity)
		return
	}
	in.ReproCommand = strings.TrimSpace(in.ReproCommand)
	if strings.Contains(in.ReproCommand, "```") {
		http.Error(w, "repro_command must not contain ```", http.StatusBadRequest)
		return
	}
	asked := in.BudgetEUR > 0
	in.BudgetEUR = policy.CardBudget(current().Document.Budget, p.Budget, policy.TrackDirect, in.BudgetEUR)
	if asked {
		if _, rest, err := alerts.ParseCard(in.Objective); err != nil || strings.TrimSpace(rest) != strings.TrimSpace(in.Objective) {
			http.Error(w, "objective must not carry a card block: budget_eur sets the budget", http.StatusBadRequest)
			return
		}
		in.Objective = alerts.CardText(in.Objective, alerts.CardFields{BudgetEUR: in.BudgetEUR})
	}
	sha, err := forgejo.DefaultBranchHeadSHA(r.Context(), repoParts.Owner, repoParts.Name, "")
	if err != nil {
		http.Error(w, "base sha: "+err.Error(), http.StatusBadGateway)
		return
	}
	id := kernel.NewTaskID()
	issueBody := in.Objective + "\n\nFiled by the factory's intake."
	if in.ReproCommand != "" {
		issueBody += "\n\nReproduction, run against the pull request head before approval:\n\n```repro\n" + in.ReproCommand + "\n```"
	}
	_, rest, _ := strings.Cut(in.Objective, "\n")
	b := brief.OfHumanIssue(textutil.FirstLine(in.Objective), rest)
	b.Body = issueBody
	// a human's issue, as the webhook files one: on the last try, marked
	// when its brief fails
	ctx, err := WithBriefDocs(brief.WithTry(r.Context(), brief.Tries), current(), p.Repository)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	task, ref, err := FileAgentTask(ctx, store, forgejo, f.cfg.Workflows, f.timeline, p, b, []string{"agent"}, kernel.Task{
		ID: id, Priority: in.Priority, RiskClass: "standard", BudgetEUR: in.BudgetEUR,
		Objective: in.Objective, SHA: sha, Source: kernel.SourceAPI, ReproCommand: in.ReproCommand,
		// the intake token's holder files as the bot, with a writer's standing
		Author: forgejo.BotUser, AuthorWriter: true,
	})
	var no *brief.Refusal
	if errors.As(err, &no) {
		http.Error(w, no.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{ // #nosec G104 -- best-effort response write
		"id": task.ID, "budget_eur": in.BudgetEUR,
		"issue_number": ref.Number, "issue_url": ref.URL,
	})
}

// taskRow serves a task's row as JSON.
func (f *flow) taskRow(w http.ResponseWriter, r *http.Request) {
	task, ok, err := f.store.Task(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(task) // #nosec G104 -- best-effort response write
}

// sessionID is the shape factoryd gives session ids (NewID("s-")).
var sessionID = regexp.MustCompile(`^s-[0-9a-f]{12}$`)

// recordHandler serves a task's records: its timeline
// (sessions/<id>/timeline.jsonl) or, with a session path value, one
// session's event history (sessions/<id>/<session>.jsonl). Only an
// existing task's id and a well-formed session id reach the object store.
// records serves a task's records: its timeline
// (sessions/<id>/timeline.jsonl) or, with a session path value, one
// session's event history (sessions/<id>/<session>.jsonl). Only an
// existing task's id and a well-formed session id reach the object store.
func (f *flow) records(w http.ResponseWriter, r *http.Request) {
	tasks, objects := f.store, f.objects
	name := "timeline"
	if s := r.PathValue("session"); s != "" {
		if !sessionID.MatchString(s) {
			http.NotFound(w, r)
			return
		}
		name = s
	}
	task, ok, err := tasks.Task(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := objects.Get(r.Context(), "sessions/"+task.ID+"/"+name+".jsonl")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(body) // #nosec G104,G705 -- best-effort response write; JSON lines with nosniff, which no browser renders as HTML
}

// escalationRoute is the gateway's hand-over of escalate, behind
// the gateway-factoryd bearer (secret factory/gateway-factoryd), which
// factoryd and the gateway share: factoryd presents it for its model calls.
