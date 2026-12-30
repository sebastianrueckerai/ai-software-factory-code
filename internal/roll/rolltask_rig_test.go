package roll_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"log"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const (
	rtCode     = "sf/ai-software-factory-code"
	rtRegistry = "git.aisoftwarefactory.world/sf/"
)

var rtImages = []string{"factory-gateway", "opencode-worker", "sandbox-base", "ci-runner", "fake-provider", "gate"}

// rtPlatform is the platform manifest digest of build n of image img.
func rtPlatform(img string, n int) string {
	return registrytest.Digest(fmt.Sprintf(`{"img":%q,"build":%d}`, img, n))
}

// rtIndex is an index as main CI pushes it: the image of platform and an
// attestation that differs per push.
func rtIndex(platform, attestation string) string {
	return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + registrytest.Digest(attestation) + `","platform":{"architecture":"unknown","os":"unknown"},` +
		`"annotations":{"vnd.docker.reference.type":"attestation-manifest"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + platform + `","platform":{"architecture":"amd64","os":"linux"}}]}`
}

// rtBuild is one push of an image: its platform build n, attested as att.
type rtBuild struct {
	n   int
	att string
}

func (b rtBuild) index(img string) string  { return rtIndex(rtPlatform(img, b.n), b.att) }
func (b rtBuild) digest(img string) string { return registrytest.Digest(b.index(img)) }

// rtPins are the build of each image main's manifests pin.
type rtPins map[string]rtBuild

func rtOld() rtPins {
	p := rtPins{}
	for _, img := range rtImages {
		p[img] = rtBuild{n: 0, att: "att-0"}
	}
	return p
}

// with is p with the images given at build n, attested as att.
func (p rtPins) with(n int, att string, imgs ...string) rtPins {
	out := maps.Clone(p)
	for _, img := range imgs {
		out[img] = rtBuild{n: n, att: att}
	}
	return out
}

// rtManifests renders the four manifests of the code repository, pinning
// pins and naming commit as factoryd's FACTORY_COMMIT.
func rtManifests(pins rtPins, commit string) map[string]string {
	ref := func(img string) string { return rtRegistry + img + "@" + pins[img].digest(img) }
	return map[string]string{
		"k8s/factoryd.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: factoryd
spec:
  template:
    spec:
      containers:
      - name: factoryd
        image: ` + ref("factory-gateway") + `
        env:
        - name: FACTORY_COMMIT
          value: "` + commit + `"
        - name: CI_RUNNER_IMAGE
          value: ` + ref("ci-runner") + `
        - name: WORKER_IMAGE
          value: ` + ref("opencode-worker") + `
        - name: SANDBOX_BASE_IMAGE
          value: ` + ref("sandbox-base") + `
        - name: GATE_IMAGE
          value: ` + ref("gate") + `
`,
		"k8s/deployment.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: factory-gateway
spec:
  template:
    spec:
      containers:
      - name: gateway
        image: ` + ref("factory-gateway") + `
`,
		"k8s/fake-provider.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: fake-provider}
spec:
  template:
    spec:
      containers:
      - name: fake-provider
        image: ` + ref("fake-provider") + `
`,
		"k8s/gate-factory.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: gate, namespace: factory-agents-gate-factory}
spec:
  template:
    spec:
      containers:
      - name: gate
        image: ` + ref("gate") + `
`,
	}
}

// rtStore is the real store, with the roller's polls counted: the poll
// after the one the test asked for cancels the roller's context.
type rtStore struct {
	*factoryd.PGStore
	mu     sync.Mutex
	polls  int
	limit  int
	cancel context.CancelFunc
}

func (s *rtStore) SettleRollRequests(ctx context.Context) ([]factoryd.RollRequest, error) {
	s.mu.Lock()
	s.polls++
	over := s.polls > s.limit
	s.mu.Unlock()
	if over {
		s.cancel()
		return nil, context.Canceled
	}
	return s.PGStore.SettleRollRequests(ctx)
}

// rtWorkflows records the starts and signals of the workflows.
type rtWorkflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
	signals []string
}

func (w *rtWorkflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *rtWorkflows) Signal(_ context.Context, id, name string, sig activityio.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signals = append(w.signals, fmt.Sprintf("%s %s %s", id, name, sig.Body))
	return nil
}

func (w *rtWorkflows) Terminate(context.Context, string, string, string) error { return nil }

// rtWorld is the roller's world: main of the code repository with its
// history and runs on a fake Forgejo, the registry of main CI's images, the
// cluster's API, the real store and the roller over them.
type rtWorld struct {
	t      *testing.T
	f      *forgetest.Forgejo
	fj     *forge.Forgejo
	reg    *registrytest.Registry
	key    *ecdsa.PrivateKey
	kube   *kubetest.Server
	kubeC  *kube.InClusterKube
	store  *rtStore
	wf     *rtWorkflows
	roller *roll.Roller
	logs   *strings.Builder
	// c0 is the commit factoryd's manifest names
	c0   string
	pins rtPins
	run  int64
	// oldKey is a second key that the roller accepts, keyErr what the read of
	// the keys fails with
	oldKey *ecdsa.PrivateKey
	keyErr error
}

func newRtWorld(t *testing.T) *rtWorld {
	t.Helper()
	ctx := context.Background()
	pg := factorydtest.Store(t, "roll")
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := pg.RecordPolicy(ctx, "rt-roll", tree); err != nil {
		t.Fatal(err)
	}

	w := &rtWorld{t: t, f: forgetest.New(t), pins: rtOld(), logs: &strings.Builder{}}
	w.f.AddUser("factory-projects", "pw")
	w.f.AddToken("projects-tok", "factory-projects")
	w.f.AddRepo(rtCode, map[string]string{"README.md": "hi\n", "main.go": "package main\n"})
	w.f.Grant(rtCode, w.f.BotUser, "write")
	w.f.Grant(rtCode, "factory-projects", "write")
	w.c0 = w.f.Branch(rtCode, "main")
	w.f.Commit(rtCode, "main", "roll c0: pins\n\nMain CI's push run 1 published", rtManifests(w.pins, w.c0))
	w.fj = &forge.Forgejo{BaseURL: w.f.URL, PublicURL: "https://git.example", BotUser: w.f.BotUser, BotPassword: w.f.BotPassword, ProjectsToken: "projects-tok",
		Seeded: map[string]string{policy.SecretCIRegistrar: "projects-tok", policy.SecretMerge: "projects-tok", policy.SecretGate: "projects-tok", policy.SecretChat: "projects-tok"}}

	w.reg = registrytest.New(t)
	var err2 error
	if w.key, err2 = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err2 != nil {
		t.Fatal(err2)
	}
	if w.oldKey, err2 = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err2 != nil {
		t.Fatal(err2)
	}
	w.publish("pinned", w.pins, rtImages...)
	w.kube = kubetest.New(t)
	old := kube.SaDirForTest(w.kube.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", w.kube.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", w.kube.Port)
	kube, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}

	w.kubeC = kube
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, Store: pg, Events: pg}
	w.wf = &rtWorkflows{}
	w.store = &rtStore{PGStore: pg}
	own, _ := kernel.SplitRepo(rtCode)
	w.roller = &roll.Roller{
		Forgejo: w.fj, Store: w.store, Workflows: w.wf, Timeline: tl, Repo: own, Token: "projects-tok",
		Registry: &registry.Registry{BaseURL: w.reg.URL, User: w.reg.User, Password: w.reg.Password},
		SigningKeys: func(context.Context) ([]*ecdsa.PublicKey, error) {
			return []*ecdsa.PublicKey{&w.oldKey.PublicKey, &w.key.PublicKey}, w.keyErr
		},
		Flux: kube, Kube: kube, Namespace: "factory",
		Budget: func() policy.Budget { return policy.Budget{TaskDefaultEUR: 5} }, Poll: time.Nanosecond,
		LinkHosts: func() []string { return nil },
	}
	oldLog := log.Writer()
	log.SetOutput(w.logs)
	t.Cleanup(func() { log.SetOutput(oldLog) })
	return w
}

// publish pushes the builds of imgs under tag, signed, as main CI does; an
// image never signed is pushed with sign false by publishUnsigned.
func (w *rtWorld) publish(tag string, pins rtPins, imgs ...string) {
	w.t.Helper()
	for _, img := range imgs {
		w.pushImage(tag, img, pins[img])
		w.reg.Sign(w.key, "sf/"+img, pins[img].digest(img))
	}
}

func (w *rtWorld) pushImage(tag, img string, b rtBuild) {
	w.reg.PutManifest("sf/"+img, tag, b.index(img))
	w.reg.PutManifest("sf/"+img, b.digest(img), b.index(img))
}

var rtGreen = []string{"ci / image (push)", "ci / image-sandbox (push)", "ci / image-runner (push)", "ci / image-fake-provider (push)", "ci / image-gate (push)"}

// push commits files on main as a merged change would and gives it a push
// run in status, its five image jobs green when green; it answers the
// commit.
func (w *rtWorld) push(message string, files map[string]string, status string, green bool) string {
	w.t.Helper()
	sha := w.f.Commit(rtCode, "main", message, files)
	w.run++
	w.f.AddRun(rtCode, forgetest.Run{ID: 50 + w.run, CommitSHA: sha, PrettyRef: "main", Event: "push", Status: status, Created: time.Now()})
	if green {
		for _, c := range rtGreen {
			w.f.AddStatus(rtCode, sha, c, "success")
		}
	}
	return sha
}

// publishCommit pushes every image of pins under the tag of sha's run, as
// main CI does for each push.
func (w *rtWorld) publishCommit(sha string, pins rtPins) {
	w.t.Helper()
	w.publish(textutil.ShortSHA(sha), pins, rtImages...)
}

// logged is what the roller logged.
func (w *rtWorld) logged() string { return w.logs.String() }

// polls runs the roller through n polls.
func (w *rtWorld) polls(n int) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.store.mu.Lock()
	w.store.polls, w.store.limit, w.store.cancel = 0, n, cancel
	w.store.mu.Unlock()
	w.roller.Run(ctx)
}

// rolls are the roll requests of the repository, from the store.
func (w *rtWorld) rolls() []factoryd.RollRequest {
	w.t.Helper()
	rows, err := w.store.DB().QueryContext(context.Background(), `SELECT sha FROM roll_requests ORDER BY run_id, sha`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []factoryd.RollRequest
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, factoryd.RollRequest{SHA: sha})
	}
	return out
}
