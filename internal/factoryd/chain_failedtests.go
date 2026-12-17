package factoryd

import (
	"context"
	"errors"
	"log"
	"net"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// failedTestsBudget bounds every log read of one request together, well
// inside the activity's own time: a stalled read costs the list, never the
// request.
var failedTestsBudget = 45 * time.Second

// failedTests are the entries of the red jobs of sha's failing checks, read
// from their whole logs through Forgejo's job log API: every red job
// appears, naming the tests its log shows failing, or saying why its log
// shows none: it has none, it is cancelled, it is too long, it could not be
// read (in time). more counts the entries past maxFailedTests. Any other
// failure logs and leaves the list out: a request opens without it rather
// than not at all. Job names and packages are the free text kept, and go
// through the scrubber.
func (r *chain) failedTests(ctx context.Context, t kernel.Task, repo kernel.Repo, sha string) (out []gateresults.FailedTest, more int) {
	ctx, cancel := context.WithTimeout(ctx, failedTestsBudget)
	defer cancel()
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		log.Printf("task %s: failed tests: no project for %s (%v)", t.ID, t.Repository, err)
		return nil, 0
	}
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if err != nil {
		log.Printf("task %s: failed tests: status of %s: %v", t.ID, sha, err)
		return nil, 0
	}
	token := r.forgejo.Access(p).Actions
	seen := map[int64]bool{}
	for _, s := range cs.Statuses {
		n, ok := runNumberOf(s, repo)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		jobs, err := r.runJobs(ctx, token, repo, n)
		if err != nil {
			log.Printf("task %s: failed tests: run %d: %v", t.ID, n, err)
			kind := failKindLogMissing
			if timedOut(err) {
				kind = failKindLogSlow
			}
			out, more = appendFailed(out, more, gateresults.FailedTest{Job: r.Scrub.String(s.Context), Kind: kind})
			continue
		}
		for _, j := range jobs {
			if j.Status != "failure" && j.Status != "cancelled" {
				continue
			}
			name := r.Scrub.String(j.Name)
			scan := newFailScan()
			err := r.forgejo.ScanActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, forge.WholeLog, maxJobLog, scan.line)
			scan.end()
			for _, f := range scan.out {
				f.Job, f.Package = name, r.Scrub.String(f.Package)
				out, more = appendFailed(out, more, f)
			}
			more += scan.more
			kind := ""
			switch {
			case errors.Is(err, forge.ErrLogCut):
				kind = failKindLogCut
			case err != nil && timedOut(err):
				kind = failKindLogSlow
			case len(scan.out) == 0 && scan.more == 0 && j.Status == "cancelled":
				kind = failKindCancelled
			case err == nil && len(scan.out) == 0 && scan.more == 0:
				kind = failKindNoneInLog
			case err != nil:
				kind = failKindLogMissing
			}
			if err != nil {
				log.Printf("task %s: failed tests: log of job %s of run %d: %v", t.ID, j.Name, n, err)
			}
			if kind != "" {
				out, more = appendFailed(out, more, gateresults.FailedTest{Job: name, Kind: kind})
			}
		}
	}
	return out, more
}

func timedOut(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}

func appendFailed(out []gateresults.FailedTest, more int, f gateresults.FailedTest) ([]gateresults.FailedTest, int) {
	if len(out) >= maxFailedTests {
		return out, more + 1
	}
	return append(out, f), more
}
