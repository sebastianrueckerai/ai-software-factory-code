package upkeep

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// BaseParts are the parts of the cluster's base layer, by their names in the
// project file, which are also the names that part-guard knows. All else stands on
// them, and a revert needs them, so each move of one waits for a fresh backup.
var BaseParts = []string{"barman-plugin", "cert-manager", "cilium", "cnpg-operator", "flux", "forgejo", "job-images", "kubernetes", "local-path", "openbao", "postgres", "talos", "temporal"}

// PartDeps are what a part's move reads and writes beside the jobs' own.
type PartDeps struct {
	// Chain judges a commit of main by the rule of the chain poller's head
	// (ChainPoller.CommitVerdict)
	Chain interface {
		CommitVerdict(ctx context.Context, repository, sha string) (verdict string, findings []string, err error)
	}
	Rollout *factoryd.RolloutChecks
	// Pauses starts the pause of a move that can change stored data or is of
	// the base layer, and Busy are the namespaces where a session or a
	// check runs or is about to (Placer.Busy).
	Pauses factoryd.Pauses
	Busy   func(ctx context.Context) ([]string, error)
	// Kube reads and writes the ConfigMaps the factory shares with the
	// cluster's own jobs, and reads the nodes. Namespace is the factory's.
	Kube interface {
		ConfigMapData(ctx context.Context, namespace, name string) (map[string]string, error)
		SetConfigMapData(ctx context.Context, namespace, name string, data map[string]string) error
		Nodes(ctx context.Context) ([]kube.NodeState, error)
	}
	Namespace string
}

// The ConfigMaps of a part's move. The factory writes partMoveMap in its own
// namespace: id, the card, part, phase and deadline. The CronJob part-guard,
// which alone has rights on the platform, answers in its map state: id,
// phase, why, and the deadline of the ask it answers, and names a move in touched
// from the moment it stops the part, in held while Flux is suspended for its
// restore, and in swapped and restored once the old data is back (letGo). The job node-update writes its own map state: done_<part>
// and failed_<part>, the version every node runs and the one that failed.
const (
	partMoveMap         = "part-move"
	guardNamespace      = factoryd.GuardNamespace
	nodeUpdateNamespace = factoryd.NodeUpdateNamespace
	stateMap            = factoryd.JobStateMap
)

// The phases of partMoveMap. backup asks for a backup, and at its deadline
// the guard ends by itself. merge says that the new version runs or is about
// to: at its deadline the guard restores the backup, since no verdict came.
// restore asks for that restore now. reverted says that main holds the old
// version again, so the guard lets Flux go on. ended says that the move is
// over and the cluster stays as it is.
const (
	phaseBackup   = "backup"
	phaseMerge    = "merge"
	phaseRestore  = "restore"
	phaseReverted = "reverted"
	phaseEnded    = "ended"
)

// The guard's answers.
const (
	guardBackedUp = "backed-up"
	guardRestored = "restored"
	guardFailed   = "failed"
)

// The bounds of a move: how long the factory waits until no session and no
// check runs, the longer wait from the fourth night on after partShortNights
// nights that put the move off, and how long after the merge of a move that can
// change stored data the guard restores without a verdict.
const (
	partPauseShort  = 4 * time.Hour
	partShortNights = 3
	partVerdict     = 3 * time.Hour
)

// partRun is the card of a part's move with what its steps read.
type partRun struct {
	kernel.Task
	repo  kernel.Repo
	p     kernel.Project
	rt    policy.Routine
	part  policy.Part
	filed BumpFiled
}

// partOf reads the card taskID of a part's move.
func (r *Jobs) partOf(ctx context.Context, taskID string) (partRun, error) {
	if r.Parts == nil {
		return partRun{}, activityio.TerminalError("this factoryd moves no parts")
	}
	t, ok, err := r.Store.Task(ctx, taskID)
	if err != nil || !ok {
		return partRun{}, cmp.Or(err, activityio.TerminalError("no update card %s", taskID))
	}
	m := partRun{Task: t}
	if m.filed, err = r.bumpFiled(ctx, taskID); err != nil {
		return partRun{}, err
	}
	if m.p, ok, err = r.Store.ProjectByRepository(ctx, t.Repository); err != nil || !ok {
		return partRun{}, cmp.Or(err, activityio.TerminalError("no project has the repository %s", t.Repository))
	}
	m.repo = m.p.Repo()
	if m.rt, ok = r.Policy().Routine(m.p.Name, m.filed.Routine); !ok {
		return partRun{}, activityio.TerminalError("the routine %s/%s, which filed this card, is no longer in the configuration", m.p.Name, m.filed.Routine)
	}
	parts := r.Policy().Projects[m.p.Name].Parts
	i := slices.IndexFunc(parts, func(o policy.Part) bool { return o.Name == m.filed.Move.Group })
	if i < 0 {
		return partRun{}, activityio.TerminalError("the project file names no part %s", m.filed.Move.Group)
	}
	m.part = parts[i]
	return m, nil
}

// partStep records step, in words, on the card of a part's move.
func (r *Jobs) partStep(ctx context.Context, m partRun, step string) {
	if err := r.Timeline.WriteRow(ctx, m.ID, kernel.EventPartStep, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"step": step}); err != nil {
		log.Printf("part %s: the step's event: %v", m.part.Name, err)
	}
}

// PartOpen opens the pull request of the move of card taskID's part on the
// current main: one commit on the card's branch, cut from that main, and the
// card's text of the versions it moves to. A card whose pull request stands
// answers it. A move that cannot be made is a terminal error with why.
func (r *Jobs) PartOpen(ctx context.Context, taskID string) (taskflow.PartOpened, error) {
	defer beat(ctx)()
	m, err := r.partOf(ctx, taskID)
	if err != nil {
		return taskflow.PartOpened{}, err
	}
	if m.PRNumber != 0 {
		pr, err := r.Forgejo.PullRequestState(ctx, m.repo.Owner, m.repo.Name, m.PRNumber)
		return m.opened(pr), err
	}
	if !m.part.NodeJob {
		if c, ok, err := r.Routines.Project(ctx, kernel.CanaryProject); err != nil || !ok || c.ReadyAt.IsZero() {
			return taskflow.PartOpened{}, cmp.Or(err, activityio.TerminalError("no project %s is ready, whose card tests the cluster after the move: add its project file, and the registration makes it ready", kernel.CanaryProject))
		}
	}
	tree, list, err := r.partList(ctx, m.p)
	if err != nil {
		return taskflow.PartOpened{}, err
	}
	of := func(u Move) bool { return u.Group == m.part.Name }
	if i := slices.IndexFunc(list.Kept, of); i >= 0 {
		return taskflow.PartOpened{}, activityio.TerminalError("the part %s %s", m.part.Name, list.Kept[i].Why)
	}
	if m.part.NodeJob {
		if why, err := r.nodeJobWaits(ctx); err != nil || why != "" {
			return taskflow.PartOpened{}, cmp.Or(err, activityio.TerminalError("%s", why))
		}
	}
	i := slices.IndexFunc(list.Units, of)
	if i >= 0 && m.part.NodeJob && strings.Contains(list.Units[i].To, ", ") {
		return taskflow.PartOpened{}, activityio.TerminalError("the part %s moves to several versions (%s), and the job node-update moves the nodes to one: give each version a part of its own", m.part.Name, list.Units[i].To)
	}
	if i < 0 {
		return taskflow.PartOpened{Current: fmt.Sprintf("main %s has nothing left to move for the part %s", textutil.ShortSHA(tree.head), m.part.Name)}, nil
	}
	if m.part.NodeJob && m.part.Name == "kubernetes" {
		if why, err := r.talosBehind(ctx, tree, r.Policy().Projects[m.p.Name].Parts); err != nil || why != "" {
			return taskflow.PartOpened{}, cmp.Or(err, activityio.TerminalError("%s", why))
		}
	}
	res := tree.results[slices.IndexFunc(tree.results, func(t follow.Result) bool { return t.Part.Name == m.part.Name })]
	if line, err := r.storeLacks(ctx, tree, res); err != nil || line != "" {
		return taskflow.PartOpened{}, cmp.Or(err, activityio.TerminalError("%s", line))
	}
	if m.filed.Move.To != list.Units[i].To {
		m.filed.Again = "" // of another version
	}
	m.filed.Move, m.filed.Data, m.filed.Nodes, m.filed.Base = list.Units[i], partData(res), m.part.NodeJob, slices.Contains(BaseParts, m.part.Name)
	b, objective := r.bumpFace(m.Repository, m.rt, m.filed, kernel.SourcePart, "The references that move:\n- "+strings.Join(movesText(res.Moves), "\n- "))
	if m.part.Notes != "" { // the project file's own link
		b.Body += "\n\nThe maker's release notes: " + m.part.Notes
	}
	pr, err := r.openPart(ctx, &m, tree.head, res.Changes, b)
	if err != nil {
		return taskflow.PartOpened{}, err
	}
	if _, err := r.Routines.RetargetBump(ctx, taskID, objective, 0, []string{"running"}); err != nil {
		return taskflow.PartOpened{}, err
	}
	if err := r.writeBump(ctx, m.Task, m.filed, b); err != nil {
		return taskflow.PartOpened{}, err
	}
	// last: a card with its pull request on its row does none of this again
	return m.opened(pr), r.Store.SetTaskPR(ctx, taskID, pr.Number)
}

var talosPin = regexp.MustCompile(`factory\.talos\.dev/installer/[0-9a-f]+:(v[^@\s]+)`)

// talosBehind names a node whose Talos is not the one that the part talos of parts
// pins on main, "" for none: the job node-update moves Kubernetes only once every
// node runs it, so the move would hold the pause for its whole bound.
func (r *Jobs) talosBehind(ctx context.Context, tree mainTree, parts []policy.Part) (string, error) {
	i := slices.IndexFunc(parts, func(p policy.Part) bool { return p.Name == "talos" && p.NodeJob })
	if i < 0 {
		return "", nil
	}
	var pin string
	for file, text := range tree.files {
		of := slices.ContainsFunc(parts[i].Paths, func(p string) bool { return file == p || strings.HasPrefix(file, p+"/") })
		if m := talosPin.FindSubmatch(text); of && m != nil {
			pin = string(m[1])
		}
	}
	if pin == "" {
		return "", nil
	}
	nodes, err := r.Parts.Kube.Nodes(ctx)
	if err != nil {
		return "", fmt.Errorf("the nodes' versions: %w", err)
	}
	for _, n := range nodes {
		if n.OS != "Talos ("+pin+")" {
			return fmt.Sprintf("the node %s runs %s, and main names Talos %s. Kubernetes moves only once every node runs that Talos, so the next run tries this move again. The log of the job node-update says what keeps the node back", n.Name, n.OS, pin), nil
		}
	}
	return "", nil
}

// nodeJobWaits says until when the job node-update starts nothing after a try that
// it gave up, "" when it may start: the move would hold the pause until then.
func (r *Jobs) nodeJobWaits(ctx context.Context) (string, error) {
	state, err := r.Parts.Kube.ConfigMapData(ctx, nodeUpdateNamespace, stateMap)
	if err != nil {
		return "", fmt.Errorf("the state of the job node-update: %w", err)
	}
	seconds, _ := strconv.ParseInt(state["retry_after"], 10, 64) // empty before the first such try
	if until := time.Unix(seconds, 0); time.Now().Before(until) {
		return fmt.Sprintf("the job node-update starts nothing before %s, since it gave up its last try. The next run tries this move again", alerts.Stamp(until)), nil
	}
	return "", nil
}

// nodesRefuse reports whether the job node-update marked the version of move m
// as failed: it starts nothing for that version until a human clears the mark.
func (r *Jobs) nodesRefuse(ctx context.Context, p kernel.Project, m Move) bool {
	parts := r.Policy().Projects[p.Name].Parts
	i := slices.IndexFunc(parts, func(o policy.Part) bool { return o.Name == m.Group })
	return i >= 0 && parts[i].NodeJob && r.nodeJob(ctx, partRun{part: parts[i], filed: BumpFiled{Move: m}}, "").failed
}

// opened is m's open pull request pr as the card's run reads it.
func (m partRun) opened(pr forge.PullRequestRef) taskflow.PartOpened {
	return taskflow.PartOpened{PR: gateresults.PullRequest{Number: pr.Number, URL: pr.URL}, Head: m.filed.Head, Data: m.filed.Data, Nodes: m.part.NodeJob, Base: m.filed.Base}
}

// openPart commits changes on card m's branch, cut from head of main, and
// opens the pull request with the card's text b. The text closes no issue:
// the card ends after its judgment. A pull request that an earlier attempt
// opened closes: its head may hold a push of another hand.
func (r *Jobs) openPart(ctx context.Context, m *partRun, head string, changes map[string][]byte, b brief.Text) (forge.PullRequestRef, error) {
	branch, fork := sessionfacts.TaskBranch(m.Task), r.Forgejo.Fork(m.repo)
	old, err := r.Forgejo.FindOpenPullRequestForBranch(ctx, m.repo.Owner, m.repo.Name, fork, branch)
	if err != nil {
		return forge.PullRequestRef{}, err
	}
	if old != nil {
		if err := r.Forgejo.ClosePullRequest(ctx, m.repo.Owner, m.repo.Name, old.Number); err != nil {
			return forge.PullRequestRef{}, err
		}
	}
	if err := r.cutBranch(ctx, m.repo, branch, head); err != nil {
		return forge.PullRequestRef{}, err
	}
	if m.filed.Head, err = r.commitMove(ctx, fork, branch, m.ID, b.Title, lookup{want: changes}); err != nil {
		return forge.PullRequestRef{}, err
	}
	return r.Forgejo.CreatePullRequest(ctx, m.repo.Owner, m.repo.Name, fork.Owner+":"+branch, kernel.MainBranch, b.Title,
		fmt.Sprintf("%s\n\nOpened by the factory for card #%d.", b.Body, m.IssueNumber))
}

// PartPause pauses every project for the move of card taskID's part, which
// can change stored data or is of the base layer, and waits until no session and
// no check runs. It answers "", or why the move is put off: some still ran
// after partPauseShort, and after taskflow.PartPauseLong once partShortNights
// nights put it off. It ends none of them. The next run tries the move again.
func (r *Jobs) PartPause(ctx context.Context, taskID string) (string, error) {
	defer beat(ctx)()
	m, pr, err := r.partPull(ctx, taskID)
	if err != nil || pr.Merged {
		return "", err
	}
	nights, err := r.Routines.PutOffs(ctx, m.Repository, m.part.Name)
	if err != nil {
		return "", err
	}
	bound := partPauseShort
	if nights >= partShortNights {
		bound = taskflow.PartPauseLong
	}
	moves := m.part.Name
	if m.part.NodeJob {
		moves = "the nodes (" + moves + ")"
	}
	since, err := r.Parts.Pauses.StartPause(ctx, taskID, moves, time.Now())
	if err != nil {
		return "", err
	}
	r.partStep(ctx, m, "no new session and no new check starts, and the move waits for the running ones.")
	for {
		busy, err := r.Parts.Busy(ctx)
		if err == nil && len(busy) == 0 {
			return "", nil
		}
		if err != nil {
			log.Printf("part %s: the sessions and checks that run: %v", m.part.Name, err)
		}
		if !time.Now().Before(since.Add(bound)) {
			if err := r.markClosed(ctx, taskID, factoryd.UpdateClose{Again: true, PutOff: m.part.Name}); err != nil {
				return "", err
			}
			return partPutOff(bound), nil
		}
		if err := factoryd.Pause(ctx, factoryd.RollPoll); err != nil {
			return "", err
		}
	}
}

// partPutOff is the end of a card whose move did not start within bound.
func partPutOff(bound time.Duration) string {
	return fmt.Sprintf("Sessions or checks still ran after %d hours, so the factory did not start the move. The next run tries it again", int(bound.Hours()))
}

// markClosed records end, how the factory ends update card taskID, once.
func (r *Jobs) markClosed(ctx context.Context, taskID string, end factoryd.UpdateClose) error {
	marks, err := r.Store.TaskEventsOfKind(ctx, taskID, kernel.EventBumpClosed, 1)
	if err != nil || len(marks) > 0 {
		return err
	}
	return r.Timeline.WriteRow(ctx, taskID, kernel.EventBumpClosed, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"close": end})
}

// partPull is card taskID's move with its pull request.
func (r *Jobs) partPull(ctx context.Context, taskID string) (partRun, forge.PullRequestRef, error) {
	m, err := r.partOf(ctx, taskID)
	if err != nil {
		return m, forge.PullRequestRef{}, err
	}
	pr, err := r.Forgejo.PullRequestState(ctx, m.repo.Owner, m.repo.Name, m.PRNumber)
	return m, pr, err
}

// setPhase writes phase of m's move with its deadline for the guard.
func (r *Jobs) setPhase(ctx context.Context, m partRun, phase string, deadline time.Time) error {
	if err := r.Parts.Kube.SetConfigMapData(ctx, r.Parts.Namespace, partMoveMap,
		map[string]string{"id": m.ID, "part": m.part.Name, "phase": phase, "deadline": deadline.UTC().Format(time.RFC3339)}); err != nil {
		return fmt.Errorf("the ConfigMap %s: %w", partMoveMap, err)
	}
	return nil
}

// askGuard writes phase of m's move and waits until the guard answers want
// for it. said is that answer in the guard's words, which alone tell what it did,
// and failed is why there is none: it failed, or gave no answer within
// taskflow.PartBackupBound. An ask that stands is waited for again, unless
// the guard answered that it failed, or its deadline passed with no answer: the
// guard ignores an ask that is old.
func (r *Jobs) askGuard(ctx context.Context, m partRun, phase, want string) (said, failed string, err error) {
	have, err := r.Parts.Kube.ConfigMapData(ctx, r.Parts.Namespace, partMoveMap)
	if err != nil {
		return "", "", fmt.Errorf("the ConfigMap %s: %w", partMoveMap, err)
	}
	asked, err := time.Parse(time.RFC3339, have["deadline"])
	if state := r.guardState(ctx, m, asked); err != nil || have["id"] != m.ID || have["phase"] != phase || state["phase"] == guardFailed || state == nil && !time.Now().Before(asked) {
		asked = time.Now().Add(taskflow.PartBackupBound).Truncate(time.Second)
		if err := r.setPhase(ctx, m, phase, asked); err != nil {
			return "", "", err
		}
	}
	for {
		state := r.guardState(ctx, m, asked)
		switch {
		case state["phase"] == want:
			return cmp.Or(strings.TrimSuffix(state["why"], "."), guardNamespace+" answered "+want), "", nil
		case state["phase"] == guardFailed:
			return "", cmp.Or(state["why"], guardNamespace+" gave no reason"), nil
		case !time.Now().Before(asked):
			return "", fmt.Sprintf("the job %[1]s, which backs up and restores a part's data, did not answer within %[2]d minutes. Read its log in the namespace %[1]s", guardNamespace, int(taskflow.PartBackupBound.Minutes())), nil
		}
		if err := factoryd.Pause(ctx, factoryd.RollPoll); err != nil {
			return "", "", err
		}
	}
}

// guardState is the guard's answer to the ask of m's move with the deadline
// asked, nil for none.
func (r *Jobs) guardState(ctx context.Context, m partRun, asked time.Time) map[string]string {
	state, err := r.Parts.Kube.ConfigMapData(ctx, guardNamespace, stateMap)
	if err != nil {
		log.Printf("part %s: the state of %s: %v", m.part.Name, guardNamespace, err)
	}
	if state["id"] != m.ID || state["deadline"] != asked.UTC().Format(time.RFC3339) {
		return nil
	}
	return state
}

// PartBackup asks the guard for the backup before the move of card taskID's part,
// of the part's own data and of what a new cluster needs, and is why there is
// none, "" once it stands.
func (r *Jobs) PartBackup(ctx context.Context, taskID string) (string, error) {
	defer beat(ctx)()
	m, pr, err := r.partPull(ctx, taskID)
	if err != nil || pr.Merged {
		return "", err
	}
	said, why, err := r.askGuard(ctx, m, phaseBackup, guardBackedUp)
	if err != nil || why != "" {
		if why != "" {
			why = "the factory did not merge the move, since the backup before it failed: " + why
		}
		return why, err
	}
	r.partStep(ctx, m, said+".")
	return "", nil
}

// PartLand lands the pull request of card taskID's move
// (forge.LandPullRequest), at the head the factory pushed alone, once no check
// of it fails.
func (r *Jobs) PartLand(ctx context.Context, taskID string) (taskflow.PartLanded, error) {
	defer beat(ctx)()
	m, pr, err := r.partPull(ctx, taskID)
	if err != nil {
		return taskflow.PartLanded{}, err
	}
	if pr.Merged {
		return taskflow.PartLanded{Commit: pr.MergeCommit, At: pr.MergedAt, Settles: pr.MergedAt}, r.mergedStep(ctx, m, pr)
	}
	head := m.filed.Head
	if pr.HeadSHA != head {
		same, err := r.sameTree(ctx, m.repo, pr.HeadSHA, head)
		if err != nil {
			return taskflow.PartLanded{}, err
		}
		if same { // the empty commit that ran the checks again
			head = pr.HeadSHA
		}
	}
	var down []string
	if r.Parts.Rollout.Probe != nil {
		for _, f := range r.Parts.Rollout.Probe(ctx) {
			name, _, _ := strings.Cut(f, ":")
			down = append(down, name)
		}
	}
	if m.filed.Data {
		// before the merge: a factoryd that dies right after it leaves the
		// guard its deadline
		if err := r.setPhase(ctx, m, phaseMerge, time.Now().Add(forge.LandChecksBound+forge.MergeWaitBound+partVerdict)); err != nil {
			return taskflow.PartLanded{}, err
		}
	}
	why := r.Forgejo.LandPullRequest(ctx, m.repo, m.PRNumber, forge.Attribution{Role: "routine", Task: taskID}, moveTitle(m.filed.Move), factoryd.HeadVet(head))
	if pr, err = r.Forgejo.PullRequestState(ctx, m.repo.Owner, m.repo.Name, m.PRNumber); err != nil {
		return taskflow.PartLanded{}, err
	}
	if !pr.Merged {
		return taskflow.PartLanded{Why: cmp.Or(why, fmt.Sprintf("pull request #%d was closed without a merge", m.PRNumber))}, nil
	}
	at := time.Now()
	if m.filed.Data {
		if err := r.setPhase(ctx, m, phaseMerge, at.Add(partVerdict)); err != nil {
			log.Printf("part %s: the deadline of the verdict: %v", m.part.Name, err)
		}
	}
	return taskflow.PartLanded{Commit: pr.MergeCommit, At: at, Settles: at, Down: down}, r.mergedStep(ctx, m, pr)
}

// mergedStep records the merge of m's pull request pr on its card, once: the
// window of the move opens with it (ClusterMoved). It waits for a database that
// is away: the next attempt of PartLand no longer knows what was down before.
func (r *Jobs) mergedStep(ctx context.Context, m partRun, pr forge.PullRequestRef) error {
	step := kernel.PartMerged + textutil.ShortSHA(pr.MergeCommit) + "."
	return retry.Do(ctx, retry.Waits{By: time.Now().Add(forge.AwayBound), First: time.Second, Most: 15 * time.Second}, gateway.StoreAway, func() error {
		steps, err := r.Store.TaskEventsOfKind(ctx, m.ID, kernel.EventPartStep, 50)
		if err != nil || slices.ContainsFunc(steps, func(e kernel.Event) bool { return e.Detail["step"] == step }) {
			return err
		}
		return r.Timeline.WriteRow(ctx, m.ID, kernel.EventPartStep, kernel.FactoryDecider, kernel.ViaFactoryd,
			map[string]any{"step": step, "merged_at": pr.MergedAt.UTC().Format(time.RFC3339Nano)})
	})
}

// sameTree reports whether commits a and b of the bot's fork of repo hold the
// same files.
func (r *Jobs) sameTree(ctx context.Context, repo kernel.Repo, a, b string) (bool, error) {
	fork := r.Forgejo.Fork(repo)
	was, err := r.Forgejo.TreeFiles(ctx, fork, a)
	if err != nil {
		return false, err
	}
	is, err := r.Forgejo.TreeFiles(ctx, fork, b)
	return err == nil && maps.EqualFunc(was, is, bytes.Equal), err
}

// PartNodes waits until the job node-update moved every node to the version
// that landed brings, once Flux applied it, and answers landed with the time
// from which alerts count, since the job restarts the nodes, or with Why the
// move failed. A job that stopped by itself ends the wait, and no version is to
// blame.
func (r *Jobs) PartNodes(ctx context.Context, taskID string, landed taskflow.PartLanded) (taskflow.PartLanded, error) {
	defer beat(ctx)()
	m, err := r.partOf(ctx, taskID)
	if err != nil {
		return landed, err
	}
	if landed.Why, err = r.followChain(ctx, m.repo, landed); err != nil || landed.Why != "" {
		return landed, err
	}
	state, rests, err := r.awaitNodeJob(ctx, m, m.version(), landed.At, func(s nodeJobState) (bool, time.Duration) {
		if s.done || s.failed {
			return true, 0
		}
		return s.idle && s.stopped != "", nodeJobRun
	})
	if err != nil {
		return landed, err
	}
	version := m.version()
	switch {
	case state.done:
		landed.Settles = time.Now()
		r.partStep(ctx, m, "every node runs "+version+", and the job's canary passed.")
	case state.failed:
		landed.Why = fmt.Sprintf("the job node-update refused %s %s or could not finish it. Its log in the namespace node-update says why", m.part.Name, version)
	case rests:
		landed.Again, landed.Why = true, fmt.Sprintf("the job node-update stopped by itself (%s) and moves no node to %s %s. Its log in the namespace node-update says why", state.stopped, m.part.Name, version)
	default:
		landed.Why = fmt.Sprintf("the nodes did not all reach %s %s within %d hours. The log of the job node-update names the node that waits", m.part.Name, version, int(taskflow.PartNodesBound.Hours()))
	}
	return landed, nil
}

// version is the version that m's move brings, without its digest.
func (m partRun) version() string { return tagOf(m.filed.Move.To) }

func tagOf(version string) string {
	v, _, _ := strings.Cut(version, "@")
	return v
}

// nodeJobState is the state of the job node-update for one version of a part:
// read, the job has read the version that main names, and only then is it idle,
// it works on no node, or stopped, the last stop that it reported and whose cause
// still stands: before that both speak of an older version. done and failed are
// how it ended with the move's version.
type nodeJobState struct {
	read, idle, done, failed bool
	stopped, node, phase     string
	unread                   error
}

// nodeJob is the job's state while main names the version pin of m's part.
func (r *Jobs) nodeJob(ctx context.Context, m partRun, pin string) nodeJobState {
	s, err := r.Parts.Kube.ConfigMapData(ctx, nodeUpdateNamespace, stateMap)
	if err != nil {
		return nodeJobState{unread: err}
	}
	state := nodeJobState{done: s["done_"+m.part.Name] == m.version(), failed: s["failed_"+m.part.Name] == m.version(), node: s["node"], phase: s["phase"]}
	if state.read = s["seen_"+m.part.Name] == pin; state.read {
		state.idle, state.stopped = s["phase"] == "" || s["phase"] == "idle", s["stopped"]
	}
	return state
}

// nodeJobRun is longer than the 2 minutes between two runs of the job
// node-update and a run's look at the cluster: a run writes the version that it
// read first, and clears an older stop or starts a node only after that.
const nodeJobRun = 5 * time.Minute

// awaitNodeJob waits until over holds of the job's state for as long as it says.
// rests is false once taskflow.PartNodesBound passed since the merge at merged.
func (r *Jobs) awaitNodeJob(ctx context.Context, m partRun, pin string, merged time.Time, over func(nodeJobState) (bool, time.Duration)) (state nodeJobState, rests bool, err error) {
	var since time.Time
	for until := merged.Add(taskflow.PartNodesBound); ; {
		state, now := r.nodeJob(ctx, m, pin), time.Now()
		is, rest := over(state)
		if is = is && state.unread == nil; !is {
			since = time.Time{}
		} else if since.IsZero() {
			since = now
		}
		if is && now.Sub(since) >= rest {
			return state, true, nil
		}
		if !is && !now.Before(until) {
			return state, false, nil
		}
		if err := factoryd.Pause(ctx, factoryd.RollPoll); err != nil {
			return state, false, err
		}
	}
}

// putBack says on the card that the old version is back, and backMark is that with
// what the nodes keep, the end of the cause that the return records.
func (m partRun) putBack() string {
	if m.part.NodeJob {
		return "The factory put the pin of " + m.filed.Move.From + " back"
	}
	return "The factory put " + m.filed.Move.From + " back"
}

func (m partRun) backMark() string {
	if m.part.NodeJob {
		return m.putBack() + ". A node that already ran " + m.filed.Move.To + " keeps it."
	}
	return m.putBack() + "."
}

// PartJudge judges the merge of card taskID's move and is why it fails, ""
// when the cluster passes. In order: the project's chain is green on the
// merge, the dependencies answer but for those down before it, a canary card
// merges (a move of the nodes has the canary of its own job), and after
// alerts.RolloutSettle the dependencies answer again, no alert that the
// project's namespaces raised since counts (factoryd.AwaitAlertJudgment), and
// the platform ended no session since. A move that went back already fails for the cause that its first
// judgment gave: a restore of Temporal starts the card's run again before that return.
func (r *Jobs) PartJudge(ctx context.Context, taskID string, landed taskflow.PartLanded) (taskflow.PartFault, error) {
	defer beat(ctx)()
	fault := func(why string, err error) (taskflow.PartFault, error) { return taskflow.PartFault{Why: why}, err }
	m, err := r.partOf(ctx, taskID)
	if err != nil {
		return fault("", err)
	}
	var closed factoryd.UpdateClose
	back, err := r.bumpEvent(ctx, taskID, kernel.EventBumpClosed, "close", &closed)
	if err != nil {
		return fault("", err)
	}
	phase, err := r.phaseOf(ctx, m)
	if err != nil {
		return fault("", err)
	}
	if back && closed.Why != "" { // the first judgment's cause, which the return wrote
		return taskflow.PartFault{Why: strings.TrimSuffix(closed.Why, ". "+m.backMark()), Again: closed.Again}, nil
	}
	if back || phase == phaseRestore || phase == phaseReverted {
		return fault("the factory took this move back already, and its run started again", nil)
	}
	if phase == phaseEnded { // an earlier attempt judged the move and broke off
		return fault(r.restoreBegan(ctx, m))
	}
	if why, err := r.judgePart(ctx, m, landed); err != nil || why != "" {
		return fault(why, err)
	}
	deaths, err := r.Store.PlatformDeaths(ctx, landed.Settles)
	if err != nil {
		return fault("", err)
	}
	for _, d := range deaths {
		if d.Kind == "session" {
			return taskflow.PartFault{Again: true, Why: fmt.Sprintf("the platform ended the session %s of card %s at %s, after the move. That may have another cause, so the next run tries the move again", d.SessionID, d.TaskID, alerts.Stamp(d.Record.At))}, nil
		}
	}
	r.partStep(ctx, m, "no alert counts against the move and no session died after the merge: the move is settled.")
	if !m.filed.Data {
		return fault("", nil)
	}
	return fault(r.restoreBegan(ctx, m))
}

// restoreBegan ends the ask of m's move, judged good, and is why the move goes
// back all the same: the guard's deadline ran out before the ask ended was
// written, and the guard is past the point where it reads the ask. "" says that
// the guard touched nothing, or that nobody can read whether it did: PartEnd
// waits for it.
func (r *Jobs) restoreBegan(ctx context.Context, m partRun) (string, error) {
	hold, err := r.endAsk(ctx, m)
	if err != nil || hold == nil || !hold.touched {
		return "", err
	}
	return guardNamespace + " began to restore the backup before the factory had judged the move, so the old version comes back", nil
}

// phaseOf is the phase of m's move that the guard reads now, "" when it
// reads none of this card.
func (r *Jobs) phaseOf(ctx context.Context, m partRun) (string, error) {
	if !m.filed.Data {
		return "", nil
	}
	ask, err := r.Parts.Kube.ConfigMapData(ctx, r.Parts.Namespace, partMoveMap)
	if err != nil {
		return "", fmt.Errorf("the ConfigMap %s: %w", partMoveMap, err)
	}
	if ask["id"] != m.ID {
		return "", nil
	}
	return ask["phase"], nil
}

// guardHold is what keeps the guard on a move: why, touched, it stopped the
// move's part, and restored, the data of before the move is back, so the version
// that main took cannot stay. unread says that nobody knows any of it.
type guardHold struct {
	why                       string
	touched, restored, unread bool
}

// letGo is the one answer to whether the guard let m's move go, nil when it did:
// it stopped no part for it, and Flux runs. Every end of a move of stored data
// asks it first, and the pause stands until then.
func (r *Jobs) letGo(ctx context.Context, m partRun) *guardHold {
	state, err := r.Parts.Kube.ConfigMapData(ctx, guardNamespace, stateMap)
	switch {
	case err != nil:
		return &guardHold{unread: true, why: fmt.Sprintf("the factory cannot read the state of the job %[1]s (%[2]v), so it does not know whether Flux runs. Check that job in the namespace %[1]s", guardNamespace, err)}
	case state["touched"] != m.ID && state["held"] != m.ID:
		return nil
	}
	return &guardHold{
		why:      fmt.Sprintf("the job %[1]s does not let Flux go on. Read its log in the namespace %[1]s", guardNamespace),
		touched:  state["touched"] == m.ID,
		restored: state["restored"] == m.ID || state["swapped"] == m.ID,
	}
}

// refusal is why the guard refused the ask that stands for m's move, "" when it
// did not.
func (r *Jobs) refusal(ctx context.Context, m partRun) (string, error) {
	ask, err := r.Parts.Kube.ConfigMapData(ctx, r.Parts.Namespace, partMoveMap)
	if err != nil {
		return "", fmt.Errorf("the ConfigMap %s: %w", partMoveMap, err)
	}
	asked, _ := time.Parse(time.RFC3339, ask["deadline"])
	state := r.guardState(ctx, m, asked)
	if state["phase"] != guardFailed {
		return "", nil
	}
	return cmp.Or(state["why"], "it gave no reason"), nil
}

// awaitLetGo waits for letGo, taskflow.PartReleaseBound at most, and is what
// holds the move then. It ends at once when the guard refused the ask that ends
// the move: the data in place does not fit the new version.
func (r *Jobs) awaitLetGo(ctx context.Context, m partRun) (*guardHold, error) {
	for by := time.Now().Add(taskflow.PartReleaseBound); ; {
		hold := r.letGo(ctx, m)
		if hold == nil {
			return nil, nil
		}
		why, err := r.refusal(ctx, m)
		if err != nil {
			return nil, err
		}
		if why != "" {
			hold.restored, hold.why = true, guardNamespace+" cannot let Flux go on: "+strings.TrimSuffix(why, ".")
			return hold, nil
		}
		if !time.Now().Before(by) {
			return hold, nil
		}
		if err := factoryd.Pause(ctx, factoryd.RollPoll); err != nil {
			return nil, err
		}
	}
}

// endAsk tells the guard that m's move is over, and only then reads whether the
// guard let it go. The guard writes touched before its last read of the ask, so
// one of the two sees the other. The ask reverted ends the move too, and it alone
// fits data that is restored.
func (r *Jobs) endAsk(ctx context.Context, m partRun) (*guardHold, error) {
	phase, err := r.phaseOf(ctx, m)
	if err != nil {
		return nil, err
	}
	if phase != phaseEnded && phase != phaseReverted {
		if hold := r.letGo(ctx, m); hold != nil && hold.restored {
			return hold, nil
		}
		if err := r.setPhase(ctx, m, phaseEnded, time.Now()); err != nil {
			return nil, err
		}
	}
	return r.letGo(ctx, m), nil
}

// PartEnd tells the guard that the move of card taskID is over, however it
// ended, so no ask of it restores a backup later, and is why the card cannot end
// yet: the guard still holds the move. The card's end lifts the pause.
func (r *Jobs) PartEnd(ctx context.Context, taskID string) (taskflow.PartEnded, error) {
	defer beat(ctx)()
	t, ok, err := r.Store.Task(ctx, taskID)
	if err != nil || !ok {
		return taskflow.PartEnded{}, cmp.Or(err, activityio.TerminalError("no update card %s", taskID))
	}
	// the project file may name the part no more
	m := partRun{Task: t}
	if m.filed, err = r.bumpFiled(ctx, taskID); err != nil {
		return taskflow.PartEnded{}, err
	}
	m.part.Name = m.filed.Move.Group
	phase, err := r.phaseOf(ctx, m)
	if err != nil || phase == "" {
		return taskflow.PartEnded{}, err
	}
	hold, err := r.endAsk(ctx, m)
	if err == nil && hold != nil && (phase == phaseReverted || !hold.restored) {
		hold, err = r.awaitLetGo(ctx, m)
	}
	if err != nil || hold == nil {
		return taskflow.PartEnded{}, err
	}
	if !hold.unread {
		hold.why += ". Flux is stopped, so no change of the platform reaches the cluster"
	}
	return taskflow.PartEnded{NoKeep: hold.restored, ByHand: !hold.unread, Why: hold.why}, nil
}

// PartIdle waits until the job node-update rests after the failed move of card
// taskID: it drains and restarts a node also after it reported the version as
// failed. An idle job rests once it is through with the version, or once main
// holds the old pin again; else it goes on with the next node.
// The wait ends taskflow.PartNodesBound after the merge at merged.
func (r *Jobs) PartIdle(ctx context.Context, taskID string, merged time.Time) (taskflow.PartIdled, error) {
	defer beat(ctx)()
	m, err := r.partOf(ctx, taskID)
	if err != nil {
		return taskflow.PartIdled{}, err
	}
	tree, err := r.followBehind(ctx, m.p)
	if err != nil {
		return taskflow.PartIdled{}, err
	}
	// a return that broke off may have put the old pin back
	back := !slices.ContainsFunc(tree.results, func(t follow.Result) bool {
		return t.Part.Name == m.part.Name && slices.ContainsFunc(t.Markers, func(k follow.Marker) bool { return strings.Contains(k.Have, m.version()) })
	})
	over := func(s nodeJobState) (bool, time.Duration) {
		return s.idle && (back || s.done || s.failed || s.stopped != ""), nodeJobRun
	}
	pin := m.version()
	if back {
		pin = tagOf(m.filed.Move.From)
	}
	if state := r.nodeJob(ctx, m, pin); !state.idle {
		r.partStep(ctx, m, "the pause stands until the nodes are free: "+state.busy()+".")
	}
	state, rests, err := r.awaitNodeJob(ctx, m, pin, merged, over)
	if err != nil {
		return taskflow.PartIdled{}, err
	}
	idled := taskflow.PartIdled{Runs: r.nodesRun(ctx, m)}
	switch {
	case rests:
	case state.idle:
		idled.Why = fmt.Sprintf("Main still names the new version %d hours after the merge, so the job node-update may move the next node. The pause ends now. Merge the revert to stop the job", int(taskflow.PartNodesBound.Hours()))
	default:
		idled.Why = fmt.Sprintf("%d hours after the merge, %s. The pause ends now, so a restart can end sessions and checks. Read the job's log in the namespace node-update and remove the cause", int(taskflow.PartNodesBound.Hours()), state.busy())
	}
	return idled, nil
}

// PartUnpause ends the pause of the move of card taskID.
func (r *Jobs) PartUnpause(ctx context.Context, taskID string) error {
	return r.Parts.Pauses.EndPause(ctx, taskID)
}

// busy says what the job does that is not idle.
func (s nodeJobState) busy() string {
	switch {
	case s.unread != nil:
		return "the state of the job node-update cannot be read (" + s.unread.Error() + ")"
	case !s.read:
		return "the job node-update has not read the version that main names"
	}
	return "the job node-update still works on " + s.node + " (" + s.phase + ")"
}

// nodesRun says which nodes run the version that m's failed move brought: the
// job node-update takes at most one node back, and Kubernetes never.
func (r *Jobs) nodesRun(ctx context.Context, m partRun) string {
	version := m.version()
	nodes, err := r.Parts.Kube.Nodes(ctx)
	if err != nil {
		return fmt.Sprintf("The nodes' versions could not be read (%v), so some may run %s", err, version)
	}
	var on []string
	for _, n := range nodes {
		if n.Kubelet == version || strings.Contains(n.OS, "("+version+")") {
			on = append(on, n.Name)
		}
	}
	switch {
	case len(on) > 0:
		return fmt.Sprintf("These nodes run %s and stay on it until a newer version arrives: %s", version, strings.Join(on, ", "))
	case m.part.Name == "kubernetes":
		return "No node runs " + version + ", but the control plane may. The log of the job node-update names what it moved"
	}
	return "No node runs " + version
}

func (r *Jobs) judgePart(ctx context.Context, m partRun, landed taskflow.PartLanded) (string, error) {
	if why, err := r.followChain(ctx, m.repo, landed); err != nil || why != "" {
		return why, err
	}
	r.partStep(ctx, m, "the chain is green on "+textutil.ShortSHA(landed.Commit)+" or a later commit of main that holds it.")
	if why := r.partAnswers(ctx, landed.Down); why != "" {
		return why, nil
	}
	if !m.part.NodeJob {
		if why, err := r.awaitCanary(ctx, m, landed); err != nil || why != "" {
			return why, err
		}
		r.partStep(ctx, m, "the canary card merged.")
	}
	for until := time.Now().Add(alerts.RolloutSettle); time.Now().Before(until); {
		if err := factoryd.Pause(ctx, min(factoryd.RollPoll, until.Sub(time.Now()))); err != nil {
			return "", err
		}
	}
	if why := r.partAnswers(ctx, landed.Down); why != "" {
		return "after the " + alerts.RolloutSettle.String() + " of settling, " + why, nil
	}
	alert, stuck, err := factoryd.AwaitAlertJudgment(ctx, r.Parts.Rollout.Alerts, m.p.Namespaces, landed.Settles, time.Now(), true)
	if err != nil || alert == nil {
		return stuck, err
	}
	why := fmt.Sprintf("the alert “%s” of namespace %s fired after the merge", alert.Source, alert.Detail["namespace"])
	if !alert.Event() {
		return fmt.Sprintf("%s and still fires: %s", why, alert.Detail["summary"]), nil
	}
	return fmt.Sprintf("%s, and the factory filed a card for it: %s", why, alert.Detail["summary"]), nil
}

// partAnswers is why the cluster does not answer, "" when every dependency
// probe but those in down does.
func (r *Jobs) partAnswers(ctx context.Context, down []string) string {
	if r.Parts.Rollout.Probe == nil {
		return ""
	}
	failing := slices.DeleteFunc(r.Parts.Rollout.Probe(ctx), func(f string) bool {
		name, _, _ := strings.Cut(f, ":")
		return slices.Contains(down, name)
	})
	if len(failing) == 0 {
		return ""
	}
	return "a dependency does not answer: " + strings.Join(failing, "; ")
}

// awaitCanary files the canary card of m's move and is why it does not prove
// the cluster, "" once it merged.
func (r *Jobs) awaitCanary(ctx context.Context, m partRun, landed taskflow.PartLanded) (string, error) {
	line := m.part.Name + "-" + textutil.ShortSHA(landed.Commit)
	for {
		c, err := r.canary(ctx, line, "", taskflow.CanaryBound)
		if err != nil {
			return "", err
		}
		if c.Result != "" {
			return c.Why, nil
		}
		if err := factoryd.Pause(ctx, factoryd.RollPoll); err != nil {
			return "", err
		}
	}
}

// PartReturn puts the old version of card taskID's part back, which failed
// for fault, and records the cause for the reports. The guard restores the part's
// data first, or says that the part stores none, before any read of Forgejo, which may be the part
// that is broken. Then main takes a revert of the merge, unless the restore
// brought back the main from before it, and the project's chain must be
// green again. A move that never merged leaves nothing to return, unless the
// guard holds it, which only a restore ends. landed
// without a commit says that the merge step broke off: the new version may
// run once the guard's ask is past the backup.
func (r *Jobs) PartReturn(ctx context.Context, taskID string, landed taskflow.PartLanded, fault taskflow.PartFault) (taskflow.PartReturned, error) {
	defer beat(ctx)()
	m, err := r.partOf(ctx, taskID)
	if err != nil {
		return taskflow.PartReturned{}, err
	}
	phase, err := r.phaseOf(ctx, m)
	if err != nil {
		return taskflow.PartReturned{}, err
	}
	merge := landed.Commit
	merged := func() error {
		if merge != "" {
			return nil
		}
		pr, err := r.Forgejo.PullRequestState(ctx, m.repo.Owner, m.repo.Name, m.PRNumber)
		if err == nil && pr.Merged {
			merge = pr.MergeCommit
		}
		return err
	}
	if merge == "" && phase != phaseMerge && phase != phaseRestore && phase != phaseReverted {
		if err := merged(); err != nil {
			return taskflow.PartReturned{}, err
		}
		if hold := r.letGo(ctx, m); merge == "" && (hold == nil || hold.unread) {
			return taskflow.PartReturned{Said: "Nothing merged, so the cluster keeps " + m.filed.Move.From}, nil
		}
	}
	back := m.putBack()
	if err := r.markClosed(ctx, taskID, factoryd.UpdateClose{Again: fault.Again, Why: strings.TrimSuffix(fault.Why, ".") + ". " + m.backMark()}); err != nil {
		return taskflow.PartReturned{}, err
	}
	restore := m.filed.Data && phase != phaseReverted // else an earlier return came past it
	if m.filed.Data && !restore {
		// the guard refuses reverted until a restore ended well
		why, err := r.refusal(ctx, m)
		if err != nil {
			return taskflow.PartReturned{}, err
		}
		restore = why != ""
	}
	if restore {
		said, failed, err := r.askGuard(ctx, m, phaseRestore, guardRestored)
		if err != nil || failed != "" {
			hold := r.letGo(ctx, m)
			return taskflow.PartReturned{Took: true, NoKeep: hold != nil && hold.restored, ByHand: true, Why: "The restore of the part's data failed: " + failed}, err
		}
		r.partStep(ctx, m, said+".")
	}
	if err := merged(); err != nil {
		return taskflow.PartReturned{}, err
	}
	head, err := r.Forgejo.BranchHeadSHA(ctx, m.repo.Owner, m.repo.Name, kernel.MainBranch)
	if err != nil {
		return taskflow.PartReturned{}, fmt.Errorf("main's head: %w", err)
	}
	holds := false
	if merge != "" {
		// a Forgejo restored from before the merge does not know the commit
		if holds, err = r.Forgejo.Holds(ctx, m.repo, head, merge); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return taskflow.PartReturned{}, err
		}
	}
	var revert int64
	if holds {
		short := textutil.ShortSHA(merge)
		body := fmt.Sprintf("The move of the part %s (pull request #%d) failed its test, so this pull request reverts its merge %s.", m.part.Name, m.PRNumber, short)
		state, stuck, err := factoryd.LandRevert(ctx, r.Forgejo, m.repo, merge, factoryd.RevertBranch(kernel.SourcePart, merge), "Return the move of the part "+m.part.Name, body, "routine", func(number int64) {
			r.partStep(ctx, m, fmt.Sprintf("the test failed: pull request #%d reverts the merge.", number))
		})
		if err != nil {
			return taskflow.PartReturned{}, err
		}
		if stuck != "" {
			// the guard's state tells whether old data is back under the new version
			hold := r.letGo(ctx, m)
			return taskflow.PartReturned{PR: state.Number, Took: true, NoKeep: m.filed.Data && hold != nil && (hold.restored || hold.unread), Why: "The revert did not merge: " + stuck}, nil
		}
		revert, head = state.Number, state.MergeCommit
	}
	if m.filed.Data {
		if err := r.setPhase(ctx, m, phaseReverted, time.Now()); err != nil {
			return taskflow.PartReturned{}, err
		}
		// a restored Forgejo is green without Flux
		if hold, err := r.awaitLetGo(ctx, m); err != nil {
			return taskflow.PartReturned{}, err
		} else if hold != nil {
			if !hold.unread {
				hold.why = "Flux is stopped: " + hold.why
			}
			return taskflow.PartReturned{PR: revert, Took: true, NoKeep: true, ByHand: !hold.unread, Why: fmt.Sprintf("Main holds %s again, but %s", m.filed.Move.From, hold.why)}, nil
		}
	}
	if stuck, err := r.followChain(ctx, m.repo, taskflow.PartLanded{Commit: head, At: time.Now()}); err != nil || stuck != "" {
		return taskflow.PartReturned{PR: revert, Took: true, NoKeep: true, Why: "Main holds " + m.filed.Move.From + " at " + textutil.ShortSHA(head) + ", but " + stuck}, err
	}
	r.partStep(ctx, m, "the return held: the chain is green on "+textutil.ShortSHA(head)+".")
	return taskflow.PartReturned{PR: revert, Took: true, Said: back}, nil
}

// followCommits are the commits whose statuses judge a merge: the merge
// commit, and the commits of main after it that contain it. Flux posts its
// status on the revision it applied, which is main's head then: when main
// moved on between the merge and Flux's run, Flux may skip the merge commit
// and post on the newer head alone.
func (r *Jobs) followCommits(ctx context.Context, repo kernel.Repo, commit string) []string {
	out := []string{commit}
	head, err := r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil || head == commit {
		return out
	}
	if holds, err := r.Forgejo.Holds(ctx, repo, head, commit); err != nil || !holds {
		return out
	}
	later, err := r.Forgejo.CommitsBetween(ctx, repo.Owner, repo.Name, commit, head)
	if err != nil {
		return out
	}
	for _, c := range later {
		out = append(out, c.SHA)
	}
	return out
}

// followChain waits for the project's chain to be green on the merge commit
// or on a later commit of main that contains it, by the rule the chain poller
// holds a head to (ChainPoller.CommitVerdict: the CI runs of the push and the
// contexts chain.requires). It answers why not: a red commit, with the run's
// name and link or the context and its text, at once unless its red CI runs
// have a re-run to come, and a chain that is
// not green RolloutCap after the merge.
func (r *Jobs) followChain(ctx context.Context, repo kernel.Repo, landed taskflow.PartLanded) (string, error) {
	until := landed.At.Add(alerts.RolloutCap)
	for {
		var red, waiting string
		var readErr error
		good := false
		for _, c := range r.followCommits(ctx, repo, landed.Commit) {
			verdict, findings, err := r.Parts.Chain.CommitVerdict(ctx, repo.String(), c)
			if err != nil {
				readErr = err
				break
			}
			switch verdict {
			case "success":
				good = true
			case "failure":
				if red == "" {
					where := "the merge commit " + textutil.ShortSHA(c)
					if c != landed.Commit {
						where = "commit " + textutil.ShortSHA(c) + " after the merge commit " + textutil.ShortSHA(landed.Commit)
					}
					red = fmt.Sprintf("the chain is red on %s: %s", where, strings.Join(findings, "; "))
				}
			default:
				if waiting == "" {
					waiting = strings.Join(findings, "; ")
				}
			}
		}
		switch {
		case readErr == nil && good:
			return "", nil
		case readErr == nil && red != "":
			return red, nil
		}
		now := time.Now()
		if !now.Before(until) {
			if readErr != nil {
				return "", readErr
			}
			return fmt.Sprintf("the chain is not green on the merge commit %s within %s: %s", textutil.ShortSHA(landed.Commit), alerts.RolloutCap, waiting), nil
		}
		if readErr != nil {
			log.Printf("part: the chain of %s: %v", textutil.ShortSHA(landed.Commit), readErr)
		}
		if err := factoryd.Pause(ctx, min(factoryd.RollPoll, until.Sub(now))); err != nil {
			return "", err
		}
	}
}
