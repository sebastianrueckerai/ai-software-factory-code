package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// ciLogRefusal is a read of a job's log that factoryd refuses: the status
// and the one sentence the agent corrects its call by.
type ciLogRefusal struct {
	status int
	msg    string
}

func (e *ciLogRefusal) Error() string { return e.msg }

func refuseLog(status int, f string, args ...any) error {
	return &ciLogRefusal{status: status, msg: fmt.Sprintf(f, args...)}
}

// jobOfRun picks the job a call names from the run's jobs: a number is the
// job's position in the list, a string its exact name, or, when no job has
// that name, its digits as a position.
func jobOfRun(jobs []forge.ActionJob, run int64, want any) (int, error) {
	pos := -1
	switch w := want.(type) {
	case float64:
		if w >= 0 && w == math.Trunc(w) && w < float64(len(jobs)) {
			pos = int(w)
		}
	case string:
		w = strings.TrimSpace(w)
		if pos = slices.IndexFunc(jobs, func(j forge.ActionJob) bool { return j.Name == w }); pos < 0 {
			if n, err := strconv.Atoi(w); err == nil && n >= 0 && n < len(jobs) {
				pos = n
			}
		}
	}
	if pos >= 0 {
		return pos, nil
	}
	var names []string
	for i, j := range jobs {
		names = append(names, fmt.Sprintf("%d %s", i, textutil.Truncate(textutil.OneLine(j.Name), 80)))
	}
	if len(names) == 0 {
		return 0, refuseLog(http.StatusNotFound, "run %d has no job yet: read again shortly", run)
	}
	return 0, refuseLog(http.StatusNotFound, "no job %v in run %d: its jobs are %s", want, run, strings.Join(names, ", "))
}

// CILogText is one part of the log of job want of run number run of repo:
// the job's first line, then at most architectLines lines of at most
// architectReadBytes bytes from line from (1 when 0), each with its
// number, then a line that says how to read on. The log is scrubbed whole
// before it is cut into parts. A *ciLogRefusal says what to change.
func CILogText(ctx context.Context, f *forge.Forgejo, token string, repo kernel.Repo, run int64, want any, from int, scrub func(string) string) (string, error) {
	runs, err := f.ActionRuns(ctx, token, repo.Owner, repo.Name, url.Values{"run_number": {strconv.FormatInt(run, 10)}, "limit": {"1"}})
	if err != nil {
		return "", ciLogFault(err, "the runs of "+repo.String())
	}
	i := slices.IndexFunc(runs, func(r forge.ActionRun) bool { return r.Index == run })
	if i < 0 {
		return "", refuseLog(http.StatusNotFound, "no run %d of %s: the run's number is the N of its link /actions/runs/N", run, repo)
	}
	jobs, err := f.ActionRunJobs(ctx, token, repo.Owner, repo.Name, runs[i].ID)
	if err != nil {
		return "", ciLogFault(err, fmt.Sprintf("the jobs of run %d", run))
	}
	pos, err := jobOfRun(jobs, run, want)
	if err != nil {
		return "", err
	}
	j := jobs[pos]
	title := fmt.Sprintf("Run %d, job %s (number %d), attempt %d, %s", run, scrub(textutil.OneLine(j.Name)), pos, j.Attempt, j.Status)
	if j.Status == "waiting" || j.Status == "blocked" {
		return "", refuseLog(http.StatusConflict, "%s: the job has not run yet, so it has no log: read again once it ran", title)
	}
	body, err := f.ActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, forge.WholeLog, forge.MaxForgejoAnswer)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", refuseLog(http.StatusNotFound, "%s: the job has no log: read again once it ran", title)
	}
	if err != nil {
		return "", ciLogFault(err, fmt.Sprintf("the log of job %d of run %d", pos, run))
	}
	text, cut := string(body), len(body) >= forge.MaxForgejoAnswer
	if cut {
		_, text, _ = strings.Cut(text, "\n")
	}
	lines := strings.Split(strings.TrimRight(scrub(text), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	for k, l := range lines {
		lines[k] = StripLogTimestamp(strings.TrimRight(l, "\r"))
	}
	var sb strings.Builder
	sb.WriteString(title + ":\n")
	if cut {
		sb.WriteString("The log is longer than 1 MiB: line 1 is the first whole line of its last MiB.\n")
	}
	if len(lines) == 0 {
		sb.WriteString("The log has no lines yet.")
		return sb.String(), nil
	}
	from = max(from, 1)
	if from > len(lines) {
		return "", refuseLog(http.StatusBadRequest, "the log has %d lines: from_line %d to %d", len(lines), 1, len(lines))
	}
	var page strings.Builder
	to, clipped := from, false
	for ; to <= min(from+architectLines-1, len(lines)); to++ {
		line := lines[to-1]
		if page.Len()+len(line) > architectReadBytes {
			if to > from {
				break
			}
			line, clipped = textutil.Truncate(line, architectReadBytes), true
		}
		fmt.Fprintf(&page, "%d: %s\n", to, line)
	}
	to--
	sb.WriteString(page.String())
	if clipped {
		fmt.Fprintf(&sb, "Line %d is cut at %d bytes.\n", to, architectReadBytes)
	}
	if to < len(lines) {
		fmt.Fprintf(&sb, "Lines %d to %d of %d. Read on with from_line %d.", from, to, len(lines), to+1)
	} else {
		fmt.Fprintf(&sb, "Lines %d to %d of %d: the end of the log.", from, to, len(lines))
	}
	return sb.String(), nil
}

// ciLogFault logs a Forgejo error of reading what and refuses the read with
// the sentence that says to try again.
func ciLogFault(err error, what string) error {
	log.Printf("ci log: %s: %v", what, err)
	return refuseLog(http.StatusBadGateway, "Forgejo did not answer the read of %s: try again shortly", what)
}

// CILogHandler is POST /internal/ci-log, the gateway's hand-over of a
// session's ci_log: {task_id, run, job, from_line} answers {"text"}, one
// part of the log of a job of the task's own repository, read with the
// project's Actions token and scrubbed by scrub. A refusal is one sentence.
func CILogHandler(store HealthStore, f *forge.Forgejo, scrub func(string) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID   string `json:"task_id"`
			Run      int64  `json:"run"`
			Job      any    `json:"job"`
			FromLine int    `json:"from_line"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if in.TaskID == "" || in.Run < 1 || in.Job == nil || in.FromLine < 0 {
			http.Error(w, "task_id, run (1 or more) and job are required, and from_line is 1 or more", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		t, ok, err := store.Task(ctx, in.TaskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
			return
		}
		if kernel.Final(t.Status) {
			http.Error(w, "task "+in.TaskID+" is "+t.Status+": a task that ended reads no log", http.StatusConflict)
			return
		}
		repo, err := kernel.SplitRepo(t.Repository)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		p, ok, err := store.ProjectByRepository(ctx, t.Repository)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no project owns the repository "+t.Repository+" of task "+in.TaskID, http.StatusConflict)
			return
		}
		text, err := CILogText(ctx, f, f.Access(p).Actions, repo, in.Run, in.Job, in.FromLine, scrub)
		var no *ciLogRefusal
		switch {
		case errors.As(err, &no):
			http.Error(w, no.msg, no.status)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"text": text}) // #nosec G104 -- best-effort response write
		}
	}
}
