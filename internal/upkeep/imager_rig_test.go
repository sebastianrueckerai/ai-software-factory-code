package upkeep_test

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"fmt"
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

const (
	imagerBase = "git.aisoftwarefactory.world/sf/sandbox-base@sha256:0000000000000000000000000000000000000000000000000000000000000001"
	// printf '{"Apt":["jq"],"Upstream":null,"Env":null,"Path":null,"Egress":null}\n<the base digest>\n3' | sha256sum
	imagerKeyDefault = "k-9bcaefd89cbc36efdebefff9"
	// the same over {"Apt":["chromium"],"Upstream":null,"Env":null,"Path":null,"Egress":["cdn.example.org"]}
	imagerKeyBrowser = "k-6d5682c91cf3a01c5f573d8c" // gitleaks:allow, a public digest

	imagerInfra       = "sf/ai-software-factory-infra"
	imagerFork        = "factory-agent/ai-software-factory-infra"
	imagerCode        = "sf/ai-software-factory-code"
	imagerDemoRepo    = "demo-app/demo-app"
	imagerDemoFile    = "factory/projects/demo-app.yaml"
	imagerMaintenance = "factory/processes/maintenance.yaml"
	imagerDemoImages  = "images:\n  default:\n    apt: [jq]\n"
	imagerBothImages  = "images:\n  default:\n    apt: [jq]\n  browser:\n    apt: [chromium]\n    egress: [cdn.example.org]\n"
	imagerDefaultRepo = "sf/sandbox-demo-app.default"
	imagerBrowserRepo = "sf/sandbox-demo-app.browser"
)

// imagerRig is the imager under test with everything around it, built in a
// synctest bubble: sf/ai-software-factory-infra holding the policy fixture
// under factory/, demo-app/demo-app holding factory/images.yaml, the code
// repository whose project-image.yml the imager dispatches, a registry that
// holds the built images, Forgejo's package list for the admin sweep, a
// real Postgres store, and a recorder of the signals sent to tasks. Every
// field is for the tests to read; Imager is the one under test.
type imagerRig struct {
	T        *testing.T
	Ctx      context.Context
	Forge    *forgetest.Forgejo
	Registry *registrytest.Registry
	Store    *upkeep.Store
	// DB reads the rows the store has no reader for.
	DB      *sql.DB
	Signals *imagerSignals
	Imager  *upkeep.Imager
	// Key signs the images the imager trusts.
	Key *ecdsa.PrivateKey
	// Start is the bubble's time when the test body starts.
	Start time.Time

	mu    sync.Mutex
	paths map[string]bool
	good  policy.Version
	// frozen keeps the policy in force at the version loaded last, as when
	// the loader has not read main's head yet.
	frozen bool
	// broken is set while BreakUsed holds the column renamed.
	broken bool
}

// infraProject is the infra repository's project with the tokens its file names.
func infraProject(context.Context, string) (kernel.Project, bool, error) {
	return kernel.Project{Tokens: policy.SeedTokens{Merge: policy.SecretMerge, Gate: policy.SecretGate}}, true, nil
}

// imagerOpts: Images is demo-app's factory/images.yaml ("" for none); Edit
// changes the configuration tree (paths under factory/) before it is
// committed; Unsigned leaves the digests the tree pins unsigned, as in a
// store that lost them.
type imagerOpts struct {
	Images   string
	Edit     func(main map[string]string)
	Unsigned bool
}

// imagerTest builds the rig, its servers and its store outside a bubble (a
// listening socket would keep the bubble's clock from moving), and runs body
// in one: the fake clock starts at the same instant for every test.
func imagerTest(t *testing.T, o imagerOpts, body func(r *imagerRig)) {
	t.Helper()
	r := newImagerRig(t, o)
	synctest.Test(t, func(t *testing.T) {
		r.T, r.Start = t, time.Now()
		t.Cleanup(func() { r.DB.Close() }) // its connections belong to the bubble
		body(r)
	})
}

func newImagerRig(t *testing.T, o imagerOpts) *imagerRig {
	t.Helper()
	fixture, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	main := map[string]string{}
	for rel, b := range fixture {
		main["factory/"+rel] = string(b)
	}
	if o.Edit != nil {
		o.Edit(main)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// pools of the test's own: the bubble owns the connections it opens
	dsn, _ := schematest.Empty(t, "upkeep")
	pg, err := factoryd.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	store := &upkeep.Store{PGStore: pg}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}

	fake := forgetest.New(t)
	fake.AddOrg("sf", fake.AdminUser)
	fake.AddRepo(imagerInfra, main)
	fake.AddRepo(imagerCode, map[string]string{".forgejo/workflows/project-image.yml": "name: project-image\n"})
	demo := map[string]string{"README.md": "demo\n"}
	if o.Images != "" {
		demo["factory/images.yaml"] = o.Images
	}
	fake.AddRepo(imagerDemoRepo, demo)
	fake.AddRepo("linkshort/linkshort", map[string]string{"README.md": "linkshort\n"})
	fake.Grant(imagerInfra, fake.BotUser, "write")
	fake.ProtectMain(imagerInfra)
	fake.Grant(imagerCode, fake.BotUser, "read")
	fake.Grant("linkshort/linkshort", fake.BotUser, "read")
	fake.Grant(imagerDemoRepo, fake.BotUser, "read")
	fake.AddUser("config-reader", "config-reader-pw")
	fake.AddToken("config-tok", "config-reader")
	fake.Grant(imagerInfra, "config-reader", "read")
	fake.AddUser("ci", "ci-pw")
	fake.AddToken("ci-tok", "ci")
	fake.Grant(imagerCode, "ci", "write")

	reg := registrytest.New(t)
	signals := &imagerSignals{}
	r := &imagerRig{T: t, Ctx: context.Background(), Forge: fake, Registry: reg, Store: store, DB: db, Signals: signals,
		Key: key, paths: map[string]bool{}}
	for p := range main {
		r.paths[p] = true
	}
	// an idle connection would keep the bubble's clock from moving
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	f := &forge.Forgejo{BaseURL: fake.URL, BotUser: fake.BotUser, BotPassword: fake.BotPassword, HTTP: client,
		Seeded: map[string]string{policy.SecretMerge: "merge-tok", policy.SecretGate: "gate-tok"}, Projects: infraProject}
	r.Imager = &upkeep.Imager{
		Forgejo:    f,
		Config:     &forge.ConfigTree{Forgejo: f, Token: "config-tok", Repo: kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}, Branch: "main", Dir: "factory"},
		Policy:     r.version,
		Store:      store,
		Registry:   &registry.Registry{BaseURL: reg.URL, HTTP: client, User: "puller", Password: "pull-pw"},
		Keys:       func(context.Context) ([]*ecdsa.PublicKey, error) { return []*ecdsa.PublicKey{&key.PublicKey}, nil },
		Base:       imagerBase,
		Builder:    kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"},
		BuildToken: "ci-tok",
		Ladder:     activityio.ModelLadder{Start: "factory/small", Stronger: "factory/big"}.Aliases(),
		Now:        time.Now,
		Workflows:  signals,
		OpenBao:    imagerKV{"username": fake.AdminUser, "password": fake.AdminPassword},
	}
	for project, c := range r.version().Projects {
		for image, pin := range c.Images {
			if o.Unsigned {
				continue
			}
			reg.Sign(key, "sf/sandbox-"+project+"."+image, pin.Digest)
		}
	}
	return r
}

// version is the policy in force: the tree on the infra repository's main,
// read as the config loader does, its ID counting the heads it loaded. A
// main that fails the check is not loaded: the version before stays in force.
func (r *imagerRig) version() policy.Version {
	r.mu.Lock()
	defer r.mu.Unlock()
	head := r.Forge.Branch(imagerInfra, "main")
	if r.frozen || head == r.good.Commit {
		return r.good
	}
	files := map[string][]byte{}
	for p := range r.paths {
		if body, ok := r.Forge.File(imagerInfra, head, p); ok {
			files[strings.TrimPrefix(p, "factory/")] = []byte(body)
		}
	}
	tree, err := factoryd.CheckTree(files, activityio.ModelLadder{Start: "factory/small", Stronger: "factory/big"}.Aliases())
	if err != nil {
		if r.good.Commit == "" {
			r.T.Errorf("the tree on main fails its check: %v", err)
		}
		return r.good
	}
	v, _, err := r.Store.RecordPolicy(r.Ctx, head, tree)
	if err != nil {
		r.T.Errorf("recording the policy: %v", err)
		return r.good
	}
	v.Commit = head
	r.good = v
	return v
}

// Freeze stops the policy in force from following main until Thaw.
func (r *imagerRig) Freeze() { r.mu.Lock(); r.frozen = true; r.mu.Unlock() }

// Thaw lets the policy in force follow main again.
func (r *imagerRig) Thaw() { r.mu.Lock(); r.frozen = false; r.mu.Unlock() }

// Pass runs exactly one pass of the imager at the current time, through
// Run, and waits for it to end.
func (r *imagerRig) Pass() {
	r.T.Helper()
	ctx, cancel := context.WithCancel(r.Ctx)
	done := make(chan struct{})
	go func() { r.Imager.Run(ctx, 1000*time.Hour); close(done) }()
	synctest.Wait()
	cancel()
	<-done
}

// Edit commits files on main of the infra repository as a person does.
func (r *imagerRig) Edit(files map[string]string) {
	r.mu.Lock()
	for p := range files {
		r.paths[p] = true
	}
	r.mu.Unlock()
	r.Forge.Commit(imagerInfra, "main", "a person's edit", files)
}

// File is path at ref ("main", a branch) of repo, "" when missing.
func (r *imagerRig) File(repo, ref, path string) string {
	s, _ := r.Forge.File(repo, ref, path)
	return s
}

// Publish stores the image of tag in repository: a manifest of layers of
// the sizes given, an index naming it as its linux/amd64 image beside an
// attestation, and, when signer is not nil, cosign's signature of the
// index. It answers the index's digest, which a pin names.
func (r *imagerRig) Publish(repository, tag string, signer *ecdsa.PrivateKey, layers ...int64) string {
	var ls []string
	for i, n := range layers {
		ls = append(ls, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:%064x","size":%d}`, i, n))
	}
	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:c0","size":7777},"layers":[` + strings.Join(ls, ",") + `]}`
	index := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` + strings.Repeat("a", 64) + `","platform":{"architecture":"unknown","os":"unknown"},` +
		`"annotations":{"vnd.docker.reference.type":"attestation-manifest"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + registrytest.Digest(manifest) + `","platform":{"architecture":"amd64","os":"linux"}}]}`
	digest := r.Registry.PutManifest(repository, tag, index)
	r.Registry.PutManifest(repository, digest, index)
	r.Registry.PutManifest(repository, registrytest.Digest(manifest), manifest)
	if signer != nil {
		r.Registry.Sign(signer, repository, digest)
	}
	return digest
}

// Alerts are the alerts raised so far, the oldest first.
func (r *imagerRig) Alerts() []alerts.Alert {
	r.T.Helper()
	alerts, err := r.Store.Alerts(r.Ctx, 1000)
	if err != nil {
		r.T.Fatal(err)
	}
	slices.Reverse(alerts)
	return alerts
}

// Pulls are the pull requests of the infra repository, oldest first.
func (r *imagerRig) Pulls() []*forgetest.Issue {
	repo := r.Forge.Repo(imagerInfra)
	var out []*forgetest.Issue
	r.Forge.Edit(func() {
		for _, is := range repo.Issues {
			if is.Pull != nil {
				c := *is
				p := *is.Pull
				c.Pull = &p
				out = append(out, &c)
			}
		}
	})
	return out
}

// Dispatches are the builds asked of the code repository, as their inputs.
func (r *imagerRig) Dispatches() []map[string]string {
	repo := r.Forge.Repo(imagerCode)
	var out []map[string]string
	r.Forge.Edit(func() {
		for _, d := range repo.Actions.Dispatches {
			out = append(out, d.Inputs)
		}
	})
	return out
}

// Writes are the requests that changed the infra repository or its fork,
// as "METHOD repository/path auth", the oldest first.
func (r *imagerRig) Writes() []string {
	var out []string
	for _, q := range r.Forge.Requests() {
		if q.Method == http.MethodGet {
			continue
		}
		for _, repo := range []string{imagerInfra, imagerFork} {
			if rest, ok := strings.CutPrefix(q.Path, "/api/v1/repos/"+repo); ok {
				out = append(out, q.Method+" "+repo+rest+" "+q.Auth)
			}
		}
	}
	return out
}

// Park parks the card parker (running unless it says otherwise) on image
// target of demo-app, as the tool card, when not nil, adds: the card's row
// is inserted too.
func (r *imagerRig) Park(parker kernel.Task, target, tool string, card *kernel.Task) {
	r.T.Helper()
	p := activityio.ImagePark{Task: parker.ID, Project: "demo-app", Target: target, Tool: tool}
	if card != nil {
		r.Task(*card)
		p.ToolTask, p.ToolIssue = card.ID, card.IssueNumber
	}
	parker.Status = cmp.Or(parker.Status, "running")
	r.Task(parker)
	if _, err := r.Store.ParkImage(r.Ctx, p, true); err != nil {
		r.T.Fatal(err)
	}
}

// Task inserts a card of demo-app.
func (r *imagerRig) Task(t kernel.Task) {
	r.T.Helper()
	t.Repository, t.Objective, t.Track = cmp.Or(t.Repository, imagerDemoRepo), cmp.Or(t.Objective, t.ID), "direct"
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	if err := r.Store.CreateTask(r.Ctx, t); err != nil {
		r.T.Fatal(err)
	}
}

// Parks are every park of the store, woken or not, by task.
func (r *imagerRig) Parks() map[string]activityio.ImagePark {
	r.T.Helper()
	rows, err := r.DB.QueryContext(r.Ctx, `SELECT task, project, target, tool, tool_task, refused, refused_kind, woken_at FROM image_parks`)
	if err != nil {
		r.T.Fatal(err)
	}
	defer rows.Close()
	out := map[string]activityio.ImagePark{}
	for rows.Next() {
		var p activityio.ImagePark
		if err := rows.Scan(&p.Task, &p.Project, &p.Target, &p.Tool, &p.ToolTask, &p.Refused, &p.RefusedKind, &p.WokenAt); err != nil {
			r.T.Fatal(err)
		}
		out[p.Task] = p
	}
	if err := rows.Err(); err != nil {
		r.T.Fatal(err)
	}
	return out
}

// imagerSignals records the signals sent to tasks as "<task> <signal>
// <image>: <refusal>"; the other methods of the interface are not used.
type imagerSignals struct {
	factoryd.Workflows
	mu  sync.Mutex
	got []string
	// Started are the tasks whose workflow was started.
	Started []string
}

func (w *imagerSignals) Start(_ context.Context, taskID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Started = append(w.Started, taskID)
	return nil
}

func (w *imagerSignals) Signal(_ context.Context, taskID, name string, sig activityio.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got = append(w.got, fmt.Sprintf("%s %s %s: %s", taskID, name, sig.Image, sig.Refusal))
	return nil
}

// Got is the recorded signals.
func (w *imagerSignals) Got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.got)
}

// imagerKV is a kv-v2 secret reader that answers its fields for any path.
type imagerKV map[string]string

func (k imagerKV) KV(context.Context, string) (map[string]string, error) { return k, nil }

// Build publishes the image of tag into repository as Publish does and
// answers its digest and the versions Forgejo's package list holds for
// it: the tag, the manifest its index names and, signed, cosign's tag and
// signature manifest.
func (r *imagerRig) Build(repository, tag string, signer *ecdsa.PrivateKey, layers ...int64) (string, []string) {
	r.T.Helper()
	digest := r.Publish(repository, tag, signer, layers...)
	tok, err := r.Imager.Registry.Token(r.Ctx)
	if err != nil {
		r.T.Fatal(err)
	}
	_, entries, err := r.Imager.Registry.IndexEntries(r.Ctx, tok, repository, digest)
	if err != nil {
		r.T.Fatal(err)
	}
	versions := []string{tag}
	for _, e := range entries {
		if e != "sha256:"+strings.Repeat("a", 64) {
			versions = append(versions, e)
		}
	}
	if signer != nil {
		sig := "sha256-" + strings.TrimPrefix(digest, "sha256:")
		_, sigEntries, err := r.Imager.Registry.IndexEntries(r.Ctx, tok, repository, sig)
		if err != nil {
			r.T.Fatal(err)
		}
		versions = append(append(versions, sig), sigEntries...)
	}
	slices.Sort(versions)
	return digest, versions
}

// Pin is the image_pins row of project's image, and whether there is one.
func (r *imagerRig) Pin(project, image string) (upkeep.ImagePinRow, bool) {
	r.T.Helper()
	rows, err := r.Store.ImagePins(r.Ctx)
	if err != nil {
		r.T.Fatal(err)
	}
	for _, row := range rows {
		if row.Project == project && row.Image == image {
			return row, true
		}
	}
	return upkeep.ImagePinRow{}, false
}

// SavePin writes row to image_pins.
func (r *imagerRig) SavePin(row upkeep.ImagePinRow) {
	r.T.Helper()
	if err := r.Store.SaveImagePin(r.Ctx, row); err != nil {
		r.T.Fatal(err)
	}
}

// Finish ends card id as status at at.
func (r *imagerRig) Finish(id, status string, at time.Time) {
	r.T.Helper()
	if _, err := r.DB.ExecContext(r.Ctx, `UPDATE tasks SET status = $2, finished_at = $3 WHERE id = $1`, id, status, at); err != nil {
		r.T.Fatal(err)
	}
}

// Card is the task row id, and whether there is one.
func (r *imagerRig) Card(id string) (kernel.Task, bool) {
	r.T.Helper()
	t, ok, err := r.Store.Task(r.Ctx, id)
	if err != nil {
		r.T.Fatal(err)
	}
	return t, ok
}

// Issues are the issues of demo-app's repository, oldest first.
func (r *imagerRig) Issues() []*forgetest.Issue {
	repo := r.Forge.Repo(imagerDemoRepo)
	var out []*forgetest.Issue
	r.Forge.Edit(func() {
		for _, is := range repo.Issues {
			if is.Pull == nil {
				out = append(out, is)
			}
		}
	})
	return out
}

// AddPackages lists versions of the container package name, created at at.
func (r *imagerRig) AddPackages(name string, versions []string, at time.Time) {
	for _, v := range versions {
		r.Forge.AddPackageAt("sf", "container", name, v, at)
	}
}

// PackageVersions are the versions the package list holds of name, sorted.
func (r *imagerRig) PackageVersions(name string) []string {
	var out []string
	for _, p := range r.Forge.Packages("sf") {
		if p.Name == name && p.Type == "container" {
			out = append(out, p.Version)
		}
	}
	slices.Sort(out)
	return out
}

// Lists is how many times the admin started a listing of the packages of sf.
func (r *imagerRig) Lists() int {
	n := 0
	for _, q := range r.Forge.Requests() {
		if q.Method == http.MethodGet && q.Path == "/api/v1/packages/sf" && q.Query.Get("page") == "1" {
			n++
		}
	}
	return n
}

// BreakUsed makes the store's ImageUsed fail until FixUsed, by renaming the
// column it reads; the test's end undoes it, as the database is shared.
func (r *imagerRig) BreakUsed() {
	r.T.Helper()
	if _, err := r.DB.ExecContext(r.Ctx, `ALTER TABLE tasks RENAME COLUMN image_digest TO image_digest_broken`); err != nil {
		r.T.Fatal(err)
	}
	r.broken = true
	r.T.Cleanup(func() {
		if r.broken {
			r.FixUsed()
		}
	})
}

// FixUsed undoes BreakUsed.
func (r *imagerRig) FixUsed() {
	r.T.Helper()
	if _, err := r.DB.ExecContext(r.Ctx, `ALTER TABLE tasks RENAME COLUMN image_digest_broken TO image_digest`); err != nil {
		r.T.Fatal(err)
	}
	r.broken = false
}
