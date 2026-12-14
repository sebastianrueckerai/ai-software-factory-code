package upkeep_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const (
	bumpProject = "ai-software-factory-code"
	bumpRepo    = "sf/ai-software-factory-code"
	bumpUpdate  = "list: [upstream-bump, list]\napply: [upstream-bump, apply]\negress: [proxy.golang.org]\npins: [upstream-files.txt]\n"
)

// bumpDue is a Wednesday morning, far from the weekly routine's own slot.
var bumpDue = time.Date(2026, 3, 11, 9, 0, 0, 0, time.UTC)

// bumpUpdated is what a fake update pod hands back.
type bumpUpdated struct {
	units    []factoryd.Move
	packages map[string][]factoryd.ScanPackage
	text     string
	files    map[string]string
	gone     []string
}

type bumpLeases struct{}

func (bumpLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (bumpLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

type bumpKV map[string]string

func (k bumpKV) KV(context.Context, string) (map[string]string, error) { return k, nil }

// bumpWorkflows records the cards whose workflows start.
type bumpWorkflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
	runs    []factoryd.RoutineRunInput
}

func (w *bumpWorkflows) StartRoutineRun(_ context.Context, in factoryd.RoutineRunInput) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.runs = append(w.runs, in)
	return nil
}

func (w *bumpWorkflows) routineRuns() []factoryd.RoutineRunInput {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.runs)
}

func (w *bumpWorkflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

// bumpRig is the code project on a fake Forgejo with its weekly bump, a
// Postgres store, and a cluster whose pods the test answers.
type bumpRig struct {
	t      *testing.T
	store  *factoryd.PGStore
	fj     *forgetest.Forgejo
	kube   *kubetest.Server
	runner *factoryd.Runner
	wf     *bumpWorkflows

	mu sync.Mutex
	// results answer the update pods in turn, the last again.
	results []bumpUpdated
	// copyLogs answer the copy pods in turn, the last again; copyExit is their exit.
	copyLogs []string
	copyExit int32
	// pod, when set, answers every pod in place of the above.
	pod func(kind string, secret map[string]string) (string, int32)
	// events is the order of pod runs and store reads: "update pod",
	// "copy pod", "scan pod", "database pod" and "HEAD <path>".
	events []string
	// updates and copies are the secrets the update and copy pods held.
	updates, copies []map[string]string
	// pullsAtRead says for each read of the store whether the code
	// repository held a pull request then.
	pullsAtRead []bool
}

func newBumpRig(t *testing.T, results ...bumpUpdated) *bumpRig {
	t.Helper()
	return newBumpRigOn(t, bumpMain(), results...)
}

// bumpMain is the code repository's main: the update's file and the files
// its copy reads, each holding its own name.
func bumpMain() map[string]string {
	files := map[string]string{policy.UpdatePath: bumpUpdate}
	for _, p := range bumpMainFiles() {
		files[p] = "main's " + p + "\n"
	}
	return files
}

func newBumpRigOn(t *testing.T, files map[string]string, results ...bumpUpdated) *bumpRig {
	t.Helper()
	return newBumpRigTree(t, files, nil, results...)
}

// newBumpRigTree is newBumpRigOn over the policy tree that tweak changes.
func newBumpRigTree(t *testing.T, files map[string]string, tweak func(*policy.Tree), results ...bumpUpdated) *bumpRig {
	t.Helper()
	ctx := context.Background()
	b := &bumpRig{t: t, results: results, wf: &bumpWorkflows{}}
	b.fj = forgetest.New(t)
	repo := b.fj.AddRepo(bumpRepo, files)
	repo.Labels = append(repo.Labels, forgetest.Label{ID: 1, Name: "routine"}, forgetest.Label{ID: 2, Name: "state/queued"})
	b.fj.Grant(bumpRepo, b.fj.BotUser, "write")
	b.fj.AddOrg("upstream", b.fj.AdminUser)
	b.fj.HoldDownloads("upstream")
	b.fj.Before("/api/packages/upstream/", b.storeRead)
	b.kube = kubetest.New(t)
	old := kube.SaDirForTest(b.kube.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", b.kube.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", b.kube.Port)
	kube, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	b.store, err = factoryd.OpenStore(ctx, schematest.DSN(t, "bump"))
	if err != nil {
		t.Fatal(err)
	}
	bumpReset(t, b.store)
	t.Cleanup(func() { b.store.Close() })
	tree := bumpTree(t)
	if tweak != nil {
		tweak(&tree)
	}
	if _, _, err := b.store.RecordPolicy(ctx, "c1", tree); err != nil {
		t.Fatal(err)
	}
	fg := &forge.Forgejo{BaseURL: b.fj.URL, PublicURL: "https://git.example", BotUser: b.fj.BotUser, BotPassword: b.fj.BotPassword}
	version := func() policy.Version {
		v, _, err := b.store.CurrentPolicy(context.Background())
		if err != nil {
			t.Error(err)
		}
		return v
	}
	objs := objectstest.New(t)
	mem := &objects.S3{Endpoint: objs.URL, Region: objs.Region, Bucket: objs.Bucket, AccessKey: objs.AccessKey, SecretKey: objs.SecretKey}
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:" + strings.Repeat("c", 64),
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               bumpLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               version,
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) {
			return version(), true, nil
		},
		Workflows:   b.wf,
		Timeline:    &factoryd.Timeline{Objects: mem, Store: b.store, Events: b.store},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
	b.runner, err = factoryd.NewRunner(cfg, b.store, kube, fg, nil, mem, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	b.runner.Routines = b.store
	b.runner.Upstream = &factoryd.UpstreamPod{
		Kube: kube, Forgejo: fg, OpenBao: bumpKV{"username": b.fj.AdminUser, "password": b.fj.AdminPassword},
		Namespace: "factory", RunnerImage: "reg/ci-runner@sha256:" + strings.Repeat("d", 64), StoreHost: "store.test", Poll: time.Millisecond,
	}
	b.answerPods()
	return b
}

// bumpTree is the policy package's fixture tree.
func bumpTree(t *testing.T) policy.Tree {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// bumpMainFiles are the files of the code repository's main that the update's copy reads.
func bumpMainFiles() []string {
	return []string{"upstream-files.txt", "upstream-images.txt", "go.mod", "go.sum", "opencode-plugin/package.json", "opencode-plugin/package-lock.json", "scripts/upstream-copy", "scripts/upstream-files"}
}

// storeRead notes a read of the store and whether the code repository held a
// pull request then.
func (b *bumpRig) storeRead(int) {
	open := b.fj.Issue(bumpRepo, 1) != nil
	b.mu.Lock()
	defer b.mu.Unlock()
	reqs := b.fj.Requests()
	b.events = append(b.events, reqs[len(reqs)-1].Method+" "+reqs[len(reqs)-1].Path)
	b.pullsAtRead = append(b.pullsAtRead, open)
}

// answer is the log and the exit of a pod of kind that held secret.
func (b *bumpRig) answer(kind string, secret map[string]string) (string, int32) {
	b.mu.Lock()
	b.events = append(b.events, kind)
	if b.pod != nil {
		fn := b.pod
		b.mu.Unlock()
		return fn(kind, secret)
	}
	defer b.mu.Unlock()
	switch kind {
	case "update pod":
		b.updates = append(b.updates, secret)
		r := b.results[0]
		if len(b.results) > 1 {
			b.results = b.results[1:]
		}
		return bumpUpdateLog(b.t, r), 0
	case "copy pod":
		b.copies = append(b.copies, secret)
		if len(b.copyLogs) == 0 {
			return "", b.copyExit
		}
		log := b.copyLogs[0]
		if len(b.copyLogs) > 1 {
			b.copyLogs = b.copyLogs[1:]
		}
		return log, b.copyExit
	}
	return "", 0
}

// answerPods ends each pod the runner creates, with the phase and log that
// answer gives for the pod's secret.
func (b *bumpRig) answerPods() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		seen := 0
		secrets := map[string]map[string]string{}
		for ctx.Err() == nil {
			reqs := b.kube.Requests()
			for ; seen < len(reqs); seen++ {
				r := reqs[seen]
				if r.Method != http.MethodPost {
					continue
				}
				if ns, ok := strings.CutSuffix(strings.TrimPrefix(r.Path, "/api/v1/namespaces/"), "/secrets"); ok && ns != r.Path {
					var o struct {
						StringData map[string]string `json:"stringData"`
					}
					if json.Unmarshal(r.Body, &o) == nil {
						secrets[ns] = o.StringData
					}
				}
				if ns, ok := strings.CutSuffix(strings.TrimPrefix(r.Path, "/api/v1/namespaces/"), "/pods"); ok && ns != r.Path {
					b.endPod(ns, r.Body, secrets[ns])
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Millisecond):
			}
		}
	}()
	b.t.Cleanup(func() { cancel(); <-done })
}

func (b *bumpRig) endPod(ns string, body []byte, secret map[string]string) {
	var o struct {
		Metadata struct{ Name string } `json:"metadata"`
	}
	if err := json.Unmarshal(body, &o); err != nil {
		b.t.Error(err)
		return
	}
	kind := "copy pod"
	switch {
	case secret["list"] != "":
		kind = "update pod"
	case secret["held"] != "":
		kind = "scan pod"
	case secret["ecosystems"] != "":
		kind = "database pod"
	}
	log, exit := b.answer(kind, secret)
	phase := "Succeeded"
	if exit != 0 {
		phase = "Failed"
	}
	path := "/api/v1/namespaces/" + ns + "/pods/" + o.Metadata.Name
	b.kube.SetLog(path, log)
	b.kube.Put(path, `{"status":{"phase":"`+phase+`","containerStatuses":[{"state":{"terminated":{"exitCode":`+strconv.Itoa(int(exit))+`}}}]}}`)
}

// run is the weekly bump's run at due.
func (b *bumpRig) run() (factoryd.RoutineRunResult, error) {
	return b.runAt(bumpDue)
}

func (b *bumpRig) runAt(due time.Time) (factoryd.RoutineRunResult, error) {
	return b.runner.RoutineRun(b.t.Context(), factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: due})
}

func bumpUpdateLog(t *testing.T, u bumpUpdated) string {
	t.Helper()
	var units strings.Builder
	for _, m := range u.units {
		line := map[string]any{"name": m.Group, "from": m.From, "to": m.To}
		if p := u.packages[m.Group]; p != nil {
			line["packages"] = p
		}
		b, _ := json.Marshal(line)
		units.Write(append(b, '\n'))
	}
	entries := map[string]string{"./units": units.String(), "./text": u.text, "./changed": "", "./gone": strings.Join(u.gone, "\x00")}
	for _, p := range slices.Sorted(maps.Keys(u.files)) {
		entries["./changed"] += p + "\x00"
		entries["./files/"+p] = u.files[p]
	}
	return "go: downloading example.com/m v1.2.3\nupdate: result\n" + bumpTarB64(t, entries) + "update: end\n"
}

// bumpTarB64 is files as a pod prints its result: a gzipped tar in base64
// lines of 76.
func bumpTarB64(t *testing.T, files map[string]string) string {
	t.Helper()
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	s := base64.StdEncoding.EncodeToString(z.Bytes())
	var out strings.Builder
	for len(s) > 76 {
		out.WriteString(s[:76] + "\n")
		s = s[76:]
	}
	return out.String() + s + "\n"
}

func bumpReset(t *testing.T, s *factoryd.PGStore) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE tasks, cases, case_steps, case_signals, events, intake_events, ledger, alerts, policy_versions,
		policy_activations, chat_tokens, chat_messages, chat_conversations, holds, cap_resets, task_deps, routine_runs, routine_state, bump_drops RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
}

const (
	bumpFork = "factory-agent/ai-software-factory-code"
)

// bumpCards are the code project's cards in the store.
func bumpCards(t *testing.T, b *bumpRig) []kernel.Task {
	t.Helper()
	cards, err := b.store.ProjectTasks(t.Context(), bumpRepo)
	if err != nil {
		t.Fatal(err)
	}
	return cards
}

// bumpOnlyCard is the one card of the code project.
func bumpOnlyCard(t *testing.T, b *bumpRig) kernel.Task {
	t.Helper()
	cards := bumpCards(t, b)
	if len(cards) != 1 {
		t.Fatalf("%d cards, want one", len(cards))
	}
	return cards[0]
}

// bumpPull is pull request n of the code repository.
func bumpPull(t *testing.T, b *bumpRig, n int64) *forgetest.Issue {
	t.Helper()
	pr := b.fj.Issue(bumpRepo, n)
	if pr == nil || pr.Pull == nil {
		t.Fatalf("no pull request #%d", n)
	}
	return pr
}

// bumpRuns are the weekly bump's runs in the store, newest first.
func bumpRuns(t *testing.T, b *bumpRig) []factoryd.RoutineRun {
	t.Helper()
	runs, err := b.store.RoutineRuns(t.Context(), bumpProject, "weekly-bump", 10)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// bumpTerminal says err is one the run does not retry.
func bumpTerminal(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.NonRetryable()
}

// bumpField is key of each of secrets.
func bumpField(secrets []map[string]string, key string) []string {
	var out []string
	for _, s := range secrets {
		out = append(out, s[key])
	}
	return out
}

// runInActivity runs the weekly bump's run at due as the activity RoutineRun,
// which the runner's waits need.
func (b *bumpRig) runInActivity(due time.Time) (factoryd.RoutineRunResult, error) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestActivityEnvironment()
	env.RegisterActivityWithOptions(b.runner.RoutineRun, activity.RegisterOptions{Name: factoryd.ActivityRoutineRun})
	val, err := env.ExecuteActivity(factoryd.ActivityRoutineRun, factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: due})
	var res factoryd.RoutineRunResult
	if err == nil {
		err = val.Get(&res)
	}
	return res, err
}

// bumpEvents are the events of kind on card id.
func bumpEvents(t *testing.T, b *bumpRig, id, kind string) []kernel.Event {
	t.Helper()
	events, err := b.store.TaskEventsOfKind(t.Context(), id, kind, 20)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// bumpSetCard puts card id in status with spent EUR settled on its ledger, which only grows.
func bumpSetCard(t *testing.T, b *bumpRig, id, status string, spent float64) {
	t.Helper()
	if err := bumpSetCardErr(t.Context(), b, id, status, spent); err != nil {
		t.Fatal(err)
	}
}

func bumpSetCardErr(ctx context.Context, b *bumpRig, id, status string, spent float64) error {
	db := b.store.DB()
	var have float64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE task_id = $1`, id).Scan(&have); err != nil {
		return err
	}
	if spent < have {
		return fmt.Errorf("card %s has settled %v, more than %v: the ledger only grows", id, have, spent)
	}
	if spent > have {
		if _, err := db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur) VALUES ($1, 'model', 'small', $2)`, id, spent-have); err != nil {
			return err
		}
	}
	_, err := db.ExecContext(ctx, `UPDATE tasks SET status = $2, finished_at = CASE WHEN $3 THEN now() END, spent_eur = (SELECT COALESCE(sum(eur), 0) FROM ledger WHERE task_id = $1) WHERE id = $1`,
		id, status, kernel.Final(status))
	return err
}
