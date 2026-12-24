package projects

import (
	"context"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// ResourceQuotaHard is the quota's ResourceQuota: CPU and memory bound
// requests and limits alike, storage the claims' requests.
func ResourceQuotaHard(q policy.Quota) map[string]any {
	return map[string]any{
		"requests.cpu": q.CPU, "limits.cpu": q.CPU,
		"requests.memory": q.Memory, "limits.memory": q.Memory,
		"requests.storage": q.Storage,
	}
}

// FactoryPRCardStore is what a pass that turns a pull request factoryd
// opened into a card needs from the store (roadmap 187): to file the row
// with the open pull request linked, to read the cards a pull request already
// has and whether one reached the gates, so it files again only what its
// own failure ended, and to record its close of the card it replaces.
// PGStore answers to it; a test may give a Registrar both this and
// ProjectStore in one Store.
type FactoryPRCardStore interface {
	CreateTask(ctx context.Context, t kernel.Task) error
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	// TasksByPR are the cards whose rows link pull request number on
	// repository, newest first; none means the pull request has none yet.
	TasksByPR(ctx context.Context, repository string, number int64) ([]kernel.Task, error)
	// ClosedByPerson reports whether the newest answer on card id, the
	// event that ended its question, is a person's; a card the factory or
	// its agent ended has none.
	ClosedByPerson(ctx context.Context, id string) (bool, error)
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	// a project without agents gets a human card (FileFactoryPRTask)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	// ChainCard is repository's newest card of source, which the gate's
	// check reads before it files its own.
	ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error)
}

// ProjectStore is the projects: the configuration's files joined with
// the projects table.
type ProjectStore interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
	Project(ctx context.Context, name string) (kernel.Project, bool, error)
	// EnsureProjectRows inserts a row for each name that has none and
	// returns the names it inserted.
	EnsureProjectRows(ctx context.Context, names []string) ([]string, error)
	SetProjectTokens(ctx context.Context, name string, t factoryd.ProjectTokens) error
	// ClaimReadToken stores hash as the read token's when none is stored
	// and reports whether it did: of two reconciles racing, only the one
	// that stored its hash sets the Actions secret.
	ClaimReadToken(ctx context.Context, name, hash string) (bool, error)
	ForgetReadToken(ctx context.Context, name, hash string) error
	// SetProjectReady sets ready_at unless it is set.
	SetProjectReady(ctx context.Context, name string) error
}

// RemovalStore's halves (roadmap 272): the cards a removal reads and the
// rows it deletes.

// OwnProject is the project whose namespaces hold ns, factoryd's own
// namespace: the factory's own code, found by its file.
func OwnProject(ctx context.Context, store interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}, ns string) (kernel.Project, bool, error) {
	return factoryd.FindProject(ctx, store, func(p kernel.Project) bool { return p.File && slices.Contains(p.Namespaces, ns) })
}
