package upkeep_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const (
	imagelookUUIDA = "aaaaaaaa-1111-4111-8111-111111111111"
	imagelookUUIDB = "bbbbbbbb-2222-4222-8222-222222222222"
	imagelookUUIDC = "cccccccc-3333-4333-8333-333333333333"
	imagelookUUIDD = "dddddddd-4444-4444-8444-444444444444"
	imagelookGrey  = "a login form, the button grey"
	imagelookBot   = "factory-agent"
	imagelookToken = "msg-tok"
)

// imagelookPNG is a PNG header and some pixel bytes, which the sniffer reads as image/png.
var imagelookPNG = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{7}, 64)...)

// imagelookGIF is the same bytes under a GIF header.
var imagelookGIF = append([]byte("GIF89a"), imagelookPNG...)

type imagelookCall struct {
	Task, Alias, Thread, Ask, Type string
	Image                          []byte
}

// imagelookVision is the vision model behind factoryd's door.
type imagelookVision struct {
	mu    sync.Mutex
	calls []imagelookCall
	err   error
	empty bool
	text  string
	// hold, when set, keeps each call until it is closed
	hold chan struct{}
}

func (v *imagelookVision) Vision(_ context.Context, taskID, alias, thread, ask string, image []byte, contentType string) (string, error) {
	v.mu.Lock()
	v.calls = append(v.calls, imagelookCall{taskID, alias, thread, ask, contentType, image})
	hold := v.hold
	v.mu.Unlock()
	if hold != nil {
		<-hold
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.empty {
		return " ", v.err
	}
	return cmp.Or(v.text, imagelookGrey), v.err
}

func (v *imagelookVision) called() []imagelookCall {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]imagelookCall(nil), v.calls...)
}

func (v *imagelookVision) set(f func(*imagelookVision)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f(v)
}

// imagelookGateway is the gateway's label door: it answers every label with choice at p 0.97
// and keeps the requests.
type imagelookGateway struct {
	URL    string
	mu     sync.Mutex
	choice string
	asked  []gateway.LabelIn
}

func newImagelookGateway(t *testing.T) *imagelookGateway {
	g := &imagelookGateway{choice: "true"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in gateway.LabelIn
		if r.URL.Path != "/v1/tools/label" || json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		g.asked = append(g.asked, in)
		choice := g.choice
		g.mu.Unlock()
		json.NewEncoder(w).Encode(gateway.LabelOut{Choice: choice, P: 0.97})
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

func (g *imagelookGateway) questions() []gateway.LabelIn {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]gateway.LabelIn(nil), g.asked...)
}

// imagelookWorker is the session pod's worker: POST /image of a workspace file.
type imagelookWorker struct {
	Port int
	mu   sync.Mutex
	in   []string
}

func newImagelookWorker(t *testing.T) *imagelookWorker {
	w := &imagelookWorker{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		w.in = append(w.in, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		w.mu.Unlock()
		var in struct{ Path string }
		json.Unmarshal(b, &in)
		switch in.Path {
		case "shots/home.png":
			rw.Write(imagelookPNG)
		case "shots/huge.png":
			rw.Write(bytes.Repeat([]byte{1}, policy.MaxLookBytes+1))
		case "shots/notes.txt":
			io.WriteString(rw, "just words")
		case "/etc/hostname":
			http.Error(rw, "/etc/hostname is outside the workspace", http.StatusForbidden)
		case "shots/denied.png":
			http.Error(rw, "bad token", http.StatusUnauthorized)
		case "shots/broken.png":
			http.Error(rw, "disk gone", http.StatusInternalServerError)
		case "old.png":
			http.NotFound(rw, r)
		default:
			http.Error(rw, "no file "+in.Path+" in the workspace", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	w.Port, _ = strconv.Atoi(port)
	return w
}

func (w *imagelookWorker) received() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.in...)
}

type imagelookNoWorkflows struct{ factoryd.Workflows }

type imagelookLeases struct{}

func (imagelookLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (imagelookLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// imagelookHeld is an object store whose first read waits until hold closes, telling entered first.
type imagelookHeld struct {
	objects.ObjectStore
	skip    int
	armed   bool
	mu      sync.Mutex
	entered chan struct{}
	hold    chan struct{}
}

// arm holds the Get after skip others.
func (h *imagelookHeld) arm(skip int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.armed, h.skip = true, skip
}

func (h *imagelookHeld) Get(ctx context.Context, key string) ([]byte, error) {
	h.mu.Lock()
	first := h.armed && h.skip == 0
	if h.armed && h.skip > 0 {
		h.skip--
	}
	if first {
		h.armed = false
	}
	h.mu.Unlock()
	if first {
		h.entered <- struct{}{}
		<-h.hold
	}
	return h.ObjectStore.Get(ctx, key)
}

// imagelookRig is a runner over Postgres, a fake Forgejo, a fake Kubernetes API, an S3 fake, a session
// pod's worker and a vision model whose coder class names vision_model vision. Repository sf/app holds
// the cards the tests file; every task's timeline starts.
type imagelookRig struct {
	t       *testing.T
	fj      *forgetest.Forgejo
	store   *factoryd.PGStore
	objs    *objectstest.Store
	s3      *objects.S3
	held    *imagelookHeld
	tl      *factoryd.Timeline
	runner  *factoryd.Runner
	vision  *imagelookVision
	gw      *imagelookGateway
	worker  *imagelookWorker
	version policy.Version
}

func newImagelookRig(t *testing.T) *imagelookRig {
	t.Helper()
	ctx := context.Background()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	r := &imagelookRig{t: t, vision: &imagelookVision{}, gw: newImagelookGateway(t), worker: newImagelookWorker(t),
		version: policy.Version{ID: 7, Commit: "c7", Tree: tree}}
	coder := r.version.Document.Classes["coder"]
	coder.VisionModel = "vision"
	r.version.Document.Classes["coder"] = coder
	r.version.Document.Labels = map[string]policy.LabelStep{policy.PurposeThinIssue: {}, policy.PurposeAnswerScreener: {}}

	r.store, err = factoryd.OpenStore(ctx, schematest.DSN(t, "imagelook"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.DB().ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	r.fj = forgetest.New(t)
	r.fj.AddRepo("sf/app", map[string]string{"README.md": "x"})
	r.fj.Grant("sf/app", r.fj.BotUser, "write")
	r.objs = objectstest.New(t)
	r.s3 = &objects.S3{Endpoint: r.objs.URL, Region: r.objs.Region, Bucket: r.objs.Bucket, AccessKey: r.objs.AccessKey, SecretKey: r.objs.SecretKey}
	r.held = &imagelookHeld{ObjectStore: r.s3, entered: make(chan struct{}, 4), hold: make(chan struct{})}
	r.tl = &factoryd.Timeline{Objects: r.s3, Events: r.store, Store: r.store}

	ks := kubetest.New(t)
	old := kube.SaDirForTest(ks.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", ks.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", ks.Port)
	kube, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	ks.Put("/api/v1/namespaces/factory-agents-x/pods/p1", `{"status":{"phase":"Running","podIP":"127.0.0.1"}}`)

	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Gates:                &factoryd.GateWatch{},
		Workflows:            imagelookNoWorkflows{},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		Leases:               imagelookLeases{},
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Policy:               func() policy.Version { return r.version },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return r.version, true, nil },
		Timeline:             r.tl,
	}
	forgejo := &forge.Forgejo{BaseURL: r.fj.URL, BotUser: r.fj.BotUser, BotPassword: r.fj.BotPassword}
	supervisor := &factoryd.SupervisorModel{GatewayURL: r.gw.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}}
	r.runner, err = factoryd.NewRunner(cfg, r.store, kube, forgejo, nil, r.held, supervisor)
	if err != nil {
		t.Fatal(err)
	}
	r.runner.SetTestEndpoints(r.worker.Port, cfg.GitBaseURL)
	r.runner.Vision = r.vision
	return r
}

// serve makes Forgejo serve body at /attachments/uuid.
func (r *imagelookRig) serve(uuid string, body []byte) { r.fj.AddAttachment(uuid, body) }

// asset is an attachment of name, which Forgejo lists with size bytes.
func imagelookAsset(name, uuid string, size int64) forgetest.Asset {
	return forgetest.Asset{Name: name, Size: size, UUID: uuid}
}

// issue files an issue on sf/app with assets on it and comments on it, and returns its number.
func (r *imagelookRig) issue(assets []forgetest.Asset, comments ...forgetest.Comment) int64 {
	r.t.Helper()
	is := r.fj.AddIssue("sf/app", "visitor", "a card", "the body")
	r.fj.Edit(func() {
		is.Assets = assets
		is.Comments = comments
	})
	return is.Number
}

// task creates a running coder task on sf/app issue n, with its timeline started.
func (r *imagelookRig) task(id string, n int64, edit ...func(*kernel.Task)) kernel.Task {
	r.t.Helper()
	t := kernel.Task{ID: id, Repository: "sf/app", IssueNumber: n, Status: "running", RequiredCapabilities: []string{"coder"}, Track: "direct"}
	for _, e := range edit {
		e(&t)
	}
	ctx := context.Background()
	if err := r.store.CreateTask(ctx, t); err != nil {
		r.t.Fatal(err)
	}
	if err := r.tl.Append(ctx, id, "created", map[string]any{}); err != nil {
		r.t.Fatal(err)
	}
	return t
}

// session starts task id's session in pod factory-agents-x/p1.
func (r *imagelookRig) session(id string) {
	r.t.Helper()
	ls := factoryd.LiveSession{TaskID: id, SessionID: "s1", Namespace: "factory-agents-x", Pod: "p1", MessageToken: imagelookToken,
		StartedAt: time.Now(), Deadline: time.Now().Add(time.Hour)}
	if err := r.store.PutLiveSession(context.Background(), ls); err != nil {
		r.t.Fatal(err)
	}
}

// look posts body to the image-look door as the gateway does.
func (r *imagelookRig) look(body string) (int, string) {
	r.t.Helper()
	rr := httptest.NewRecorder()
	r.runner.ImageLookHandler(r.vision)(rr, httptest.NewRequest(http.MethodPost, "/internal/image-look", strings.NewReader(body)))
	return rr.Code, strings.TrimSpace(rr.Body.String())
}

// attachmentReads are the attachment requests Forgejo took, as "uuid auth".
func (r *imagelookRig) attachmentReads() []string {
	var out []string
	for _, q := range r.fj.Requests() {
		if u, ok := strings.CutPrefix(q.Path, "/attachments/"); ok {
			out = append(out, u+" "+q.Auth)
		}
	}
	return out
}

// issueReads counts the requests for issue n's own record.
func (r *imagelookRig) issueReads(n int) int {
	c := 0
	for _, q := range r.fj.Requests() {
		if q.Path == "/api/v1/repos/sf/app/issues/"+strconv.Itoa(n) {
			c++
		}
	}
	return c
}

// forgejoReads counts the requests Forgejo took.
func (r *imagelookRig) forgejoReads() int { return len(r.fj.Requests()) }
