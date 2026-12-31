package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// mainLogRead is how many bytes of a repair card's log the tails of
// its failed jobs are read from.
const mainLogRead = 64 << 10

// RunnerLogPrefix opens a line forgejo-runner writes itself, not a step's
// output (act/runner/logger.go, runners 12 and 13): among them the error
// each failed step ended on.
const RunnerLogPrefix = "\u2699\ufe0f [runner]:"

// killMarkers match a line a tool killed by a signal ends on: the marker
// alone or after unindented prefixes such as the package and the tool
// ("pkg: /usr/local/go/pkg/tool/linux_amd64/vet: signal: killed"). A
// test's own output is indented, so it is not one. The runner's own
// step-exit line counts too: a killed top process leaves no other.
var killMarkers = regexp.MustCompile(`(?i)^(?:` + regexp.QuoteMeta(RunnerLogPrefix) + ` RUN )?(?:\S+: )*(signal: killed|exit (?:status|code) 137|OOMKilled)\s*$`)

// killMarker is the kill marker a line of log shows, "" for none.
func killMarker(log []byte) string {
	for _, line := range strings.Split(string(log), "\n") {
		if m := killMarkers.FindStringSubmatch(StripLogTimestamp(strings.TrimRight(line, "\r"))); m != nil {
			return m[1]
		}
	}
	return ""
}

// ciPlatformReruns bounds the re-runs of a killed job whose pod the
// platform ended: each attempt up to it is re-run.
const ciPlatformReruns = 2

// runnerOpening matches the line forgejo-runner 13 opens a job's log
// with, which names the runner by its registration's UUID: "Runner <uuid>
// (version:<v>) received task <n> of job <job>, triggered by event: <e>".
var runnerOpening = regexp.MustCompile(`^(?:` + regexp.QuoteMeta(RunnerLogPrefix) + ` )?Runner ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) \(version:[^)]*\) received task `)

// logHeadRead bounds the read of a long log's head for its opening line.
const logHeadRead = 4 << 10

// The checks gate waits up to ciRecordWait for the death record of a
// killed job's runner pod, which the CI spawner writes within a poll of
// the pod's end, asking every ciRecordPoll.
const (
	ciRecordWait = 30 * time.Second
	ciRecordPoll = 5 * time.Second
)

// runnerUUIDOfLog is the UUID of the runner a job log's first line opens
// it with, "" when that line is no runner's opening: a job's own output
// comes after it and names no runner.
func runnerUUIDOfLog(log []byte) string {
	first, _, _ := bytes.Cut(log, []byte("\n"))
	if m := runnerOpening.FindStringSubmatch(StripLogTimestamp(strings.TrimRight(string(first), "\r"))); m != nil {
		return m[1]
	}
	return ""
}

// runnerDiedMarker is what a red job's note names when its log ends cut.
const runnerDiedMarker = "the runner died: its log holds no closing line and no FAIL line"

// killedChecks reads the runs of the failing checks of cs. A killed job is
// re-run by the cause its runner pod's death record names: one whose pod
// the platform ended at each attempt up to ciPlatformReruns, one its own
// pod's limit killed never, and one without that cause at its first
// attempt only (the attempt is the once-marker, whoever re-ran it), and a
// run the platform turned red runs its red jobs again (RerunPlatformRed);
// unsettled answers true while a re-run is queued or running, or one was just
// asked for, or ended green since the read of cs, and while Forgejo or the database is away; a sibling job that
// merely runs holds nothing back. notes name, for the red verdict, each kill
// and the re-run or the missing one, and a job that failed again at its re-run.
// Anything Forgejo refuses to show leaves the check red as it stands.
func (r *chain) killedChecks(ctx context.Context, t kernel.Task, repo kernel.Repo, cs forge.CombinedStatus, logOf func(string) ([]byte, error), reran *[]rerunNote, waited map[[2]int64]bool) (unsettled bool, notes []string) {
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		log.Printf("task %s: killed checks: no project for %s (%v)", t.ID, t.Repository, err)
		return err != nil, nil
	}
	token := r.forgejo.Access(p).Actions
	seen := map[int64]bool{}
	records := recordWait{by: time.Now().Add(ciRecordWait), waited: waited}
	for _, s := range cs.Statuses {
		n, ok := RunNumberOf(s, repo)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		run, err := r.runNumbered(ctx, token, repo, n)
		var jobs []forge.ActionJob
		if err == nil {
			jobs, err = r.forgejo.TimedRunJobs(ctx, token, repo.Owner, repo.Name, run)
		}
		if forge.Away(err) {
			log.Printf("checks gate: CI run %d: %s", n, r.Scrub.String(err.Error()))
			unsettled = true
			continue
		}
		if err != nil {
			if marker := killMarkerOf(logOf, s.TargetURL); marker != "" {
				notes = append(notes, fmt.Sprintf("check %q was killed (%s) and no re-run was offered: CI run %d is not readable (%s)",
					s.Context, marker, n, r.Scrub.String(err.Error())))
			}
			continue
		}
		wait := false
		var red []forge.ActionJob
		for _, j := range jobs {
			switch {
			case !forge.DoneStatus(j.Status):
				wait = wait || rerunning(j, *reran)
			case slices.ContainsFunc(*reran, func(n rerunNote) bool { return n.id == j.ID && n.Attempt > j.Attempt }):
				wait = true // asked; Forgejo still lists the attempt
			case j.Status == "failure":
				red = append(red, j)
			}
		}
		if !wait && len(forge.RedJobs(jobs)) == 0 && slices.ContainsFunc(jobs, func(j forge.ActionJob) bool { return j.Attempt > 1 }) {
			wait = true // the re-run ended green after the read of the status
		}
		if wait {
			unsettled = true
			continue
		}
		switch again, hold, err := RerunPlatformRed(ctx, r.forgejo, r.cfg.Cluster, r.Rollout, token, repo, run, jobs, time.Now()); {
		case hold:
			log.Printf("checks gate: CI run %d is red; asking again what the platform did: %s", n, r.Scrub.String(err.Error()))
			unsettled = true
			continue
		case err != nil:
			notes = append(notes, fmt.Sprintf("CI run %d is red, and what the platform did to it did not read or its re-run failed: %s", n, textutil.OneLine(r.Scrub.String(err.Error()))))
		case len(again) > 0:
			for _, j := range again {
				*reran = append(*reran, rerunNote{Job: j.Name, Run: n, Attempt: j.Attempt + 1, id: j.ID})
			}
			log.Printf("checks gate: CI run %d: the platform took it down or moved a part of the cluster while it ran, so its red jobs run again", n)
			unsettled = true
			continue
		}
		for _, j := range red {
			done, note := r.killedJob(ctx, token, repo, n, j, records, reran)
			unsettled = unsettled || done
			if note != "" {
				notes = append(notes, note)
			}
		}
	}
	return unsettled, notes
}

// CIFacts are the records of what the platform did while a CI run ran.
type CIFacts interface {
	// CIDeath is the death record of a CI runner pod by its runner's
	// registration UUID.
	CIDeath(ctx context.Context, runner string) (kube.DeathRecord, bool, error)
	// ClusterMoved reports whether a part of the cluster was on its move, the
	// factory on its roll, or the work paused for one, at some time from from
	// to to.
	ClusterMoved(ctx context.Context, from, to time.Time) (bool, error)
	// PauseHeld reports whether the pause of a part's move held back the CI
	// jobs of repository at some time from from to to.
	PauseHeld(ctx context.Context, repository string, from, to time.Time) (bool, error)
}

// PlatformReadWait is how long after a red run's end a read that fails holds
// its verdict (RerunPlatformRed): a log Forgejo does not serve yet, a record
// or a call that fails once. Past it the run is judged on what was read.
const PlatformReadWait = 10 * time.Minute

// RerunPlatformRed runs the red jobs of run of repo again, once
// (forge.RerunRedOnce), when the platform may be why they are red. That holds
// for a failed job that ran while a part of the cluster moved
// (CIFacts.ClusterMoved). It holds for an ended run the platform took down:
// every red job is cancelled, and the runner pod of one of them died of a
// platform cause by its death record. The CI spawner stores such a record
// before it cancels the run of a job whose build machine is gone. A cancel no
// such record explains is a human's, and the run stays red. It answers the
// jobs it re-ran, none when the rule does not hold or their re-run is spent (a
// red job past its first attempt). An error names what it could not read or
// ask: a record, a job log, the runner of a job that started, the re-run. hold
// says the caller waits for its next read instead of judging: the newest job
// ended less than PlatformReadWait before now. So long the re-run also waits
// for the dependencies that rollout probes, since it is the only one. A re-run
// that Forgejo refuses (forge.ErrNoRerun) is an answer and holds nothing. A red
// job whose end Forgejo has not written holds too, up to PlatformReadWait after the
// run's end, which then counts as the job's.
//
// A run whose red jobs were all cancelled before a runner took them, while the
// pause of a part's move held them back (CIFacts.PauseHeld), never ran: Forgejo
// cancels a job that waits a day. While the pause stands hold is true, and once
// it ended they run again, whatever their attempt. A human's cancel of such a job
// looks the same until heldCancel after the pause.
func RerunPlatformRed(ctx context.Context, f *forge.Forgejo, facts CIFacts, rollout *RolloutChecks, token string, repo kernel.Repo, run forge.ActionRun, jobs []forge.ActionJob, now time.Time) (again []forge.ActionJob, hold bool, err error) {
	red := forge.RedJobs(jobs)
	if facts == nil || len(red) == 0 {
		return nil, false, nil
	}
	if slices.ContainsFunc(red, func(j forge.ActionJob) bool { return j.Stopped.IsZero() }) {
		if run.Stopped.Unix() <= 0 || now.Sub(run.Stopped) < PlatformReadWait {
			return nil, true, errors.New("Forgejo has not written the end of a red job yet")
		}
		red = slices.Clone(red)
		for i := range red {
			if red[i].Stopped.IsZero() {
				red[i].Stopped = run.Stopped
			}
		}
	}
	if held, err := neverRan(ctx, f, facts, token, repo, run.ID, jobs, red); err != nil {
		return nil, now.Sub(red[0].Stopped) < PlatformReadWait, err
	} else if held {
		if stands, err := facts.PauseHeld(ctx, repo.String(), now, now); err != nil || stands {
			return nil, true, cmp.Or(err, errors.New("the pause of a part's move holds its jobs back, and they run again once it ends"))
		}
		if err := f.RerunRed(ctx, token, repo.Owner, repo.Name, run.ID, red); err != nil {
			return nil, now.Sub(red[0].Stopped) < PlatformReadWait && !errors.Is(err, forge.ErrNoRerun), err
		}
		return red, false, nil
	}
	if slices.ContainsFunc(red, func(j forge.ActionJob) bool { return j.Attempt > 1 }) {
		return nil, false, nil
	}
	ended := time.Time{}
	for _, j := range jobs {
		if j.Stopped.After(ended) {
			ended = j.Stopped
		}
	}
	early := now.Sub(ended) < PlatformReadWait
	defer func() { hold = err != nil && early && !errors.Is(err, forge.ErrNoRerun) }()
	platform := false
	for _, j := range red {
		if platform || j.Status != "failure" || j.Started.IsZero() {
			continue
		}
		if platform, err = facts.ClusterMoved(ctx, j.Started, j.Stopped); err != nil {
			return nil, false, fmt.Errorf("the moves of the cluster's parts: %w", err)
		}
	}
	if !platform {
		platform, err = tookDown(ctx, f, facts, token, repo, jobs, red)
	}
	if err != nil || !platform {
		return nil, false, err
	}
	if early && rollout != nil && rollout.Probe != nil {
		if down := rollout.Probe(ctx); len(down) > 0 {
			return nil, false, errors.New("its re-run waits until the dependencies answer: " + strings.Join(down, "; "))
		}
	}
	ran, err := f.RerunRedOnce(ctx, token, repo.Owner, repo.Name, run.ID, red)
	if err != nil || !ran {
		return nil, false, err
	}
	return red, false, nil
}

// heldCancel is how long after a pause Forgejo's cancel of a job still counts as
// the pause's: the job had waited nearly its day when the pause ended. A re-run
// that no runner takes for a day after the pause is cancelled for another cause.
const heldCancel = time.Hour

// neverRan reports whether run runID of jobs ended with its red jobs cancelled
// that no runner took, while a pause held them back or at most heldCancel after
// it.
func neverRan(ctx context.Context, f *forge.Forgejo, facts CIFacts, token string, repo kernel.Repo, runID int64, jobs, red []forge.ActionJob) (bool, error) {
	ended := time.Time{}
	for _, j := range red {
		if j.Status != "cancelled" || j.Started.Unix() > 0 {
			return false, nil
		}
		if j.Stopped.After(ended) {
			ended = j.Stopped
		}
	}
	if slices.ContainsFunc(jobs, func(j forge.ActionJob) bool { return !forge.DoneStatus(j.Status) }) {
		return false, nil
	}
	run, err := f.ActionRunByID(ctx, token, repo.Owner, repo.Name, runID)
	if err != nil {
		return false, fmt.Errorf("run %d: %w", runID, err)
	}
	from := ended.Add(-heldCancel)
	if run.Created.After(from) {
		from = run.Created
	}
	held, err := facts.PauseHeld(ctx, repo.String(), from, ended)
	if err != nil {
		return false, fmt.Errorf("the pauses for the moves of the cluster's parts: %w", err)
	}
	return held, nil
}

// tookDown reports whether the platform took the run of jobs down, whose red
// ones are red, as RerunPlatformRed says.
func tookDown(ctx context.Context, f *forge.Forgejo, facts CIFacts, token string, repo kernel.Repo, jobs, red []forge.ActionJob) (bool, error) {
	if slices.ContainsFunc(jobs, func(j forge.ActionJob) bool { return !forge.DoneStatus(j.Status) }) ||
		slices.ContainsFunc(red, func(j forge.ActionJob) bool { return j.Status != "cancelled" }) {
		return false, nil
	}
	for _, j := range red {
		if j.Started.IsZero() {
			continue // no runner took it
		}
		runner, err := runnerOfJob(ctx, f, token, repo, j)
		switch {
		case err != nil:
			return false, err
		case runner == "":
			return false, fmt.Errorf("the log of job %s names no runner yet", j.Name)
		}
		death, ok, err := facts.CIDeath(ctx, runner)
		if err != nil {
			return false, fmt.Errorf("the death of runner %s: %w", runner, err)
		}
		if ok && death.Class == kube.DeathPlatform {
			return true, nil
		}
	}
	return false, nil
}

// runnerOfJob is the UUID of the runner the first line of job j's log at
// its attempt names, "" for a log that names none.
func runnerOfJob(ctx context.Context, f *forge.Forgejo, token string, repo kernel.Repo, j forge.ActionJob) (string, error) {
	var first string
	err := f.ScanActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, forge.WholeLog, logHeadRead, func(l string) {
		if first == "" {
			first = l
		}
	})
	if err != nil && !errors.Is(err, forge.ErrLogCut) {
		return "", fmt.Errorf("the log of job %s: %w", j.Name, err)
	}
	return runnerUUIDOfLog([]byte(first)), nil
}

// RunNumberOf is the number of the actions run of repo that failing status
// s points at.
func RunNumberOf(s forge.CommitStatus, repo kernel.Repo) (int64, bool) {
	prefix := "/" + repo.Owner + "/" + repo.Name + "/actions/runs/"
	if s.State != "failure" && s.State != "error" || !strings.HasPrefix(s.TargetURL, prefix) {
		return 0, false
	}
	number, _, _ := strings.Cut(strings.TrimPrefix(s.TargetURL, prefix), "/")
	n, err := strconv.ParseInt(number, 10, 64)
	return n, err == nil
}

// rerunning is whether j, not done, is a re-run in progress: past its first
// attempt, or one this gate asked for.
func rerunning(j forge.ActionJob, reran []rerunNote) bool {
	return j.Attempt > 1 || slices.ContainsFunc(reran, func(n rerunNote) bool { return n.id == j.ID })
}

func killMarkerOf(logOf func(string) ([]byte, error), target string) string {
	if logOf == nil {
		return ""
	}
	body, err := logOf(target)
	if err != nil {
		return ""
	}
	return killMarker(body)
}

// runJobs lists the jobs of run number n.
func (r *chain) runJobs(ctx context.Context, token string, repo kernel.Repo, n int64) ([]forge.ActionJob, error) {
	run, err := r.runNumbered(ctx, token, repo, n)
	if err != nil {
		return nil, err
	}
	return r.forgejo.ActionRunJobs(ctx, token, repo.Owner, repo.Name, run.ID)
}

// runNumbered is run number n.
func (r *chain) runNumbered(ctx context.Context, token string, repo kernel.Repo, n int64) (forge.ActionRun, error) {
	runs, err := r.forgejo.ActionRuns(ctx, token, repo.Owner, repo.Name, url.Values{"run_number": {strconv.FormatInt(n, 10)}})
	if err != nil {
		return forge.ActionRun{}, err
	}
	i := slices.IndexFunc(runs, func(a forge.ActionRun) bool { return a.Index == n })
	if i < 0 {
		return forge.ActionRun{}, fmt.Errorf("forgejo lists no run %d", n)
	}
	return runs[i], nil
}

// rerunRedChecks runs the red jobs of each run a red status of sha points
// at again, once (forge.RerunRedOnce), on sha itself: ran is true once one
// re-ran, or a re-run of one is queued or running. A run with a job still
// running is left as it is, and so is each one Forgejo re-runs nothing of
// (forge.ErrNoRerun).
func (r *chain) rerunRedChecks(ctx context.Context, t kernel.Task, repo kernel.Repo, sha string) (ran bool, err error) {
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		return false, err
	}
	token := r.forgejo.Access(p).Actions
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if err != nil {
		return false, err
	}
	seen := map[int64]bool{}
	for _, s := range cs.Statuses {
		n, ok := RunNumberOf(s, repo)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		run, err := r.runNumbered(ctx, token, repo, n)
		if err != nil {
			return ran, err
		}
		id := run.ID
		jobs, err := r.forgejo.ActionRunJobs(ctx, token, repo.Owner, repo.Name, id)
		if err != nil {
			return ran, err
		}
		if slices.ContainsFunc(jobs, func(j forge.ActionJob) bool { return !forge.DoneStatus(j.Status) }) {
			ran = ran || slices.ContainsFunc(jobs, func(j forge.ActionJob) bool { return !forge.DoneStatus(j.Status) && j.Attempt > 1 })
			continue
		}
		again, err := r.forgejo.RerunRedOnce(ctx, token, repo.Owner, repo.Name, id, forge.RedJobs(jobs))
		if errors.Is(err, forge.ErrNoRerun) {
			continue
		}
		if err != nil {
			return ran, err
		}
		ran = ran || again
	}
	return ran, nil
}

// killedJob judges one red job: it re-runs a killed job (asked true) by
// the cause the death of the pod that ran the attempt names, waited for
// as wait says: the platform's at each attempt up to ciPlatformReruns, the
// pod's own limit never, and a kill without that cause at its first
// attempt only. It answers the note the red verdict carries.
func (r *chain) killedJob(ctx context.Context, token string, repo kernel.Repo, run int64, j forge.ActionJob, wait recordWait, reran *[]rerunNote) (asked bool, note string) {
	body, err := r.forgejo.ActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, forge.WholeLog, mainLogRead)
	if err != nil {
		log.Printf("checks gate: log of job %s of run %d: %v", j.Name, run, err)
		return false, ""
	}
	marker := killMarker(body)
	if marker == "" && runnerDied(body) {
		marker = runnerDiedMarker
	}
	if marker != "" {
		switch death := r.jobDeath(ctx, token, repo, j, body, wait); death.Class {
		case kube.DeathPlatform:
			if j.Attempt > ciPlatformReruns {
				return false, fmt.Sprintf("job %q of CI run %d: the platform ended its pod again (%s) at attempt %d: no further re-run follows", j.Name, run, death.Short(), j.Attempt)
			}
			return r.rerunJob(ctx, token, repo, run, j, marker, fmt.Sprintf("job %q of CI run %d: the platform ended its pod (%s), so a re-run follows", j.Name, run, death.Short()), reran)
		case kube.DeathOwnLimit:
			return false, fmt.Sprintf("job %q of CI run %d was killed (%s): %s, which is the job's own use, so no re-run follows", j.Name, run, marker, ownLimit(death))
		}
	}
	ours := slices.ContainsFunc(*reran, func(n rerunNote) bool { return n.id == j.ID })
	switch {
	case j.Attempt > 1 && ours && marker != "":
		return false, fmt.Sprintf("job %q of CI run %d was killed again (%s) at attempt %d, its one re-run: no second re-run follows", j.Name, run, marker, j.Attempt)
	case j.Attempt > 1 && ours:
		return false, fmt.Sprintf("job %q of CI run %d failed again at attempt %d, its re-run: a test failure, not a kill", j.Name, run, j.Attempt)
	case j.Attempt > 1:
		return false, fmt.Sprintf("job %q of CI run %d failed again at attempt %d, its re-run", j.Name, run, j.Attempt)
	case marker == "":
		return false, ""
	}
	return r.rerunJob(ctx, token, repo, run, j, marker, "", reran)
}

// ownLimit is how an own_limit death reads in a job's note: Short's words
// with the limit's value when the record holds one.
func ownLimit(d kube.DeathRecord) string {
	switch {
	case d.Limit != "" && d.Rule == kube.RuleMemoryLimit:
		return "the pod reached its " + kube.Quantity(d.Limit) + " memory limit"
	case d.Limit != "" && d.Rule == kube.RuleStorageLimit:
		return "the pod passed its " + kube.Quantity(d.Limit) + " storage limit"
	}
	return d.Short()
}

// rerunJob asks Forgejo to re-run killed job j and answers note with the
// ask.
func (r *chain) rerunJob(ctx context.Context, token string, repo kernel.Repo, run int64, j forge.ActionJob, marker, note string, reran *[]rerunNote) (asked bool, _ string) {
	err := r.forgejo.RerunActionJob(ctx, token, repo.Owner, repo.Name, j.ID)
	switch {
	case errors.Is(err, forge.ErrNoRerun):
		return false, fmt.Sprintf("job %q of CI run %d was killed (%s) and no re-run was offered: forgejo has no rerun API, or the project's Actions token lacks the right", j.Name, run, marker)
	case err != nil:
		return false, fmt.Sprintf("job %q of CI run %d was killed (%s) and its re-run failed (%s)", j.Name, run, marker, textutil.OneLine(r.Scrub.String(err.Error())))
	}
	log.Printf("checks gate: %s", cmp.Or(note, fmt.Sprintf("job %s of run %d was killed (%s): re-run once", j.Name, run, marker)))
	*reran = append(*reran, rerunNote{Job: j.Name, Run: run, Attempt: j.Attempt + 1, id: j.ID})
	return true, note
}

// recordWait is the checks gate's wait for the death records of killed
// jobs' runner pods: the jobs of one pass wait together until by, and an
// attempt in waited, whose wait ran out in an earlier pass, waits no more.
// The spawner writes a record before the pod's namespace goes, so one read
// finds a record written after a wait.
type recordWait struct {
	by     time.Time
	waited map[[2]int64]bool
}

// jobDeath is the death record of the runner pod that ran j's attempt, by
// the runner UUID its log's first line names: body is the log's tail, a
// whole log when shorter than the read, else its head is read for the
// line. A record not written yet is asked for every ciDeathPoll as wait
// allows. A zero record when there is none.
func (r *chain) jobDeath(ctx context.Context, token string, repo kernel.Repo, j forge.ActionJob, body []byte, wait recordWait) kube.DeathRecord {
	if r.cfg.Cluster == nil {
		return kube.DeathRecord{}
	}
	runner := runnerUUIDOfLog(body)
	if len(body) >= mainLogRead {
		var err error
		if runner, err = runnerOfJob(ctx, r.forgejo, token, repo, j); err != nil {
			log.Printf("checks gate: head of %v", err)
		}
	}
	if runner == "" {
		return kube.DeathRecord{}
	}
	attempt := [2]int64{j.ID, j.Attempt}
	for {
		death, ok, err := r.cfg.Cluster.CIDeath(ctx, runner)
		switch {
		case err != nil:
			log.Printf("checks gate: death of runner %s: %s", runner, r.Scrub.String(err.Error()))
			return kube.DeathRecord{}
		case ok:
			return death
		case wait.waited[attempt] || !time.Now().Before(wait.by):
			wait.waited[attempt] = true
			return kube.DeathRecord{}
		}
		select {
		case <-ctx.Done():
			return kube.DeathRecord{}
		case <-time.After(min(ciRecordPoll, time.Until(wait.by))):
		}
	}
}
