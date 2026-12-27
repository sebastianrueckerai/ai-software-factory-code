package upkeep

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The ConfigMaps of a node's canary, in the factory's namespace: the job
// node-update asks in the request (id, node, target), and the factory
// answers in the result (id, result).
const (
	canaryRequestMap = "node-canary-request"
	canaryResultMap  = "node-canary-result"
)

const (
	canaryProven = "proven"
	canaryFailed = "failed"
	// canaryNodeBound is how long a node's canary may take to merge: the job
	// waits an hour longer.
	canaryNodeBound = 3 * time.Hour
	// canaryBudgetEUR is the budget of one canary card.
	canaryBudgetEUR = 1
)

// canaryLine is what a canary writes into its file, and canaryNodeName a
// node's name: both come from a ConfigMap and go into a card and a pod.
var (
	canaryLine     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	canaryNodeName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}$`)
)

// canaryVerdict is a canary's Result, proven or failed, "" while its card
// runs, and Why it failed.
type canaryVerdict struct{ Result, Why string }

// canary files the canary card that writes line on the project
// kernel.CanaryProject, once, and judges it: proven once its pull request
// merged and, with a node, each of its sessions ran there, failed when it
// ended without a merge or did not merge within bound of its filing.
func (r *Jobs) canary(ctx context.Context, line, node string, bound time.Duration) (canaryVerdict, error) {
	sum := sha256.Sum256([]byte("canary\x00" + line + "\x00" + node))
	id := "t-" + hex.EncodeToString(sum[:6])
	t, ok, err := r.Store.Task(ctx, id)
	if err != nil {
		return canaryVerdict{}, err
	}
	if !ok {
		return canaryVerdict{}, r.fileCanary(ctx, id, line, node, bound)
	}
	if t.PRNumber != 0 {
		repo, err := kernel.SplitRepo(t.Repository)
		if err != nil {
			return canaryVerdict{}, err
		}
		pr, err := r.Forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
		if err != nil {
			return canaryVerdict{}, err
		}
		if pr.Merged {
			return r.canaryPlace(ctx, t, node)
		}
	}
	name := cases.ShownName(t)
	switch {
	case kernel.Final(t.Status):
		return canaryVerdict{canaryFailed, fmt.Sprintf("the canary card %s ended %s without a merge", name, t.Status)}, nil
	case !time.Now().Before(t.CreatedAt.Add(bound)):
		return canaryVerdict{canaryFailed, fmt.Sprintf("the canary card %s did not merge within %s", name, bound)}, nil
	}
	return canaryVerdict{}, nil
}

// canaryPlace is the verdict of merged canary t: with a node, the cluster
// must have run each of its sessions there (kernel.EventCanaryRan).
func (r *Jobs) canaryPlace(ctx context.Context, t kernel.Task, node string) (canaryVerdict, error) {
	if node == "" {
		return canaryVerdict{Result: canaryProven}, nil
	}
	ran, err := r.Store.TaskEventsOfKind(ctx, t.ID, kernel.EventCanaryRan, 20)
	if err != nil {
		return canaryVerdict{}, err
	}
	if i := slices.IndexFunc(ran, func(e kernel.Event) bool { return e.Detail["node"] != node }); i >= 0 {
		return canaryVerdict{canaryFailed, fmt.Sprintf("a session of the canary card %s ran on %v, not on %s", cases.ShownName(t), ran[i].Detail["node"], node)}, nil
	}
	if len(ran) == 0 {
		return canaryVerdict{canaryFailed, fmt.Sprintf("the canary card %s names no node its session ran on", cases.ShownName(t))}, nil
	}
	return canaryVerdict{Result: canaryProven}, nil
}

// fileCanary files canary card id. The node its session must run on is an
// event under its ID that only this code writes, and only a card of source
// kernel.SourceCanary is read for one.
func (r *Jobs) fileCanary(ctx context.Context, id, line, node string, bound time.Duration) error {
	p, ok, err := r.Routines.Project(ctx, kernel.CanaryProject)
	if err != nil || !ok {
		return cmp.Or(err, fmt.Errorf("the canary: no project %s is registered: add its project file", kernel.CanaryProject))
	}
	if _, err := r.Timeline.Events.Record(ctx, kernel.Event{Repository: p.Repository, TaskID: id, Kind: kernel.EventCanaryFiled, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"node": node}}); err != nil {
		return err
	}
	b := cases.SourceBriefs[kernel.SourceCanary](cases.BriefFacts{})
	b.Body = CanaryText(line, bound)
	t, _, err := factoryd.FileAgentTask(ctx, r.Store, r.Forgejo, r.Workflows, r.Timeline, p, b, nil,
		kernel.Task{ID: id, RiskClass: "standard", BudgetEUR: canaryBudgetEUR, Source: kernel.SourceCanary, CreatedAt: time.Now()})
	if err == nil {
		log.Printf("canary: filed %s for %s", cases.ShownName(t), line)
	}
	return err
}

// CanaryText is the body of the canary card that writes line.
func CanaryText(line string, bound time.Duration) string {
	return fmt.Sprintf("The factory changed a part of its own cluster. A canary is a small card that proves that the cluster still works: it runs a session, the checks and a merge like any other card.\n\n"+
		"Write the line `%s` in `canary.txt`. The file is in the root of the repository. Add the line at the end, create the file when it does not exist, and change nothing else.\n\n"+
		"The card is done when the pull request with this line is merged. The factory waits %s for the merge at most.", line, textutil.Plural(int(bound.Hours()), "hour", "hours"))
}

// CanaryPass answers the job node-update: it files one canary card for each
// id of the request, pinned to the request's node, and writes the verdict
// under that id. main runs it each minute.
func (r *Jobs) CanaryPass(ctx context.Context) error {
	k, ns := r.Parts.Kube, r.Parts.Namespace
	ask, err := k.ConfigMapData(ctx, ns, canaryRequestMap)
	if errors.Is(err, kernel.ErrNotFound) || err == nil && ask["id"] == "" {
		return nil // no node was ever updated
	}
	if err != nil {
		return err
	}
	answered, err := k.ConfigMapData(ctx, ns, canaryResultMap)
	if err != nil || answered["id"] == ask["id"] {
		return err
	}
	if !canaryLine.MatchString(ask["id"]) || !canaryNodeName.MatchString(ask["node"]) {
		return fmt.Errorf("the ConfigMap %s names the id %q and the node %q: write an id of letters, digits, dots and dashes, and a node's name", canaryRequestMap, ask["id"], ask["node"])
	}
	c, err := r.canary(ctx, ask["id"], ask["node"], canaryNodeBound)
	if err != nil || c.Result == "" {
		return err
	}
	log.Printf("canary: %s on node %s: %s %s", ask["id"], ask["node"], c.Result, c.Why)
	return k.SetConfigMapData(ctx, ns, canaryResultMap, map[string]string{"id": ask["id"], "result": c.Result})
}
