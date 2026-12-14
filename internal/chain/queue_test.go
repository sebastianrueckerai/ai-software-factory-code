package chain_test

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func waiting(id int64, name string) forge.CIJob {
	return forge.CIJob{ID: id, Name: name, Status: "waiting"}
}

func taken(id int64, name string, taskID int64) forge.CIJob {
	return forge.CIJob{ID: id, Name: name, Status: "running", TaskID: taskID}
}

// A job's queue time runs from the first poll that sees it waiting to the
// first that sees it taken; it is kept by the job's task. A job that
// vanishes while waiting is dropped unmeasured.
func TestAJobsQueueRunsFromWaitingToTaken(t *testing.T) {
	m, reader := meters(t)
	synctest.Test(t, func(t *testing.T) {
		q := factoryd.NewCIQueue(m)
		ctx := context.Background()
		q.Observe(ctx, "pr-untrusted", []forge.CIJob{waiting(7, "check"), waiting(8, "job-env-audit"), waiting(9, "image-build")})
		time.Sleep(10 * time.Second)
		q.Observe(ctx, "pr-untrusted", []forge.CIJob{waiting(7, "check"), taken(8, "job-env-audit", 208)})
		time.Sleep(10 * time.Second)
		q.Observe(ctx, "pr-untrusted", []forge.CIJob{taken(7, "check", 207), taken(8, "job-env-audit", 208)})
		time.Sleep(10 * time.Second)
		q.Observe(ctx, "pr-untrusted", []forge.CIJob{taken(7, "check", 207)})

		if got, want := histograms(t, reader, "factory.ci.job.queue"), map[string]point{
			"job=job-env-audit,label=pr-untrusted": {1, 10},
			"job=check,label=pr-untrusted":         {1, 20},
		}; !maps.Equal(got, want) {
			t.Fatalf("queue %v; want %v", got, want)
		}
		if s, ok := q.Seconds(207); !ok || s != 20 {
			t.Fatalf("task 207 queued %v, %v; want 20 s", s, ok)
		}
		if s, ok := q.Seconds(208); !ok || s != 10 {
			t.Fatalf("task 208 queued %v, %v; want 10 s", s, ok)
		}
		if _, ok := q.Seconds(209); ok {
			t.Fatal("an unknown task has a queue time")
		}
		if got := sums(t, reader, "factory.ci.job.queue.unmeasured"); len(got) != 0 {
			t.Fatalf("measured jobs counted unmeasured: %v", got)
		}
	})
}

// A job already taken when first seen counts unmeasured, once; at a
// label's first poll nothing counts, and each label starts on its own.
func TestAJobTakenBeforeItWasSeenCountsUnmeasuredOnce(t *testing.T) {
	m, reader := meters(t)
	q := factoryd.NewCIQueue(m)
	ctx := context.Background()
	q.Observe(ctx, "ubuntu-latest", []forge.CIJob{taken(1, "check", 11)})
	for range 2 {
		q.Observe(ctx, "ubuntu-latest", []forge.CIJob{taken(1, "check", 11), taken(2, "image", 12)})
	}
	q.Observe(ctx, "pr-untrusted", []forge.CIJob{taken(3, "check", 13)})
	// a job that leaves the list and comes back is seen anew
	q.Observe(ctx, "ubuntu-latest", []forge.CIJob{taken(2, "image", 12)})
	q.Observe(ctx, "ubuntu-latest", []forge.CIJob{taken(1, "check", 11), taken(2, "image", 12)})
	if got, want := sums(t, reader, "factory.ci.job.queue.unmeasured"), map[string]int64{
		"job=image,label=ubuntu-latest": 1,
		"job=check,label=ubuntu-latest": 1,
	}; !maps.Equal(got, want) {
		t.Fatalf("unmeasured %v; want %v", got, want)
	}
	if got := histograms(t, reader, "factory.ci.job.queue"); len(got) != 0 {
		t.Fatalf("queue %v; want none measured", got)
	}
}

// The waiting jobs read longest waiting first, a tie by name.
func TestTheWaitingJobsReadLongestWaitingFirst(t *testing.T) {
	m, _ := meters(t)
	synctest.Test(t, func(t *testing.T) {
		q := factoryd.NewCIQueue(m)
		ctx := context.Background()
		if got := q.Waiting(); got == nil || len(got) != 0 {
			t.Fatalf("Waiting of no jobs = %#v; want an empty list", got)
		}
		q.Observe(ctx, "a", []forge.CIJob{waiting(1, "lint")})
		time.Sleep(5 * time.Second)
		q.Observe(ctx, "b", []forge.CIJob{waiting(2, "check"), waiting(3, "build")})
		time.Sleep(7 * time.Second)
		want := []factoryd.QueuedJob{{Label: "a", Job: "lint", WaitingS: 12}, {Label: "b", Job: "build", WaitingS: 7}, {Label: "b", Job: "check", WaitingS: 7}}
		if got := q.Waiting(); !slices.Equal(got, want) {
			t.Fatalf("Waiting = %v; want %v", got, want)
		}
	})
}

// A measured queue time is kept for a day after it was measured.
func TestAQueueTimeIsKeptForADay(t *testing.T) {
	m, _ := meters(t)
	synctest.Test(t, func(t *testing.T) {
		q := factoryd.NewCIQueue(m)
		ctx := context.Background()
		q.Observe(ctx, "l", []forge.CIJob{waiting(1, "check")})
		time.Sleep(3 * time.Second)
		q.Observe(ctx, "l", []forge.CIJob{taken(1, "check", 11)})
		time.Sleep(24 * time.Hour)
		q.Observe(ctx, "l", nil)
		if s, ok := q.Seconds(11); !ok || s != 3 {
			t.Fatalf("task 11 a day on: %v, %v; want 3 s", s, ok)
		}
		time.Sleep(time.Second)
		q.Observe(ctx, "l", nil)
		if _, ok := q.Seconds(11); ok {
			t.Fatal("task 11 kept its queue time past a day")
		}
	})
}

// The jobs of a head are its finished tasks, oldest first, with the run
// time and, where measured, the queue time; the search reads newest
// pages until a page adds none of the head's, three at most.
func TestTheJobsOfAHeadListNameQueueAndRun(t *testing.T) {
	m, _ := meters(t)
	f := actionsForge(t)
	const head = "c62cd2d"
	var tasks []forgetest.Task
	other := func(id int64) forgetest.Task {
		return forgetest.Task{ID: id, Name: "other", HeadSHA: "e5", Status: "success"}
	}
	for id := int64(260); id > 214; id-- {
		tasks = append(tasks, other(id))
	}
	tasks = append(tasks, // the end of page 1
		task(214, "image-build", "success", "4m20s", "5m13s"),
		task(213, "deploy", "running", "5m", "5m"),
		task(212, "job-env-audit", "success", "0s", "2m26s"),
		task(207, "check", "success", "0s", "4m18s"))
	for id := int64(206); id > 156; id-- { // page 2: none of the head's, ends the search
		tasks = append(tasks, other(id))
	}
	tasks = append(tasks, task(110, "check", "success", "-1h", "-50m")) // page 3: never read
	setTasks(f, tasks...)

	q := factoryd.NewCIQueue(m)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		q.Observe(ctx, "l", nil)
		q.Observe(ctx, "l", []forge.CIJob{waiting(1, "check")})
		time.Sleep(30 * time.Second)
		q.Observe(ctx, "l", []forge.CIJob{taken(1, "check", 207)})
	})
	c := &forge.Forgejo{BaseURL: f.URL}
	jobs, err := factoryd.CIJobsOf(context.Background(), c, ciToken, "sf", "code", head, q)
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"name": "check", "status": "success", "queue_s": 30.0, "run_s": 258.0},
		{"name": "job-env-audit", "status": "success", "run_s": 146.0},
		{"name": "image-build", "status": "success", "run_s": 53.0},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("CIJobsOf = %v; want %v", jobs, want)
	}
	var pages []string
	for _, r := range f.Requests() {
		pages = append(pages, r.Query.Get("page"))
	}
	if !slices.Equal(pages, []string{"1", "2"}) {
		t.Fatalf("read pages %v; want 1 and 2", pages)
	}

	// a head whose jobs fill every page is read three pages deep
	var many []forgetest.Task
	for id := int64(200); id > 0; id-- {
		many = append(many, task(id, "check", "success", "0s", "1s"))
	}
	setTasks(f, many...)
	if jobs, err := factoryd.CIJobsOf(context.Background(), c, ciToken, "sf", "code", head, q); err != nil || len(jobs) != 150 {
		t.Fatalf("CIJobsOf of a head on every page = %d jobs, %v; want the 150 of three pages", len(jobs), err)
	}
}

// A head without finished jobs lists none once the tasks run out, and a
// failing read fails.
func TestTheJobsOfAHeadEndWithTheTasksOrFail(t *testing.T) {
	m, _ := meters(t)
	f := actionsForge(t)
	setTasks(f, task(1, "check", "running", "0s", "0s"))
	c := &forge.Forgejo{BaseURL: f.URL}
	jobs, err := factoryd.CIJobsOf(context.Background(), c, ciToken, "sf", "code", "c62cd2d", factoryd.NewCIQueue(m))
	if err != nil || jobs == nil || len(jobs) != 0 {
		t.Fatalf("CIJobsOf = %#v, %v; want an empty list", jobs, err)
	}
	if _, err := factoryd.CIJobsOf(context.Background(), c, "wrong", "sf", "code", "c62cd2d", factoryd.NewCIQueue(m)); err == nil {
		t.Fatal("CIJobsOf with a token the forge refuses succeeded")
	}
}
