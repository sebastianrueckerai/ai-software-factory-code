package console

import (
	"fmt"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// labGates are the gates a task row names.
var labGates = []string{gateresults.GateIntake, gateresults.GateSession, gateresults.GateChecks, gateresults.GatePolicy, gateresults.GateMigration,
	gateresults.GateReproduction, gateresults.GateCriteria, gateresults.GateReview, gateresults.GateApproval, gateresults.GateMerge, gateresults.GateHuman,
	gateresults.GateCommissioning, gateresults.GateScreening, gateresults.GateAudit, gateresults.GateProvider, gateresults.GateDependencies,
	gateresults.GateMergeQueue}

// labReply is one scripted answer of the model.
type labReply []labChunk

type labChunk struct {
	Say   string
	Think string
	Call  [][2]string
}

// labSceneJSON is labScene as a recording script posts it to /lab/scene.
type labSceneJSON struct {
	Project       labProject
	Remote        string
	Projects      []kernel.Project
	Config        *policy.ProjectConfig
	MonthCap      float64
	PRFiles       map[string]string
	Tasks         []cardfaces.BoardTask
	Deps          map[string][]string
	Plans         map[string][]plans.PlanRevision
	Questions     map[string][]plans.PlanQuestion
	Approvals     []kernel.ApprovalRequest
	Objects       map[string]string
	Events        []kernel.Event
	Chat          []messenger.ChatMessage
	Proposals     []messenger.ChatProposal
	UsedProposals []messenger.ChatProposal
	Spend         float64
	ChatSpend     float64
	GitHub        string
	Alerts        []alerts.Alert
	Drawer        string
	Autonomy      string
	Seen          map[int64]int64
	Working       []int64
	Inbox, Open   int64
	Archived      []int64
	Routines      []upkeep.RoutineView
	Runs          map[string][]kernel.RoutineRun
	RoutinesAt    time.Time
	Metrics       metrics.MetricsReport
	Costs         *policy.Costs
	Replies       []labReply
}

func (j labSceneJSON) scene() labScene {
	return labScene{project: j.Project, remote: j.Remote, projects: j.Projects, config: j.Config, monthCap: j.MonthCap,
		prFiles: j.PRFiles, tasks: j.Tasks, deps: j.Deps, plans: j.Plans, questions: j.Questions, approvals: j.Approvals,
		objects: j.Objects, events: j.Events, chat: j.Chat, proposals: j.Proposals, usedProposals: j.UsedProposals,
		spend: j.Spend, chatSpend: j.ChatSpend, github: j.GitHub, alerts: j.Alerts, drawer: j.Drawer, autonomy: j.Autonomy,
		seen: j.Seen, working: j.Working, inbox: j.Inbox, open: j.Open, archived: j.Archived, routines: j.Routines,
		runs: j.Runs, routinesAt: j.RoutinesAt, metrics: j.Metrics, costs: j.Costs, replies: j.Replies}
}

// check refuses a scene the console never holds: a status, gate or lane
// outside its list, a time after now, a reference to a task the scene
// lacks, a task without its timeline object.
func (j labSceneJSON) check(now time.Time) error {
	ids := map[string]bool{}
	for _, t := range j.Tasks {
		ids[t.ID] = true
	}
	for _, t := range j.Tasks {
		if !slices.Contains(factoryd.Statuses, t.Status) {
			return fmt.Errorf("task %s: status %q is none of %v", t.ID, t.Status, factoryd.Statuses)
		}
		if t.Gate != "" && !slices.Contains(labGates, t.Gate) {
			return fmt.Errorf("task %s: gate %q is none of %v", t.ID, t.Gate, labGates)
		}
		if t.Kind == "agent" && !slices.Contains(policy.TrackNames, t.Track) {
			return fmt.Errorf("task %s: track %q is none of %v", t.ID, t.Track, policy.TrackNames)
		}
	}
	late := func(what string, at time.Time) error {
		if at.After(now) {
			return fmt.Errorf("%s %s is after now", what, at.Format(time.RFC3339))
		}
		return nil
	}
	var errs []error
	for _, t := range j.Tasks {
		errs = append(errs, late("task "+t.ID+" CreatedAt", t.CreatedAt))
	}
	for _, e := range j.Events {
		errs = append(errs, late("event At", e.At))
	}
	for _, m := range j.Chat {
		errs = append(errs, late("chat message At", m.At))
	}
	for _, a := range j.Alerts {
		errs = append(errs, late("alert RaisedAt", a.RaisedAt))
	}
	for _, a := range j.Approvals {
		errs = append(errs, late("approval CreatedAt", a.CreatedAt))
	}
	known := func(what, id string) error {
		if id != "" && !ids[id] {
			return fmt.Errorf("%s %q names no task of the scene", what, id)
		}
		return nil
	}
	for _, t := range j.Tasks {
		errs = append(errs, known("parent", t.Parent), known("roll", t.RollID))
	}
	for k, vs := range j.Deps {
		errs = append(errs, known("dependency key", k))
		for _, v := range vs {
			errs = append(errs, known("dependency", v))
		}
	}
	for _, e := range j.Events {
		errs = append(errs, known("event task", e.TaskID))
	}
	for _, a := range j.Alerts {
		errs = append(errs, known("alert task", a.TaskID))
	}
	errs = append(errs, known("Drawer", j.Drawer))
	if c := j.Costs; c != nil {
		day := func(what, v string) error {
			if _, err := time.Parse(policy.DateLayout, v); err != nil {
				return fmt.Errorf("costs %s %q is no date in YYYY-MM-DD form", what, v)
			}
			return nil
		}
		errs = append(errs, day("from", c.From), day("to", c.To))
		for _, d := range c.Days {
			errs = append(errs, day("day", d.Day))
		}
		for _, tc := range c.Tasks {
			errs = append(errs, known("costs task", tc.TaskID))
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	for _, t := range j.Tasks {
		if _, ok := j.Objects["sessions/"+t.ID+"/timeline.jsonl"]; !ok {
			return fmt.Errorf("task %s lacks the object sessions/%s/timeline.jsonl", t.ID, t.ID)
		}
	}
	return nil
}
