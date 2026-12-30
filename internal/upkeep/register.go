package upkeep

import (
	"context"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Jobs runs the factory's scheduled jobs on top of the engine: a routine's
// run with its passes, the moves of the update cards, of units and of parts, the canary and
// the copy of what a pull request adds to the build inputs.
type Jobs struct {
	Store factoryd.Store
	// Routines keeps the routines' runs and reads the project a run files
	// on.
	Routines RoutineRunStore
	// Seen keeps the versions that the update saw (SeenVersions).
	Seen interface {
		Seen(ctx context.Context, project string, at time.Time) (map[string][]SeenVersion, error)
		Listed(ctx context.Context, project string, m Move, main string, at time.Time) (time.Time, error)
	}
	Forgejo  *forge.Forgejo
	Timeline *factoryd.Timeline
	// ConfigRepo is the configuration repository, where the failure card
	// of a routine of every project files (failureCard).
	ConfigRepo kernel.Repo
	// Code is the factory's own code repository: the store copies the build
	// inputs of this one alone, by the scripts of its main.
	Code kernel.Repo
	// Policy is the configuration in force.
	Policy    func() policy.Version
	Workflows factoryd.Workflows
	// GitBaseURL is the in-cluster git base the pods clone from
	// (RunnerConfig.GitBaseURL).
	GitBaseURL string
	// TaskImage is the image a card of a repository runs its sandbox on
	// (Runner.TaskImage): the update and the scan run their pods on it.
	TaskImage func(ctx context.Context, t kernel.Task) (string, *imagegen.Manifest, error)
	// Upstream runs the one-shot pods: the copy, the update, the scan and
	// the agentdoc pass; nil copies nothing.
	Upstream *UpstreamPod
	// RaiseCopy raises the alert of main's copy that keeps failing, and with
	// no hold resolves it (AlertIntake.CopyPass).
	RaiseCopy func(ctx context.Context, holds []chain.RunnerHold, started bool, now time.Time) error
	// Health holds the file changes the code-review pass stores; nil
	// refuses the pass.
	Health *codehealth.Store
	// Parts wires the moves of the parts of the cluster and the canary; nil
	// moves none.
	Parts *PartDeps
	// Config reads the configuration tree at a commit: the agentdoc pass
	// hands its pod the tree in force.
	Config forge.ConfigSource
	// DocsToken is the docs writer's Forgejo token (FORGEJO_DOCS_TOKEN),
	// which the agentdoc pass commits with; "" refuses the pass.
	DocsToken string
	// TemplatePass runs the template pass over every project with a
	// template and counts the cards it filed (Registrar.TemplateUpdates).
	TemplatePass func(ctx context.Context) (cards int, err error)

	// updateLocks holds a *sync.Mutex by project, so its finder runs, the
	// scan's and the schedule's, go one at a time (updatePass): two would
	// file one move twice (one factoryd replica)
	updateLocks sync.Map
	// copiedHeads are the pull request heads the upstream pass handled
	// (CopyUpstreamHeads); only that pass reads and writes it.
	copiedHeads map[string]bool
	// Clock is the time CopyMain reads; nil is time.Now.
	Clock func() time.Time
	// copiedMain is the last copy of main; only the pass CopyMain reads and
	// writes it
	copiedMain mainCopy
}

// Register registers the part's workflows and activities on w by the names
// their histories hold. A zero Jobs registers the activities' types, as a
// replay needs them.
func Register(w interface {
	RegisterWorkflowWithOptions(w any, options workflow.RegisterOptions)
	RegisterActivityWithOptions(a any, options activity.RegisterOptions)
}, j *Jobs) {
	w.RegisterWorkflowWithOptions(RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
	for name, fn := range map[string]any{
		ActivityRoutineRun:           heldByPause(j.RoutineRun),
		ActivityRoutineRunFailed:     j.RoutineRunFailed,
		taskflow.ActivityBumpMove:    heldByPause(j.BumpMove),
		stepnames.ActivityAwaitPause: j.AwaitPause,
		taskflow.ActivityBumpRed:     j.BumpRed,
		taskflow.ActivityBumpDrop:    j.BumpDrop,
		taskflow.ActivityPartOpen:    j.PartOpen,
		taskflow.ActivityPartPause:   j.PartPause,
		taskflow.ActivityPartBackup:  j.PartBackup,
		taskflow.ActivityPartLand:    j.PartLand,
		taskflow.ActivityPartNodes:   j.PartNodes,
		taskflow.ActivityPartJudge:   j.PartJudge,
		taskflow.ActivityPartReturn:  j.PartReturn,
		taskflow.ActivityPartEnd:     j.PartEnd,
		taskflow.ActivityPartIdle:    j.PartIdle,
		taskflow.ActivityPartUnpause: j.PartUnpause,
	} {
		w.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
}

func (r *Jobs) repoURL(repo kernel.Repo) string { return factoryd.CloneURL(r.GitBaseURL, repo) }

// untrusted is s made safe to post on t's issue: links to hosts the
// policy does not name are cut.
func (r *Jobs) untrusted(t kernel.Task, s string) string {
	return sanitize.Outbound(s, factoryd.OutboundHosts(r.Policy().Tree, r.Forgejo.PublicURL, t.Repository))
}
