package forgetest

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Actions are a repository's Forgejo Actions records, which a test
// fills in: runs with their jobs, the task list, the runners and the
// workflow dispatches received.
type Actions struct {
	Runs       []*Run
	Tasks      []Task
	Runners    []*Runner
	Dispatches []Dispatch
}

// Run is one workflow run.
type Run struct {
	ID           int64     `json:"id"`
	Index        int64     `json:"index_in_repo"`
	CommitSHA    string    `json:"commit_sha"`
	PrettyRef    string    `json:"prettyref"`
	Event        string    `json:"event"`
	TriggerEvent string    `json:"trigger_event"`
	WorkflowID   string    `json:"workflow_id"`
	Status       string    `json:"status"`
	Created      time.Time `json:"created"`
	Started      time.Time `json:"started"`
	Stopped      time.Time `json:"stopped"`
	EventPayload string    `json:"event_payload"`
	Jobs         []*Job    `json:"-"`
	Reruns       int       `json:"-"`
	Cancels      int       `json:"-"`
}

// Job is one job of a run. Logs holds its log by attempt ("1") or by
// attempt and step ("1/2"). Needs names the jobs of its run it needs: a
// re-run of one of them re-runs it.
type Job struct {
	ID      int64             `json:"id"`
	RunID   int64             `json:"run_id"`
	Name    string            `json:"name"`
	Status  string            `json:"status"`
	Attempt int64             `json:"attempt"`
	Started time.Time         `json:"-"`
	Stopped time.Time         `json:"-"`
	RunsOn  []string          `json:"runs_on"`
	TaskID  int64             `json:"task_id"`
	Handle  string            `json:"handle"`
	Steps   []Step            `json:"steps"`
	Logs    map[string]string `json:"-"`
	// NoEnd: the job ended, and Forgejo has not written its status yet.
	NoEnd  bool     `json:"-"`
	Reruns int      `json:"-"`
	Needs  []string `json:"-"`
}

// Step is one step of a job's attempt.
type Step struct {
	Number  int64     `json:"number"`
	Name    string    `json:"name"`
	Status  string    `json:"status"`
	Stopped time.Time `json:"stopped,omitzero"`
}

// Task is one entry of actions/tasks.
type Task struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	HeadSHA      string    `json:"head_sha"`
	RunNumber    int64     `json:"run_number"`
	Event        string    `json:"event"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	RunStartedAt time.Time `json:"run_started_at"`
}

// Runner is a registered runner.
type Runner struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	UUID      string `json:"uuid"`
	Token     string `json:"token"`
	Ephemeral bool   `json:"ephemeral"`
	// OwnerID and RepoID say whose the runner is: a repository's own has a
	// RepoID, an organisation's an OwnerID, the instance's neither.
	OwnerID int64 `json:"owner_id"`
	RepoID  int64 `json:"repo_id"`
}

// Dispatch is one workflow dispatch received.
type Dispatch struct {
	Workflow, Ref string
	Inputs        map[string]string
}

// AddRun adds a run with its jobs to full and answers it; ids and
// indexes left zero are given, and a push run without a payload is one of the
// branch PrettyRef.
func (f *Forgejo) AddRun(full string, run Run, jobs ...Job) *Run {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.repos[full]
	if run.ID == 0 {
		run.ID = f.id()
	}
	if run.Index == 0 {
		run.Index = int64(len(r.Actions.Runs) + 1)
	}
	if run.EventPayload == "" && run.Event == "push" && run.PrettyRef != "" {
		run.EventPayload = `{"ref":"refs/heads/` + run.PrettyRef + `"}`
	}
	for _, j := range jobs {
		if j.ID == 0 {
			j.ID = f.id()
		}
		j.RunID = run.ID
		run.Jobs = append(run.Jobs, &j)
	}
	r.Actions.Runs = append(r.Actions.Runs, &run)
	return &run
}

func done(status string) bool {
	return slices.Contains([]string{"success", "failure", "cancelled", "skipped"}, status)
}

func (f *Forgejo) job(r *Repo, id int64) (*Run, *Job) {
	for _, run := range r.Actions.Runs {
		for _, j := range run.Jobs {
			if j.ID == id {
				return run, j
			}
		}
	}
	return nil, nil
}

// serveLog answers a log with Range "bytes=-N" honoured as a 206.
func serveLog(w http.ResponseWriter, r *http.Request, log string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if n, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Range"), "bytes=-")); err == nil && strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
		from := max(len(log)-n, 0)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, max(len(log)-1, 0), len(log)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte(log[from:])) // #nosec G705 -- a test fake answering the log a test gave it; a failed write reaches the client as a cut body
		return
	}
	_, _ = w.Write([]byte(log)) // #nosec G705 -- a test fake answering the log a test gave it; a failed write reaches the client as a cut body
}

func (f *Forgejo) routeActions() {
	m := f.routes
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/runners/jobs", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		labels := strings.Split(r.URL.Query().Get("labels"), ",")
		out := []*Job{}
		for _, run := range repo.Actions.Runs {
			for _, j := range run.Jobs {
				if (j.Status == "waiting" || j.Status == "running") && (labels[0] == "" || slices.ContainsFunc(labels, func(l string) bool { return slices.Contains(j.RunsOn, l) })) {
					out = append(out, j)
				}
			}
		}
		// Forgejo lists them by id, newest first, all on one page
		slices.SortFunc(out, func(a, b *Job) int { return cmp.Compare(b.ID, a.ID) })
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/runners", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			writeJSON(w, http.StatusOK, append(slices.Clone(repo.Actions.Runners), f.Runners...))
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/actions/runners", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var opt struct {
			Name      string `json:"name"`
			Ephemeral bool   `json:"ephemeral"`
		}
		if decode(r, &opt) != nil || opt.Name == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Name]: Required")
			return
		}
		id := f.id()
		rn := &Runner{ID: id, Name: opt.Name, UUID: fmt.Sprintf("uuid-%d", id), Token: fmt.Sprintf("runner-token-%d", id), Ephemeral: opt.Ephemeral, RepoID: 1}
		repo.Actions.Runners = append(repo.Actions.Runners, rn)
		writeJSON(w, http.StatusCreated, rn)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/actions/runners/{id}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		n := len(repo.Actions.Runners)
		repo.Actions.Runners = slices.DeleteFunc(repo.Actions.Runners, func(rn *Runner) bool { return rn.ID == pathInt(r, "id") })
		if len(repo.Actions.Runners) == n {
			apiError(w, http.StatusNotFound, "runner does not exist")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/tasks", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		p, _ := strconv.Atoi(r.URL.Query().Get("page"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		p, limit = max(p, 1), min(cmpInt(limit, f.DefaultItems), f.MaxItems)
		from := min((p-1)*limit, len(repo.Actions.Tasks))
		writeJSON(w, http.StatusOK, map[string]any{"workflow_runs": append([]Task{}, repo.Actions.Tasks[from:min(from+limit, len(repo.Actions.Tasks))]...),
			"total_count": len(repo.Actions.Tasks)})
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		q := r.URL.Query()
		runs := []*Run{}
		for i := len(repo.Actions.Runs) - 1; i >= 0; i-- {
			run := repo.Actions.Runs[i]
			if (q.Get("event") == "" || run.Event == q.Get("event")) && (q.Get("status") == "" || run.Status == q.Get("status")) &&
				(q.Get("head_sha") == "" || run.CommitSHA == q.Get("head_sha")) && (q.Get("ref") == "" || run.PrettyRef == q.Get("ref")) &&
				(q.Get("run_number") == "" || strconv.FormatInt(run.Index, 10) == q.Get("run_number")) {
				runs = append(runs, run)
			}
		}
		p, _ := strconv.Atoi(q.Get("page"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		p, limit = max(p, 1), min(cmpInt(limit, f.DefaultItems), f.MaxItems)
		from := min((p-1)*limit, len(runs))
		writeJSON(w, http.StatusOK, map[string]any{"workflow_runs": runs[from:min(from+limit, len(runs))], "total_count": len(runs)})
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		for _, run := range repo.Actions.Runs {
			if run.ID == pathInt(r, "id") {
				writeJSON(w, http.StatusOK, run)
				return
			}
		}
		apiError(w, http.StatusNotFound, "run does not exist")
	})
	// a cancel ends every job not done as cancelled, the run with them
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/actions/runs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		for _, run := range repo.Actions.Runs {
			if run.ID == pathInt(r, "id") {
				run.Cancels++
				run.Status = "cancelled"
				for _, j := range run.Jobs {
					if !done(j.Status) {
						j.Status = "cancelled"
					}
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		apiError(w, http.StatusNotFound, "run does not exist")
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		for _, run := range repo.Actions.Runs {
			if run.ID == pathInt(r, "id") {
				writeJSON(w, http.StatusOK, append([]*Job{}, run.Jobs...))
				return
			}
		}
		apiError(w, http.StatusNotFound, "run does not exist")
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/actions/runs/{id}/rerun", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		for _, run := range repo.Actions.Runs {
			if run.ID == pathInt(r, "id") {
				if !done(run.Status) {
					apiError(w, http.StatusBadRequest, "run is not done")
					return
				}
				run.Reruns++
				run.Status = "waiting"
				for _, j := range run.Jobs {
					j.Attempt++
					j.Status = "waiting"
				}
				writeJSON(w, http.StatusOK, run)
				return
			}
		}
		apiError(w, http.StatusNotFound, "run does not exist")
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		if _, j := f.job(repo, pathInt(r, "id")); j != nil {
			writeJSON(w, http.StatusOK, j)
			return
		}
		apiError(w, http.StatusNotFound, "job does not exist")
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/actions/jobs/{id}/rerun", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		run, j := f.job(repo, pathInt(r, "id"))
		switch {
		case j == nil:
			apiError(w, http.StatusNotFound, "job does not exist")
		case !done(j.Status):
			apiError(w, http.StatusBadRequest, "job is not done")
		default:
			j.Reruns++
			rerun := map[string]bool{j.Name: true}
			for more := true; more; {
				more = false
				for _, x := range run.Jobs {
					if !rerun[x.Name] && slices.ContainsFunc(x.Needs, func(n string) bool { return rerun[n] }) {
						rerun[x.Name], more = true, true
					}
				}
			}
			for _, x := range run.Jobs {
				if rerun[x.Name] {
					x.Attempt++
					x.Status = "waiting"
				}
			}
			run.Status = "waiting"
			writeJSON(w, http.StatusOK, j)
		}
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/jobs/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		_, j := f.job(repo, pathInt(r, "id"))
		key := r.URL.Query().Get("attempt")
		if s := r.URL.Query().Get("step"); s != "" {
			key += "/" + s
		}
		log, ok := "", false
		if j != nil {
			log, ok = j.Logs[key]
		}
		if !ok {
			apiError(w, http.StatusNotFound, "log does not exist")
			return
		}
		serveLog(w, r, log)
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/actions/workflows/{workflow}/dispatches", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		var opt struct {
			Ref    string            `json:"ref"`
			Inputs map[string]string `json:"inputs"`
		}
		if decode(r, &opt) != nil || opt.Ref == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Ref]: Required")
			return
		}
		if _, _, ok := f.git.read(repo.Full(), opt.Ref, ".forgejo/workflows/"+r.PathValue("workflow")); !ok {
			apiError(w, http.StatusNotFound, "workflow does not exist")
			return
		}
		repo.Actions.Dispatches = append(repo.Actions.Dispatches, Dispatch{Workflow: r.PathValue("workflow"), Ref: opt.Ref, Inputs: opt.Inputs})
		w.WriteHeader(http.StatusNoContent)
	})
}

func cmpInt(a, b int) int {
	if a > 0 {
		return a
	}
	return b
}
