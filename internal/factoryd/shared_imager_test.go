package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	imagerBase = "git.aisoftwarefactory.world/sf/sandbox-base@sha256:0000000000000000000000000000000000000000000000000000000000000001"
	// printf '{"Apt":["jq"],"Upstream":null,"Env":null,"Path":null,"Egress":null}\n<the base digest>\n2' | sha256sum
	keyDefault = "k-21da109c06519bda5dc9e83b"
	// the same over {"Apt":["chromium"],"Upstream":null,"Env":null,"Path":null,"Egress":["cdn.example.org"]}
	keyBrowser      = "k-927695707916775c36d611ff"
	infraAPI        = "/api/v1/repos/sf/ai-software-factory-infra"
	forkAPI         = "/api/v1/repos/factory-agent/ai-software-factory-infra"
	codeAPI         = "/api/v1/repos/sf/ai-software-factory-code"
	demoProjectFile = "factory/projects/demo-app.yaml"
	demoImages      = "images:\n  default:\n    apt: [jq]\n"
	bothImages      = "images:\n  default:\n    apt: [jq]\n  browser:\n    apt: [chromium]\n    egress: [cdn.example.org]\n"
)

// imagerForgejo is a scripted Forgejo for the imager: each project
// repository's factory/images.yaml on main, the dispatches of the code
// repository's project-image.yml, and sf/ai-software-factory-infra with
// its commits, main, the bot's fork and the pull requests. The bot reads
// every repository, owns its fork and merges; factory-config's token reads
// the infra repository; factory-ci's dispatches workflows only.

var imagerLadder = ModelLadder{Start: "factory/small", Stronger: "factory/big"}.Aliases()

// imageBook is the imager's store: image_builds and the alerts, one per
// kind and fingerprint as the alerts table's unique index keeps them.

type imagerForgejo struct {
	mu         sync.Mutex
	images     map[string]string            // factory/images.yaml by repository
	commits    map[string]map[string]string // the infra repository's commits: every file by its path
	main       string
	fork       map[string]forkBranch // the fork's branches by name; nil: no fork
	prs        []*imagerPR
	dispatches []string
	writes     []string
	comments   []string
	refuse     int // Forgejo answers the bot's merge 405 (1) or 409 (2)
	inForce    policy.Version
	// packages are sf's container package versions by package name, which
	// the site admin lists and deletes, created the created_at of a version
	// by name (none: long ago); lists counts the lists, the next failLists of
	// which answer 500; with bumpOnList a list loads a new version of main's
	// commit, with moveOnList a person merges on main
	packages   map[string][]string
	created    map[string]string
	lists      int
	failLists  int
	bumpOnList bool
	moveOnList bool
	issues     []string          // the issues filed on demo-app/demo-app, title and body
	checks     map[string]string // the combined state of a commit's checks by sha, "" for none
	failIssues int               // the next issues filed on demo-app/demo-app answer 500
	// denyDispatch refuses factory-ci's dispatches, as a token without
	// Actions write is refused
	denyDispatch bool
}

func (s *imagerForgejo) commit(files map[string]string) string {
	sha := fmt.Sprintf("c%d", len(s.commits)+1)
	s.commits[sha] = files
	return sha
}

func (s *imagerForgejo) wire(pr *imagerPR) map[string]any {
	b := s.fork[pr.head]
	return map[string]any{"number": pr.number, "title": pr.title, "body": pr.body, "state": pr.state, "merged": pr.merged, "mergeable": true,
		"merge_base": b.base, "base": map[string]string{"ref": pr.base},
		"head": map[string]any{"ref": pr.head, "sha": b.head, "repo": map[string]string{"full_name": "factory-agent/ai-software-factory-infra"}}}
}

func (s *imagerForgejo) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		by := "nobody"
		if u, pw, ok := r.BasicAuth(); ok && u == "factory-agent" && pw == "bot-pw" {
			by = "bot"
		} else if ok && u == "sebastian" && pw == "admin-pw" {
			by = "admin"
		} else if a := r.Header.Get("Authorization"); a == "token config-tok" {
			by = "config"
		} else if a == "token ci-tok" {
			by = "ci"
		}
		p, q := r.URL.Path, r.URL.Query()
		if r.Method != http.MethodGet {
			s.writes = append(s.writes, r.Method+" "+strings.TrimPrefix(p, "/api/v1/repos/")+" by "+by)
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		pr := func() *imagerPR {
			var n int
			fmt.Sscanf(strings.TrimPrefix(p, infraAPI+"/pulls/"), "%d", &n)
			return s.prs[n-1]
		}
		content := func(c string) {
			json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(c)), "encoding": "base64", "sha": blobOf(c)})
		}
		switch {
		case by == "nobody":
			http.NotFound(w, r)
		case by == "admin" && r.Method == http.MethodGet && p == "/api/v1/packages/sf" && q.Get("page") != "1":
			fmt.Fprint(w, `[]`)
		case by == "admin" && r.Method == http.MethodGet && p == "/api/v1/packages/sf":
			s.lists++
			if s.failLists > 0 {
				s.failLists--
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			if s.bumpOnList {
				s.inForce.ID++
			}
			if s.moveOnList {
				s.main = s.commit(maps.Clone(s.commits[s.main]))
			}
			out := []map[string]string{}
			for _, name := range slices.Sorted(maps.Keys(s.packages)) {
				if strings.Contains(name, strings.ToLower(q.Get("q"))) {
					for _, v := range s.packages[name] {
						out = append(out, map[string]string{"type": "container", "name": name, "version": v, "created_at": cmp.Or(s.created[v], "2026-01-01T00:00:00Z")})
					}
				}
			}
			json.NewEncoder(w).Encode(out)
		case by == "admin" && r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/packages/sf/container/"):
			name, version, _ := strings.Cut(strings.TrimPrefix(p, "/api/v1/packages/sf/container/"), "/")
			if !slices.Contains(s.packages[name], version) {
				http.NotFound(w, r)
				return
			}
			s.packages[name] = slices.DeleteFunc(s.packages[name], func(v string) bool { return v == version })
			w.WriteHeader(http.StatusNoContent)
		case by == "admin":
			t.Errorf("unexpected %s %s by the admin", r.Method, r.URL)
			http.NotFound(w, r)
		case by == "ci":
			if r.Method != http.MethodPost || p != codeAPI+"/actions/workflows/project-image.yml/dispatches" || s.denyDispatch {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			b, _ := json.Marshal(body)
			s.dispatches = append(s.dispatches, string(b))
			w.WriteHeader(http.StatusNoContent)
		case by == "config" && (r.Method != http.MethodGet || !strings.HasPrefix(p, infraAPI+"/")):
			http.NotFound(w, r)
		case by == "config" && p == infraAPI+"/branches/main":
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, s.main)
		case by == "config" && strings.HasPrefix(p, infraAPI+"/raw/"):
			c, ok := s.commits[q.Get("ref")][strings.TrimPrefix(p, infraAPI+"/raw/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, c)
		case by == "config" && strings.HasPrefix(p, infraAPI+"/git/trees/"):
			sha := strings.TrimPrefix(p, infraAPI+"/git/trees/")
			if _, ok := s.commits[sha]; ok {
				fmt.Fprintf(w, `{"total_count":1,"tree":[{"path":"factory","type":"tree","mode":"040000","sha":"T%s"}]}`, sha)
				return
			}
			var entries []treeEntry
			for path, c := range s.commits[strings.TrimPrefix(sha, "T")] {
				if rel, ok := strings.CutPrefix(path, "factory/"); ok {
					entries = append(entries, treeEntry{Path: rel, Type: "blob", Mode: "100644", SHA: blobOf(c)})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(entries), "tree": entries})
		case by == "config":
			t.Errorf("unexpected %s %s by config", r.Method, r.URL)
			http.NotFound(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(p, infraAPI+"/commits/") && strings.HasSuffix(p, "/status"):
			fmt.Fprintf(w, `{"state":%q,"statuses":[]}`, s.checks[strings.TrimSuffix(strings.TrimPrefix(p, infraAPI+"/commits/"), "/status")])
		case r.Method == http.MethodGet && p == infraAPI+"/pulls" && q.Get("state") == "open":
			out := []map[string]any{}
			for _, pr := range s.prs {
				if pr.state == "open" && q.Get("page") == "1" {
					out = append(out, s.wire(pr))
				}
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && p == infraAPI+"/pulls":
			head, ok := strings.CutPrefix(body["head"].(string), "factory-agent:")
			if _, cut := s.fork[head]; !ok || !cut || body["base"] != "main" {
				t.Errorf("pull request %v", body)
			}
			s.prs = append(s.prs, &imagerPR{number: int64(len(s.prs) + 1), head: head, title: body["title"].(string), body: body["body"].(string), base: "main", state: "open"})
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(s.wire(s.prs[len(s.prs)-1]))
		case r.Method == http.MethodGet && strings.HasPrefix(p, infraAPI+"/pulls/") && strings.HasSuffix(p, "/files"):
			out := []map[string]string{}
			if b := s.fork[pr().head]; q.Get("page") == "1" {
				for _, path := range changed(s.commits[b.base], s.commits[b.head]) {
					out = append(out, map[string]string{"filename": path})
				}
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasPrefix(p, infraAPI+"/pulls/") && strings.HasSuffix(p, "/merge"):
			pr, b := pr(), s.fork[pr().head]
			switch {
			case s.refuse == 1:
				http.Error(w, `{"message":"User not allowed to merge PR"}`, http.StatusMethodNotAllowed)
				return
			case s.refuse == 2:
				http.Error(w, `{"message":"merge conflict"}`, http.StatusConflict)
				return
			case body["Do"] != "merge" || body["head_commit_id"] != b.head || pr.state != "open":
				http.Error(w, `{"message":"head moved"}`, http.StatusConflict)
				return
			}
			files := maps.Clone(s.commits[s.main])
			for _, path := range changed(s.commits[b.base], s.commits[b.head]) {
				files[path] = s.commits[b.head][path]
			}
			s.main = s.commit(files)
			pr.state, pr.merged, pr.mergedBy = "closed", true, by
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPatch && strings.HasPrefix(p, infraAPI+"/pulls/") && body["state"] == "closed":
			pr().state = "closed"
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPost && strings.HasPrefix(p, infraAPI+"/issues/") && strings.HasSuffix(p, "/comments"):
			var n int
			fmt.Sscanf(strings.TrimPrefix(p, infraAPI+"/issues/"), "%d", &n)
			s.comments = append(s.comments, fmt.Sprintf("#%d: %s", n, body["body"]))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":1}`)
		case r.Method == http.MethodGet && p == forkAPI && s.fork == nil:
			http.NotFound(w, r)
		case r.Method == http.MethodGet && p == forkAPI || r.Method == http.MethodPost && p == infraAPI+"/forks":
			if s.fork == nil {
				s.fork = map[string]forkBranch{"main": {head: s.main}}
				w.WriteHeader(http.StatusAccepted)
			}
			fmt.Fprint(w, `{"fork":true,"private":true,"parent":{"full_name":"sf/ai-software-factory-infra"}}`)
		case p == forkAPI+"/sync_fork" && r.Method == http.MethodGet:
			behind := 0
			if s.fork["main"].head != s.main {
				behind = 1
			}
			fmt.Fprintf(w, `{"allowed":true,"commits_behind":%d}`, behind)
		case p == forkAPI+"/sync_fork" && r.Method == http.MethodPost:
			s.fork["main"] = forkBranch{head: s.main}
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, forkAPI+"/branches/"):
			name := strings.TrimPrefix(p, forkAPI+"/branches/")
			b, ok := s.fork[name]
			switch {
			case !ok:
				http.NotFound(w, r)
			case r.Method == http.MethodDelete:
				delete(s.fork, name)
				w.WriteHeader(http.StatusNoContent)
			default:
				fmt.Fprintf(w, `{"commit":{"id":%q}}`, b.head)
			}
		case r.Method == http.MethodGet && strings.HasPrefix(p, forkAPI+"/contents/"):
			ref := q.Get("ref")
			if b, ok := s.fork[ref]; ok {
				ref = b.head
			}
			c, ok := s.commits[ref][strings.TrimPrefix(p, forkAPI+"/contents/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			content(c)
		case r.Method == http.MethodPost && p == forkAPI+"/contents":
			from := s.fork[body["branch"].(string)]
			files := maps.Clone(s.commits[from.head])
			for _, op := range body["files"].([]any) {
				op := op.(map[string]any)
				path := op["path"].(string)
				c, _ := base64.StdEncoding.DecodeString(op["content"].(string))
				if old, exists := files[path]; op["operation"] != "update" || !exists || op["sha"] != blobOf(old) {
					t.Errorf("%v of %s with sha %v, exists %v", op["operation"], path, op["sha"], exists)
				}
				files[path] = string(c)
			}
			sha := s.commit(files)
			if nb, _ := body["new_branch"].(string); nb != "" {
				s.fork[nb] = forkBranch{head: sha, base: from.head}
			} else {
				s.fork[body["branch"].(string)] = forkBranch{head: sha, base: from.base}
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"commit":{"sha":%q}}`, sha)
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/contents/factory/images.yaml"):
			repo := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/repos/"), "/contents/factory/images.yaml")
			c, ok := s.images[repo]
			if q.Get("ref") != "main" || !ok {
				http.NotFound(w, r)
				return
			}
			content(c)
		case r.Method == http.MethodPost && p == "/api/v1/repos/demo-app/demo-app/issues" && s.failIssues > 0:
			s.failIssues--
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.Method == http.MethodPost && p == "/api/v1/repos/demo-app/demo-app/issues":
			s.issues = append(s.issues, body["title"].(string)+"\n\n"+body["body"].(string))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d}`, 100+len(s.issues))
		case r.Method == http.MethodPut && strings.HasPrefix(p, "/api/v1/repos/demo-app/demo-app/issues/") && strings.HasSuffix(p, "/labels"):
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && strings.Count(strings.TrimPrefix(p, "/api/v1/repos/"), "/") == 1:
			fmt.Fprint(w, `{"default_branch":"main"}`)
		default:
			t.Errorf("unexpected %s %s by %s", r.Method, r.URL, by)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// load makes main's tree the version in force, as the loader does.

func (s *imagerForgejo) load(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	files := map[string][]byte{}
	for path, c := range s.commits[s.main] {
		if rel, ok := strings.CutPrefix(path, "factory/"); ok {
			files[rel] = []byte(c)
		}
	}
	tree, err := CheckTree(files, imagerLadder)
	if err != nil {
		t.Fatalf("main's tree: %v", err)
	}
	s.inForce = policy.Version{ID: s.inForce.ID + 1, Commit: s.main, Tree: tree}
}

func (s *imagerForgejo) version() policy.Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inForce
}

// file is path at the head of the fork's branch, or main's for "main".

type forkBranch struct{ head, base string }

type imagerPR struct {
	number            int64
	head, title, body string
	base, state       string
	merged            bool
	mergedBy          string
}

type imageBook struct {
	mu      sync.Mutex
	builds  map[string]imageBuild // by project/image/key
	alerts  []Alert
	parks   []ImagePark
	tasks   map[string]Task
	pins    map[string]ImagePinRow // by project/image
	used    map[string]bool        // the store repositories of the images a card names lately
	usedErr error                  // ImageUsed's answer when set
	asked   []string               // ImageUsed's questions, "<repository> <image> <store> since <time>"
}

type imageSignals struct {
	mu  sync.Mutex
	got []string
}

type imageBuild struct {
	dispatched, read time.Time
	dispatches       int
}

type imagerRig struct {
	signals  *imageSignals
	fj       *imagerForgejo
	im       *Imager
	book     *imageBook
	registry map[string]string
	tokens   *int
	now      *time.Time
	key      *ecdsa.PrivateKey // the images key
}

// newImagerRig is sf/ai-software-factory-infra with main's factory/ the
// policy fixture, edited by edit, in force, demo-app/demo-app's
// factory/images.yaml images (none for ""), a registry holding the
// images key's signature of every digest main pins and the imager as
// factoryd wires it.

func newImagerRig(t *testing.T, images string, edit func(main map[string]string)) *imagerRig {
	t.Helper()
	fixture, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	main := map[string]string{}
	for rel, b := range fixture {
		main["factory/"+rel] = string(b)
	}
	if edit != nil {
		edit(main)
	}
	fj := &imagerForgejo{images: map[string]string{}, commits: map[string]map[string]string{}, packages: map[string][]string{}}
	if images != "" {
		fj.images["demo-app/demo-app"] = images
	}
	fj.main = fj.commit(main)
	fj.load(t)
	srv := fj.server(t)
	f := &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw", HTTP: srv.Client()}
	config := &ForgejoConfig{Forgejo: f, Token: "config-tok", Repo: Repo{Owner: "sf", Name: "ai-software-factory-infra"}, Branch: "main", Dir: "factory"}
	entries := map[string]string{}
	reg, tokens := testRegistry(t, entries)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for project, c := range fj.inForce.Projects {
		for image, pin := range c.Images {
			maps.Copy(entries, cosignSigned(key, imageRepository(project, image), pin.Digest))
		}
	}
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	book := &imageBook{builds: map[string]imageBuild{}, tasks: map[string]Task{}, pins: map[string]ImagePinRow{}, used: map[string]bool{}}
	signals := &imageSignals{}
	im := &Imager{Forgejo: f, Config: config, Policy: fj.version, Store: book, Registry: reg, Key: &key.PublicKey, Base: imagerBase,
		Builder: Repo{Owner: "sf", Name: "ai-software-factory-code"}, BuildToken: "ci-tok", Ladder: imagerLadder, Now: func() time.Time { return now },
		Workflows: signals, OpenBao: &fakeKV{data: map[string]string{"username": "sebastian", "password": "admin-pw"}}}
	return &imagerRig{signals: signals, fj: fj, im: im, book: book, registry: entries, tokens: tokens, now: &now, key: key}
}

func (r *imagerRig) publish(repository, tag string, signer *ecdsa.PrivateKey, layers ...int64) string {
	var ls []string
	for i, n := range layers {
		ls = append(ls, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:%064x","size":%d}`, i, n))
	}
	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:c0","size":7777},"layers":[` + strings.Join(ls, ",") + `]}`
	index := strings.Replace(testIndexTemplate, "IMG", sha256Of(manifest), 1)
	r.registry[repository+"/manifests/"+tag] = index
	r.registry[repository+"/manifests/"+sha256Of(index)] = index
	r.registry[repository+"/manifests/"+sha256Of(manifest)] = manifest
	if signer != nil {
		maps.Copy(r.registry, cosignSigned(signer, repository, sha256Of(index)))
	}
	return sha256Of(index)
}

// build publishes the image of tag into repository as publish does, and
// answers its digest and the versions the store lists for it: the tag, the
// manifest its index names, and, signed, cosign's tag and signature
// manifest.

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{7}, 64)...)

type fakeVision struct {
	mu    sync.Mutex
	calls []string
	image []byte
	err   error
	// empty answers no words
	empty bool
	// text answers in place of the login form's words
	text string
	// hold, when set, keeps each call until it is closed
	hold chan struct{}
}

func (f *fakeVision) Vision(_ context.Context, taskID, alias, thread, ask string, image []byte, contentType string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, taskID+"|"+alias+"|"+thread+"|"+ask+"|"+contentType)
	f.image = image
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.empty {
		return " ", f.err
	}
	return cmp.Or(f.text, "a login form, the button grey"), f.err
}

const (
	uuidA = "aaaaaaaa-1111-4111-8111-111111111111"
	uuidB = "bbbbbbbb-2222-4222-8222-222222222222"
	uuidC = "cccccccc-3333-4333-8333-333333333333"
	uuidD = "dddddddd-4444-4444-8444-444444444444"
)

func (b *imageBook) CreateHumanCard(context.Context, Task, HumanAsk) (Task, bool, error) {
	return Task{}, false, errors.New("the image pass files no human card")
}

func (b *imageBook) CreateTask(_ context.Context, t Task) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tasks[t.ID] = t
	return nil
}

func (b *imageBook) DeleteImagePin(_ context.Context, project, image string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pins, project+"/"+image)
	return nil
}

func (b *imageBook) ImageDispatches(_ context.Context, project, image, key string) (time.Time, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.builds[project+"/"+image+"/"+key]
	return r.dispatched, r.dispatches, nil
}

func (b *imageBook) ImagePins(context.Context) ([]ImagePinRow, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []ImagePinRow
	for _, k := range slices.Sorted(maps.Keys(b.pins)) {
		out = append(out, b.pins[k])
	}
	return out, nil
}

func (b *imageBook) ImageReadAt(_ context.Context, project, image, key string) (time.Time, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.builds[project+"/"+image+"/"+key].read, nil
}

func (b *imageBook) ImageUsed(_ context.Context, repository, image, store string, since time.Time) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, repository+" "+image+" "+store+" since "+since.Format(time.RFC3339))
	return b.used[store], b.usedErr
}

func (b *imageBook) InsertAlert(_ context.Context, a Alert) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, have := range b.alerts {
		if have.Kind == a.Kind && have.Fingerprint == a.Fingerprint {
			return 0, nil
		}
	}
	b.alerts = append(b.alerts, a)
	return int64(len(b.alerts)), nil
}

func (b *imageBook) OpenImageParks(context.Context) ([]ImagePark, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []ImagePark
	for _, p := range b.parks {
		if t, ok := b.tasks[p.Task]; p.WokenAt == nil && !(ok && (Final(t.Status) || t.Status == "merged")) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (b *imageBook) Project(_ context.Context, name string) (Project, bool, error) {
	return demoProject(), name == "demo-app", nil
}

func (b *imageBook) RecordImageDispatch(_ context.Context, project, image, key string, at time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.builds[project+"/"+image+"/"+key]
	r.dispatched = at
	r.dispatches++
	b.builds[project+"/"+image+"/"+key] = r
	return nil
}

func (b *imageBook) RecordImageRead(_ context.Context, project, image, key string, at time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.builds[project+"/"+image+"/"+key]
	r.read = at
	b.builds[project+"/"+image+"/"+key] = r
	return nil
}

func (b *imageBook) ResetImageDispatches(_ context.Context, project, image, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.builds[project+"/"+image+"/"+key]; ok {
		r.dispatches = 0
		b.builds[project+"/"+image+"/"+key] = r
	}
	return nil
}

func (b *imageBook) SaveImagePin(_ context.Context, r ImagePinRow) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pins[r.Project+"/"+r.Image] = r
	return nil
}

func (b *imageBook) Task(_ context.Context, id string) (Task, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.tasks[id]
	return t, ok, nil
}

// imageSignals records the imager's signals as "<task> <signal> <image>:
// <refusal>", and a reopen as "reopen <task> <signal>".

func (b *imageBook) WakeImagePark(_ context.Context, task string, created time.Time, refused string, kind ParkRefusalKind) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, p := range b.parks {
		if p.Task == task && p.CreatedAt.Equal(created) && p.WokenAt == nil {
			now := time.Now()
			b.parks[i].WokenAt, b.parks[i].Refused, b.parks[i].RefusedKind = &now, refused, kind
		}
	}
	return nil
}

func (w *imageSignals) Alive(context.Context, string) (bool, error) { return true, nil }

func (w *imageSignals) ExecutionStatus(context.Context, string, string) (string, error) {
	return ExecutionRunning, nil
}

func (w *imageSignals) Reopen(_ context.Context, taskID, name string, _ TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got = append(w.got, "reopen "+taskID+" "+name)
	return nil
}

func (w *imageSignals) RunningRuns(context.Context) ([]RunningRun, error) { return nil, nil }

func (w *imageSignals) Signal(_ context.Context, taskID, name string, sig TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got = append(w.got, taskID+" "+name+" "+sig.Image+": "+sig.Refusal)
	return nil
}

func (w *imageSignals) Start(context.Context, string) error { return nil }

func (w *imageSignals) StartRoutineRun(context.Context, RoutineRunInput) error { return nil }

func (w *imageSignals) Terminate(context.Context, string, string, string) error { return nil }
