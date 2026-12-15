package chain_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

const ciToken = "registrar-tok"

// actionsForge is a fake Forgejo with sf/code, whose Actions the
// registrar's token reads.
func actionsForge(t *testing.T) *forgetest.Forgejo {
	t.Helper()
	f := forgetest.New(t)
	f.AddRepo(codeRepo, map[string]string{"README.md": "x\n"})
	f.AddUser("registrar", "pw")
	f.AddToken(ciToken, "registrar")
	f.Grant(codeRepo, "registrar", "read")
	return f
}

// polls runs c against f in a bubble of fake time: the first poll at its
// start, then one after each step, a minute apart. The bubble keeps no
// connection open between polls, so its clock moves only while c waits.
func polls(t *testing.T, f *forgetest.Forgejo, m *telemetry.Metrics, runs factoryd.CIRunRecorder, steps ...func()) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		c := &factoryd.CIRuns{Owner: "sf", Repo: "code", Token: ciToken, Metrics: m, Runs: runs,
			Forgejo: &forge.Forgejo{BaseURL: f.URL, HTTP: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}}}
		ctx, cancel := context.WithCancel(t.Context())
		var done sync.WaitGroup
		done.Go(func() { c.Run(ctx) })
		time.Sleep(ciHalf)
		for _, step := range steps {
			step()
			time.Sleep(time.Minute)
		}
		cancel()
		done.Wait()
	})
}

const ciHalf = 30 * time.Second

var ten = time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)

func at(d string) time.Time {
	dur, err := time.ParseDuration(d)
	if err != nil {
		panic(err)
	}
	return ten.Add(dur)
}

// task is an actions/tasks entry that ran from start to end, offsets of
// 10:00.
func task(id int64, name, status, start, end string) forgetest.Task {
	return forgetest.Task{ID: id, Name: name, HeadSHA: "c62cd2d", Event: "pull_request", Status: status,
		CreatedAt: at(start), RunStartedAt: at(start), UpdatedAt: at(end)}
}

// setTasks makes f's task list tasks, newest first.
func setTasks(f *forgetest.Forgejo, tasks ...forgetest.Task) {
	r := f.Repo(codeRepo)
	f.Edit(func() { r.Actions.Tasks = tasks })
}

// setRun puts run in place of the run of its id, or adds it as the newest.
func setRun(f *forgetest.Forgejo, run forgetest.Run) {
	r := f.Repo(codeRepo)
	f.Edit(func() {
		for _, old := range r.Actions.Runs {
			if old.ID == run.ID {
				*old = run
				return
			}
		}
		r.Actions.Runs = append(r.Actions.Runs, &run)
	})
}

// What already finished at the first poll is history; after it each job
// and each run is emitted once when it finishes, a job that finishes
// after a newer one too, with its duration and attributes.
func TestEachFinishedJobAndRunIsEmittedOnce(t *testing.T) {
	m, reader := meters(t)
	f := actionsForge(t)
	setTasks(f, task(102, "lint", "success", "1m", "2m"), task(101, "check", "running", "0s", "0s"), task(100, "check", "success", "-5m", "-1m"))
	setRun(f, forgetest.Run{ID: 50, CommitSHA: "a0", Event: "push", Status: "success", Created: at("-10m"), Stopped: at("-5m")})
	setRun(f, forgetest.Run{ID: 51, CommitSHA: "c62cd2d", Event: "pull_request", Status: "running", Created: at("-2s")})

	var boot []string
	polls(t, f, m, nil,
		func() {
			boot = f.Calls(http.MethodGet)
			if got := histograms(t, reader, "factory.ci.job.duration"); len(got) != 0 {
				t.Errorf("the first poll emitted jobs %v", got)
			}
			if got := histograms(t, reader, "factory.ci.run.duration"); len(got) != 0 {
				t.Errorf("the first poll emitted runs %v", got)
			}
			setTasks(f, task(103, "image-build", "running", "4m20s", "4m20s"), task(102, "lint", "success", "1m", "2m"),
				task(101, "check", "success", "0s", "4m18s"), task(100, "check", "success", "-5m", "-1m"))
			setRun(f, forgetest.Run{ID: 51, CommitSHA: "c62cd2d", Event: "pull_request", Status: "success", Created: at("-2s"), Stopped: at("5m13s")})
			setRun(f, forgetest.Run{ID: 52, CommitSHA: "9f1e0c3", Event: "push", Status: "running", Created: at("5m39s")})
		},
		func() {
			setTasks(f, task(103, "image-build", "success", "4m20s", "5m13s"), task(102, "lint", "success", "1m", "2m"),
				task(101, "check", "success", "0s", "4m18s"), task(100, "check", "success", "-5m", "-1m"))
			setRun(f, forgetest.Run{ID: 52, CommitSHA: "9f1e0c3", Event: "push", Status: "failure", Created: at("5m39s"), Stopped: at("9m40s")})
		},
		func() {})

	if want := []string{"GET /api/v1/repos/sf/code/actions/tasks token " + ciToken, "GET /api/v1/repos/sf/code/actions/runs token " + ciToken}; !slices.Equal(boot, want) {
		t.Fatalf("the first poll read %q; want the newest page of each, %q", boot, want)
	}
	jobs := histograms(t, reader, "factory.ci.job.duration")
	if want := map[string]point{
		"event=pull_request,job=check,status=success":       {1, 258},
		"event=pull_request,job=image-build,status=success": {1, 53},
	}; !maps.Equal(jobs, want) {
		t.Fatalf("job durations %v; want %v", jobs, want)
	}
	runs := histograms(t, reader, "factory.ci.run.duration")
	if want := map[string]point{
		"event=pull_request,status=success": {1, 315},
		"event=push,status=failure":         {1, 241},
	}; !maps.Equal(runs, want) {
		t.Fatalf("run durations %v; want %v", runs, want)
	}
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/actions/tasks") && r.Query.Get("limit") != "50" || strings.HasSuffix(r.Path, "/actions/runs") && r.Query.Get("limit") != "20" {
			t.Fatalf("%s: want tasks read 50 and runs 20 a page", r)
		}
	}
}

// Each finished run appends one ci_runs row, pushed at its creation and
// lasting to its last job's finish. A run without a commit, and a later
// run of a commit already recorded, add none.
func TestAFinishedRunIsRecordedOncePerCommit(t *testing.T) {
	m, _ := meters(t)
	s := pgStore(t)
	f := actionsForge(t)
	setRun(f, forgetest.Run{ID: 50, CommitSHA: "a0", Event: "push", Status: "success", Created: at("-10m"), Stopped: at("-5m")})
	polls(t, f, m, s,
		func() {
			setRun(f, forgetest.Run{ID: 51, CommitSHA: "c62cd2d", Event: "pull_request", Status: "success", Created: at("-2s"), Stopped: at("5m13s")})
		},
		func() {
			setRun(f, forgetest.Run{ID: 52, CommitSHA: "9f1e0c3", Event: "push", Status: "failure", Created: at("5m39s"), Stopped: at("9m40s")})
			setRun(f, forgetest.Run{ID: 53, Event: "push", Status: "success", Created: at("6m"), Stopped: at("7m")})
		},
		func() {
			setRun(f, forgetest.Run{ID: 54, CommitSHA: "c62cd2d", Event: "pull_request", Status: "success", Created: at("20m"), Stopped: at("21m")})
		})
	rows, err := s.DB().QueryContext(context.Background(), `SELECT repository, commit, pushed_at, duration_ms FROM ci_runs ORDER BY pushed_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	type row struct {
		repo, commit string
		pushed       time.Time
		ms           int64
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.repo, &r.commit, &r.pushed, &r.ms); err != nil {
			t.Fatal(err)
		}
		r.pushed = r.pushed.UTC()
		got = append(got, r)
	}
	want := []row{{codeRepo, "c62cd2d", at("-2s"), 315000}, {codeRepo, "9f1e0c3", at("5m39s"), 241000}}
	if !slices.Equal(got, want) {
		t.Fatalf("ci_runs %v; want %v", got, want)
	}
}
