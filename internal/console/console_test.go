package console

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// htmxSHA256 pins the vendored htmx 2.0.11 (npm htmx.org-2.0.11.tgz,
// dist/htmx.min.js, integrity sha512-Thx/WtpeOQqSrqBCw/A1cwGJGg4U...).
const htmxSHA256 = "d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717"

func TestVendoredHTMXIsPinned(t *testing.T) {
	b, err := staticFS.ReadFile("static/htmx.min.js")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != htmxSHA256 {
		t.Fatalf("static/htmx.min.js sha256 = %x, want %s", sum, htmxSHA256)
	}
}

// fakeForgejo is the OAuth2 provider and the API, recording what it was asked.
type fakeForgejo struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	user      string
	challenge string // from the authorize URL the test followed
	grants    []url.Values
	calls     []string // "METHOD path auth"
	issues    []map[string]any
	comments  map[string]string // path -> body
	expiresIn int
	refuse    bool            // token endpoint answers 400
	noRefresh bool            // token endpoint answers no refresh token
	failEdit  bool            // issue PATCHes answer 500
	spent     map[string]bool // refresh tokens used once: Forgejo invalidates them on use
	tokenN    int
	failAPI   bool
	revoked   string // the Forgejo token whose every API call answers 401
	// tokens maps a Forgejo token to its login for /user; the token
	// probes answer 200 where adminReach or notificationReach is set, else
	// 403, as a token of read:user, write:repository and write:issue gets
	tokens            map[string]string
	adminReach        bool
	notificationReach bool
	probeStatus       int // when set, the probes answer it
	// lacks is the write scope a token misses on the write probes, each a
	// POST of [], which Forgejo answers 403 without the scope and 422 with
	// it, as it judges the scope before it binds the body; probeFiles
	// answers them 201, as if Forgejo filed something; probes are the
	// probes asked, "path body"
	lacks      string
	probeFiles bool
	probes     []string

	reviews    []map[string]string
	failReview bool
	closed     []string // "path state"
	labelled   []string // "path [label ids]"
	commentN   int64    // forges a fresh comment id per POST, as Forgejo does
	deleted    []string // DELETE paths
	patched    []string // "path {body}" per PATCH of an issue
	// deps are the issues an issue's path depends on, as Forgejo lists them;
	// a close answers 412 while one is left. depsStay makes a removal answer
	// 201 and keep the edge, depsFail makes it answer failDeps's message
	deps       map[string][]map[string]any
	depsStay   bool
	failDeps   string
	depsStatus int     // failDeps's status, 500 when 0
	assets     []asset // multipart uploads to an issue's or a comment's assets
	failAssets bool    // asset uploads answer 500

	statuses map[string]string // commit sha -> its combined status as Forgejo answers it
	pullHead string            // PR 9's current head; empty answers no pull read
	pullDiff string            // PR 9's diff; empty answers the short fixture
	// posted are the comment bodies per path, in the order they came
	posted map[string][]string
	// listed, when it holds a path, is the comments its read answers
	listed map[string][]factoryd.IssueComment
	// scene is a lab scene's repository, answered after the rig's own:
	// its labels are labLabels, and file numbers an issue filed on it and
	// makes it a card
	scene string
	file  func(issue map[string]any) int64
	// trees are the git trees answers by ref, raw JSON; archives the
	// tarball answers by ref
	trees    map[string]string
	archives map[string][]byte
	// rawAt are files at refs other than main, "<ref> <escaped path>" to
	// the content
	rawAt map[string]string
	// issueReads answer the reads of these issue paths in place of the
	// rig's issues, a pull request among them
	issueReads map[string]map[string]any
	// merged are the merges of sf/code's pull requests, "path head", the
	// head the merge pinned; a pinned head other than the pull request's
	// own in issueReads is refused 409, as Forgejo refuses it
	merged []string
	// pullFiles are the changed files of pull requests other than the
	// rig's own, by the files path, as one page's raw JSON
	pullFiles map[string]string
}

// setPullHead makes the pull request at path read with head sha.
func (f *fakeForgejo) setPullHead(path, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issueReads == nil {
		f.issueReads = map[string]map[string]any{}
	}
	f.issueReads[path] = map[string]any{"head": map[string]any{"sha": sha}}
}

// setPull makes the pull request at path read in state, merged when set.
func (f *fakeForgejo) setPull(path, state string, merged bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issueReads == nil {
		f.issueReads = map[string]map[string]any{}
	}
	f.issueReads[path] = map[string]any{"state": state, "merged": merged}
}

// briefHead opens the issue body of a card the tests file with the why
// line "The board needs it." and its summary.
const briefHead = "Why: The board needs it.\n\nSummary: It builds what the title names. A test checks it.\n\n---\n\n"

// rigIssue is the path of an issue under 900 of a repository of the rig.
var rigIssue = regexp.MustCompile(`^/api/v1/repos/[^/]+/[^/]+/issues/[1-8]?[0-9]?[0-9]$`)

// asset is an upload as Forgejo's asset endpoints read it: the query's name
// and the file of the form field attachment.
type asset struct {
	path, name, field, file string
	data                    []byte
}

func newFakeForgejo(t *testing.T) *fakeForgejo {
	f := &fakeForgejo{t: t, user: "sebastian", comments: map[string]string{}, posted: map[string][]string{}, expiresIn: 3600, spent: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// commentBodies are the bodies posted as comments on path, in order.
func (f *fakeForgejo) commentBodies(path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.posted[path])
}

func (f *fakeForgejo) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/login/oauth/access_token" {
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("token form: %v", err)
		}
		f.grants = append(f.grants, r.PostForm)
		if f.refuse {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		if rt := r.PostForm.Get("refresh_token"); r.PostForm.Get("grant_type") == "refresh_token" {
			if f.spent[rt] {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			f.spent[rt] = true
		}
		if r.PostForm.Get("grant_type") == "authorization_code" {
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
				http.Error(w, `{"error":"unauthorized_client","error_description":"failed PKCE code challenge"}`, http.StatusBadRequest)
				return
			}
		}
		f.tokenN++
		answer := map[string]any{"access_token": fmt.Sprintf("access-%d", f.tokenN),
			"refresh_token": fmt.Sprintf("refresh-%d", f.tokenN), "token_type": "bearer", "expires_in": f.expiresIn}
		if f.noRefresh {
			delete(answer, "refresh_token")
		}
		json.NewEncoder(w).Encode(answer)
		return
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
	if f.revoked != "" && r.Header.Get("Authorization") == "Bearer "+f.revoked {
		http.Error(w, `{"message":"token is required"}`, http.StatusUnauthorized)
		return
	}
	if f.failAPI {
		http.Error(w, "boom", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/issues") || strings.HasSuffix(r.URL.Path, "/pulls")) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if string(body) == "[]" {
			f.probes = append(f.probes, r.URL.Path+" "+string(body))
			scope := "write:repository"
			if strings.HasSuffix(r.URL.Path, "/issues") {
				scope = "write:issue"
			}
			switch {
			case f.lacks == scope:
				http.Error(w, `{"message":"token does not have at least one of required scope(s): [`+scope+`]"}`, http.StatusForbidden)
			case f.probeFiles:
				w.WriteHeader(http.StatusCreated)
				io.WriteString(w, `{"number":43}`)
			default:
				http.Error(w, `[{"classification":"DeserializationError","message":"json: cannot unmarshal array into Go value of type api.CreateIssueOption"}]`,
					http.StatusUnprocessableEntity)
			}
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
		login, known := f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if f.tokens != nil && !known {
			http.Error(w, `{"message":"token is required"}`, http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"login": cmp.Or(login, f.user)})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/users", r.Method == http.MethodGet && r.URL.Path == "/api/v1/notifications":
		if f.probeStatus != 0 {
			http.Error(w, "boom", f.probeStatus)
			return
		}
		if r.URL.Path == "/api/v1/admin/users" && f.adminReach || r.URL.Path == "/api/v1/notifications" && f.notificationReach {
			w.Write([]byte(`[]`))
			return
		}
		http.Error(w, `{"message":"token does not have required scope"}`, http.StatusForbidden)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/labels":
		// two a page, as a Forgejo whose MAX_RESPONSE_ITEMS is below the
		// limit asked for; an empty page ends the list
		pages := map[string][]factoryd.RepoLabel{
			"1": {{ID: 1, Name: "agent"}, {ID: 2, Name: "human"}},
			"2": {{ID: 7, Name: "priority/p1"}, {ID: 9, Name: "state/done"}},
			"3": {{ID: 3, Name: "backlog"}},
		}
		json.NewEncoder(w).Encode(append([]factoryd.RepoLabel{}, pages[r.URL.Query().Get("page")]...))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/linkshort/linkshort/labels":
		pages := map[string][]factoryd.RepoLabel{
			"1": {{ID: 21, Name: "agent"}, {ID: 22, Name: "human"}},
			"2": {{ID: 23, Name: "backlog"}, {ID: 24, Name: "plan"}},
		}
		json.NewEncoder(w).Encode(append([]factoryd.RepoLabel{}, pages[r.URL.Query().Get("page")]...))
	case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/issues/") && strings.HasSuffix(r.URL.Path, "/labels"):
		var body struct {
			Labels []int64 `json:"labels"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		f.labelled = append(f.labelled, fmt.Sprintf("%s %v", r.URL.Path, body.Labels))
		w.Write([]byte(`[]`))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/pulls/31/files":
		// two pages, as a pull request of more files than a page holds
		pages := map[string]string{
			"1": `[{"filename":"internal/console/board.go","status":"modified","additions":120,"deletions":38},` +
				`{"filename":"internal/console/drawer_test.go","status":"added","additions":85,"deletions":0}]`,
			"2": `[{"filename":"internal/console/old.go","status":"removed","additions":0,"deletions":12}]`,
		}
		w.Write([]byte(cmp.Or(pages[r.URL.Query().Get("page")], "[]")))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/pulls/32/files":
		// a pull request of more files than the drawer reads: every page full
		var files []map[string]any
		for i := range 50 {
			files = append(files, map[string]any{"filename": fmt.Sprintf("gen/p%s-%d.go", r.URL.Query().Get("page"), i), "status": "added", "additions": 1})
		}
		json.NewEncoder(w).Encode(files)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/pulls/9" && f.pullHead != "":
		json.NewEncoder(w).Encode(map[string]any{"head": map[string]any{"sha": f.pullHead}})
	case r.Method == http.MethodGet && f.pullFiles[r.URL.Path] != "":
		page := "[]"
		if r.URL.Query().Get("page") == "1" {
			page = f.pullFiles[r.URL.Path]
		}
		w.Write([]byte(page))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/pulls/9/files":
		pages := map[string]string{"1": `[{"filename":"a.go","status":"modified","additions":40,"deletions":3},` +
			`{"filename":"b.go","status":"modified","additions":5,"deletions":5}]`}
		w.Write([]byte(cmp.Or(pages[r.URL.Query().Get("page")], "[]")))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/git/trees/"):
		// the recursive tree of a ref, raw JSON, by the ref's name
		if body, ok := f.trees[strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/git/trees/")]; ok {
			w.Write([]byte(body))
		} else {
			http.Error(w, `{"message":"The target couldn't be found."}`, http.StatusNotFound)
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/archive/"):
		// the tarball of a ref, by the ref's name without .tar.gz
		ref := strings.TrimSuffix(strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/archive/"), ".tar.gz")
		if body, ok := f.archives[ref]; ok {
			w.Header().Set("Content-Type", "application/gzip")
			w.Write(body)
		} else {
			http.Error(w, `{"message":"The target couldn't be found."}`, http.StatusNotFound)
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/raw/"):
		if body, ok := f.rawAt[r.URL.Query().Get("ref")+" "+strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/raw/")]; ok {
			io.WriteString(w, body)
			return
		}
		// the files at main, by their escaped paths
		files := map[string]string{"README.md": strings.Repeat("r", 1200), "bin/x": "\x00" + strings.Repeat("b", 99),
			"docs/a%20b.md": "spaced", "big.txt": strings.Repeat("g", 70<<10), "huge.txt": strings.Repeat("h", 1<<20+1),
			"long.txt": longFile}
		body, ok := files[strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/repos/sf/code/raw/")]
		if !ok || r.URL.Query().Get("ref") != "main" {
			http.Error(w, `{"message":"The target couldn't be found."}`, http.StatusNotFound)
			return
		}
		io.WriteString(w, body)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/linkshort/linkshort/issues":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.issues = append(f.issues, body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"number": 42})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/sf/code/issues":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.issues = append(f.issues, body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"number": 41})
	case r.Method == http.MethodGet && f.scene != "" && r.URL.Path == "/api/v1/repos/"+f.scene+"/labels":
		labels := []factoryd.RepoLabel{}
		if r.URL.Query().Get("page") == "1" {
			labels = labLabels
		}
		json.NewEncoder(w).Encode(labels)
	case r.Method == http.MethodPost && f.scene != "" && r.URL.Path == "/api/v1/repos/"+f.scene+"/issues":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.issues = append(f.issues, body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"number": f.file(body)})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews"):
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		f.reviews = append(f.reviews, body)
		if f.failReview {
			http.Error(w, `{"message":"review refused"}`, http.StatusUnprocessableEntity)
			return
		}
		w.Write([]byte(`{"id":12}`))
	case strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/code/issues/") && strings.HasSuffix(r.URL.Path, "/dependencies"):
		switch r.Method {
		case http.MethodGet:
			list := f.deps[r.URL.Path]
			if r.URL.Query().Get("page") != "1" || list == nil {
				list = []map[string]any{}
			}
			json.NewEncoder(w).Encode(list)
		case http.MethodDelete:
			if f.failDeps != "" {
				http.Error(w, `{"message":`+strconv.Quote(f.failDeps)+`}`, cmp.Or(f.depsStatus, http.StatusInternalServerError))
				return
			}
			var meta struct {
				Index int64 `json:"index"`
			}
			json.NewDecoder(r.Body).Decode(&meta)
			f.deleted = append(f.deleted, r.URL.Path+" "+strconv.FormatInt(meta.Index, 10))
			if !f.depsStay {
				f.deps[r.URL.Path] = slices.DeleteFunc(f.deps[r.URL.Path], func(d map[string]any) bool { return d["number"] == float64(meta.Index) || d["number"] == meta.Index })
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
		}
	case r.Method == http.MethodPatch && len(f.deps[r.URL.Path+"/dependencies"]) > 0:
		http.Error(w, `{"message":"cannot close this issue because it still has open dependencies"}`, http.StatusPreconditionFailed)
	case r.Method == http.MethodGet && f.issueReads[r.URL.Path] != nil:
		json.NewEncoder(w).Encode(f.issueReads[r.URL.Path])
	case r.Method == http.MethodGet && rigIssue.MatchString(r.URL.Path):
		// the rig's cards' issues, as filed: an issue of 900 or more is none
		json.NewEncoder(w).Encode(map[string]any{"title": "Fix the cache", "body": "It drops entries.", "state": "open"})
	case r.Method == http.MethodPatch && (strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/code/issues/") || rigIssue.MatchString(r.URL.Path)):
		// the issue as it stands after the edit: the rig's issues are titled
		// "Fix the cache" with the body "It drops entries." until edited
		if f.failEdit {
			http.Error(w, `{"message":"edit refused"}`, http.StatusInternalServerError)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		f.patched = append(f.patched, r.URL.Path+" "+string(raw))
		var body map[string]string
		json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"title": cmp.Or(body["title"], "Fix the cache"), "body": cmp.Or(body["body"], "It drops entries.")})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/repos/") && strings.Contains(r.URL.Path, "/pulls/") && strings.HasSuffix(r.URL.Path, "/merge"):
		var body struct {
			Head string `json:"head_commit_id"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		pull := strings.TrimSuffix(r.URL.Path, "/merge")
		if read, ok := f.issueReads[pull]["head"].(map[string]any); ok && body.Head != "" && read["sha"] != body.Head {
			http.Error(w, `{"message":"head out of date"}`, http.StatusConflict)
			return
		}
		f.merged = append(f.merged, pull+" "+body.Head)
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/repos/") && strings.Contains(r.URL.Path, "/pulls/"):
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		f.closed = append(f.closed, r.URL.Path+" "+body["state"])
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/assets"):
		if f.failAssets {
			http.Error(w, `{"message":"asset refused"}`, http.StatusInternalServerError)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for field, files := range r.MultipartForm.File {
			for _, fh := range files {
				file, _ := fh.Open()
				data, _ := io.ReadAll(file)
				file.Close()
				f.assets = append(f.assets, asset{path: r.URL.Path, name: r.URL.Query().Get("name"), field: field, file: fh.Filename, data: data})
			}
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && f.listed[r.URL.Path] != nil:
		json.NewEncoder(w).Encode(f.listed[r.URL.Path])
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
		out := []map[string]string{}
		for _, b := range f.posted[r.URL.Path] {
			out = append(out, map[string]string{"body": b})
		}
		json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		f.comments[r.URL.Path] = body["body"]
		f.posted[r.URL.Path] = append(f.posted[r.URL.Path], body["body"])
		f.commentN++
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"id": f.commentN})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/code/issues/"):
		f.deleted = append(f.deleted, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/branches/main":
		fmt.Fprintf(w, `{"name":"main","commit":{"id":%q}}`, ciHead)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/code/commits/") && strings.HasSuffix(r.URL.Path, "/status"):
		// a commit without statuses: Forgejo answers an empty combined status
		sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/sf/code/commits/"), "/status")
		io.WriteString(w, cmp.Or(f.statuses[sha], `{"state":"","statuses":null}`))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/sf/code/pulls/9.diff":
		io.WriteString(w, cmp.Or(f.pullDiff, "diff --git a/cache.go b/cache.go\n-\treturn nil\n+\treturn c.entries[k]\n"))
	default:
		http.NotFound(w, r)
	}
}

// fakeTasks is the board's task store. read is called, with the mutex held,
// on every Task read; a test may set it to change the rows while a request
// runs (item 141: factoryd ends an accepted plan and files its cards seconds
// after the console's first read of it).
type fakeTasks struct {
	mu    sync.Mutex
	tasks []factoryd.BoardTask
	// offBoard are cards the store holds beside a test's own: the card of
	// the rig's pending merge request, which every request has
	offBoard []factoryd.BoardTask
	// marked are the issues MarkChatFiled was asked for, "repo#n why"
	marked []string
	// byIssue are the TaskByIssue reads, "repo#n"
	byIssue []string
	plans   map[string][]factoryd.PlanRevision // by task, oldest first
	// questions are the plans' questions by "task revision"
	questions map[string][]factoryd.PlanQuestion
	// proofs are the plans' proof rows by task, idx order
	proofs map[string][]factoryd.PlanProof
	// mergedRows are the cards with a pull_request_merged row, which merges
	// a card without a merge commit
	mergedRows map[string]bool
	// planClosed are the plans that hold a plan_closed row
	planClosed map[string]time.Time
	// criteria are the criteria verdict rows by task
	criteria map[string][]factoryd.CriterionVerdict
	deps     map[string][]string // the tasks a task depends on
	carries  map[string][]string // the cards a roll task carries
	// roadmap names, by "repository item", the card that builds a roadmap
	// item (the roadmap pull of 2026-11-01)
	roadmap  map[string]factoryd.Task
	refusals map[string][]factoryd.IntakeRefusal
	chain    map[string]factoryd.ChainFacts
	read     func(s *fakeTasks, id string)
	// boardReads are the BoardTask reads, by id
	boardReads []string
	// parks are the open image parks, every project's
	parks []factoryd.ImagePark
}

// ProjectImageParks are the parks of project's cards.
func (s *fakeTasks) ProjectImageParks(_ context.Context, project string) ([]factoryd.ImagePark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.ImagePark
	for _, p := range s.parks {
		if p.Project == project {
			out = append(out, p)
		}
	}
	return out, nil
}

// Dependencies are the tasks task id depends on, those not done first.
func (s *fakeTasks) Dependencies(_ context.Context, id string) ([]factoryd.Dependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var open, done []factoryd.Dependency
	for _, t := range s.tasks {
		d := factoryd.Dependency{TaskID: t.ID, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status}
		switch {
		case !slices.Contains(s.deps[id], t.ID):
		case t.Status == "done":
			done = append(done, d)
		default:
			open = append(open, d)
		}
	}
	return append(open, done...), nil
}

// stored are the store's cards: the test's, and those of offBoard the test
// names none of. The caller holds the lock.
func (s *fakeTasks) stored() []factoryd.BoardTask {
	out := slices.Clone(s.tasks)
	for _, t := range s.offBoard {
		if !slices.ContainsFunc(s.tasks, func(o factoryd.BoardTask) bool { return o.ID == t.ID }) {
			out = append(out, t)
		}
	}
	return out
}

func (s *fakeTasks) TaskStatuses(_ context.Context, ids []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, id := range ids {
		for _, t := range s.stored() {
			if t.ID == id {
				out[id] = t.Status
			}
		}
	}
	return out, nil
}

func (s *fakeTasks) ParentEnds(_ context.Context, ids []string) (map[string]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tasks := s.stored()
	out := map[string]time.Time{}
	for _, t := range tasks {
		if !slices.Contains(ids, t.ID) || t.Parent == "" {
			continue
		}
		for _, p := range tasks {
			if p.ID == t.Parent && factoryd.Final(p.Status) && p.FinishedAt != nil {
				out[t.ID] = *p.FinishedAt
			}
		}
	}
	return out, nil
}

func (s *fakeTasks) Dependents(_ context.Context, id string) ([]factoryd.Dependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Dependency
	for _, t := range s.tasks {
		if slices.Contains(s.deps[t.ID], id) {
			out = append(out, factoryd.Dependency{TaskID: t.ID, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
		}
	}
	return out, nil
}

func (s *fakeTasks) CountAdmitted(_ context.Context, repository string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, bt := range s.tasks {
		t := bt.Task
		if t.Repository != repository || t.Kind != "agent" || t.Unbound() {
			continue
		}
		if slices.Contains([]string{"running", "closing"}, t.Status) || (t.Status == "in-review" && t.Gate != factoryd.GateApproval) ||
			(t.Status == "queued" && t.AdmittedAt != nil) {
			n++
		}
	}
	return n, nil
}

// RoadmapHolder names the card that builds repository's roadmap item.
func (s *fakeTasks) RoadmapHolder(_ context.Context, repository string, item int, refile int64) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	holder, ok := s.roadmap[fmt.Sprintf("%s %d", repository, item)]
	if ok && refile > 0 && holder.IssueNumber == refile && (holder.Status == "closed" || holder.Status == "failed") {
		return factoryd.Task{}, false, nil
	}
	return holder, ok, nil
}

func (s *fakeTasks) IntakeRefusals(_ context.Context, repository string, issue int64) ([]factoryd.IntakeRefusal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refusals[fmt.Sprintf("%s %d", repository, issue)], nil
}

func (s *fakeTasks) CountQueue(_ context.Context, repository string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, bt := range s.tasks {
		t := bt.Task
		if t.Repository == repository && t.Kind == "agent" && !t.Unbound() && t.Status == "queued" && t.AdmittedAt == nil {
			n++
		}
	}
	return n, nil
}

func (s *fakeTasks) PlanRevision(_ context.Context, id string, n int) (factoryd.PlanRevision, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	revs := s.plans[id]
	for i := len(revs) - 1; i >= 0; i-- {
		if n == 0 || revs[i].Revision == n {
			return revs[i], true, nil
		}
	}
	return factoryd.PlanRevision{}, false, nil
}

func (s *fakeTasks) PlanQuestions(_ context.Context, id string, revision int) ([]factoryd.PlanQuestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.questions[fmt.Sprintf("%s %d", id, revision)]), nil
}

func (s *fakeTasks) PlanProofs(_ context.Context, id string) ([]factoryd.PlanProof, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.proofs[id]), nil
}

// answer is factoryd.AnswerPlanQuestion on the fake's questions: the
// confirmation is decided, a real question answered, either once; a
// confirmation the round's hold-outs wait on is refused, as the store
// refuses it (UndecidedProofs, ErrHoldoutsOpen).
func (s *fakeTasks) answer(id string, revision, idx int, decision, answer, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	qs := s.questions[fmt.Sprintf("%s %d", id, revision)]
	switch {
	case idx < 1 || idx > len(qs):
		return factoryd.ErrNotFound
	}
	q := &qs[idx-1]
	confirming := q.Kind == factoryd.QuestionConfirmation
	switch {
	case !confirming && decision != "":
		return factoryd.ErrDecisionReserved
	case confirming && decision != factoryd.DecisionConfirm && decision != factoryd.DecisionRevise:
		return factoryd.ErrDecisionRequired
	case confirming && decision == factoryd.DecisionRevise && strings.TrimSpace(answer) == "":
		return factoryd.ErrReviseWords
	case confirming && s.undecidedProofs(id, revision) > 0:
		return factoryd.ErrHoldoutsOpen
	case q.Answered():
		return factoryd.ErrAnswered
	}
	q.Answer, q.Decision, q.AnsweredBy = answer, decision, by
	return nil
}

// undecidedProofs is the store's UndecidedProofs on the fake's rows: how
// many of round's hold-outs wait for the human's okay or drop.
func (s *fakeTasks) undecidedProofs(id string, round int) int {
	n := 0
	for _, p := range s.proofs[id] {
		if p.Origin == factoryd.ProofOriginHoldout && p.Round == round && p.State == factoryd.ProofProposed {
			n++
		}
	}
	return n
}

// decide is factoryd.DecideHoldout on the fake's hold-outs: the round's
// confirmation unanswered, the row's state taking the verb.
func (s *fakeTasks) decide(id string, round, idx int, verb, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.questions[fmt.Sprintf("%s %d", id, round)] {
		if q.Kind == factoryd.QuestionConfirmation && q.Decision != "" {
			return factoryd.ErrAnswered
		}
	}
	state := map[string]string{"okay": factoryd.ProofOkayed, "drop": factoryd.ProofDropped}[verb]
	if state == "" {
		return fmt.Errorf("%w: %s", factoryd.ErrHoldoutClick, verb)
	}
	holds := false
	for i, p := range s.proofs[id] {
		if p.Idx != idx || p.Origin != factoryd.ProofOriginHoldout {
			continue
		}
		holds = true
		if p.Round == round && p.State == factoryd.ProofProposed {
			s.proofs[id][i].State = state
			return nil
		}
	}
	if holds {
		return factoryd.ErrHoldoutClick
	}
	return factoryd.ErrNoHoldout
}

func (s *fakeTasks) CriteriaVerdicts(_ context.Context, taskID string) ([]factoryd.CriterionVerdict, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.criteria[taskID], nil
}

func (s *fakeTasks) PlanCards(_ context.Context, plan string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if t.Parent == plan && t.Source == factoryd.SourcePlan {
			out = append(out, t.Task)
		}
	}
	return out, nil
}

// PlanDelivered mirrors factoryd.PlanDelivered: a plan card counts
// delivered when it is done, merged or closed, or its successor — the row
// factoryd.SuccessorID names, whatever source it filed under — is.
func (s *fakeTasks) PlanDelivered(_ context.Context, plan string) (bool, factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var open factoryd.Task
	for _, t := range s.tasks {
		if t.Parent != plan || t.Source != factoryd.SourcePlan {
			continue
		}
		c := t.Task
		for seen := map[string]bool{}; c.Status != "done" && c.Status != "merged"; {
			if seen[c.ID] {
				break
			}
			seen[c.ID] = true
			next, ok := s.taskByIDSansHook(factoryd.SuccessorID(c.ID))
			if !ok {
				break
			}
			c = next
		}
		if c.Status != "done" && c.Status != "merged" && c.Status != "closed" {
			if open.ID == "" {
				open = t.Task
			}
		}
	}
	return open.ID == "", open, nil
}

// taskByIDSansHook finds a task without the read hook, for fakes that
// read others' tasks themselves.
func (s *fakeTasks) taskByIDSansHook(id string) (factoryd.Task, bool) {
	for _, t := range s.tasks {
		if t.ID == id {
			return t.Task, true
		}
	}
	return factoryd.Task{}, false
}

func (s *fakeTasks) Task(_ context.Context, id string) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.read != nil {
		s.read(s, id)
	}
	for _, t := range s.stored() {
		if t.ID == id {
			return t.Task, true, nil
		}
	}
	return factoryd.Task{}, false, nil
}

func (s *fakeTasks) RollCarries(_ context.Context, id string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if slices.Contains(s.carries[id], t.ID) {
			out = append(out, t.Task)
		}
	}
	return out, nil
}

// TaskByIssue mirrors PGStore.TaskByIssue: the live card first, the
// newest one among the rest.
func (s *fakeTasks) TaskByIssue(_ context.Context, repository string, issue int64) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byIssue = append(s.byIssue, fmt.Sprintf("%s#%d", repository, issue))
	var held []factoryd.Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.IssueNumber == issue {
			held = append(held, t.Task)
		}
	}
	slices.SortFunc(held, factoryd.IssueCardOrder)
	if len(held) == 0 {
		return factoryd.Task{}, false, nil
	}
	return held[0], true, nil
}

// BoardTasks lists repository's open cards, as the store does, in its
// order: a chat task and a helper task are none, every final card is
// gone, and each card holds its live helpers.
func (s *fakeTasks) BoardTasks(_ context.Context, repository string) ([]factoryd.BoardTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cards := slices.DeleteFunc(slices.Clone(s.tasks), func(t factoryd.BoardTask) bool {
		return t.Repository != repository || t.Kind == factoryd.KindChat || factoryd.Final(t.Status) || t.Report()
	})
	for i := range cards {
		cards[i].Helpers = factoryd.HelpersOf(s.tasks, cards[i].ID)
	}
	factoryd.SortBoardTasks(cards)
	return cards, nil
}

func (s *fakeTasks) FinishedTasks(_ context.Context, q factoryd.FinishedQuery) ([]factoryd.BoardTask, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, rest := factoryd.FinishedPage(s.tasks, q)
	return page, rest, nil
}

// setHold puts hold h on card id, as the store takes one, on a card that
// has not started; nil ends the hold that holds it. False: the card took
// none, or no hold held it.
func (s *fakeTasks) setHold(id string, h *factoryd.CardHold) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.tasks, func(t factoryd.BoardTask) bool { return t.ID == id })
	if i < 0 || h != nil && !s.tasks[i].Holdable() || h == nil && !s.tasks[i].Held() {
		return false
	}
	s.tasks[i].Hold = h
	if h == nil {
		s.tasks[i].HoldView = factoryd.HoldView{}
	}
	return true
}

func (s *fakeTasks) BoardTask(_ context.Context, id string) (factoryd.BoardTask, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.boardReads = append(s.boardReads, id)
	all := s.stored()
	i := slices.IndexFunc(all, func(t factoryd.BoardTask) bool { return t.ID == id })
	if i < 0 {
		return factoryd.BoardTask{}, false, nil
	}
	bt := all[i]
	bt.Helpers = factoryd.HelpersOf(s.tasks, id)
	return bt, true, nil
}

// set replaces the tasks; the escalated ones carry reason. ChainLive is
// DeployLive over the set, as the store reads the column: a card whose
// change no green chain covers is not live, done or not.
// ChainFacts reads the chain rows the test seeded for repository's pull
// request pr, with the chain's acting cards from the task set, newest
// first as the store's ChainCard reads them.
func (s *fakeTasks) ChainFacts(_ context.Context, repository string, pr int64) (factoryd.ChainFacts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.chain[fmt.Sprintf("%s %d", repository, pr)]
	for _, actor := range []struct {
		source string
		into   **factoryd.Task
	}{{factoryd.SourceChainStall, &f.Stall}, {factoryd.SourceChainRepair, &f.Repair}} {
		newest := -1
		for i, t := range s.tasks {
			if t.Repository == repository && t.Source == actor.source && (newest < 0 || t.CreatedAt.After(s.tasks[newest].CreatedAt)) {
				newest = i
			}
		}
		if newest >= 0 {
			*actor.into = &s.tasks[newest].Task
		}
	}
	return f, nil
}

func (s *fakeTasks) set(reason string, tasks ...factoryd.Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks = nil
	for _, t := range tasks {
		b := factoryd.BoardTask{Task: t}
		if t.Status == "waiting-human" {
			b.Escalation = reason
		}
		s.tasks = append(s.tasks, b)
	}
	for i := range s.tasks {
		s.tasks[i].ChainLive = factoryd.DeployLive(s.tasks, s.tasks[i])
	}
}

// SetBrief stores task id's why line, summary and unchecked mark.
func (s *fakeTasks) SetBrief(_ context.Context, id, why, summary string, unchecked bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			s.tasks[i].Why, s.tasks[i].Summary, s.tasks[i].BriefUnchecked = why, summary, unchecked
			return nil
		}
	}
	return fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
}

// MarkChatFiled notes the issue whose card a chat filing marks.
func (s *fakeTasks) MarkChatFiled(_ context.Context, repository string, issue int64, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marked = append(s.marked, fmt.Sprintf("%s#%d %s", repository, issue, why))
	return nil
}

// SetObjective stores task id's objective.
func (s *fakeTasks) SetObjective(_ context.Context, id, objective string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			s.tasks[i].Objective = objective
			return nil
		}
	}
	return fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
}

// RaiseTaskBudget raises task id's budget by eur, as the store's one
// statement does, and answers the budget before and after.
func (s *fakeTasks) RaiseTaskBudget(_ context.Context, id string, eur float64) (float64, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			from := s.tasks[i].BudgetEUR
			s.tasks[i].BudgetEUR += eur
			return from, s.tasks[i].BudgetEUR, nil
		}
	}
	return 0, 0, fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
}

func (s *fakeTasks) AddTaskDeps(_ context.Context, id string, dependsOn []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deps == nil {
		s.deps = map[string][]string{}
	}
	for _, d := range dependsOn {
		if !slices.Contains(s.deps[id], d) {
			s.deps[id] = append(s.deps[id], d)
		}
	}
	return nil
}

func (s *fakeTasks) RemoveTaskDeps(_ context.Context, id string, dependsOn []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deps[id] = slices.DeleteFunc(s.deps[id], func(d string) bool { return slices.Contains(dependsOn, d) })
	return nil
}

// SetTaskAccent stores task id's accent colour; "" removes it.
func (s *fakeTasks) SetTaskAccent(_ context.Context, id, accent string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			s.tasks[i].Accent = accent
			return nil
		}
	}
	return fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
}

// fakeWriters are each project's writers by repository, the factory's own
// sf/code among them (Config.Writers).
type fakeWriters struct {
	mu    sync.Mutex
	by    map[string][]string
	asked int
	err   error
	delay time.Duration
}

// writes is Config.Writes over the same lists, by repository.
func (w *fakeWriters) writes(_ context.Context, repository, user string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return false, w.err
	}
	return slices.Contains(w.by[repository], user), nil
}

func (w *fakeWriters) list(context.Context) (string, map[string][]string, error) {
	time.Sleep(w.delay)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked++
	if w.err != nil {
		return "", nil, w.err
	}
	return "sf/code", maps.Clone(w.by), nil
}

type fakeObjects map[string][]byte

func (o fakeObjects) Put(_ context.Context, k string, b []byte) error { o[k] = b; return nil }
func (o fakeObjects) Get(_ context.Context, k string) ([]byte, error) { return o[k], nil }
func (o fakeObjects) Delete(_ context.Context, k string) error        { delete(o, k); return nil }

// fakeApprovals is the approval_requests table.
type fakeApprovals struct {
	mu   sync.Mutex
	rows []factoryd.ApprovalRequest
	// left records, by request id, whether its decision left the case to Act
	left map[int64]bool
}

func (a *fakeApprovals) ApprovalRequests(_ context.Context, status string) ([]factoryd.ApprovalRequest, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []factoryd.ApprovalRequest
	for _, r := range a.rows {
		if r.Status == status {
			out = append(out, r)
		}
	}
	return out, nil
}

func (a *fakeApprovals) DecideApproval(ctx context.Context, id int64, kind, status, by, note string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.left == nil {
		a.left = map[int64]bool{}
	}
	a.left[id] = factoryd.CaseLeftToAct(ctx)
	for i, r := range a.rows {
		if r.ID == id && r.Kind == kind && r.Status == "pending" {
			a.rows[i].Status, a.rows[i].DecidedBy, a.rows[i].DecisionNote = status, by, note
			return nil
		}
	}
	return factoryd.ErrNotFound
}

// approveMerge decides task taskID's pending merge request of pull
// request pr approved by by, as factoryd's ApproveMerge does before it
// signals the workflow.
func (a *fakeApprovals) approveMerge(taskID string, pr int64, by string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, q := range a.rows {
		if q.Kind == factoryd.ApprovalMerge && q.TaskID == taskID && q.PRNumber == pr && q.Status == "pending" {
			a.rows[i].Status, a.rows[i].DecidedBy = "approved", by
			return nil
		}
	}
	return fmt.Errorf("task %s has no pending merge approval for pull request #%d", taskID, pr)
}

func (a *fakeApprovals) get(id int64) factoryd.ApprovalRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.rows {
		if r.ID == id {
			return r
		}
	}
	return factoryd.ApprovalRequest{}
}

// fakeResources is cloudres.AgentStore: it records the calls.
type fakeResources struct {
	rows     []cloudres.Resource
	use      map[string]cloudres.EnvelopeUse
	standing map[string]cloudres.StandingUse
	calls    []string
}

func (f *fakeResources) Commissions(_ context.Context, since time.Time) ([]cloudres.Resource, error) {
	f.calls = append(f.calls, "commissions")
	return f.rows, nil
}

func (f *fakeResources) Use(_ context.Context, repo string) (cloudres.EnvelopeUse, error) {
	return f.use[repo], nil
}

func (f *fakeResources) Standing(_ context.Context, repo string) (cloudres.StandingUse, error) {
	return f.standing[repo], nil
}

// Promote records the standing block it was given for sf/code and for
// demo-app/demo-app.
func (f *fakeResources) Promote(_ context.Context, id int64, by string, standing func(repo string) policy.Standing) error {
	f.calls = append(f.calls, fmt.Sprintf("promote %d by %s under %v and %v", id, by, standing("sf/code"), standing("demo-app/demo-app")))
	if id == 410 {
		return fmt.Errorf("resource %d: %w", id, cloudres.ErrLeaseEnded)
	}
	if id == 500 {
		return errors.New(`pq: deadlock detected in "cloud_resources"`)
	}
	if id == 501 {
		return errors.New("the store rejected the token ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	}
	if id == 420 {
		return fmt.Errorf("resource %d: %w: server type cx53 is not in the standing types [cx23]", id, cloudres.ErrBeyondStanding)
	}
	return nil
}

func (f *fakeResources) EndLease(_ context.Context, id int64, by string) error {
	f.calls = append(f.calls, fmt.Sprintf("release %d by %s", id, by))
	if id == 404 {
		return fmt.Errorf("resource %d: %w", id, cloudres.ErrNotOpen)
	}
	return nil
}

// Commission answers a row by id from rows; 13 and any unknown id have
// none.
func (f *fakeResources) Commission(_ context.Context, id int64) (cloudres.Resource, bool, error) {
	for _, r := range f.rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return cloudres.Resource{}, false, nil
}

// fakeAlerts is the alerts table.
type fakeAlerts struct {
	rows []factoryd.Alert
}

func (a *fakeAlerts) Alerts(_ context.Context, limit int) ([]factoryd.Alert, error) {
	return a.rows[:min(limit, len(a.rows))], nil
}

type fakeLedger struct {
	mu        sync.Mutex
	from, to  time.Time
	costs     policy.Costs
	monthCaps map[string]float64 // budget.month_eur by project file
	processes map[string]policy.Process
	chat      *policy.ChatConfig // the policy's chat block
	commands  policy.Commands    // commands.yaml
	approvers []string           // the policy's; nil: sebastian
	files     map[string]policy.ProjectConfig
	calls     map[string][]policy.ModelCall // by task
	risk      policy.Risk
	routines  []policy.Routine  // policy.yaml's
	briefs    map[string]string // the routines' briefs by path
	down      bool              // no policy in force can be read
	// premiumCap is the policy's budget.premium_month_eur and premium the
	// month's spend on the premium class
	premiumCap, premium float64
	// enforced is the month's enforced spend the fake answers, the day's
	// and the premium's derived as the store derives them
	enforced policy.Enforced
}

// testProcesses are the shipped two processes: maintenance builds direct
// only, spec has a plan track.
func testProcesses() map[string]policy.Process {
	stages := []policy.Stage{
		{Name: "screening", OnFindings: "human", When: "outsider"},
		{Name: "checks", OnFindings: "agent", Enabled: true},
		{Name: "merge", OnFindings: "human", Enabled: true},
	}
	return map[string]policy.Process{
		"maintenance": {Tracks: policy.Tracks{Direct: policy.Track{Class: "coder"}},
			Stages: stages, Merge: policy.Merge{Queue: "none"}},
		"spec": {Tracks: policy.Tracks{Direct: policy.Track{Class: "coder"},
			Plan: &policy.Track{Class: "planner", Plan: &policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}}},
			Dependencies: &policy.Dependencies{WaitUntil: "done", OnFailed: "human"}, Stages: stages, Merge: policy.Merge{Queue: "project"}},
	}
}

func (l *fakeLedger) Costs(_ context.Context, from, to time.Time) (policy.Costs, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.from, l.to = from, to
	return l.costs, nil
}

// Enforced is the fake's enforced spend: the month's as set, the day's
// summed of its costs days and the premium's its premium figure; a
// period's whole, unless set, is its count and the count its reset ended.
func (l *fakeLedger) Enforced(_ context.Context, at time.Time) (policy.Enforced, error) {
	e := l.enforced
	e.Premium = l.premium
	for _, d := range l.costs.Days {
		if d.Day == at.Format(policy.DateLayout) {
			e.Day += d.Total
		}
	}
	whole := func(all *float64, count float64, r *policy.CapReset) {
		if *all == 0 {
			*all = count
			if r != nil {
				*all += r.BeforeEUR
			}
		}
	}
	whole(&e.DayAll, e.Day, e.DayReset)
	whole(&e.MonthAll, e.Month, e.MonthReset)
	whole(&e.PremiumAll, e.Premium, e.PremiumReset)
	return e, nil
}

func (l *fakeLedger) ModelCalls(_ context.Context, taskID string) ([]policy.ModelCall, error) {
	return l.calls[taskID], nil
}

// CallTotals sums the tasks' calls' tokens and EUR as the store's one
// query does over the audit rows.
func (l *fakeLedger) CallTotals(_ context.Context, tasks []string) (map[string]policy.CallTotals, error) {
	out := map[string]policy.CallTotals{}
	for _, id := range tasks {
		var t policy.CallTotals
		for _, c := range l.calls[id] {
			t.Prompt, t.Cached, t.Output = t.Prompt+c.PromptTokens, t.Cached+c.CachedTokens, t.Output+c.OutputTokens
			t.ModeledEUR += c.EUR
		}
		if t != (policy.CallTotals{}) {
			out[id] = t
		}
	}
	return out, nil
}

func (l *fakeLedger) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	if l.down {
		return policy.Version{}, false, errors.New("the ledger is down")
	}
	v := policy.Version{ID: 4, Commit: "c9d98bb0aa11", LoadedAt: time.Date(2026, 9, 27, 22, 50, 7, 0, time.UTC),
		ActivatedAt: time.Date(2026, 9, 27, 22, 56, 38, 0, time.UTC),
		Tree: policy.Tree{Document: policy.Document{Version: 1, Budget: policy.Budget{TaskDefaultEUR: 2, TaskMaxEUR: 5, DayEUR: 20, MonthEUR: 50, PremiumMonthEUR: l.premiumCap},
			Classes:         map[string]policy.Class{"coder": {Models: []string{"factory/small"}}},
			Limits:          policy.Limits{Sessions: 3, AgentTime: 20 * time.Minute, SupervisorCalls: 3, SupervisorTimeout: 6 * time.Minute, StrongerAfter: 1},
			Approvers:       []string{"sebastian"},
			EnvelopeDefault: policy.Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23"}, MaxCount: 2, MaxLeaseHours: 4, VolumeMaxGB: 20},
			Chat:            l.chat, Risk: l.risk, Routines: l.routines},
			Projects: map[string]policy.ProjectConfig{
				"demo-app": {Repository: "demo-app/demo-app", MergeRule: "human", Objects: "factory", Agents: "coder", Namespaces: []string{"demo-staging", "demo-prod"},
					Envelope: &policy.Envelope{MonthlyEUR: 30, ServerTypes: []string{"cx23", "cx33"}, MaxCount: 3, MaxLeaseHours: 8},
					Standing: &policy.Standing{MonthlyEUR: 12, ServerTypes: []string{"cx23"}, MaxCount: 2}},
				"infra": {Repository: "sf/infra", MergeRule: "human", Objects: "seed", Agents: "none"},
			},
			Processes: l.processes, Commands: l.commands, Briefs: l.briefs}}
	maps.Copy(v.Tree.Projects, l.files)
	if l.approvers != nil {
		v.Document.Approvers = l.approvers
	}
	for name, eur := range l.monthCaps {
		p := v.Tree.Projects[name]
		p.Budget = &policy.ProjectBudget{MonthEUR: eur}
		v.Tree.Projects[name] = p
	}
	return v, true, nil
}

type rig struct {
	c          *Console
	fg         *fakeForgejo
	tasks      *fakeTasks
	writers    *fakeWriters
	objects    fakeObjects
	ledger     *fakeLedger
	approvals  *fakeApprovals
	resources  *fakeResources
	alerts     *fakeAlerts
	projects   *fakeProjects
	sessions   *fakeSessions
	events     *fakeEvents
	chat       *fakeChat
	chatTokens *fakeChatTokens
	// deaths are the session death records by task id and session id
	deaths map[[2]string]factoryd.DeathRecord
	// lives are the running sessions by task id
	lives map[string]factoryd.LiveSession
	// cardSteps are card_step's answers by task id, step 1 first, and
	// boardDigests the board digests by repository; openCases are the
	// open cases by task id, endedCases the cases that ended, and
	// caseSteps their steps by case id
	cardSteps    map[string][]string
	boardDigests map[string]factoryd.BoardDigest
	openCases    map[string][]factoryd.Case
	endedCases   []factoryd.Case
	caseSteps    map[int64][]factoryd.CaseStep
	// stopKinds are the kinds of the stops the code that words them names,
	// by task id: a waiting card's case is of its stop's kind, else other
	stopKinds map[string]factoryd.CaseKind
	// caseAsks are the newest ask of each case by id
	caseAsks map[int64]factoryd.CaseAsk
	// roomFacts are the room facts RoomFacts answers by card, in place of
	// its live ask's stored facts, else its record's
	roomFacts map[string]factoryd.CaseFacts
	// briefs are the texts each card's sessions got, by task id
	briefs map[string][]factoryd.SessionBrief
	// web is the chat's fake web door; the gateway is the lab's scripted
	// model, nil in the tests
	web     *fakeWeb
	gateway *chatGateway
	// infra is the lab's configuration tree, nil in the tests
	infra    *infraFake
	mirrors  *fakeMirrors
	routines *fakeRoutines
	deps     *fakeDeps
	receipts *fakeReceipts
	figures  *fakeFigures
	// repoWriters are the writers of each project's repository, the
	// writer lists' map (writers.by)
	repoWriters map[string][]string
	signalErr   error
	retried     []string // "task by user" per RetryCard
	retryErr    error
	holdStopped bool     // what HoldCard answers as Stopped
	holdErr     error    // what HoldCard returns beside its result
	holdCalls   []string // "task|release|reason|by" per HoldCard
	handed      []string // "task by user" per GoCard
	goErr       error
	metrics     *sdkmetric.ManualReader
	invited     []string // "repository user permission" per AddCollaborator
	issueDeps   []string // "repository#issue on #dependency", the bot's issue dependencies
	closed      []string // "task by user" per CloseCard
	// closeAnswers are "task by user "note" after [writes]" per
	// RecordCloseAnswer: the Forgejo writes made before it; its id is the
	// entry's number, which dropped lists per DropCloseAnswer
	closeAnswers  []string
	dropped       []int64
	reran         []string // "repository@sha" per RerunStall
	rerunErr      error
	dismissed     []string // "repository@sha by user" per DismissStall
	rollRetried   []string // card id per RetryRoll
	followRetried []string // card id per RetryFollow
	dismissErr    error
	synced        []string // "project by user" per GitHubSync
	syncErr       error
	syncGate      chan struct{} // GitHubSync waits on it, when set
	// chatToken is every project's chat token, the wake's identity
	chatToken string
	// imageAsks are "repository: tool | need | image, by user" per
	// RequestImage, which answers imageAsk and imageErr, judging the
	// filing of imageAsk by its admission first
	imageAsks []string
	imageAsk  factoryd.ImageAsk
	imageErr  error
	// acted are the answers Act took, actErr its refusal, actErrs the
	// refusal of the nth answer; the fake has a case-resolving answer's
	// Post post its comment, as Act does, and actDid says what an answer
	// ran
	acted   []factoryd.ActInput
	actErr  error
	actErrs map[int]error
	actDid  func(factoryd.ActInput) []factoryd.CaseAction
	// actProposes makes Act answer a proposal: nothing ran
	actProposes bool
	// drawn is PoolDrawn's answer, drawnErr its failure
	drawn    policy.Draw
	drawnErr error
}

// fakeReceipts is the Receipts seam's fake: the stored receipts by task
// id, none for a task the map holds no entry for.
type fakeReceipts struct {
	rows map[string]factoryd.MergeReceipt
}

func (f *fakeReceipts) MergeReceipt(_ context.Context, taskID string) (factoryd.MergeReceipt, bool, error) {
	r, ok := f.rows[taskID]
	return r, ok, nil
}

var monthly = 8.99

// writerOf logs user in, as a further session of the rig, as a writer of
// repository alone.
func (r *rig) writerOf(t *testing.T, user, repository string) (*http.Cookie, *session) {
	t.Helper()
	r.repoWriters[repository] = append(r.repoWriters[repository], user)
	return memberLogin(t, r, user)
}

// readerOfCode logs user in as a writer of demo-app alone whom Forgejo
// shows the code project's repository: a reader of its board.
func (r *rig) readerOfCode(t *testing.T, user string) (*http.Cookie, *session) {
	t.Helper()
	r.c.cfg.HTTP = &http.Client{Transport: readerForgejo{http.DefaultTransport}}
	return r.writerOf(t, user, "demo-app/demo-app")
}

// forgetWriters drops the console's writer lists and its writes answers,
// so its next check reads the rig's anew.
func (r *rig) forgetWriters() {
	r.c.mu.Lock()
	r.c.writersT, r.c.written = time.Time{}, nil
	r.c.mu.Unlock()
}

// liveCasesOf are card taskID's live cases: its own, and its pending
// requests' cases, at the human, where none of its own holds the request.
func (r *rig) liveCasesOf(ctx context.Context, taskID string) ([]factoryd.Case, error) {
	base, err := r.ownCasesOf(ctx, taskID)
	for _, q := range r.requestCases(ctx, taskID) {
		if !slices.ContainsFunc(base, func(k factoryd.Case) bool { return factoryd.RequestAnswers(q.req, k) }) {
			base = append(base, q.c)
		}
	}
	return base, err
}

// ownCasesOf are the cases the rig holds for a task: those a test seats, else
// the one live case of a card waiting on a human, of the kind its stop
// opens in production.
func (r *rig) ownCasesOf(ctx context.Context, taskID string) ([]factoryd.Case, error) {
	if r.openCases != nil {
		return r.openCases[taskID], nil
	}
	// a card waiting on a human has its live case, as after the
	// cases' heal, unless the test seats cases of its own
	k, ok, _ := r.tasks.Task(ctx, taskID)
	if !ok || k.Status != "waiting-human" {
		return nil, nil
	}
	// the case's problem is the card's question, as caseFromAsk sets it
	bt, _, _ := r.tasks.BoardTask(ctx, taskID)
	problem, _, _ := strings.Cut(strings.TrimPrefix(bt.Escalation, factoryd.AgentAsks), "\n")
	if bt.Question != nil {
		problem = bt.Question.Ask
	}
	key := ""
	if k.Track == policy.TrackPlan {
		if open := r.tasks.planCases(taskID); len(open) > 0 {
			return open, nil
		}
		// a plan's case is its first open question, keyed on the newest
		// revision as caseFromAsk keys it
		if rev, ok, _ := r.tasks.PlanRevision(ctx, taskID, 0); ok {
			key = fmt.Sprintf("rig@r%d", rev.Revision)
			qs, _ := r.tasks.PlanQuestions(ctx, taskID, rev.Revision)
			if i := slices.IndexFunc(qs, func(q factoryd.PlanQuestion) bool { return !q.Answered() }); i >= 0 {
				problem = qs[i].Text
			}
		}
	}
	kind, facts := factoryd.CaseOther, map[string]any(nil)
	var money *factoryd.CaseMoney
	switch {
	case k.Kind == "human":
		// the question rides on its case, as the ask that opens it stores it
		kind = factoryd.CaseHumanCard
		if q := bt.Question; q != nil {
			facts = factoryd.HumanAsk{Q: *q, Asker: "agent", Via: factoryd.ViaChat}.Event(k).Detail
		}
	case k.Track == policy.TrackPlan:
		kind = factoryd.CasePlanQuestion
	case strings.HasPrefix(bt.Escalation, factoryd.AgentAsks):
		// an agent's question opens its own kind, its reason, its typed
		// question and its offered answers the case's facts, on a card with
		// room for a session
		kind, facts = factoryd.CaseAgentEscalate, roomyFacts(func(f *factoryd.CaseFacts) { f.Attempts = 1 })
		facts["reason"], facts["choices"], facts[factoryd.FactAsked] = bt.Escalation, bt.Choices, factoryd.AskFacts{Question: problem}
	default:
		// any other stop opens the kind its code names, on the card's
		// facts, as the trip opens it
		v, _ := r.c.inForce(ctx)
		trip, err := factoryd.TripCase(k, factoryd.CardFacts(k, v, ""), factoryd.TripInput{TaskID: k.ID, Reason: bt.Escalation, Choices: bt.Choices,
			Kind: cmp.Or(r.stopKinds[taskID], factoryd.CaseOther)}, func(s string) string { return s })
		if err != nil {
			return nil, err
		}
		kind, facts, money = trip.Kind, trip.Facts, trip.Money
	}
	return []factoryd.Case{{ID: 1, TaskID: taskID, Kind: kind, StateKey: key, Status: factoryd.CaseAtHuman, Problem: problem, CommentID: bt.QuestionComment, Facts: facts, Money: money}}, nil
}

// planCases are the cases of a plan's newest revision at the human, one for
// each unanswered question, as the asks open them.
func (s *fakeTasks) planCases(id string) []factoryd.Case {
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := 0
	for key := range s.questions {
		var task string
		var n int
		if _, err := fmt.Sscanf(key, "%s %d", &task, &n); err == nil && task == id {
			revision = max(revision, n)
		}
	}
	var out []factoryd.Case
	for i, q := range s.questions[fmt.Sprintf("%s %d", id, revision)] {
		if q.Answered() {
			continue
		}
		kind := factoryd.CasePlanQuestion
		if q.Kind == factoryd.QuestionConfirmation {
			kind = factoryd.CasePlanConfirmation
		}
		out = append(out, factoryd.Case{ID: int64(500 + i), TaskID: id, Kind: kind, Status: factoryd.CaseAtHuman, Problem: q.Text,
			Facts: map[string]any{"revision": float64(revision), "index": float64(i + 1), "question": q.Text, "choices": anySlice(q.Choices),
				"recommended": q.Recommended, "grounds": q.Grounds}})
	}
	return out
}

func anySlice(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// requestCase is a pending approval request of a task and the case that
// carries it, as the store opens one for each.
type requestCase struct {
	req factoryd.ApprovalRequest
	c   factoryd.Case
}

func (r *rig) requestCases(_ context.Context, taskID string) []requestCase {
	pending, _ := r.approvals.ApprovalRequests(context.Background(), "pending")
	var out []requestCase
	for _, q := range pending {
		kind := map[string]factoryd.CaseKind{factoryd.ApprovalMerge: factoryd.CaseMergeApproval,
			factoryd.ApprovalCriteria: factoryd.CasePlanCriteria, factoryd.ApprovalCriteriaRerun: factoryd.CasePlanCriteria}[q.Kind]
		if q.TaskID == taskID && kind != "" {
			// the case the request opens, as openRequestCase opens it
			k, err := factoryd.RequestCase(q)
			if err != nil {
				k = factoryd.Case{TaskID: taskID, Repository: q.Project, Kind: kind, Facts: map[string]any{"approval": q.ID}}
			}
			k.ID, k.Status, k.OpenedAt = 7000+q.ID, factoryd.CaseAtHuman, q.CreatedAt
			out = append(out, requestCase{q, k})
		}
	}
	return out
}

func newRig(t *testing.T) *rig {
	fg := newFakeForgejo(t)
	reader := sdkmetric.NewManualReader()
	metrics, err := telemetry.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	repoWriters := map[string][]string{"sf/code": {"sebastian"}, "demo-app/demo-app": {"sebastian"}, "linkshort/linkshort": {"sebastian"}}
	reviewed := factoryd.BoardTask{Task: factoryd.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 9}}
	r := &rig{fg: fg, tasks: &fakeTasks{offBoard: []factoryd.BoardTask{reviewed}}, stopKinds: map[string]factoryd.CaseKind{}, writers: &fakeWriters{by: repoWriters}, objects: fakeObjects{}, ledger: &fakeLedger{files: map[string]policy.ProjectConfig{}, processes: testProcesses()},
		approvals: &fakeApprovals{rows: []factoryd.ApprovalRequest{
			{ID: 3, Kind: "resource", TaskID: "t-res", Project: "sf/code", Status: "pending", MonthlyEUR: &monthly,
				Reason: "load test (beyond the envelope: a lease of 300 minutes exceeds the envelope's 4 h)",
				Spec: json.RawMessage(`{"server_type":"cx33","purpose":"load test","lease_minutes":300,"volume_gb":0,"location":"fsn1",` +
					`"reservation_eur":0.072,"hourly_eur":0.0144,"beyond_envelope":["a lease of 300 minutes exceeds the envelope's 4 h"]}`)},
			{ID: 4, Kind: "merge", TaskID: "t-m", Project: "sf/code", PRNumber: 9, Status: "pending",
				Spec: json.RawMessage(`{"risk_class":"high","migration":true,"migrations":["internal/factoryd/migrations/0018_x.sql"],` +
					`"verdict_summary":"adds the column safely","review":{"verdict":"approve","summary":"adds the column safely",` +
					`"verdicts":{"internal/api.go: the handler leaks the client":{"state":"dropped","why":"handler.go:40 closes it on every path","evidence":"grep finds the client closed in handler.go:40","round":1},` +
					`"a follow-up files the docs":{"state":"remark","why":"a style preference"}}},"head_sha":"abc123",` +
					`"failed_tests":[{"job":"test","test":"TestA","package":"p/q","kind":"failed"}],"recommendation":"Adds the column; merge it.","why_human":["the project's merge rule is human","risk class high is requires_approval"],` +
					`"earlier_reviews":[{"verdict":"concerns","summary":"the column lacks a default","findings":["0018_x.sql: add a default"],` +
					`"verdicts":{"0018_x.sql: add a default":{"state":"dropped","evidence":"main already held the default","round":1}}}],` +
					`"audit":{"verdict":"findings","model":"big","deployment":"zai/glm-5.3","findings":[` +
					`{"item":"secret in the diff: private key","file":"internal/x/x_test.go","line":14,"why":"an added line has the shape of a private key (pre-check)"},` +
					`{"item":"the audit gave no verdict","why":"the answer is not one JSON object: EOF"}]}}`)},
			{ID: 5, Kind: "merge", TaskID: "t-old", Project: "sf/code", PRNumber: 8, Status: "denied"},
		}},
		resources: &fakeResources{}, alerts: &fakeAlerts{}, projects: &fakeProjects{rows: projectRows()}, metrics: reader,
		figures:     &fakeFigures{report: metricsFiguresReport()},
		events:      &fakeEvents{bus: factoryd.NewEventBus()},
		mirrors:     &fakeMirrors{rows: map[string]factoryd.Mirror{}, push: map[string][]factoryd.PushMirror{}},
		routines:    &fakeRoutines{},
		deps:        &fakeDeps{},
		receipts:    &fakeReceipts{},
		repoWriters: repoWriters,
		chatToken:   "chat-token"}
	r.chatTokens = &fakeChatTokens{}
	r.chat = &fakeChat{tasks: r.tasks, chatTokens: r.chatTokens}
	r.sessions = newFakeSessions()
	c, err := New(Config{
		Metrics:   metrics,
		PublicURL: "https://console.example", ForgejoURL: fg.srv.URL, ForgejoPublicURL: "https://git.example",
		ClientID: "cid", ClientSecret: "csecret", SessionKey: []byte("0123456789abcdef0123456789abcdef"),
		Sessions: r.sessions, Facts: fakeFacts{},
		Tasks: r.tasks, Writers: r.writers.list, Writes: r.writers.writes, Timelines: r.objects, Policies: r.ledger, Costs: r.ledger, Dependencies: r.deps, Receipts: r.receipts,
		ConfigRepo: "https://git.example/sf/infra", ConfigDir: "factory",
		Approvals: r.approvals, Resources: r.resources, Alerts: r.alerts,
		DeploymentHealth: func(ctx context.Context, p factoryd.Project, deployment, namespace string) (string, error) {
			return factoryd.DeploymentHealthText(ctx, healthStub{}, p, deployment, namespace, time.Date(2026, 10, 22, 22, 0, 0, 0, time.UTC))
		},
		ClusterFacts: func(ctx context.Context, taskID, sessionID string, since, until time.Time, hideCommand bool) (string, error) {
			return factoryd.ClusterFactsReader{Store: rigCluster{r: r}, Live: rigLive{r}}.Text(ctx, taskID, sessionID, since, until, time.Date(2026, 10, 22, 22, 0, 0, 0, time.UTC), hideCommand)
		},
		Projects: r.projects, Events: r.events, Figures: r.figures, Bus: r.events.bus, Chat: r.chat, ChatTokens: r.chatTokens, Mirrors: r.mirrors, Routines: r.routines,
		CardDigest: func(ctx context.Context, taskID string) (factoryd.CardDigest, error) {
			k, _, err := r.tasks.Task(ctx, taskID)
			return factoryd.CardDigest{Head: factoryd.DigestHead{Issue: int(k.IssueNumber), BudgetEUR: k.BudgetEUR, SpentEUR: k.SpentEUR,
				Status: k.Status, Gate: k.Gate}}, err
		},
		CardStep: func(ctx context.Context, taskID string, n int, cardRead string, _ factoryd.TranscriptPointer) (string, error) {
			k, _, err := r.tasks.Task(ctx, taskID)
			if err != nil {
				return "", err
			}
			steps := r.cardSteps[taskID]
			if n >= 1 && n <= len(steps) {
				return steps[n-1], nil
			}
			return "", factoryd.ErrNoStep(fmt.Sprintf("#%d has steps 1 to %d; %s numbers them", k.IssueNumber, len(steps), cardRead))
		},
		BoardDigest: func(_ context.Context, repository string) (factoryd.BoardDigest, error) {
			return r.boardDigests[repository], nil
		},
		SessionBriefs: func(_ context.Context, taskID string) ([]factoryd.SessionBrief, error) {
			return r.briefs[taskID], nil
		},
		OpenCasesOf: r.liveCasesOf,
		CaseByID: func(ctx context.Context, id int64) (factoryd.Case, error) {
			all := slices.Clone(r.endedCases)
			for _, open := range r.openCases {
				all = append(all, open...)
			}
			for _, a := range r.approvals.rows {
				for _, q := range r.requestCases(ctx, a.TaskID) {
					all = append(all, q.c)
				}
			}
			if i := slices.IndexFunc(all, func(k factoryd.Case) bool { return k.ID == id }); i >= 0 {
				return all[i], nil
			}
			return factoryd.Case{}, fmt.Errorf("case %d: %w", id, factoryd.ErrNotFound)
		},
		CaseDesk: func(ctx context.Context, repository string) (factoryd.CaseDesk, error) {
			// the desk reads every case of the repository, a final card's
			// too (a plan's wait beside its done plan)
			r.tasks.mu.Lock()
			tasks := slices.DeleteFunc(slices.Clone(r.tasks.tasks), func(t factoryd.BoardTask) bool {
				return t.Repository != repository
			})
			r.tasks.mu.Unlock()
			d := factoryd.CaseDesk{Asks: map[int64]factoryd.CaseAsk{}}
			for id, ask := range r.caseAsks {
				d.Asks[id] = ask
			}
			// a pending merge request's case is on the desk, its card on the board or not
			for _, a := range r.approvals.rows {
				if a.Project == repository && a.Kind == factoryd.ApprovalMerge && !slices.ContainsFunc(tasks, func(bt factoryd.BoardTask) bool { return bt.ID == a.TaskID }) {
					tasks = append(tasks, factoryd.BoardTask{Task: factoryd.Task{ID: a.TaskID, Repository: repository}})
				}
			}
			for _, bt := range tasks {
				open, _ := r.ownCasesOf(ctx, bt.ID)
				for _, q := range r.requestCases(ctx, bt.ID) {
					if q.c.Kind == factoryd.CaseMergeApproval && !slices.ContainsFunc(open, func(k factoryd.Case) bool { return factoryd.RequestAnswers(q.req, k) }) {
						open = append(open, q.c)
					}
				}
				for _, k := range open {
					d.Cases = append(d.Cases, k)
				}
			}
			return d, err
		},
		// the newest of the cases OpenCasesOf answers that an answer on
		// the card ends, as the store reads it
		NewestAskCase: func(ctx context.Context, taskID string) (factoryd.Case, error) {
			open, err := r.c.cfg.OpenCasesOf(ctx, taskID)
			var newest factoryd.Case
			for _, k := range open {
				if factoryd.AnsweredOnCard(k.Kind) && k.ID > newest.ID {
					newest = k
				}
			}
			return newest, err
		},
		Act: func(ctx context.Context, in factoryd.ActInput) (factoryd.ActResult, error) {
			r.acted = append(r.acted, in)
			out := factoryd.ActResult{Text: fmt.Sprintf("Case %d took %s.", in.CaseID, in.Res.Action)}
			if r.actProposes {
				return factoryd.ActResult{Text: fmt.Sprintf("Proposed %s on #1: the human confirms it on the card.", in.Res.Action), Proposed: true}, nil
			}
			if r.actDid != nil {
				out.Did = r.actDid(in)
			}
			if err := cmp.Or(r.actErrs[len(r.acted)], r.actErr); err != nil {
				return factoryd.ActResult{Did: out.Did}, err // what ran before the failure, as Act answers it
			}
			if in.Work != nil {
				// Act runs a choice's work once it accepts the answer
				posted, err := in.Work(ctx)
				if err != nil {
					return factoryd.ActResult{}, err
				}
				out.Comment, in.Post = posted, nil
				if factoryd.IsBoardAction(in.Res.Action) {
					return out, nil
				}
			}
			// the real keepsOpen mirrored: a note records a step and ends
			// nothing, withdraw ends with no answer row, and the chain
			// stall's re-run alone keeps its case live — a park settles
			if in.CaseID == 0 || in.Res.Action == factoryd.ActNote || in.Res.Action == factoryd.ActWithdraw || in.Res.Action == factoryd.AnswerRerunAgain {
				return out, nil
			}
			if in.Post != nil {
				id, err := in.Post(ctx)
				if err != nil {
					return out, err
				}
				out.Comment = id
			}
			// the answer's row, as Act records it: a grant of sessions is
			// session_granted, a human card's choice names its value
			k, _, _ := r.tasks.Task(ctx, in.TaskID)
			detail := map[string]any{"action": in.Res.Action, "case_id": in.CaseID, "answer": cmp.Or(in.Res.Note, in.Res.Action)}
			if out.Comment != 0 {
				detail["comment"] = out.Comment
			}
			if k.Kind == "human" {
				detail["value"] = in.Res.Action
			}
			for k, v := range in.Detail {
				if _, set := detail[k]; !set {
					detail[k] = v
				}
			}
			kind := factoryd.EventQuestionAnswered
			if n, _ := in.Res.Args["sessions"].(int); in.Res.Action == factoryd.ActExtend && n > 0 {
				kind = factoryd.EventSessionGranted
			}
			_, err := r.events.Record(ctx, factoryd.Event{Repository: k.Repository, TaskID: in.TaskID, IssueNumber: k.IssueNumber,
				Kind: kind, Actor: in.By, Via: in.Via, Detail: detail})
			return out, err
		},
		PoolDrawn: func(context.Context, string, time.Time) (policy.Draw, error) { return r.drawn, r.drawnErr },
		RoomFacts: func(ctx context.Context, t factoryd.Task) (factoryd.CaseFacts, error) {
			if f, ok := r.roomFacts[t.ID]; ok {
				return f, nil
			}
			if k, err := r.c.cfg.NewestAskCase(ctx, t.ID); err == nil && k.ID != 0 {
				return factoryd.FactsOf(k), nil
			}
			v, _, err := r.ledger.CurrentPolicy(ctx)
			return factoryd.CardFacts(t, v, ""), err
		},
		CaseSteps: func(_ context.Context, caseID int64) ([]factoryd.CaseStep, error) { return r.caseSteps[caseID], nil },
		ChatToken: func(factoryd.Project) string { return r.chatToken },
		GitHubSync: func(_ context.Context, project, by string) (string, error) {
			if r.syncGate != nil {
				<-r.syncGate
			}
			r.synced = append(r.synced, project+" by "+by)
			return "Pull request #3 brings GitHub's default branch of acme/app at abc1234 to main.", r.syncErr
		},
		CheckMerge: func(context.Context, string, int64, string) error { return nil },
		ApproveMerge: func(_ context.Context, taskID string, pr int64, approver string) error {
			fg.mu.Lock()
			fg.calls = append(fg.calls, fmt.Sprintf("SIGNAL approved %s #%d by %s", taskID, pr, approver))
			fg.mu.Unlock()
			if r.signalErr != nil {
				return r.signalErr
			}
			return r.approvals.approveMerge(taskID, pr, approver)
		},
		RerunChecks: func(_ context.Context, taskID string, pr int64, by string) error {
			fg.mu.Lock()
			defer fg.mu.Unlock()
			fg.calls = append(fg.calls, fmt.Sprintf("SIGNAL rerun_checks %s #%d by %s", taskID, pr, by))
			return r.signalErr
		},
		CloseFactoryPR: func(_ context.Context, taskID string, pr int64, by, words string) error {
			fg.mu.Lock()
			defer fg.mu.Unlock()
			fg.calls = append(fg.calls, fmt.Sprintf("SIGNAL changes_requested %s #%d by %s: %s", taskID, pr, by, words))
			return r.signalErr
		},
		AnswerPlan: func(ctx context.Context, taskID string, revision, idx int, decision, answer, by string) error {
			if newest, _, _ := r.tasks.PlanRevision(ctx, taskID, 0); newest.Revision != revision {
				return factoryd.ErrStalePlan{Newest: newest.Revision}
			}
			if err := r.tasks.answer(taskID, revision, idx, decision, answer, by); err != nil {
				return err
			}
			fg.mu.Lock()
			defer fg.mu.Unlock()
			fg.calls = append(fg.calls, fmt.Sprintf("SIGNAL plan_answered %s %d %d by %s", taskID, revision, idx, by))
			return nil
		},
		AnswerPlanQuestions: func(ctx context.Context, taskID string, revision int, answers []factoryd.PlanAnswer, by string) error {
			if newest, _, _ := r.tasks.PlanRevision(ctx, taskID, 0); newest.Revision != revision {
				return factoryd.ErrStalePlan{Newest: newest.Revision}
			}
			for _, a := range answers {
				if err := r.tasks.answer(taskID, revision, a.Idx, a.Decision, a.Text, by); err != nil {
					return err
				}
			}
			fg.mu.Lock()
			defer fg.mu.Unlock()
			for _, a := range answers {
				fg.calls = append(fg.calls, fmt.Sprintf("SIGNAL plan_answered %s %d %d by %s", taskID, revision, a.Idx, by))
			}
			return nil
		},
		DecideHoldout: func(ctx context.Context, taskID string, revision, idx int, verb, by string) error {
			if newest, _, _ := r.tasks.PlanRevision(ctx, taskID, 0); newest.Revision != revision {
				return factoryd.ErrStalePlan{Newest: newest.Revision}
			}
			if err := r.tasks.decide(taskID, revision, idx, verb, by); err != nil {
				return err
			}
			fg.mu.Lock()
			defer fg.mu.Unlock()
			fg.calls = append(fg.calls, fmt.Sprintf("SIGNAL holdout_decided %s %d %d %s by %s", taskID, revision, idx, verb, by))
			return nil
		},
		CloseCard: func(_ context.Context, taskID, by string) error {
			r.closed = append(r.closed, taskID+" by "+by)
			return nil
		},
		RecordCloseAnswer: func(_ context.Context, taskID, by, note string) (int64, error) {
			r.closeAnswers = append(r.closeAnswers, fmt.Sprintf("%s by %s %q after %v", taskID, by, note, writesOf(fg)))
			return int64(len(r.closeAnswers)), nil
		},
		DropCloseAnswer: func(_ context.Context, id int64) error {
			r.dropped = append(r.dropped, id)
			return nil
		},
		RerunStall: func(_ context.Context, repository, sha string) error {
			r.reran = append(r.reran, repository+"@"+sha)
			return r.rerunErr
		},
		DismissStall: func(_ context.Context, repository, sha, by string) error {
			r.dismissed = append(r.dismissed, repository+"@"+sha+" by "+by)
			return r.dismissErr
		},
		RetryRoll: func(_ context.Context, card factoryd.Task) error {
			r.rollRetried = append(r.rollRetried, card.ID)
			return nil
		},
		RetryFollow: func(_ context.Context, card factoryd.Task) error {
			r.followRetried = append(r.followRetried, card.ID)
			return nil
		},
		RetryCard: func(_ context.Context, taskID, by string) (int64, error) {
			r.retried = append(r.retried, taskID+" by "+by)
			return 9, r.retryErr
		},
		GoCard: func(_ context.Context, taskID, by string) (int64, error) {
			r.handed = append(r.handed, taskID+" by "+by)
			return 16, r.goErr
		},
		HoldCard: func(_ context.Context, taskID, release, reason, by string) (factoryd.HoldResult, error) {
			r.holdCalls = append(r.holdCalls, taskID+"|"+release+"|"+reason+"|"+by)
			held := r.tasks.setHold(taskID, &factoryd.CardHold{Reason: reason, Release: release, By: by})
			return factoryd.HoldResult{Held: held, Stopped: held && r.holdStopped}, r.holdErr
		},
		ReleaseCardHold: func(_ context.Context, taskID string) (bool, error) {
			return r.tasks.setHold(taskID, nil), nil
		},
		RequestImage: func(_ context.Context, repository, tool, need, image, by string, admit func(string) error) (factoryd.ImageAsk, error) {
			r.imageAsks = append(r.imageAsks, repository+": "+tool+" | "+need+" | "+image+", by "+by)
			if r.imageAsk.Filed {
				if err := admit("Add " + tool + " to image " + r.imageAsk.Target); err != nil {
					return factoryd.ImageAsk{}, err
				}
			}
			return r.imageAsk, r.imageErr
		},
		AddCollaborator: func(_ context.Context, repo factoryd.Repo, user, permission string) error {
			r.invited = append(r.invited, repo.String()+" "+user+" "+permission)
			return nil
		},
		DeployNow:                func(context.Context, string, string, string, string) (string, error) { return "", factoryd.ErrNotHeld },
		GrantCriteria:            func(context.Context, string, string, int64) (int, error) { return 0, nil },
		DecideCriterion:          func(context.Context, string, string, string, string, string) error { return nil },
		ConfirmDeliveredCriteria: func(context.Context, string, string, string) (int, error) { return 0, nil },
		Replan:                   func(context.Context, string, string, string, bool) (string, error) { return "", nil },
		CheckProject:             func(context.Context, string, []byte) ([]string, error) { return nil, nil },
		MainExists:               func(context.Context, factoryd.Repo) (bool, error) { return false, nil },
		ReconcileError:           func(string) string { return "" },
		SetIssueDependency: func(_ context.Context, repo factoryd.Repo, number, dependency int64, remove bool) error {
			edge := fmt.Sprintf("%s#%d on #%d", repo, number, dependency)
			r.issueDeps = slices.DeleteFunc(r.issueDeps, func(e string) bool { return e == edge })
			if !remove {
				r.issueDeps = append(r.issueDeps, edge)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	return r
}

func (r *rig) do(req *http.Request, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	r.c.ServeHTTP(rec, req)
	return rec
}

func cookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

// login runs /login and the callback as Forgejo would answer them and
// returns the session cookie (nil when none was set) and the callback's
// response.
func (r *rig) login(t *testing.T) (*http.Cookie, *httptest.ResponseRecorder) {
	t.Helper()
	rec := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("/login = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	r.fg.mu.Lock()
	r.fg.challenge = loc.Query().Get("code_challenge")
	r.fg.mu.Unlock()
	state := cookie(t, rec, loginCookie)
	cb := r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=the-code&state="+url.QueryEscape(loc.Query().Get("state")), nil), state)
	return cookie(t, cb, sessionCookie), cb
}

// readSession is the login of ck as a second Console value over the same
// store reads it: the restart case (roadmap 164). nil when no row answers.
func (r *rig) readSession(t *testing.T, ck *http.Cookie) *session {
	t.Helper()
	other, err := New(r.c.cfg)
	if err != nil {
		t.Fatal(err)
	}
	other.writers, other.writersT = r.c.writers, time.Now().Add(time.Hour) // the writer check stays cached: no extra Forgejo read
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(ck)
	s, err := other.session(req)
	if err != nil {
		t.Fatalf("the session read: %v", err)
	}
	return s
}

// tokens are the session's OAuth tokens as they stand in its row now.
func (r *rig) tokens(t *testing.T, ck *http.Cookie) (access, refresh string) {
	t.Helper()
	hash := sessionIDHash(ck.Value)
	row, ok := r.sessions.row(hash)
	if !ok {
		t.Fatal("no session row")
	}
	access, err := openToken(r.c.cfg.SessionKey, row.Access, hash)
	if err != nil {
		t.Fatalf("the stored access token: %v", err)
	}
	refresh, err = openToken(r.c.cfg.SessionKey, row.Refresh, hash)
	if err != nil {
		t.Fatalf("the stored refresh token: %v", err)
	}
	return access, refresh
}

func (r *rig) loggedIn(t *testing.T) (*http.Cookie, *session) {
	t.Helper()
	ck, cb := r.login(t)
	if ck == nil || cb.Code != http.StatusSeeOther {
		t.Fatalf("login: callback = %d, session cookie %v", cb.Code, ck)
	}
	s := r.readSession(t, ck)
	if s == nil {
		t.Fatal("loggedIn: the fresh login's row does not read back")
	}
	return ck, s
}

func post(path string, form url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func TestLoginRedirectCarriesPKCEAndExplicitScope(t *testing.T) {
	r := newRig(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != "https://git.example/login/oauth/authorize" {
		t.Fatalf("redirect to %s, want the public Forgejo authorize URL", got)
	}
	q := loc.Query()
	want := map[string]string{"client_id": "cid", "redirect_uri": "https://console.example/auth/callback", "response_type": "code",
		"scope": "read:user write:repository write:issue", "code_challenge_method": "S256"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q.Get("code_challenge")) != 43 || q.Get("state") == "" {
		t.Errorf("code_challenge %q / state %q: want a S256 challenge and a state", q.Get("code_challenge"), q.Get("state"))
	}
	ck := cookie(t, rec, loginCookie)
	if ck == nil || !strings.HasPrefix(ck.Value, q.Get("state")+".") || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("login cookie %+v: want the state, HttpOnly, Secure, Lax", ck)
	}
}

func TestLoginExchangesCodeInClusterWithVerifierAndSecret(t *testing.T) {
	r := newRig(t)
	ck, cb := r.login(t)
	if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != "/" {
		t.Fatalf("callback = %d to %q, want 303 to /", cb.Code, cb.Header().Get("Location"))
	}
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" {
		t.Fatalf("session cookie %+v: want HttpOnly, Secure, Lax, path /", ck)
	}
	g := r.fg.grants[0]
	if g.Get("grant_type") != "authorization_code" || g.Get("code") != "the-code" || g.Get("client_secret") != "csecret" ||
		g.Get("redirect_uri") != "https://console.example/auth/callback" || g.Get("code_verifier") == "" {
		t.Fatalf("code exchange form %v", g)
	}
	if !strings.Contains(r.fg.calls[0], "GET /api/v1/user Bearer access-1") {
		t.Fatalf("calls %v: want the user read with the new token", r.fg.calls)
	}
	s := r.readSession(t, ck)
	if s == nil {
		t.Fatal("the fresh login's row does not read back")
	}
	if s.user != "sebastian" || s.access != "access-1" || s.refresh != "refresh-1" || strings.Contains(ck.Value, "access") {
		t.Fatalf("session %+v: tokens stay server-side", s)
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if strings.Contains(body, "access-1") || strings.Contains(body, "refresh-1") {
		t.Fatal("a token reached the page")
	}
}

// A browser keeps no answer of the login: a tab restored from its cache
// would show a callback's answer of days ago, or carry a spent state, in
// place of asking again.
func TestLoginAnswersAreNeverStored(t *testing.T) {
	r := newRig(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	_, cb := r.login(t)
	stale := r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=c&state=other", nil))
	for name, a := range map[string]*httptest.ResponseRecorder{"/login": rec, "the callback": cb, "a stale callback": stale} {
		if got := a.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q, want no-store", name, got)
		}
	}
}

// A callback whose state the login cookie does not hold exchanges nothing
// and starts the login again, keeping the cookie: it may be the pending
// login of another tab.
func TestCallbackRestartsAForeignState(t *testing.T) {
	r := newRig(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	state := cookie(t, rec, loginCookie)
	cb := r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=c&state=other", nil), state)
	if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != "/login" || cookie(t, cb, sessionCookie) != nil || len(r.fg.grants) != 0 {
		t.Fatalf("foreign state: %d to %q, grants %d: want 303 to /login, no exchange, no session", cb.Code, cb.Header().Get("Location"), len(r.fg.grants))
	}
	if cookie(t, cb, loginCookie) != nil {
		t.Fatal("a foreign state's callback touched the pending login's cookie")
	}
	st := strings.SplitN(state.Value, ".", 2)[0]
	cb = r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=c&state="+st, nil))
	if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != "/login" {
		t.Fatalf("no state cookie: %d to %q, want 303 to /login", cb.Code, cb.Header().Get("Location"))
	}
}

// An idle tab whose session ended sends its page and its event stream's
// reconnect to /login at once, as two tabs do. A /login that carries a
// pending login reuses it; two that cross before either cookie lands each
// mint one, and the callback of the overwritten one starts again and
// finishes on the login the cookie holds.
func TestConcurrentLoginsEndInOneSession(t *testing.T) {
	r := newRig(t)
	stateOf := func(rec *httptest.ResponseRecorder) (state, challenge string) {
		t.Helper()
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return loc.Query().Get("state"), loc.Query().Get("code_challenge")
	}
	page := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	pending := cookie(t, page, loginCookie)
	stream := r.do(httptest.NewRequest(http.MethodGet, "/login", nil), pending)
	if a, _ := stateOf(page); a == "" {
		t.Fatal("no state")
	} else if b, _ := stateOf(stream); b != a || cookie(t, stream, loginCookie) != nil {
		t.Fatalf("a /login with a pending login: state %q, want its %q and no new cookie", b, a)
	}

	crossed := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	kept := cookie(t, crossed, loginCookie)
	pageState, _ := stateOf(page)
	cb := r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=the-code&state="+url.QueryEscape(pageState), nil), kept)
	if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != "/login" || len(r.fg.grants) != 0 {
		t.Fatalf("the overwritten login's callback: %d to %q, grants %d: want 303 to /login, no exchange",
			cb.Code, cb.Header().Get("Location"), len(r.fg.grants))
	}
	again := r.do(httptest.NewRequest(http.MethodGet, "/login", nil), kept)
	state, challenge := stateOf(again)
	if want, _ := stateOf(crossed); state != want {
		t.Fatalf("the restart's state %q, want the kept login's %q", state, want)
	}
	r.fg.mu.Lock()
	r.fg.challenge = challenge
	r.fg.mu.Unlock()
	cb = r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=the-code&state="+url.QueryEscape(state), nil), kept)
	if ck := cookie(t, cb, sessionCookie); cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != "/" || ck == nil || r.readSession(t, ck) == nil {
		t.Fatalf("the restart's callback: %d to %q: want 303 to / with a session", cb.Code, cb.Header().Get("Location"))
	}
	if gone := cookie(t, cb, loginCookie); gone == nil || gone.MaxAge >= 0 {
		t.Fatalf("login cookie after the callback %+v: want it deleted", gone)
	}
}

// An anonymous /login keeps nothing on the server: the state and the PKCE
// verifier travel in the signed login cookie, and a cookie whose parts or
// signature were changed, or that expired, exchanges nothing: the login
// starts again.
func TestLoginKeepsNoServerStateAndRefusesATamperedCookie(t *testing.T) {
	r := newRig(t)
	for range 1000 {
		r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	}
	if n := serverState(r.c); n != 0 {
		t.Fatalf("1000 anonymous logins left %d entries of server state", n)
	}
	rec := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	ck := cookie(t, rec, loginCookie)
	parts := strings.Split(ck.Value, ".")
	if len(parts) != 4 {
		t.Fatalf("login cookie %q: want state.verifier.expiry.mac", ck.Value)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	sum := sha256.Sum256([]byte(parts[1]))
	if loc.Query().Get("code_challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) || loc.Query().Get("state") != parts[0] {
		t.Fatal("the cookie's verifier and state are not the ones the authorize URL carries")
	}
	flip := func(s string) string {
		if s[len(s)-1] == 'A' {
			return s[:len(s)-1] + "B"
		}
		return s[:len(s)-1] + "A"
	}
	for name, v := range map[string]string{
		"verifier swapped": strings.Join([]string{parts[0], randomToken(), parts[2], parts[3]}, "."),
		"expiry extended":  strings.Join([]string{parts[0], parts[1], "99999999999", parts[3]}, "."),
		"mac changed":      strings.Join([]string{parts[0], parts[1], parts[2], flip(parts[3])}, "."),
		"expired":          r.c.loginCookieValue(parts[0], parts[1], time.Now().Add(-time.Second)),
		"no mac":           strings.Join(parts[:3], "."),
	} {
		cb := r.do(httptest.NewRequest(http.MethodGet, "/auth/callback?code=c&state="+parts[0], nil),
			&http.Cookie{Name: loginCookie, Value: v})
		if cb.Code != http.StatusSeeOther || cb.Header().Get("Location") != "/login" || cookie(t, cb, sessionCookie) != nil {
			t.Errorf("%s: %d to %q, want 303 to /login and no session", name, cb.Code, cb.Header().Get("Location"))
		}
	}
	if len(r.fg.grants) != 0 {
		t.Fatalf("a refused cookie reached the code exchange %d times", len(r.fg.grants))
	}
	if _, err := New(Config{SessionKey: []byte("short")}); err == nil {
		t.Fatal("a session key under 32 bytes was accepted")
	}
}

// The card reads have no meaning when nil: New refuses a Config without
// one and names it.
func TestNewRefusesAMissingCardRead(t *testing.T) {
	r := newRig(t)
	for name, drop := range map[string]func(*Config){
		"CardDigest":               func(c *Config) { c.CardDigest = nil },
		"CardStep":                 func(c *Config) { c.CardStep = nil },
		"BoardDigest":              func(c *Config) { c.BoardDigest = nil },
		"OpenCasesOf":              func(c *Config) { c.OpenCasesOf = nil },
		"CaseByID":                 func(c *Config) { c.CaseByID = nil },
		"CaseSteps":                func(c *Config) { c.CaseSteps = nil },
		"CaseDesk":                 func(c *Config) { c.CaseDesk = nil },
		"NewestAskCase":            func(c *Config) { c.NewestAskCase = nil },
		"RoomFacts":                func(c *Config) { c.RoomFacts = nil },
		"CheckMerge":               func(c *Config) { c.CheckMerge = nil },
		"Writers":                  func(c *Config) { c.Writers = nil },
		"Writes":                   func(c *Config) { c.Writes = nil },
		"DeploymentHealth":         func(c *Config) { c.DeploymentHealth = nil },
		"ClusterFacts":             func(c *Config) { c.ClusterFacts = nil },
		"AnswerPlan":               func(c *Config) { c.AnswerPlan = nil },
		"AnswerPlanQuestions":      func(c *Config) { c.AnswerPlanQuestions = nil },
		"DecideHoldout":            func(c *Config) { c.DecideHoldout = nil },
		"GrantCriteria":            func(c *Config) { c.GrantCriteria = nil },
		"DecideCriterion":          func(c *Config) { c.DecideCriterion = nil },
		"ConfirmDeliveredCriteria": func(c *Config) { c.ConfirmDeliveredCriteria = nil },
		"RetryCard":                func(c *Config) { c.RetryCard = nil },
		"GoCard":                   func(c *Config) { c.GoCard = nil },
		"CloseCard":                func(c *Config) { c.CloseCard = nil },
		"RecordCloseAnswer":        func(c *Config) { c.RecordCloseAnswer = nil },
		"DropCloseAnswer":          func(c *Config) { c.DropCloseAnswer = nil },
		"RerunStall":               func(c *Config) { c.RerunStall = nil },
		"DismissStall":             func(c *Config) { c.DismissStall = nil },
		"RetryRoll":                func(c *Config) { c.RetryRoll = nil },
		"RetryFollow":              func(c *Config) { c.RetryFollow = nil },
		"Replan":                   func(c *Config) { c.Replan = nil },
		"DeployNow":                func(c *Config) { c.DeployNow = nil },
		"CheckProject":             func(c *Config) { c.CheckProject = nil },
		"MainExists":               func(c *Config) { c.MainExists = nil },
		"ReconcileError":           func(c *Config) { c.ReconcileError = nil },
		"AddCollaborator":          func(c *Config) { c.AddCollaborator = nil },
		"SetIssueDependency":       func(c *Config) { c.SetIssueDependency = nil },
	} {
		cfg := r.c.cfg
		drop(&cfg)
		if _, err := New(cfg); err == nil || err.Error() != "console: no "+name {
			t.Errorf("New without %s = %v, want it named", name, err)
		}
	}
}

func TestNonWriterGets403AndNoSession(t *testing.T) {
	r := newRig(t)
	r.fg.user = "mallory"
	ck, cb := r.login(t)
	if cb.Code != http.StatusForbidden || ck == nil || ck.MaxAge >= 0 || len(r.sessions.rows) != 0 {
		t.Fatalf("non-writer: %d, cookie %+v, %d sessions: want 403, cookie deleted, none", cb.Code, ck, len(r.sessions.rows))
	}
	if !strings.Contains(cb.Body.String(), "mallory writes none of the factory's projects") {
		t.Fatalf("403 body: %s", cb.Body)
	}
}

func TestWriterRemovedLosesTheSession(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	clear(r.repoWriters)
	r.repoWriters["sf/code"] = []string{"someone-else"}
	r.forgetWriters()
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck); rec.Code != http.StatusForbidden {
		t.Fatalf("GET / after removal = %d, want 403", rec.Code)
	}
	if len(r.sessions.rows) != 0 {
		t.Fatal("session kept after the writer was removed")
	}
}

func TestPagesRequireASession(t *testing.T) {
	r := newRig(t)
	for _, path := range []string{"/", "/board", "/tasks/new", "/tasks/t-1/timeline", "/costs", "/policy"} {
		rec := r.do(httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("GET %s = %d to %q, want 303 to /login", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/board", nil)
	req.Header.Set("HX-Request", "true")
	if rec := r.do(req); rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") != "/login" {
		t.Errorf("htmx poll without session = %d, HX-Redirect %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	for _, path := range []string{"/tasks", "/tasks/t-1/answer", "/logout"} {
		if rec := r.do(post(path, url.Values{"csrf": {"x"}})); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s = %d, want 401", path, rec.Code)
		}
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/", nil), &http.Cookie{Name: sessionCookie, Value: "forged"}); rec.Code != http.StatusSeeOther {
		t.Errorf("forged session = %d, want 303", rec.Code)
	}
}

func TestPostWithoutCSRFTokenIsRefused(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	form := url.Values{"title": {"x"}, "track": {"direct"}, "project": {"ai-software-factory-code"}, "body": {"Do the thing.\n\nAcceptance:\n- It works\n"}, "size": {"small"}}
	for name, tok := range map[string]string{"missing": "", "wrong": "nope"} {
		f := url.Values{}
		for k, v := range form {
			f[k] = v
		}
		if tok != "" {
			f.Set("csrf", tok)
		}
		if rec := r.do(post("/tasks", f), ck); rec.Code != http.StatusForbidden {
			t.Errorf("%s token: %d, want 403", name, rec.Code)
		}
	}
	if len(r.fg.issues) != 0 {
		t.Fatal("an issue was filed without a valid token")
	}
	req := post("/tasks", form)
	req.Header.Set("X-CSRF-Token", s.csrf)
	if rec := r.do(req, ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("htmx header token: %d, want 303", rec.Code)
	}
}

func TestBoardRendersColumnsFromTheStore(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("cannot reach the database", []factoryd.Task{
		{ID: "t-q", Kind: "agent", Status: "queued", Objective: "queued work", Repository: "sf/code", BudgetEUR: 5, IssueNumber: 11},
		{ID: "t-r", Kind: "agent", Status: "closing", Objective: "closing work", Repository: "sf/code", BudgetEUR: 5, SpentEUR: 1.23, PRNumber: 12},
		{ID: "t-e", Kind: "agent", Status: "waiting-human", Objective: "stuck work", Repository: "sf/code", BudgetEUR: 5, IssueNumber: 13},
		{ID: "t-v", Kind: "agent", Status: "in-review", Objective: "review work", Repository: "sf/code", BudgetEUR: 5},
		{ID: "t-d", Kind: "agent", Status: "done", Objective: "done work", Repository: "sf/code", BudgetEUR: 5},
		{ID: "t-f", Kind: "agent", Status: "failed", Objective: "failed work", Repository: "sf/code", BudgetEUR: 5},
		{ID: "t-h", Kind: "human", Status: "waiting-human", Objective: "human work", Repository: "sf/code", IssueNumber: 14},
		{ID: "t-hd", Kind: "human", Status: "done", Objective: "finished human work", Repository: "sf/code"},
	}...)
	withRequestCards(r)
	// the reason comes from the task's row; the board reads no timeline
	r.objects["sessions/t-e/timeline.jsonl"] = []byte(`{"step":"escalated","reason":"old reason","comment":4}
`)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	// a card in Needs you shows its ask in its title's place
	for title, objs := range map[string][]string{
		"Needs you": {`data-card="t-e"`, `data-card="t-h"`}, "Queued": {"queued work"},
		"In progress": {"closing work", "review work"}, "Done": {"done work", "failed work", "finished human work"},
	} {
		for _, obj := range objs {
			if !strings.Contains(col(t, body, title), obj) {
				t.Errorf("column %q lacks %q", title, obj)
			}
		}
	}
	for _, want := range []string{
		"cannot reach the database", `name="csrf" value="` + s.csrf + `"`, `<span class="why">The card needs a server it may not rent without a human.</span>`,
		`data-project="ai-software-factory-code"`, `<script src="/static/htmx.min.js"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("board lacks %q", want)
		}
	}
	// the issue, the pull request, the timeline, the spend under 80
	// percent, the request's money and the answers live in the drawer
	for id, wants := range map[string][]string{
		"t-q":   {`href="https://git.example/sf/code/issues/11"`, `href="/tasks/t-q/timeline"`},
		"t-r":   {"1.23 of 5.00 EUR", `href="https://git.example/sf/code/pulls/12"`},
		"t-e":   {`action="/tasks/t-e/resolve"`},
		"t-h":   {`action="/tasks/t-h/answer"`},
		"t-res": {"8.99 EUR a month"},
	} {
		drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/"+id+"/drawer?tab=overview", nil), ck).Body.String()
		for _, want := range wants {
			if !strings.Contains(drawer, want) {
				t.Errorf("the drawer of %s lacks %q:\n%s", id, want, drawer)
			}
		}
	}
	if strings.Contains(body, "old reason") {
		t.Error("board shows a superseded escalation")
	}
	frag := r.do(httptest.NewRequest(http.MethodGet, "/board", nil), ck).Body.String()
	if !strings.HasPrefix(frag, `<div id="board"`) || strings.Contains(frag, "<html") || !strings.Contains(frag, `data-card="t-e"`) {
		t.Fatalf("/board is not the bare board fragment: %.200s", frag)
	}
}

// A done card whose change is not live yet stays in progress, wearing
// where its deploy chain sits (roadmap 297): chain running while the chain
// runs, waiting for the chain until a run carries its change, chain red at
// the failed end states. A done card whose chain went green sits in Done,
// and one that finished before the chain began recording runs does too.
// A done card the chain holds at a not-green verdict — a skipped carry is
// not live — is on no surface at all, invisible until a green head
// covers it. A roll task is no card.
func TestBoardTracksEachCardsDeploy(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	at := func(mins int) *time.Time { t := time.Now().Add(-time.Duration(mins) * time.Minute); return &t }
	card := func(id string, pr int64, state string, finished int, status string, run int64) factoryd.BoardTask {
		return factoryd.BoardTask{Task: factoryd.Task{ID: id, Kind: "agent", Status: status, Repository: "sf/code",
			PRNumber: pr, Objective: id + " change", FinishedAt: at(finished)}, ChainState: state, ChainRun: run}
	}
	// t-era finished before the first chain the set records; t-wait merged
	// after t-chain's run was recorded, so the era no longer holds it live
	r.tasks.tasks = []factoryd.BoardTask{
		card("t-era", 8, "", 90, "done", 0),
		card("t-chain", 9, "running", 40, "merged", 3251),
		card("t-wait", 10, "", 30, "merged", 0),
		card("t-red", 11, "failure", 25, "merged", 3252),
		card("t-gone", 12, "cancelled", 20, "merged", 0),
		{Task: factoryd.Task{ID: "t-live", Kind: "agent", Status: "done", Repository: "sf/code",
			PRNumber: 13, Objective: "t-live change", FinishedAt: at(15)},
			ChainState: "success", ChainRun: 3248, ChainGreen: 3248, ChainGreenAt: *at(10)},
		card("t-skip", 14, "skipped", 10, "done", 0),
		{Task: factoryd.Task{ID: "t-rollcard", Kind: "agent", Status: "done", Source: factoryd.SourceRoll,
			Repository: "sf/code", PRNumber: 15, Objective: "the roll itself", FinishedAt: at(35)}},
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	progress, done := col(t, body, "In progress"), col(t, body, "Done")
	// the chain word carries its run and links it to the forge, save the
	// fallbacks when no run number is known
	for id, stage := range map[string]string{
		"t-chain": `https://git.example/sf/code/actions/runs/3251" target="_blank" rel="noopener">chain run 3251</a>`,
		"t-wait":  ">waiting for the chain</span>",
		"t-red":   `https://git.example/sf/code/actions/runs/3252" target="_blank" rel="noopener">run 3252 red</a>`,
		"t-gone":  ">chain red</span>",
	} {
		if !strings.Contains(progress, `data-card="`+id+`"`) || !strings.Contains(progress, stage) {
			t.Errorf("In progress lacks %s wearing %q:\n%s", id, stage, progress)
		}
	}
	for _, id := range []string{"t-era", "t-live"} {
		if !strings.Contains(done, `data-card="`+id+`"`) {
			t.Errorf("Done lacks the live card %s:\n%s", id, done)
		}
		if strings.Contains(progress, `data-card="`+id+`"`) {
			t.Errorf("In progress holds the live card %s", id)
		}
	}
	if cover := "live through run 3248, 5 min after merge"; !strings.Contains(done, cover) {
		t.Errorf("t-live lacks its cover clause %q:\n%s", cover, done)
	}
	for _, id := range []string{"t-chain", "t-wait", "t-red", "t-gone"} {
		if strings.Contains(done, `data-card="`+id+`"`) {
			t.Errorf("Done holds %s, whose change is not live", id)
		}
	}
	// a done card the chain holds at a skipped carry is on no surface,
	// invisible until covered
	if strings.Contains(body, `data-card="t-skip"`) {
		t.Error("t-skip rendered: a done card no green chain covers is on no surface")
	}
	if strings.Contains(body, `data-card="t-rollcard"`) {
		t.Error("the roll task rendered a card")
	}
}

// The drawer's Activity tab carries the Chain readout: the carry run
// linked to the forge, the project's required contexts, the head of
// main, and the chain's actors — the repair card of a red head, the
// stall card and the re-run of a stall — collapsed while the chain is
// quiet, open when it is red or stalled; a done card reads its cover
// run. The card's timeline page carries the same section.
func TestCardChainReadout(t *testing.T) {
	at := func(mins int) time.Time { return time.Now().Add(-time.Duration(mins) * time.Minute) }
	merged := func(id string, pr, run int64) factoryd.BoardTask {
		return factoryd.BoardTask{Task: factoryd.Task{ID: id, Kind: "agent", Status: "merged", Repository: "sf/code",
			PRNumber: pr, Objective: id + " change"}, ChainRun: run}
	}
	finished, greenAt, carried := at(15), at(10), at(14)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		tasks []factoryd.BoardTask
		chain map[string]factoryd.ChainFacts
		open  bool
		wants []string
		hides []string
	}{
		{
			name:  "quiet",
			tasks: []factoryd.BoardTask{merged("t-quiet", 9, 3251)},
			chain: map[string]factoryd.ChainFacts{"sf/code 9": {CarryRun: 3251, CarryStatus: "pending", CarryAt: carried,
				HeadRun: 3260, HeadStatus: "success", HeadAt: at(10)}},
			wants: []string{
				"run 3251 pending · 14 min",
				`https://git.example/sf/code/actions/runs/3251" target="_blank" rel="noopener">run 3251</a>`,
				`<span class="mono num"><time datetime="` + carried.UTC().Format(time.RFC3339) + `" data-layout="15:04">` + carried.In(berlin).Format("15:04") + `</time></span> <span class="mono num">14 min</span> <span class="st-waiting">pending</span>`,
				`<span class="why">required</span> <span class="mono">factory/roll</span>`,
				`https://git.example/sf/code/actions/runs/3260" target="_blank" rel="noopener">run 3260</a>`,
				`<span class="st-merged">green</span>`,
			},
			hides: []string{"repair card", "stall card", `<span class="why">re-run</span>`},
		},
		{
			name: "red head with its repair card",
			tasks: []factoryd.BoardTask{
				merged("t-red", 10, 3252),
				{Task: factoryd.Task{ID: "t-fix", Kind: "agent", Status: "running", Repository: "sf/code",
					Source: factoryd.SourceChainRepair, IssueNumber: 625, Objective: "repair the red head", CreatedAt: at(8)}},
			},
			chain: map[string]factoryd.ChainFacts{"sf/code 10": {CarryRun: 3252, CarryStatus: "failure", CarryAt: at(12)}},
			open:  true,
			wants: []string{
				"run 3252 red · repair card #625",
				`<span class="why">repair card</span> <a href="#card=ai-software-factory-code/625" hx-get="/cards/ai-software-factory-code%2F625/drawer" hx-target="#drawer" hx-swap="innerHTML">#625</a>`,
				`<span class="mono num">8 min</span> <span class="st-running">running</span>`,
				`<span class="st-failed">failure</span>`,
			},
		},
		{
			name: "stalled run with its stall card",
			tasks: []factoryd.BoardTask{
				merged("t-stall", 11, 3253),
				{Task: factoryd.Task{ID: "t-ask", Kind: "agent", Status: "waiting-human", Repository: "sf/code",
					Source: factoryd.SourceChainStall, IssueNumber: 209, Objective: "the chain stalled", CreatedAt: at(30)}},
			},
			chain: map[string]factoryd.ChainFacts{"sf/code 11": {CarryRun: 3253, CarryStatus: "stalled", CarryAt: at(26*60 + 5)}},
			open:  true,
			wants: []string{
				"run 3253 stalled 1 d 2 h · stall card #209",
				`· <a href="#card=ai-software-factory-code/209" hx-get="/cards/ai-software-factory-code%2F209/drawer" hx-target="#drawer" hx-swap="innerHTML">stall card #209</a>`,
				`<span class="st-waiting">stalled</span>`,
			},
			hides: []string{"repair card", `<span class="why">re-run</span>`},
		},
		{
			name:  "a stalled run the ladder re-ran, no stall card yet",
			tasks: []factoryd.BoardTask{merged("t-rerun", 12, 3254)},
			chain: map[string]factoryd.ChainFacts{"sf/code 12": {CarryRun: 3254, CarryStatus: "pending", CarryAt: at(30),
				HeadRun: 3261, HeadStatus: "pending", HeadAt: at(20), RerunAt: at(6)}},
			wants: []string{
				`<span class="why">re-run</span> <a href="https://git.example/sf/code/actions/runs/3261" target="_blank" rel="noopener">run 3261</a> <span class="mono num">6 min</span> <span class="st-waiting">re-run</span>`,
			},
			hides: []string{"stall card"},
		},
		{
			name: "a done card reads its cover run",
			tasks: []factoryd.BoardTask{{Task: factoryd.Task{ID: "t-cover", Kind: "agent", Status: "done", Repository: "sf/code",
				PRNumber: 13, Objective: "t-cover change", FinishedAt: &finished},
				ChainRun: 3248, ChainGreen: 3248, ChainGreenAt: greenAt}},
			chain: map[string]factoryd.ChainFacts{"sf/code 13": {CarryRun: 3248, GreenRun: 3248, GreenAt: greenAt}},
			wants: []string{
				"cover run 3248 · 5 min from merge",
				`<span class="why">cover run</span> <a href="https://git.example/sf/code/actions/runs/3248" target="_blank" rel="noopener">run 3248</a> <span class="mono num">5 min</span> <span class="st-done">live</span>`,
			},
			hides: []string{"carry run"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			ck, _ := r.loggedIn(t)
			r.tasks.tasks = c.tasks
			r.tasks.chain = c.chain
			r.ledger.files["sf/code"] = policy.ProjectConfig{Repository: "sf/code", Chain: policy.ChainConfig{Requires: []string{"factory/roll"}}}
			id := c.tasks[0].ID
			drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/"+id+"/drawer?tab=activity", nil), ck).Body.String()
			for _, want := range c.wants {
				if !strings.Contains(drawer, want) {
					t.Errorf("drawer lacks %q:\n%s", want, drawer)
				}
			}
			for _, hide := range c.hides {
				if strings.Contains(drawer, hide) {
					t.Errorf("drawer shows %q:\n%s", hide, drawer)
				}
			}
			if open := strings.Contains(drawer, `data-sec="chain" open`); open != c.open {
				t.Errorf("chain section open = %v, want %v", open, c.open)
			}
			page := r.do(httptest.NewRequest(http.MethodGet, "/tasks/"+id+"/timeline", nil), ck).Body.String()
			if !strings.Contains(page, `data-sec="chain"`) || !strings.Contains(page, c.wants[0]) {
				t.Errorf("timeline lacks the chain readout:\n%s", page)
			}
		})
	}
}

// The board names the configuration version factoryd runs and links its
// commit to the tree in Forgejo, as /policy does; without a readable
// policy the line is left out, as the approver check degrades.
func TestBoardShowsTheConfigVersion(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	line := `<a class="lchip" href="https://git.example/sf/infra/src/commit/c9d98bb0aa11/factory" target="_blank" rel="noopener" data-tip="version 4 · c9d98bb0aa11">config</a>`
	for _, path := range []string{"/", "/board"} {
		body := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck).Body.String()
		if !strings.Contains(body, line) {
			t.Errorf("%s lacks the configuration version line", path)
		}
	}
	frag := r.do(httptest.NewRequest(http.MethodGet, "/board", nil), ck).Body.String()
	if !strings.HasPrefix(frag, `<div id="board"`) || strings.Contains(frag, "<html") {
		t.Fatalf("/board is not the bare board fragment: %.200s", frag)
	}
	r.c.cfg.Policies = noPolicy{r.ledger}
	if body := r.do(httptest.NewRequest(http.MethodGet, "/board", nil), ck).Body.String(); strings.Contains(body, "<dt>configuration</dt>") {
		t.Errorf("board shows a configuration version with no policy read: %.200s", body)
	}
}

func TestNewTaskFilesTheIssueAsTheHumanWithTheTrackLabel(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	ck, s := r.loggedIn(t)
	form := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck).Body.String()
	if !strings.Contains(form, `<option value="priority/p1">`) || strings.Contains(form, "priority/p0") {
		t.Fatalf("form offers the existing priority labels only: %s", form)
	}
	// A picker over the projects agents work on, the first the
	// default; the infra project (agents none) is none of them
	picker := `<option value="ai-software-factory-code">ai-software-factory-code (sf/code)</option><option value="demo-app">demo-app (demo-app/demo-app)</option>`
	if !strings.Contains(form, picker) || strings.Contains(form, "infra") {
		t.Fatalf("form's projects: %s", form)
	}
	// roadmap 225: the track select offers direct, the default, plan where
	// the project's process has a plan track, and human
	want := `<select id="track" name="track">
<option value="direct" selected>Direct</option>
<option value="plan" data-projects="linkshort">Plan</option>
<option value="human">Human</option>
</select>`
	if !strings.Contains(form, want) {
		t.Errorf("the form lacks the track select %q:\n%s", want, form)
	}
	// each track files its label: direct agent, plan plan, human human
	for _, tc := range []struct {
		project, track, priority, body, size string
		labels                               []any
	}{
		{"ai-software-factory-code", "direct", "", "details\n\nAcceptance:\n- It works", "small", []any{1.0}},
		{"ai-software-factory-code", "human", "priority/p1", "details", "", []any{2.0, 7.0}},
		{"linkshort", "plan", "", "details\n\nAcceptance:\n- It works", "small", []any{24.0}},
		{"linkshort", "direct", "", "details", "", []any{21.0}},
		{"linkshort", "human", "", "details", "", []any{22.0}},
	} {
		wantBody := tc.body
		if tc.size != "" {
			wantBody += "\n\n```card\nsize: " + tc.size + "\n```"
		}
		r.fg.issues, r.fg.calls = nil, nil
		rec := r.do(post("/tasks", url.Values{"csrf": {s.csrf}, "project": {tc.project}, "title": {" Fix the cache "}, "body": {tc.body},
			"track": {tc.track}, "priority": {tc.priority}, "size": {tc.size}}), ck)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project="+tc.project {
			t.Fatalf("%s %s: POST /tasks = %d to %q: %s", tc.project, tc.track, rec.Code, rec.Header().Get("Location"), rec.Body)
		}
		got := r.fg.issues[0]
		if got["title"] != "Fix the cache" || got["body"] != wantBody || fmt.Sprint(got["labels"]) != fmt.Sprint(tc.labels) {
			t.Errorf("%s %s: issue %v, want labels %v and body %q", tc.project, tc.track, got, tc.labels, wantBody)
		}
		for _, call := range r.fg.calls {
			if !strings.HasSuffix(call, " Bearer access-1") {
				t.Errorf("%s %s: call %q not made with the human's token", tc.project, tc.track, call)
			}
		}
	}
	noTrack := "track must be direct, plan or human\n"
	for name, tc := range map[string]struct {
		form url.Values
		want string
	}{
		"no title":  {url.Values{"title": {"  "}, "track": {"direct"}}, "a title of 1 to 255 characters is required\n"},
		"no track":  {url.Values{"title": {"x"}, "project": {"ai-software-factory-code"}}, noTrack},
		"bad track": {url.Values{"title": {"x"}, "track": {"robot"}, "project": {"ai-software-factory-code"}}, noTrack},
		"old lane":  {url.Values{"title": {"x"}, "track": {"ready"}, "project": {"ai-software-factory-code"}}, noTrack},
		"backlog":   {url.Values{"title": {"x"}, "track": {"backlog"}, "project": {"ai-software-factory-code"}}, noTrack},
		"label":     {url.Values{"title": {"x"}, "track": {"agent"}, "project": {"ai-software-factory-code"}}, noTrack},
		"no plan track": {url.Values{"title": {"x"}, "track": {"plan"}, "project": {"ai-software-factory-code"}},
			"Project ai-software-factory-code follows process maintenance, which has no plan track: file the card on track direct.\n"},
		"bad priority": {url.Values{"title": {"x"}, "track": {"direct"}, "priority": {"urgent"}, "project": {"ai-software-factory-code"}}, "unknown priority\n"},
		"no project":   {url.Values{"title": {"x"}, "track": {"direct"}}, "choose a project agents work on\n"},
		"agents none": {url.Values{"title": {"x"}, "track": {"human"}, "project": {"ai-software-factory-infra"}},
			"Project ai-software-factory-infra runs no agents, so no card is filed on it here. A human opens an issue on sf/infra instead, and the issue goes to the human lane.\n"},
	} {
		r.fg.issues = nil
		tc.form.Set("csrf", s.csrf)
		if rec := r.do(post("/tasks", tc.form), ck); rec.Code != http.StatusBadRequest || rec.Body.String() != tc.want || len(r.fg.issues) != 0 {
			t.Errorf("%s: %d %q, want 400 %q and no issue", name, rec.Code, rec.Body, tc.want)
		}
	}
}

// Stage 16 item 3.7: the form asks for a size; a sized card's issue ends
// with its line "Size: <size>", which intake reads for the budget, and its
// event names the size.
func TestNewTaskSize(t *testing.T) {
	r, ev := newRigWithEvents(t)
	ck, s := r.loggedIn(t)
	form := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck).Body.String()
	want := `<select id="size" name="size">
<option value="">none</option>
<option value="small">small</option>
<option value="medium">medium</option>
<option value="large">large</option>
</select>`
	if !strings.Contains(form, want) {
		t.Fatalf("form lacks the size select %q: %s", want, form)
	}
	file := func(size, track, body string) *httptest.ResponseRecorder {
		r.fg.issues = nil
		return r.do(post("/tasks", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "title": {"Fix the cache"},
			"body": {body}, "track": {track}, "size": {size}}), ck)
	}
	for _, tt := range []struct{ size, track, body, wantBody string }{
		{"large", "direct", "details\n\nAcceptance:\n- It works", "details\n\nAcceptance:\n- It works\n\n```card\nsize: large\n```"},
		{"", "human", "details", "details"},
	} {
		before := ev.count()
		if rec := file(tt.size, tt.track, tt.body); rec.Code != http.StatusSeeOther {
			t.Fatalf("size %q: POST /tasks = %d: %s", tt.size, rec.Code, rec.Body)
		}
		if len(r.fg.issues) != 1 || r.fg.issues[0]["body"] != tt.wantBody {
			t.Fatalf("size %q: issues %v, want one with body %q", tt.size, r.fg.issues, tt.wantBody)
		}
		detail := map[string]any{"track": tt.track, "title": "Fix the cache"}
		if tt.size != "" {
			detail["size"] = tt.size
		}
		checkRows(t, ev, before, wantRow{kind: factoryd.EventCardFiled, repo: "sf/code", detail: detail})
	}
	before := ev.count()
	if rec := file("giant", "direct", "details"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Use small, medium or large.") {
		t.Fatalf("size giant: POST /tasks = %d: %s", rec.Code, rec.Body)
	}
	if len(r.fg.issues) != 0 || ev.count() != before {
		t.Fatalf("size giant filed %v and left %d rows", r.fg.issues, ev.count()-before)
	}
}

func TestAnswerPostsTheCommentAsTheHuman(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("cannot reach the database", []factoryd.Task{
		{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13},
		{ID: "t-r", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 14},
	}...)
	rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "answer": {"use the replica"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("answer = %d: %s", rec.Code, rec.Body)
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"]; got != "use the replica" {
		t.Fatalf("comment = %q", got)
	}
	if last := r.fg.calls[len(r.fg.calls)-1]; last != "POST /api/v1/repos/sf/code/issues/13/comments Bearer access-1" {
		t.Fatalf("last call %q: want the comment as the human", last)
	}
	ra := newRealRunner(t, policy.AutonomyManual)
	ra.seed(t, factoryd.Task{ID: "t-r", Kind: "agent", Status: "running", IssueNumber: 14, Track: policy.TrackDirect, BudgetEUR: 5})
	ra.wire(r, "t-r", false)
	for _, id := range []string{"t-r", "t-missing"} {
		rec := r.do(post("/tasks/"+id+"/answer", url.Values{"csrf": {s.csrf}, "answer": {"x"}}), ck)
		if rec.Code == http.StatusSeeOther {
			t.Errorf("answer to %s accepted", id)
		}
	}
	if len(r.fg.comments) != 1 {
		t.Fatal("a comment went to a task not waiting for a human")
	}
}

func TestAnswerPostsAnAgentChoiceAsTheMembersWords(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("The agent asks: Ship which?", factoryd.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13})
	r.tasks.tasks[0].Question = &factoryd.HumanQuestion{Ask: "Ship which?", Choices: []factoryd.QuestionChoice{
		{Value: "say:Ship A", Label: "Ship A"}, {Value: factoryd.AnswerPark, Label: "Leave it waiting"}}}
	rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "value": {"say:Ship A"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("answer = %d: %s", rec.Code, rec.Body)
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"]; got != "Ship A" {
		t.Fatalf("comment = %q, want the choice's label", got)
	}
}

// Roadmap 237: an answer reaches the sessions as at most
// factoryd.MaxAnswer bytes, so the answer box refuses a longer one, naming
// the bound and the answer's length, and posts nothing: 2000 two-byte "ä"
// are 4000 bytes and go, one more byte is refused.
func TestAnswerRefusedOverMaxAnswer(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("cannot reach the database", factoryd.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13})
	rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "answer": {strings.Repeat("ä", 2000) + "a"}}), ck)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "An answer of 1 to 4000 bytes is required, and this one has 4001.") {
		t.Fatalf("an answer of 4001 bytes = %d: %s", rec.Code, rec.Body)
	}
	if len(r.fg.comments) != 0 {
		t.Fatal("the refused answer was posted")
	}
	if rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "answer": {strings.Repeat("ä", 2000)}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("an answer of 4000 bytes = %d: %s", rec.Code, rec.Body)
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"]; got != strings.Repeat("ä", 2000) {
		t.Fatalf("comment = %d bytes, want the 4000-byte answer whole", len(got))
	}
}

func TestExpiredTokenIsRefreshedAndARefusedRefreshLogsOut(t *testing.T) {
	r := newRig(t)
	r.fg.expiresIn = 30 // under the one-minute margin
	ck, _ := r.loggedIn(t)
	r.fg.expiresIn = 3600 // the refreshed token lasts: one refresh serves every page read
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks/new = %d", rec.Code)
	}
	g := r.fg.grants[len(r.fg.grants)-1]
	if g.Get("grant_type") != "refresh_token" || g.Get("refresh_token") != "refresh-1" || g.Get("client_secret") != "csecret" {
		t.Fatalf("refresh grant %v", g)
	}
	if last := r.fg.calls[len(r.fg.calls)-1]; !strings.HasSuffix(last, "Bearer access-2") {
		t.Fatalf("after refresh: call %q", last)
	}
	if _, refresh := r.tokens(t, ck); refresh != "refresh-2" {
		t.Fatalf("after refresh: the row's refresh token is %q, want refresh-2", refresh)
	}
	r.fg.refuse = true
	r.setTokenExpiry(t, ck, time.Now()) // the refreshed token runs out too
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("refused refresh: %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if len(r.sessions.rows) != 0 {
		t.Fatal("session kept after the refresh was refused")
	}
}

// A token endpoint answer without a refresh token is refused, so every
// cookie session holds one: the login fails, and a refresh ends the
// session at once, as a refused refresh does, since the spent refresh
// token it keeps would refresh nothing.
func TestTokenAnswerWithoutRefreshTokenIsRefused(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.setTokenExpiry(t, ck, time.Now())
	r.fg.mu.Lock()
	r.fg.noRefresh = true
	r.fg.mu.Unlock()

	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("a refresh without a refresh token: %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if len(r.sessions.rows) != 0 {
		t.Fatal("session kept after a refresh without a refresh token")
	}

	rows := len(r.sessions.rows)
	other, cb := r.login(t)
	if other != nil || cb.Code != http.StatusBadGateway || cb.Body.String() != "login failed at the code exchange\n" || len(r.sessions.rows) != rows {
		t.Fatalf("the login = %d %q, cookie %v, %d sessions; want 502 login failed at the code exchange and no new session",
			cb.Code, cb.Body.String(), other, len(r.sessions.rows))
	}
}

// setTokenExpiry writes the session row's token expiry, as a token about
// to run out would have it; the row keeps its refresh token.
func (r *rig) setTokenExpiry(t *testing.T, ck *http.Cookie, at time.Time) {
	t.Helper()
	hash := sessionIDHash(ck.Value)
	sealed, err := sealToken(r.c.cfg.SessionKey, "expired-access", hash)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := r.sessions.row(hash)
	if !ok {
		t.Fatal("no session row")
	}
	if err := r.c.cfg.Sessions.UpdateConsoleSessionTokens(context.Background(), hash, sealed, row.Refresh, at); err != nil {
		t.Fatal(err)
	}
}

func TestLogoutEndsTheSession(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	rec := r.do(post("/logout", url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusSeeOther || len(r.sessions.rows) != 0 {
		t.Fatalf("logout = %d, %d sessions", rec.Code, len(r.sessions.rows))
	}
	if gone := cookie(t, rec, sessionCookie); gone == nil || gone.MaxAge >= 0 {
		t.Fatalf("session cookie not deleted: %+v", gone)
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("old cookie after logout = %d, want 303", rec.Code)
	}
}

func TestTimelinePageAndStaticAssets(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "work"})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"session_started","time":"2026-09-28T10:00:00Z","session":"s-<b>"}` + "\n")
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	if !strings.Contains(body, "session_started") || !strings.Contains(body, "s-\\u003cb\\u003e") && !strings.Contains(body, "s-&lt;b&gt;") {
		t.Fatalf("timeline page: %s", body)
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-none/timeline", nil), ck); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown task timeline = %d", rec.Code)
	}
	for _, name := range []string{"htmx.min.js", "console.js", "console.css"} {
		rec := r.do(httptest.NewRequest(http.MethodGet, "/static/"+name, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("/static/%s = %d", name, rec.Code)
		}
	}
	if csp := r.do(httptest.NewRequest(http.MethodGet, "/login", nil)).Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP %q", csp)
	}
	// img-src carries blob: beside 'self': the chat's previews of the
	// images a member has picked or pasted are object URLs the page
	// itself makes, before the message that stores them is sent
	if csp := r.do(httptest.NewRequest(http.MethodGet, "/login", nil)).Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src 'self' blob:") {
		t.Errorf("CSP %q: the chat's blob previews stay broken", csp)
	}
}

func TestCostsShowTheLastFourteenDaysAndTodayAgainstTheCap(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	today := time.Now().UTC().Format(policy.DateLayout)
	r.ledger.costs = policy.Costs{From: "2026-09-15", To: today,
		Days: []policy.DayCost{
			{Day: "2026-09-20", ByKind: map[string]float64{"model": 0.5}, Total: 0.5},
			{Day: today, ByKind: map[string]float64{"model": 1.25, "settlement": 0.5, "resource": 2}, Total: 3.75},
		},
		Tasks: []policy.TaskCost{
			{TaskID: "t-big", EUR: 3.25, Lines: []policy.CostLine{{Kind: "model", Ref: "small", EUR: 3.125}, {Kind: "model", Ref: "review/big", EUR: 0.125}}},
			{TaskID: "t-small", EUR: 1}, {TaskID: "t-tiny", EUR: 0.000543}}}
	rec := r.do(httptest.NewRequest(http.MethodGet, "/costs", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("/costs = %d: %s", rec.Code, rec.Body)
	}
	if got := r.ledger.to.Sub(r.ledger.from); got != 13*24*time.Hour {
		t.Errorf("range %v to %v: want 14 days, today included", r.ledger.from, r.ledger.to)
	}
	if r.ledger.to.UTC().Format(policy.DateLayout) != today {
		t.Errorf("range ends %v, want today (UTC)", r.ledger.to)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<strong>3.75 EUR</strong> of the 20.00 EUR day cap",
		"<th scope=\"row\">" + today + "</th><td class=\"num\">1.25</td><td class=\"num\">0.00</td><td class=\"num\">2.00</td><td class=\"num\">0.50</td><td class=\"num\">3.75</td>",
		"<th scope=\"row\">2026-09-20</th><td class=\"num\">0.50</td>",
		`<a href="/tasks/t-big/timeline">t-big</a></th><td class="num">3.25</td>`,
		`<tr class="line"><td>model small</td><td class="num">3.12</td></tr>`,
		`<tr class="line"><td>model review/big</td><td class="num">0.12</td></tr>`,
		`<a href="/tasks/t-tiny/timeline">t-tiny</a></th><td class="num">less than 0.01</td>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/costs lacks %q", want)
		}
	}
	if strings.Index(body, today) > strings.Index(body, "2026-09-20") {
		t.Error("days are not newest first")
	}
}

// The costs page lists the cap resets of its window, newest first, a
// project's by the project's name: the window ends on the console's
// clock's day, 10 March 2026, and starts 25 February, so of three, the
// one a minute before that day starts is left out. Each reads in
// Europe/Berlin until the browser reads it in its own zone: 14:02 UTC is
// 15:02 CET. The costs tool reads the same two after its ledger, in UTC. A failed read of the resets leaves the page and
// the tool their ledger and says so in one line.
func TestCostsListsResets(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	caps := &fakeCaps{}
	r.c.cfg.Caps = caps
	if body := r.do(httptest.NewRequest(http.MethodGet, "/costs", nil), ck).Body.String(); strings.Contains(body, "<caption>Resets") {
		t.Error("/costs without a reset shows the resets' table")
	}
	r.c.clock = func() time.Time { return time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC) }
	first, today := time.Date(2026, 2, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 10, 14, 2, 0, 0, time.UTC)
	caps.resets = []policy.CapReset{
		{ID: 3, Cap: policy.CapDay, At: today, Login: "sebastian", BeforeEUR: 19.62},
		{ID: 2, Cap: policy.CapProject, Repository: "demo-app/demo-app", At: first, Login: "alice", BeforeEUR: 30},
		{ID: 1, Cap: policy.CapMonth, At: first.Add(-time.Minute), Login: "sebastian", BeforeEUR: 800},
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/costs", nil), ck).Body.String()
	rows := `<tr><th scope="row"><time datetime="2026-03-10T14:02:00Z" data-layout="2006-01-02 15:04 MST">2026-03-10 15:02 CET</time></th><td>day</td><td></td><td>sebastian</td><td class="num">19.62</td></tr>
<tr><th scope="row"><time datetime="2026-02-25T00:00:00Z" data-layout="2006-01-02 15:04 MST">2026-02-25 01:00 CET</time></th><td>project</td><td>demo-app</td><td>alice</td><td class="num">30.00</td></tr>
</tbody>`
	if !strings.Contains(body, "<caption>Resets</caption>") || !strings.Contains(body, rows) || strings.Contains(body, "800.00") {
		t.Errorf("/costs lacks the window's two resets\n%s\nin\n%s", rows, body)
	}
	text, err := r.c.costsByText(context.Background(), actor{}, "day", first.Format(policy.DateLayout), today.Format(policy.DateLayout))
	if want := "No spend recorded.\nResets of the caps' counts:\n  " + today.Format("2006-01-02") + " 14:02 UTC day by sebastian, 19.62 EUR before\n  " +
		first.Format("2006-01-02") + " 00:00 UTC project demo-app by alice, 30.00 EUR before"; err != nil || text != want {
		t.Errorf("the costs tool = (%q, %v), want %q", text, err, want)
	}
	caps.err = errors.New("the store is gone")
	rec := r.do(httptest.NewRequest(http.MethodGet, "/costs", nil), ck)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "<caption>Per day,") || strings.Contains(body, "<caption>Resets") ||
		!strings.Contains(body, `<p class="problem" role="alert">the resets could not be read</p>`) {
		t.Errorf("/costs with the resets unread = %d, want the ledger and the problem line:\n%s", rec.Code, body)
	}
	if text, err := r.c.costsByText(context.Background(), actor{}, "day", first.Format(policy.DateLayout), today.Format(policy.DateLayout)); err != nil || text != "No spend recorded.\nthe resets could not be read" {
		t.Errorf("the costs tool with the resets unread = (%q, %v), want the ledger and the problem line", text, err)
	}
}

// The policy page shows the version in force read-only: its
// commit, the policy, the projects and the processes, each linked to its
// file at that commit.
func TestPolicyShowsTheCurrentVersionAndLinksToGit(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/policy", nil), ck).Body.String()
	at := "https://git.example/sf/infra/src/commit/c9d98bb0aa11/factory"
	for _, want := range []string{"version 4 · commit ", "2026-09-27T22:50:07Z", "2026-09-27T22:56:38Z", `&#34;day_eur&#34;: 20`,
		`&#34;agent_time&#34;: &#34;20m0s&#34;`,
		`<a href="` + at + `" target="_blank" rel="noopener"><code>c9d98bb0aa11</code></a>`,
		`<a href="` + at + `/policy.yaml" target="_blank" rel="noopener">policy.yaml</a>`,
		`<h3>Process maintenance (<a href="` + at + `/processes/maintenance.yaml" target="_blank" rel="noopener">processes/maintenance.yaml</a>)</h3>`,
		`<a href="` + at + `/projects/demo-app.yaml" target="_blank" rel="noopener">demo-app</a>`,
		`<a href="` + at + `/projects/infra.yaml" target="_blank" rel="noopener">infra</a>`,
		"<td>sf/infra</td><td>human</td><td>seed</td><td>none</td><td></td>",
		"<td>demo-app/demo-app</td><td>human</td><td>factory</td><td>coder</td><td>demo-staging, demo-prod</td>",
		"<td>screening</td><td>human</td><td><i class=\"lamp\" aria-hidden=\"true\"></i>no</td><td>outsider</td>",
		"<td>checks</td><td>agent</td><td><i class=\"lamp on\" aria-hidden=\"true\"></i>yes</td><td></td>",
		`<a href="https://git.example/sf/infra/src/branch/main/factory" target="_blank" rel="noopener">`} {
		if !strings.Contains(body, want) {
			t.Errorf("/policy lacks %q", want)
		}
	}
	if strings.Contains(body, "<form") && strings.Contains(body[strings.Index(body, "<h2>"):], "<form") {
		t.Error("/policy has a form: the configuration is read-only")
	}
}

func TestBoardShowsApprovalCardsOfBothKinds(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-res", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 21})
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 9}})
	// the requests stand in Needs you, their small cards the register's
	// asks; each opens its card, which holds the facts and the one decide
	// in full. The merge, which its model review approved, holds that pick
	// as its one button; the resource request, which no one suggests,
	// holds none
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	lane := col(t, body, "Needs you")
	for id, ask := range map[string]string{
		"t-res": `<strong class="title">Rent a cx33 server for 5 hours at about 0.07 EUR?</strong> <span class="why">The card needs a server it may not rent without a human.</span>`,
		"t-m": `<strong class="title">Merge this card&#39;s pull request?</strong> ` +
			`<span class="why">The change is high risk, and the factory&#39;s rules let only a human merge it.</span>`,
	} {
		if face := faceOf(t, lane, id); !strings.Contains(face, ask) {
			t.Errorf("Needs you's %s card lacks its ask %q:\n%s", id, ask, face)
		}
	}
	if face := faceOf(t, lane, "t-res"); strings.Contains(face, "<form") || strings.Contains(face, `class="by"`) {
		t.Errorf("the resource card, which no one suggests, holds a pick:\n%s", face)
	}
	face := faceOf(t, lane, "t-m")
	for _, want := range []string{`action="/tasks/t-m/resolve" hx-post="/tasks/t-m/resolve" class="press" data-to="in-review">`,
		`<input type="hidden" name="action" value="approve_merge"><button type="submit" class="pick">Merge it</button></form>`,
		`<span class="by">model review&#39;s pick</span>`} {
		if !strings.Contains(face, want) {
			t.Errorf("the merge card lacks %q:\n%s", want, face)
		}
	}
	res, merge := requestOf(t, r, ck, "t-res", 3), requestOf(t, r, ck, "t-m", 4)
	for _, want := range []string{
		// the resource request's ask: the server and its price, why the
		// card needs it, each answer's effect one line; its facts in the
		// full brief
		`<p class="o-question">Rent a cx33 server for 5 hours at about 0.07 EUR?</p>`,
		`<p class="o-askwhy">The card needs a server it may not rent without a human.</p>`,
		`<li>The agent&#39;s reason: <span class="quote">Load test.</span></li>`,
		`<span class="effect">Rents a cx33 server for 5 hours at about 0.07 EUR.</span>`,
		`<span class="effect">The card goes on without the resource.</span>`,
		`action="/approvals/3/approve"`,
		`<h4>The server</h4><p>cx33, for load test. 5 h, 8.99 EUR a month, 0.07 EUR for this lease.</p>`,
		"a lease of 300 minutes exceeds the envelope&#39;s 4 h",
	} {
		if !strings.Contains(res, want) {
			t.Errorf("the resource request lacks %q:\n%s", want, res)
		}
	}
	for _, want := range []string{
		// the merge request's ask, the review's pick and the answers; the
		// facts, the review, the recommendation and why a human in the
		// full brief
		`<p class="o-question">Merge this card&#39;s pull request?</p>`,
		`<p class="o-askwhy">The change is high risk, and the factory&#39;s rules let only a human merge it.</p>`,
		`<p class="o-by">suggested by the model review: <span class="quote">It approved the change with no finding, and the security audit raised 2 findings.</span></p>`,
		`<input type="hidden" name="action" value="approve_merge">`, `<input type="hidden" name="action" value="deny_merge">`,
		`<span class="effect">Returns the pull request to its agent with your note.</span>`,
		`name="csrf" value="` + s.csrf + `"`, `action="/tasks/t-m/resolve"`,
		`<dt>Migration</dt><dd>yes, human review required: <code>internal/factoryd/migrations/0018_x.sql</code></dd>`,
		`<dt>Model review</dt><dd>It approves the change. <span class="quote">adds the column safely</span>`,
		`<dt>Agent's recommendation</dt><dd class="reason">Adds the column; merge it.</dd>`,
		`<dt>Why a human</dt><dd><ul><li>the project&#39;s merge rule is human</li><li>risk class high is requires_approval</li></ul></dd>`,
		`<p class="failed-test">Red in the log: TestA (p/q): failed (job test)</p>`,
	} {
		if !strings.Contains(merge, want) {
			t.Errorf("the merge request lacks %q:\n%s", want, merge)
		}
	}
	// each answer is a send of its own, its note its own field, no fund
	// beside it
	for id, want := range map[string][2]int{"t-res": {2, 1}, "t-m": {3, 2}} {
		ask := askBlockOf(t, drawer(t, r, ck, id, "overview"))
		if forms, notes := strings.Count(ask, "<form "), strings.Count(ask, "<textarea"); forms != want[0] || notes != want[1] || strings.Contains(ask, "fund") {
			t.Errorf("the %s ask holds %d forms and %d notes, want %d and %d, and no fund:\n%s", id, forms, notes, want[0], want[1], ask)
		}
	}
	for _, wall := range []string{"<dl class=\"facts\">", "Risk class", "Earlier review", "Security audit", "Why a human", "Agent's recommendation", "Red in the log"} {
		if strings.Contains(lane, wall) {
			t.Errorf("a request's small card shows the facts wall %q", wall)
		}
	}
	if strings.Contains(lane, "/approvals/5/") || !strings.Contains(lane, `Needs you <span class="count">2</span>`) {
		t.Errorf("Needs you shows a decided request:\n%s", lane)
	}
}

// Approve submits the human's APPROVED review at the gated head through
// their token, and only then signals the workflow.
func TestMergeApproveReviewsThenSignals(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.fg.calls = nil
	rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActApproveMerge)), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("approve = %d: %s", rec.Code, rec.Body)
	}
	want := []string{"POST /api/v1/repos/sf/code/pulls/9/reviews Bearer access-1", "SIGNAL approved t-m #9 by sebastian"}
	if fmt.Sprint(r.fg.calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %q, want %q", r.fg.calls, want)
	}
	if rv := r.fg.reviews[0]; rv["event"] != "APPROVED" || rv["commit_id"] != "abc123" {
		t.Fatalf("review = %v", rv)
	}
}

func TestMergeApproveSignalsNothingWhenTheReviewFails(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.fg.calls, r.fg.failReview = nil, true
	rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActApproveMerge)), ck)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("approve with a refused review = %d", rec.Code)
	}
	for _, c := range r.fg.calls {
		if strings.HasPrefix(c, "SIGNAL") {
			t.Fatalf("signalled after a failed review: %q", r.fg.calls)
		}
	}
	// the review went through but the signal did not: say so
	r.fg.failReview, r.signalErr = false, errors.New("temporal unavailable")
	rec = r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActApproveMerge)), ck)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "review is on the pull request") {
		t.Fatalf("approve with a failed signal = %d: %s", rec.Code, rec.Body)
	}
}

func TestMergeDenyRequestsChangesOrRejectsAsTheHuman(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.fg.calls = nil
	for name, f := range map[string]url.Values{
		"no reason":  askForm(s.csrf, 4, factoryd.ActDenyMerge, "note", "  "),
		"bad action": askForm(s.csrf, 4, factoryd.ActDenyMerge+"/merge-anyway", "note", "x"),
	} {
		if rec := r.do(post("/tasks/t-m/resolve", f), ck); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, rec.Code)
		}
	}
	if len(r.fg.calls) != 0 || r.approvals.get(4).Status != "pending" {
		t.Fatalf("a refused deny acted: %q", r.fg.calls)
	}
	rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActDenyMerge, "note", "split the migration")), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("request changes = %d: %s", rec.Code, rec.Body)
	}
	if rv := r.fg.reviews[0]; rv["event"] != "REQUEST_CHANGES" || rv["body"] != "split the migration" || rv["commit_id"] != "abc123" ||
		r.fg.calls[0] != "POST /api/v1/repos/sf/code/pulls/9/reviews Bearer access-1" {
		t.Fatalf("review = %v, calls %q", rv, r.fg.calls)
	}
	if a := r.approvals.get(4); a.Status != "denied" || a.DecidedBy != "sebastian" || a.DecisionNote != "changes requested: split the migration" {
		t.Fatalf("request = %+v", a)
	}
	if rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActDenyMerge+"/reject", "note", "x")), ck); rec.Code != http.StatusConflict {
		t.Fatalf("deny of a decided request = %d, want 409", rec.Code)
	}

	r.approvals.rows[1].Status = "pending"
	r.fg.calls = nil
	rec = r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActDenyMerge+"/reject", "note", "not wanted")), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reject = %d: %s", rec.Code, rec.Body)
	}
	want := []string{"POST /api/v1/repos/sf/code/issues/9/comments Bearer access-1", "PATCH /api/v1/repos/sf/code/pulls/9 Bearer access-1"}
	if fmt.Sprint(r.fg.calls) != fmt.Sprint(want) || r.fg.closed[0] != "/api/v1/repos/sf/code/pulls/9 closed" ||
		r.fg.comments["/api/v1/repos/sf/code/issues/9/comments"] != "Rejected in the factory console: not wanted" {
		t.Fatalf("calls = %q, closed %q, comments %v", r.fg.calls, r.fg.closed, r.fg.comments)
	}
	if a := r.approvals.get(4); a.Status != "denied" || a.DecisionNote != "rejected: not wanted" {
		t.Fatalf("request = %+v", a)
	}
}

// askForm is the press of answer key on the case of approval request id, as
// its card's ask posts it; fields are the answer's fields, name then value.
func askForm(csrf string, request int64, key string, fields ...string) url.Values {
	v := url.Values{"csrf": {csrf}, "case_id": {strconv.FormatInt(7000+request, 10)}, "action": {key}}
	for i := 0; i+1 < len(fields); i += 2 {
		v.Set(key+"."+fields[i], fields[i+1])
	}
	return v
}

// withRequestCards files the cards of the rig's two pending requests: the
// resource request's t-res and the merge request's t-m, whose opened
// cards decide them.
func withRequestCards(r *rig) {
	r.tasks.mu.Lock()
	defer r.tasks.mu.Unlock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-res", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 21}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 9}})
}

// requestOf is the ask and the full brief of card task's opened card,
// whose answers decide request id and whose brief holds its evidence.
func requestOf(t *testing.T, r *rig, ck *http.Cookie, task string, id int64) string {
	t.Helper()
	body := drawer(t, r, ck, task, "overview")
	// a merge request asks on its case's page, a resource request on its own
	if !strings.Contains(body, fmt.Sprintf(`action="/approvals/%d/`, id)) && !strings.Contains(body, fmt.Sprintf(`name="case_id" value="%d"`, 7000+id)) {
		t.Fatalf("the opened card of %s shows no answer of request %d:\n%s", task, id, body)
	}
	return approvalFaceOf(t, body, task)
}

// A factory pull request card's approval offers what fits its head
// (roadmap 264): on red checks a re-run and a close, no Approve, and an
// approve refuses naming them; on green Approve and a close, and a re-run
// refuses. The close is the one deny: no agent works on the pull request,
// so the human's words go to its workflow, which closes the card and the
// pull request with them, whatever branch the pull request has; no review
// is posted.
func TestFactoryPullRequestApprovalFitsItsHead(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 9}})
	factory := func(red bool) {
		r.approvals.mu.Lock()
		defer r.approvals.mu.Unlock()
		r.approvals.rows[1].Spec = json.RawMessage(fmt.Sprintf(`{"risk_class":"standard","head_sha":"abc123","factory":true,"red_checks":%t,`+
			`"why_human":["the factory opened this pull request and no agent works on it, so the findings meant for an agent go to a human"]}`, red))
	}
	item := func() string {
		t.Helper()
		return requestOf(t, r, ck, "t-m", 4)
	}

	factory(true)
	got := item()
	for _, want := range []string{`name="action" value="rerun_checks"`, `<button type="submit" class="pick">Run the failed checks again</button>`,
		`<input type="hidden" name="action" value="deny_merge/reject">`, `data-press="deny_merge/reject">Reject and close it</button>`} {
		if !strings.Contains(got, want) {
			t.Errorf("the red factory request lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{`name="action" value="approve_merge"`, "Send it back", `class="o-who"`} {
		if strings.Contains(got, not) {
			t.Errorf("the red factory request shows %q:\n%s", not, got)
		}
	}
	r.fg.calls = nil
	if rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActRerunChecks)), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("re-run = %d: %s", rec.Code, rec.Body)
	}
	if rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActDenyMerge+"/reject", "note", "the template's CI file is not ours")), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("close = %d: %s", rec.Code, rec.Body)
	}
	equal(t, "the calls", r.fg.calls, []string{"SIGNAL rerun_checks t-m #9 by sebastian", "SIGNAL changes_requested t-m #9 by sebastian: the template's CI file is not ours"})

	factory(false)
	got = item()
	for _, want := range []string{`<input type="hidden" name="action" value="approve_merge">` + "\n" + `<button type="submit" class="pick">Merge it</button>`,
		`data-press="deny_merge/reject">Reject and close it</button> <span class="effect">Closes the pull request. The card ends.</span>`} {
		if !strings.Contains(got, want) {
			t.Errorf("the green factory request lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, `name="action" value="rerun_checks"`) || strings.Contains(got, "Send it back") || strings.Contains(got, "fund") {
		t.Errorf("the green factory request offers a re-run, a return or a fund:\n%s", got)
	}
	// Act reads the head's checks and refuses a re-run on a green head (its
	// own test holds the sentence): the press shows Act's words with the
	// answers' labels, and nothing runs
	r.fg.calls = nil
	r.actErr = factoryd.ErrActRefused("the checks on the head are green, so there is nothing to run again, and the human may take `approve_merge` or `deny_merge` with `reject`")
	rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActRerunChecks)), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "the checks on the head are green, so there is nothing to run again, and the human may take “Merge it” or “Reject and close it”") ||
		len(r.fg.calls) != 0 {
		t.Fatalf("re-run on green = %d %q, calls %q", rec.Code, rec.Body, r.fg.calls)
	}
	r.actErr = nil
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"high","head_sha":"abc123"}`)
	rec = r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActRerunChecks)), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "The factory did not open pull request #9, so it runs no checks again. Its checks run again when its author pushes, and “Merge it” or “Send it back” decides it.") ||
		len(r.fg.calls) != 0 {
		t.Fatalf("re-run of an agent's pull request = %d %q, calls %q", rec.Code, rec.Body, r.fg.calls)
	}
	// Merge it is one press to the approve endpoint, which lands as one
	// row on the card
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","factory":true}`)
	merge := answerForm(t, drawer(t, r, ck, "t-m", "overview"), factoryd.ActApproveMerge)
	before := r.events.count()
	if rec := r.do(post(merge.Action, merge.Values), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the merge = %d: %s", rec.Code, rec.Body)
	}
	if a := r.approvals.get(4); a.Status != "approved" || a.DecidedBy != "sebastian" {
		t.Errorf("the request = %q by %q, want approved by sebastian", a.Status, a.DecidedBy)
	}
	checkRows(t, r.events, before, wantRow{kind: factoryd.EventMergeApproved, repo: "sf/code", taskID: "t-m", detail: map[string]any{"pr": int64(9)}})
}

// An agent card's merge request on red checks (#838: the cap reached, the sync
// with main turned the head red) cannot merge: its card offers the return to
// the agent and the close, no Approve, and an approve refuses naming both.
func TestAgentApprovalOnRedChecksOffersReturnAndClose(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	ck, _ := r.loggedIn(t)
	r.approvals.mu.Lock()
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["session cap reached"]}`)
	r.approvals.mu.Unlock()

	page := drawer(t, r, ck, "t-m", "overview")
	got := requestOf(t, r, ck, "t-m", 4)
	for _, want := range []string{`<input type="hidden" name="action" value="deny_merge">`, `data-press="deny_merge">Send it back</button>`,
		`<input type="hidden" name="action" value="deny_merge/reject">`, `data-press="deny_merge/reject">Reject and close it</button>`} {
		if !strings.Contains(got, want) {
			t.Errorf("the red agent request lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{`name="action" value="approve_merge"`, `name="action" value="rerun_checks"`, "Run the failed checks again"} {
		if strings.Contains(got, not) {
			t.Errorf("the red agent request shows %q:\n%s", not, got)
		}
	}
	r.fg.calls = nil
	back := answerForm(t, page, factoryd.ActDenyMerge)
	back.Values.Set("deny_merge.note", "make the stub match the interface")
	rec := r.do(post(back.Action, back.Values), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("return = %d: %s", rec.Code, rec.Body)
	}
	if len(r.fg.reviews) != 1 || r.fg.reviews[0]["event"] != "REQUEST_CHANGES" || r.fg.reviews[0]["body"] != "make the stub match the interface" {
		t.Fatalf("reviews = %v: want one REQUEST_CHANGES with the note", r.fg.reviews)
	}
}

// A head's skipped checks count green as Forgejo ranks them (16 on: a
// skipped job reports skipped, not success); the worst check decides.
func TestHeadChecksGreenCountsSkippedAsGreen(t *testing.T) {
	r := newRig(t)
	_, s := r.loggedIn(t)
	for _, tc := range []struct {
		combined, test string
		green          bool
	}{
		{"success", "success", true},
		{"skipped", "skipped", true},
		{"failure", "failure", false},
		{"pending", "pending", false},
	} {
		r.fg.statuses = map[string]string{"abc123": fmt.Sprintf(`{"state":%q,"statuses":[{"context":"ci / check","status":%q},{"context":"ci / image-build","status":"skipped"}]}`, tc.combined, tc.test)}
		green, err := r.c.headChecksGreen(context.Background(), actor{s: s}, "sf/code", "abc123")
		if err != nil || green != tc.green {
			t.Fatalf("test %s beside a skipped job: green %t, %v; want %t", tc.test, green, err, tc.green)
		}
	}
}

// The card of a red-checks merge request whose head's checks turned green
// says so and offers the Approve again; still red keeps what fits a red
// head, the return and the close.
func TestHealedRedChecksCardOffersApprove(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	ck, _ := r.loggedIn(t)
	r.approvals.mu.Lock()
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["session cap reached"]}`)
	r.approvals.mu.Unlock()
	item := func() string {
		t.Helper()
		return requestOf(t, r, ck, "t-m", 4)
	}

	r.fg.statuses = map[string]string{"abc123": `{"state":"failure","statuses":[{"context":"ci / check","status":"failure"}]}`}
	if got := item(); strings.Contains(got, `name="action" value="approve_merge"`) || strings.Contains(got, "healed") {
		t.Errorf("the still-red card offers an approve or says the checks healed:\n%s", got)
	}

	r.fg.statuses = map[string]string{"abc123": `{"state":"success","statuses":[{"context":"ci / check","status":"success"}]}`}
	r.fg.calls = nil
	got := item()
	for _, want := range []string{`<input type="hidden" name="action" value="approve_merge">`, "<li>The checks healed after a re-run.</li>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the healed card lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{`name="action" value="rerun_checks"`, "are red"} {
		if strings.Contains(got, not) {
			t.Errorf("the healed card shows %q:\n%s", not, got)
		}
	}
	// the button path reads the head's current checks as the viewer who
	// asked for the board (#1013), the one forge call a read makes: the
	// opened card reads the request once, for its brief and its case's page
	equal(t, "the head's reads", r.fg.calls, []string{"GET /api/v1/repos/sf/code/commits/abc123/status Bearer access-1"})
}

// A merge request is about the one head it recorded (#1091): when the
// branch moves past a red head the request is withdrawn and the new head's
// request opens its own case. Until then the request offers no approve
// whatever the branch head's checks say; Act refuses the approval naming the
// recorded head's red checks (factoryd's TestAMergeCaseIsAboutOneHead).
func TestRedChecksDoNotHealOnAMovedBranchHead(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	ck, _ := r.loggedIn(t)
	r.approvals.mu.Lock()
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["session cap reached"]}`)
	r.approvals.mu.Unlock()
	r.fg.pullHead = "def456"
	r.fg.statuses = map[string]string{
		"abc123": `{"state":"failure","statuses":[{"context":"ci / check","status":"failure"}]}`,
		"def456": `{"state":"success","statuses":[{"context":"ci / check","status":"success"}]}`}
	body := drawer(t, r, ck, "t-m", "overview")
	if strings.Contains(body, `name="action" value="approve_merge"`) || strings.Contains(body, "healed") {
		t.Error("a moved green branch head offers an approve on the red recorded head")
	}

	// a moved head still red: no approve, the return and the close stand
	r2 := newRig(t)
	withRequestCards(r2)
	ck2, _ := r2.loggedIn(t)
	r2.approvals.mu.Lock()
	r2.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["session cap reached"]}`)
	r2.approvals.mu.Unlock()
	r2.fg.pullHead = "def456"
	r2.fg.statuses = map[string]string{
		"abc123": `{"state":"failure","statuses":[{"context":"ci / check","status":"failure"}]}`,
		"def456": `{"state":"failure","statuses":[{"context":"ci / check","status":"failure"}]}`}
	body = drawer(t, r2, ck2, "t-m", "overview")
	if strings.Contains(body, `name="action" value="approve_merge"`) || strings.Contains(body, "healed") {
		t.Errorf("the still-red moved head offers an approve or a healed line")
	}
	if !strings.Contains(body, `name="action" value="deny_merge"`) || !strings.Contains(body, `name="action" value="deny_merge/reject"`) {
		t.Errorf("the still-red moved head lost its return and close")
	}
}

// A red-checks card whose head's current checks cannot be read keeps the
// red face and says so (#1013): a failed read fails closed, and the card
// names it instead of failing silently.
func TestUnreadHealedHeadKeepsTheRedFaceAndSaysSo(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	ck, _ := r.loggedIn(t)
	r.approvals.mu.Lock()
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["session cap reached"]}`)
	r.approvals.mu.Unlock()
	r.fg.failAPI = true
	body := drawer(t, r, ck, "t-m", "overview")
	if !strings.Contains(body, "The head's current checks could not be read") {
		t.Errorf("the card does not say the head's checks were unread:\n%s", body)
	}
	if strings.Contains(body, "healed") || strings.Contains(body, `name="action" value="approve"`) {
		t.Errorf("the unread card offers an approve or says the checks healed:\n%s", body)
	}
}

// The agent's board read renders through an actor that carries no
// session: a red-checks merge request's healed-head read
// (#1013) fails closed as HeadUnread instead of following the nil
// session, which crashed factoryd — a member session is not required to
// paint a card, and nothing is asked of Forgejo as a member.
func TestNilActorRedChecksBoard(t *testing.T) {
	r := newRig(t)
	r.approvals.mu.Lock()
	r.approvals.rows[1].Spec = json.RawMessage(`{"risk_class":"standard","head_sha":"abc123","red_checks":true,"why_human":["session cap reached"]}`)
	r.approvals.mu.Unlock()
	r.fg.statuses = map[string]string{"abc123": `{"state":"success","statuses":[{"context":"ci / check","status":"success"}]}`}
	r.fg.calls = nil
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(t.Context(), ctxKey{}, &session{}))
	d, err := r.c.boardOf(req, boardFilter{Project: "ai-software-factory-code"}, actor{})
	if err != nil {
		t.Fatalf("boardOf through a sessionless actor: %v", err)
	}
	needs := d.Columns[colNeedsYou].Needs
	// the request rides on its case's row of its card
	i := slices.IndexFunc(needs, func(n need) bool { return n.Case != nil && n.Case.Approval != nil && n.Case.Approval.ID == 4 })
	if i < 0 || !needs[i].Case.Approval.HeadUnread || needs[i].Case.Approval.Healed {
		t.Fatalf("the merge card = %+v: want the head unread, not healed", needs)
	}
	if len(r.fg.calls) != 0 {
		t.Fatalf("the sessionless read asked Forgejo as a member: %q", r.fg.calls)
	}
}

// A factory pull request's merge request on red checks fits its re-run and
// its close, not an approval, wherever a refusal names what fits a card; on
// green checks approve and deny decide it as any merge request.
func TestFittingAFactoryPullRequest(t *testing.T) {
	card := factoryd.Task{ID: "t-f", Status: "in-review", IssueNumber: 36}
	request := func(red bool) []factoryd.ApprovalRequest {
		return []factoryd.ApprovalRequest{{TaskID: "t-f", Kind: factoryd.ApprovalMerge,
			Spec: json.RawMessage(fmt.Sprintf(`{"head_sha":"c1","factory":true,"red_checks":%t}`, red))}}
	}
	equal(t, "on red checks", fitting(card, capFactsFrom(card, 0, "", request(true))),
		"`rerun_checks` runs its red checks again, or `deny_merge` closes it with your words")
	equal(t, "on green checks", fitting(card, capFactsFrom(card, 0, "", request(false))), "`approve_merge` or `deny_merge` decides its merge request")
}

// An agent pull request's merge request on red checks fits its return and
// its close, not an approval.
func TestFittingAnAgentPullRequestOnRedChecks(t *testing.T) {
	const want = "`deny_merge` with `request_changes` returns it to the agent, or `deny_merge` with `reject` closes it"
	req := []factoryd.ApprovalRequest{{TaskID: "t-a", Kind: factoryd.ApprovalMerge, Spec: json.RawMessage(`{"head_sha":"c1","red_checks":true}`)}}
	for _, status := range []string{"in-review", "waiting-human"} {
		card := factoryd.Task{ID: "t-a", Status: status, IssueNumber: 37}
		equal(t, status, fitting(card, capFactsFrom(card, 0, "", req)), want)
	}
}

// A resource request is approved for its task, once; the project's
// envelope is its file's, no click widens it.
func TestResourceApproveForTheTaskAndDeny(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	rec := r.do(post("/approvals/3/approve", url.Values{"csrf": {s.csrf}, "scope": {"project"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d: %s", rec.Code, rec.Body)
	}
	if a := r.approvals.get(3); a.Status != "approved" || a.DecidedBy != "sebastian" || a.DecisionNote != "approved for the task" {
		t.Fatalf("request = %+v", a)
	}
	if len(r.resources.calls) != 0 || len(r.fg.calls) != 1 { // the login's GET /user only
		t.Fatalf("a task approve touched %q / %q", r.resources.calls, r.fg.calls)
	}
	if rec := r.do(post("/approvals/3/approve", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusConflict {
		t.Fatalf("second approve = %d, want 409", rec.Code)
	}
	r.approvals.rows[0].Status = "pending"
	rec = r.do(post("/approvals/3/deny", url.Values{"csrf": {s.csrf}, "note": {"use a cx23"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("deny = %d: %s", rec.Code, rec.Body)
	}
	if a := r.approvals.get(3); a.Status != "denied" || a.DecidedBy != "sebastian" || a.DecisionNote != "use a cx23" {
		t.Fatalf("request = %+v", a)
	}
	if rec := r.do(post("/approvals/5/approve", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusConflict {
		t.Fatalf("approve of a denied request = %d", rec.Code)
	}
}

func TestResourcesPageListsCommissionsAndEnvelopes(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// a lease's end reads in its title, in Europe/Berlin until the browser
	// reads it in its own zone
	titled := func(t time.Time, text string) string {
		return `<time datetime="` + t.Format(time.RFC3339) + `" data-layout="2006-01-02 15:04 MST" title="` + t.In(berlin).Format("2006-01-02 15:04 MST") + `">` + text + `</time>`
	}
	lease := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Minute)
	ended := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute)
	r.resources.rows = []cloudres.Resource{
		{ID: 10, Kind: "firewall", Repo: "sf/code", OwnerRef: "t-res", HoldID: 7, State: "live", LeaseExpires: lease},
		{ID: 11, Kind: "server", Repo: "sf/code", OwnerRef: "t-res", HoldID: 7, State: "live", Size: "cx33", Address: "203.0.113.9",
			LeaseExpires: lease, PricePerHourEUR: 0.0144, AccruedEUR: 0.0288, Purpose: "load test", MonthlyEUR: 8.99},
		{ID: 14, Kind: "volume", Repo: "sf/code", OwnerRef: "t-res", HoldID: 7, State: "live", Size: "20GB",
			LeaseExpires: lease, PricePerHourEUR: 1.144 / 730, MonthlyEUR: 1.144},
		{ID: 12, Kind: "server", Repo: "sf/code", OwnerRef: "t-res", HoldID: 8, State: "live", Size: "cx23", Lifetime: cloudres.LifetimeStanding, PromotedBy: "alice"},
		{ID: 13, Kind: "server", Repo: "sf/code", OwnerRef: "t-old", HoldID: 6, State: "deleted", Size: "cx23", LeaseExpires: ended, ReleasedBy: "sebastian"},
	}
	r.resources.use = map[string]cloudres.EnvelopeUse{"demo-app/demo-app": {OpenServers: 1, MonthEUR: 1.5}}
	r.resources.standing = map[string]cloudres.StandingUse{"demo-app/demo-app": {Count: 1, MonthlyEUR: 5.99}}
	rec := r.do(httptest.NewRequest(http.MethodGet, "/resources", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /resources = %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<h3 id="project-sf/code">sf/code</h3>`, `<h3 id="project-demo-app/demo-app">demo-app/demo-app</h3>`, `<h3 id="project-sf/infra">sf/infra</h3>`,
		"<td>cx33</td>", "<td>203.0.113.9</td>", `<td>` + titled(lease, "in 1 h") + `</td>`, `<tr class="closed">`, `<tr class="standing">`,
		`<td>` + titled(ended, "2 h ago") + ` · released by sebastian</td>`, "<td class=\"num\">0.0144</td>", "<td class=\"num\">0.03</td>", "<td><i class=\"lamp on\" aria-hidden=\"true\"></i>live</td>",
		"none: standing (made standing by alice)", "released by sebastian", "<td><i class=\"lamp\" aria-hidden=\"true\"></i>deleted</td>", `href="/tasks/t-res/timeline"`,
		// the commission's catalogue month: cx33 8.49 + IPv4 0.50 + 20 GB x 0.0572 = 10.134, the firewall free
		`<span id="promote-11" class="meta">standing, about 10.13 EUR a month against the standing block&#39;s 0.00 EUR (0.00 EUR standing now)</span>`,
		// sf/code is in no file of this configuration: the policy's default
		"No project file names this repository: the policy's envelope_default applies.",
		"task block 10.00 EUR a month, types cx23, 2 servers at once, leases up to 4 h, volumes up to 20 GB · this month 0.00 EUR used or reserved, 0 servers open",
		// demo-app's file, read-only, linked at the version's commit
		`The project's file sets it: <a href="https://git.example/sf/infra/src/commit/c9d98bb0aa11/factory/projects/demo-app.yaml" target="_blank" rel="noopener">change it in Git</a>.`,
		"task block 30.00 EUR a month, types cx23, cx33, 3 servers at once, leases up to 8 h, volumes up to 0 GB",
		"this month 1.50 EUR used or reserved, 1 server open",
		// the standing monthly line
		"standing block 12.00 EUR a month, types cx23, 2 servers · standing now 1 server, 5.99 EUR a month",
		`name="csrf" value="` + s.csrf + `"`, `<a href="/resources" aria-current="page">Resources</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/resources lacks %q", want)
		}
	}
	if strings.Contains(body, "<form method=\"post\" action=\"/envelopes\"") || strings.Contains(body, "monthly_eur") {
		t.Error("/resources offers an envelope edit")
	}
	// one promote (the unpromoted open commission's server) and a release
	// per open commission; none for the closed one
	if strings.Count(body, `/promote"`) != 1 || !strings.Contains(body, `action="/resources/11/promote"`) ||
		strings.Count(body, `/release"`) != 2 || !strings.Contains(body, `action="/resources/12/release"`) || strings.Contains(body, "/resources/13/") {
		t.Errorf("buttons: %d promote, %d release", strings.Count(body, `/promote"`), strings.Count(body, `/release"`))
	}
}

// Promote and release record who; the promote is judged against the
// standing block of the project's file in force, the default's for a
// repository no file names; no envelope edit exists.
func TestPromoteAndReleaseRecordWho(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	if rec := r.do(post("/resources/11/promote", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/resources" {
		t.Fatalf("promote = %d", rec.Code)
	}
	if rec := r.do(post("/resources/12/release", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("release = %d", rec.Code)
	}
	if rec := r.do(post("/resources/404/release", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusConflict {
		t.Fatalf("release of a closed resource = %d", rec.Code)
	}
	if rec := r.do(post("/resources/11/promote", url.Values{}), ck); rec.Code != http.StatusForbidden {
		t.Fatalf("promote without the form token = %d", rec.Code)
	}
	if want := "[promote 11 by sebastian under {0 [] 0} and {12 [cx23] 2} release 12 by sebastian release 404 by sebastian]"; fmt.Sprint(r.resources.calls) != want {
		t.Fatalf("calls = %q", r.resources.calls)
	}
	if rec := r.do(post("/envelopes", url.Values{"csrf": {s.csrf}, "project": {"sf/code"}}), ck); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /envelopes = %d, want no such route", rec.Code)
	}
}

// serverState counts the entries of every map the console holds.
func serverState(c *Console) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	v := reflect.ValueOf(c).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Map {
			n += f.Len()
		}
	}
	return n
}

// Only the policy's approvers may spend (approve a resource or
// a merge, edit an envelope, promote); other writers see the cards without
// those buttons, get 403, and may still deny and release.
func TestSpendActionsNeedAPolicyApprover(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	r.fg.user, r.repoWriters["sf/code"] = "alice", []string{"sebastian", "alice"}
	r.forgetWriters()
	ck, s := r.loggedIn(t)
	r.resources.rows = []cloudres.Resource{{ID: 11, Kind: "server", Repo: "sf/code", OwnerRef: "t-res", HoldID: 7, State: "live",
		LeaseExpires: time.Now().Add(time.Hour)}}
	// alice writes the code project, no other: she asks for it
	opened := drawer(t, r, ck, "t-res", "overview")
	if strings.Contains(opened, "/approve\"") || !strings.Contains(opened, `action="/approvals/3/deny"`) ||
		!strings.Contains(opened, `<p class="o-who">Only the project&#39;s approvers may choose Approve it.</p>`) {
		t.Fatalf("the opened card for a non-approver: approve buttons %v, deny %v", strings.Contains(opened, "/approve\""),
			strings.Contains(opened, "/deny\""))
	}
	page := r.do(httptest.NewRequest(http.MethodGet, "/resources", nil), ck).Body.String()
	if strings.Contains(page, "/promote\"") || !strings.Contains(page, "/resources/11/release\"") {
		t.Fatal("resources for a non-approver offer promote, or lack release")
	}
	r.fg.calls = nil
	for _, req := range []*http.Request{
		post("/approvals/3/approve", url.Values{"csrf": {s.csrf}}),
		post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActApproveMerge)),
		post("/resources/11/promote", url.Values{"csrf": {s.csrf}}),
	} {
		if rec := r.do(req, ck); rec.Code != http.StatusForbidden {
			t.Errorf("%s by a non-approver = %d, want 403", req.URL.Path, rec.Code)
		}
	}
	if len(r.fg.calls) != 0 || len(r.resources.calls) != 1 || r.approvals.get(3).Status != "pending" || r.approvals.get(4).Status != "pending" {
		t.Fatalf("a refused spend acted: forgejo %q, resources %q", r.fg.calls, r.resources.calls)
	}
	if rec := r.do(post("/resources/11/release", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("release by a writer = %d", rec.Code)
	}
	// a deny needs no approver, a writer of the request's project
	if rec := r.do(post("/approvals/3/deny", url.Values{"csrf": {s.csrf}, "note": {"no"}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("deny by a writer = %d", rec.Code)
	}
}

// A merge Forgejo refused after the approve says so on its opened card.
func TestMergeCardShowsWhyItHasNotMerged(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	ck, _ := r.loggedIn(t)
	r.approvals.rows[1].DecisionNote = "waiting: Forgejo refused the merge after sebastian's approval: status 405"
	body := drawer(t, r, ck, "t-m", "overview")
	if !strings.Contains(body, `<p class="problem" role="status">waiting: Forgejo refused the merge after sebastian&#39;s approval: status 405</p>`) {
		t.Fatal("the card does not show the refusal")
	}
}

// A resources button's refusal names what failed, the error and the next
// action, not the factoryd log: the bound arms keep their fixed causes,
// a store failure's 500 carries the store's error, and a token-shaped
// secret in that error reaches the page masked.
func TestStoreErrorRefusalNamesTheErrorAndMasksTokens(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	rec := r.do(post("/resources/410/promote", url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "lease has ended or it was released") {
		t.Fatalf("promote after release = %d: %s", rec.Code, rec.Body)
	}
	// beyond the standing block: the human sees which bound and raises it first
	rec = r.do(post("/resources/420/promote", url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "server type cx53 is not in the standing types [cx23]. Raise the standing block in the project's file first.") {
		t.Fatalf("promote beyond the standing block = %d: %s", rec.Code, rec.Body)
	}
	rec = r.do(post("/resources/500/promote", url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != `The resource could not be promoted: pq: deadlock detected in "cloud_resources". Press Promote again, or release it and commission it anew.` {
		t.Fatalf("a store error = %d: %s", rec.Code, rec.Body)
	}
	// a token-shaped secret in the store's error is masked in the refusal
	rec = r.do(post("/resources/501/promote", url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != "The resource could not be promoted: the store rejected the token "+tokenMask+". Press Promote again, or release it and commission it anew." {
		t.Fatalf("a store error holding a token = %d: %s", rec.Code, rec.Body)
	}
}

// Each repeated button names its row for screen readers: the resources
// page's rows. An opened card's answers are its one card's, under its
// title.
func TestRepeatedButtonsNameTheirRow(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	ck, _ := r.loggedIn(t)
	r.resources.rows = []cloudres.Resource{{ID: 11, Kind: "server", Repo: "sf/code", OwnerRef: "t-res", HoldID: 7, State: "live",
		Size: "cx33", LeaseExpires: time.Now().Add(time.Hour)}}
	page := r.do(httptest.NewRequest(http.MethodGet, "/resources", nil), ck).Body.String()
	for _, want := range []string{`aria-label="Promote cx33 server 11 of t-res"`, `aria-label="Release cx33 server 11 of t-res"`} {
		if !strings.Contains(page, want) {
			t.Errorf("/resources lacks %s", want)
		}
	}
}

// The writer list is fetched once for concurrent requests when it expires,
// and a Forgejo error serves the last good list for up to five minutes.
func TestWriterListRefreshIsSharedAndSurvivesABlip(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.writers.mu.Lock()
	r.writers.asked, r.writers.delay = 0, 50*time.Millisecond
	r.writers.mu.Unlock()
	r.c.mu.Lock()
	r.c.writersT = time.Time{}.Add(time.Hour) // expired, yet a list is known
	r.c.mu.Unlock()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.do(httptest.NewRequest(http.MethodGet, "/policy", nil), ck)
		}()
	}
	wg.Wait()
	if r.writers.asked != 1 {
		t.Fatalf("20 concurrent requests fetched the writers %d times", r.writers.asked)
	}
	r.writers.delay, r.writers.err = 0, errors.New("forgejo: 502")
	r.c.mu.Lock()
	r.c.writersT = time.Now().Add(-4 * time.Minute)
	r.c.mu.Unlock()
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/policy", nil), ck); rec.Code != http.StatusOK {
		t.Fatalf("a blip with a 4-minute-old list = %d, want the stale list served", rec.Code)
	}
	r.c.mu.Lock()
	r.c.writersT = time.Now().Add(-6 * time.Minute)
	r.c.mu.Unlock()
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/policy", nil), ck); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a blip with a 6-minute-old list = %d, want 503", rec.Code)
	}
}

func TestResponsesCarryHSTS(t *testing.T) {
	r := newRig(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	if got := rec.Header().Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains" {
		t.Fatalf("Strict-Transport-Security = %q", got)
	}
}

// The small card's one time is the stage's age while the task is in a
// stage and a finished task's total; the opened card's head names the
// stage's age, and a quiet card's mark how long it has been on the card.
func TestBoardCardShowsTotalAndCurrentGate(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now()
	asked, since := now.Add(-(2*time.Hour + 5*time.Minute + 30*time.Second)), now.Add(-(25*time.Minute + 30*time.Second))
	finished := asked.Add(47*time.Minute + 10*time.Second)
	r.tasks.set("", factoryd.Task{ID: "t-c", Kind: "agent", Status: "in-review", Objective: "checking work", Repository: "sf/code",
		CreatedAt: asked, Gate: factoryd.GateChecks, GateSince: &since},
		factoryd.Task{ID: "t-d", Kind: "agent", Status: "done", Objective: "done work", Repository: "sf/code",
			CreatedAt: asked, FinishedAt: &finished})
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for id, want := range map[string]string{
		"t-c": `<span class="st st-review"><i class="dot" aria-hidden="true"></i>verifying</span> 25 min</span>`,
		"t-d": `<span class="it st">done</span> <span class="it">47 min</span>`,
	} {
		if face := faceOf(t, body, id); !strings.Contains(face, want) {
			t.Errorf("the face of %s lacks %q:\n%s", id, want, face)
		}
	}
	if drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-c/drawer", nil), ck).Body.String(); !strings.Contains(drawer,
		`verifying</span></span> <span class="it">25 min</span> <span class="it flag">stale, no event yet, 2 h 5 min on the card</span>`) {
		t.Errorf("the opened card's head lacks the stage's time and the time on the card:\n%s", drawer)
	}
	if strings.Count(body, `class="gate"`) != 0 {
		t.Error("a card's face shows its gate")
	}
}

// A card in waiting-deps sits in Queued and reads the issues it waits on.
func TestBoardCardShowsWaitingOn(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.tasks = []factoryd.BoardTask{{Task: factoryd.Task{ID: "t-w", Kind: "agent", Status: "waiting-deps", Track: "direct", Objective: "links api",
		Repository: "sf/code", IssueNumber: 7}, WaitingOn: "#3, #5"}}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	want := `<span class="it waits">waits for <a class="ref-link" href="https://git.example/sf/code/issues/3" target="_blank" rel="noopener">#3</a>`
	if c := faceOf(t, col(t, body, "Queued"), "t-w"); !strings.Contains(c, "links api") || !strings.Contains(c, want) || !strings.Contains(c, `#5</a>`) {
		t.Fatalf("Queued column = %s, want the card waiting on #3, #5", c)
	}
}

// A card queued for a work slot reads how many wait ahead of it and how
// many run.
func TestBoardCardShowsSlotWait(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.tasks = []factoryd.BoardTask{{Task: factoryd.Task{ID: "t-s", Kind: "agent", Status: "queued", Track: "direct", Objective: "waits for room",
		Repository: "sf/code", IssueNumber: 7}, SlotWait: "waits for its turn to start, 2 ahead (7 running)"}}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if c := col(t, body, "Queued"); !strings.Contains(c, `<span class="it waits">waits for its turn to start, 2 ahead (7 running)</span>`) {
		t.Fatalf("Queued column = %s, want the slot wait", c)
	}
}

// A card that waits for a node is queued, not in progress, and its column
// reads the node line, not its turn among the queued cards.
func TestBoardCardWaitingForANodeStandsInQueued(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	ck, _ := r.loggedIn(t)
	at := time.Now().Add(-time.Minute)
	line := factoryd.NodeWaitReason + "no node has 4Gi of memory free"
	r.tasks.tasks = []factoryd.BoardTask{{Task: factoryd.Task{ID: "t-n", Kind: "agent", Status: "queued", Objective: "queued work", QueueReason: line,
		Repository: "linkshort/linkshort", CreatedAt: at, ResumedAt: &at, QueueSince: &at}, SlotWait: "waits for its turn to start, 0 ahead (0 running)"}}
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project=linkshort", nil), ck).Body.String()
	if c := faceOf(t, col(t, body, "Queued"), "t-n"); !strings.Contains(c, line) || strings.Contains(c, "its turn to start") {
		t.Fatalf("Queued column = %s, want the card with %q", c, line)
	}
	if strings.Contains(col(t, body, "In progress"), "t-n") {
		t.Fatal("the card waiting for a node stands in In progress")
	}
}

// A card waiting in its project's merge queue reads how many cards are
// ahead of it and since when it waits; a card held out of the queue
// (QueueAhead -1) waits after the open plan.
func TestBoardCardShowsMergeQueuePlace(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	ck, _ := r.loggedIn(t)
	since := time.Now().Add(-(6*time.Minute + 30*time.Second))
	for _, c := range []struct {
		ahead int
		want  string
	}{
		{2, `verifying</span></span> <span class="it">6 min</span> <span class="it waits">waits to merge behind 2 cards</span>`},
		{-1, `verifying</span></span> <span class="it">6 min</span> <span class="it waits">waits to merge after the open plan</span>`},
	} {
		r.tasks.tasks = []factoryd.BoardTask{{Task: factoryd.Task{ID: "t-q", Kind: "agent", Status: "in-review", Objective: "queued work",
			Repository: "linkshort/linkshort", CreatedAt: since, Gate: factoryd.GateMergeQueue, GateSince: &since}, QueueAhead: c.ahead}}
		body := r.do(httptest.NewRequest(http.MethodGet, "/?project=linkshort", nil), ck).Body.String()
		if strings.Contains(body, "merge queue") {
			t.Fatalf("%d ahead: the face names the merge queue:\n%s", c.ahead, faceOf(t, body, "t-q"))
		}
		if drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-q/drawer?tab=overview", nil), ck).Body.String(); !strings.Contains(drawer, c.want) {
			t.Fatalf("%d ahead: the opened card's head lacks %s:\n%s", c.ahead, c.want, drawer)
		}
	}
}

// A merged card whose row still names gate merge-queue holds no queue
// place: its drawer claims no wait after an open plan.
func TestMergedCardClaimsNoQueuePlace(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	ck, _ := r.loggedIn(t)
	since := time.Now().Add(-(6*time.Minute + 30*time.Second))
	r.tasks.tasks = []factoryd.BoardTask{{Task: factoryd.Task{ID: "t-q", Kind: "agent", Status: "merged", Objective: "queued work",
		Repository: "linkshort/linkshort", CreatedAt: since, FinishedAt: &since, Gate: factoryd.GateMergeQueue, GateSince: &since}, QueueAhead: -1}}
	if drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-q/drawer?tab=overview", nil), ck).Body.String(); strings.Contains(drawer, "merge queue") {
		t.Fatalf("the merged card's drawer names the merge queue:\n%s", drawer)
	}
}

// The timeline page opens with a table of the gates: each step that ended
// a gate is a row from its start, the task's open gate a row "open for N
// min", CI jobs rows under their checks, and every bar is scaled to the
// longest gate. A start reads in Europe/Berlin until the browser reads it
// in its own zone: 10:00:00 UTC on 28 September is 12:00:00 CEST.
func TestTimelineDurationsTable(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	since := time.Now().Add(-(12*time.Minute + 20*time.Second))
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "work",
		Gate: factoryd.GateApproval, GateSince: &since})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(strings.Join([]string{
		`{"step":"intake","time":"2026-09-28T10:00:30Z","started":"2026-09-28T10:00:00Z","source":"webhook"}`,
		`{"step":"session_start","time":"2026-09-28T10:01:00Z","attempt":1}`,
		`{"step":"session_end","time":"2026-09-28T10:21:00Z","started":"2026-09-28T10:01:00Z","attempt":1,"outcome":"no_push"}`,
		`{"step":"session_end","time":"2026-09-28T10:30:00Z","started":"2026-09-28T10:22:00Z","attempt":2,"outcome":"pushed"}`,
		`{"step":"pushed","time":"2026-09-28T10:30:01Z","commit":"c1"}`,
		`{"step":"checks","time":"2026-09-28T10:37:00Z","started":"2026-09-28T10:30:05Z","state":"success",` +
			`"jobs":[{"name":"test","status":"success","queue_s":30,"run_s":258},{"name":"vet","status":"success","run_s":146}]}`,
		`{"step":"gate_reproduction","time":"2026-09-28T10:39:00Z","started":"2026-09-28T10:37:10Z","exit":1,"command":"make x"}`,
		`{"step":"signal","time":"2026-09-28T10:40:00Z","signal":"pr_merged","author":"x"}`,
		`{"step":"approval_requested","time":"2026-09-28T10:41:00Z","approval":3}`,
	}, "\n") + "\n")
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	table := body[strings.Index(body, "<caption>Gates"):]
	table = table[:strings.Index(table, "</table>")]
	var rows []string
	for _, tr := range strings.Split(table, "<tr>")[2:] {
		cells := regexp.MustCompile(`<t[dh][^>]*>(.*?)</t[dh]>`).FindAllStringSubmatch(tr, -1)
		var row []string
		for _, c := range cells {
			row = append(row, c[1])
		}
		rows = append(rows, strings.Join(row, " | "))
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	start := func(datetime, text string) string {
		return `<time datetime="` + datetime + `" data-layout="2006-01-02 15:04:05 MST">` + text + `</time>`
	}
	// the longest is the first session: 20 min, 1200 s
	want := []string{
		`intake |  | ` + start("2026-09-28T10:00:00Z", "2026-09-28 12:00:00 CEST") + ` | 30 s | webhook | <meter min="0" max="1200" value="30">30 s</meter>`,
		`session | 1 | ` + start("2026-09-28T10:01:00Z", "2026-09-28 12:01:00 CEST") + ` | 20 min | no_push | <meter min="0" max="1200" value="1200">20 min</meter>`,
		`session | 2 | ` + start("2026-09-28T10:22:00Z", "2026-09-28 12:22:00 CEST") + ` | 8 min | pushed | <meter min="0" max="1200" value="480">8 min</meter>`,
		`checks | 2 | ` + start("2026-09-28T10:30:05Z", "2026-09-28 12:30:05 CEST") + ` | 6 min 55 s | success | <meter min="0" max="1200" value="415">6 min 55 s</meter>`,
		`job test | 2 |  | 4 min 18 s | success, queued 30 s | <meter min="0" max="1200" value="258">4 min 18 s</meter>`,
		`job vet | 2 |  | 2 min 26 s | success | <meter min="0" max="1200" value="146">2 min 26 s</meter>`,
		`reproduction | 2 | ` + start("2026-09-28T10:37:10Z", "2026-09-28 12:37:10 CEST") + ` | 1 min 50 s | failed (exit 1) | <meter min="0" max="1200" value="110">1 min 50 s</meter>`,
		`approval | 2 | ` + start(since.UTC().Format(time.RFC3339), since.In(berlin).Format("2006-01-02 15:04:05 MST")) + ` | open for 12 min | open | <meter min="0" max="1200" value="740">open for 12 min</meter>`,
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("gate rows:\n%s\nwant:\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(body, "approval_requested") || strings.Contains(body, "style=") {
		t.Fatal("the raw steps are gone, or an inline style crept in")
	}
}

// A gate that closed after the task's row entered it is not open.
func TestTimelineClosedGateIsNotOpen(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	since := time.Date(2026, 9, 28, 10, 30, 5, 0, time.UTC)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "work",
		Gate: factoryd.GateChecks, GateSince: &since})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"checks","time":"2026-09-28T10:37:00Z","started":"2026-09-28T10:30:05Z","state":"failure"}` + "\n")
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	if strings.Contains(body, "open for") || !strings.Contains(body, "<td>failure</td>") {
		t.Fatalf("durations: %s", body[strings.Index(body, "<caption>Gates"):])
	}
}

// A session_end from before attempts were recorded leaves the attempt
// empty, for its row and the rows after it.
func TestTimelineWithoutAttemptsShowsNone(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "work"})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"session_end","time":"2026-09-28T10:21:00Z","outcome":"pushed"}
{"step":"checks","time":"2026-09-28T10:37:00Z","started":"2026-09-28T10:30:05Z","state":"success"}
`)
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	if strings.Contains(body, "nil") || !strings.Contains(body, "<td>checks</td><td></td>") {
		t.Fatalf("durations: %s", body[strings.Index(body, "<caption>Gates"):])
	}
}

// Commissioning ends when the server went live, not when the lease loop
// put the step on the timeline.
func TestTimelineCommissioningEndsAtLive(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "work"})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"commissioned","time":"2026-09-28T10:01:44Z","started":"2026-09-28T10:00:00Z","live":"2026-09-28T10:01:35Z","server_type":"cx23"}
`)
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	if !strings.Contains(body, `<td>commissioning</td><td></td><td><time datetime="2026-09-28T10:00:00Z" data-layout="2006-01-02 15:04:05 MST">2026-09-28 12:00:00 CEST</time></td><td>1 min 35 s</td><td>cx23</td>`) {
		t.Fatalf("durations: %s", body[strings.Index(body, "<caption>Gates"):])
	}
}

// A running session's open row names its attempt from session_start.
func TestTimelineOpenSessionShowsItsAttempt(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	since := time.Now().Add(-3 * time.Minute)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "work",
		Gate: factoryd.GateSession, GateSince: &since})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"session_start","time":"` + since.UTC().Format(time.RFC3339) + `","attempt":3}
`)
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	if !strings.Contains(body, "<td>session</td><td>3</td>") {
		t.Fatalf("durations: %s", body[strings.Index(body, "<caption>Gates"):])
	}
}

// A close, a merge in Forgejo or a change request ends the approval wait
// as well as an approval, each with its own outcome.
func TestTimelineApprovalWaitOutcomes(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "failed", Repository: "sf/code", Objective: "work"})
	var lines []string
	for _, s := range []string{`"signal":"approved","author":"sebastian"`, `"signal":"changes_requested","author":"alice"`,
		`"signal":"pr_merged","author":"bob"`, `"signal":"pr_closed","author":"bob"`, `"signal":"issue_closed","author":"sebastian"`} {
		lines = append(lines, `{"step":"signal","time":"2026-09-28T12:00:00Z","started":"2026-09-28T10:00:00Z",`+s+`}`)
	}
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(strings.Join(lines, "\n") + "\n")
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	for _, want := range []string{"approved by sebastian", "changes requested by alice", "merged by bob", "closed"} {
		if !strings.Contains(body, "<td>2 h 0 min</td><td>"+want+"</td>") {
			t.Errorf("durations lack a 2 h approval wait ending %q", want)
		}
	}
	if n := strings.Count(body, "<td>2 h 0 min</td><td>closed</td>"); n != 2 {
		t.Errorf("%d closed approval waits, want 2 (the pull request's and the issue's)", n)
	}
}

// A machine alert shows what the supervisor did and why; a human
// escalation's detail stays off the page.
// The chat's alerts read carries the supervisor's action and diagnosis
// on resolved machine alerts; an escalation's detail stays private.
func TestAlertsReadTheSupervisorsActionAndDiagnosis(t *testing.T) {
	r, _, g := newChatRig(t)
	raised := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	r.alerts.rows = []factoryd.Alert{
		{ID: 3, Kind: factoryd.AlertInfoRequest, Source: "supervisor", TaskID: "t-e", RaisedAt: raised, Detail: map[string]any{"reason": "a private reason"}},
		{ID: 2, Kind: factoryd.AlertSupervisorTrip, Source: "no_write", TaskID: "t-e", RaisedAt: raised, Verdict: factoryd.VerdictReal, ResolvedBy: "supervisor",
			Detail: map[string]any{"action": "redirect", "diagnosis": "stop rereading the spec; write the handler"}},
		{ID: 1, Kind: factoryd.AlertGateBound, Source: "WaitChecks", TaskID: "t-c", RaisedAt: raised, BoundS: 30, Verdict: factoryd.VerdictReal, ResolvedBy: "supervisor",
			Detail: map[string]any{"action": "escalate", "diagnosis": "no runner serves the label", "recommendation": "register a runner"}},
	}
	text := strings.Join(reads(t, r, g, "alerts", `{"state":"all"}`), "")
	for _, want := range []string{
		"verdict real by supervisor, redirect: stop rereading the spec; write the handler",
		"verdict real by supervisor, escalate: no runner serves the label Recommendation: register a runner"} {
		if !strings.Contains(text, want) {
			t.Errorf("the alerts read lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "a private reason") {
		t.Error("the alerts read shows an escalation's detail")
	}
}

// The timeline names the supervisor's action and diagnosis on its steps:
// the session supervisor's decision and the gate supervisor's.
func TestTimelineShowsTheSupervisorsAction(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "work"})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"supervisor","time":"2026-09-28T10:10:00Z","detector":"no_write","decision":"continue","reason":"it is compiling"}
{"step":"gate_supervisor","time":"2026-09-28T10:40:00Z","activity":"WaitChecks","action":"wait","diagnosis":"two checks run","recommendation":""}
{"step":"checks","time":"2026-09-28T10:45:00Z","state":"success"}
`)
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	for _, want := range []string{`<th scope="col">Supervisor</th>`,
		"<td>supervisor</td><td><strong>continue</strong>: it is compiling</td>",
		"<td>gate_supervisor</td><td><strong>wait</strong>: two checks run</td>",
		"<td>checks</td><td></td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("timeline lacks %q", want)
		}
	}
}

// The steps table reads its time as the gates table reads its start, to
// the second in Europe/Berlin until the browser reads it in its own zone,
// with the raw stamp as the cell's title; a stamp that does not parse
// stays as it is on the wire.
func TestTimelineStepsTimeReadsLikeTheGates(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", factoryd.Task{ID: "t-1", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "work"})
	r.objects["sessions/t-1/timeline.jsonl"] = []byte(`{"step":"session_start","time":"2026-10-17T12:41:47.048126987Z","attempt":1}
{"step":"session_end","time":"not a time","outcome":"pushed"}
`)
	body := r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil), ck).Body.String()
	for _, want := range []string{
		`<td title="2026-10-17T12:41:47.048126987Z"><time datetime="2026-10-17T12:41:47Z" data-layout="2006-01-02 15:04:05 MST">2026-10-17 14:41:47 CEST</time></td>`,
		`<td>not a time</td>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the steps table lacks %s", want)
		}
	}
}

// A roll's card sits in the human lane only when its merge decision is
// the one remaining action: at a pending merge approval or
// in a waiting-human state; while its checks or review run the status
// mapping places it in the verifying column. A roll task is a card like
// any other (Sebastian, 2026-10-20); at its merge decision the approval
// card stands in needs you in its place.
func TestBoardShowsARollLikeAnyCard(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("", []factoryd.Task{
		{ID: "t-checks", Kind: "agent", Source: factoryd.SourceRoll, Status: "in-review", Objective: "roll c1c1c1c: factoryd, gateway", Repository: "sf/code", PRNumber: 7},
		// the rig's pending merge approval (ID 4) cards t-m: its merge
		// decision is the one remaining action
		{ID: "t-m", Kind: "agent", Source: factoryd.SourceRoll, Status: "in-review", Objective: "roll c2c2c2c: worker", Repository: "sf/code", PRNumber: 9},
		{ID: "t-branch", Kind: "agent", Source: factoryd.SourceRoll, Status: "running", Objective: "roll c3c3c3c: console", Repository: "sf/code"},
	}...)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	progress := col(t, body, "In progress")
	for _, want := range []string{"roll c1c1c1c", "roll c3c3c3c"} {
		if !strings.Contains(progress, want) {
			t.Errorf("In progress lacks %s:\n%s", want, progress)
		}
	}
	needs := col(t, body, "Needs you")
	if !strings.Contains(needs, `data-card="t-m"`) {
		t.Errorf("the pending merge approval of roll c2c2c2c is not in needs you:\n%s", needs)
	}
	if strings.Contains(progress, "roll c2c2c2c") {
		t.Errorf("the approval's roll task rendered a card in progress too:\n%s", progress)
	}
}

// interventions reads factory.human.intervention by kind, process and
// track.
func (r *rig) interventions(t *testing.T) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "factory.human.intervention" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				kind, _ := dp.Attributes.Value(attribute.Key("kind"))
				process, _ := dp.Attributes.Value(attribute.Key("process"))
				track, _ := dp.Attributes.Value(attribute.Key("track"))
				out[kind.AsString()+" "+process.AsString()+" "+track.AsString()] = dp.Value
			}
		}
	}
	return out
}

// The console counts no click of its own: its merge-card decisions act as
// the human in Forgejo and are counted by the intake, like the same
// decisions made in Forgejo.
func TestConsoleCountsInterventions(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.fg.failReview = true
	r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActApproveMerge)), ck)
	r.fg.failReview = false
	if rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActApproveMerge)), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d", rec.Code)
	}
	r.approvals.rows[1].Status = "pending"
	if rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActDenyMerge, "note", "split it")), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("request changes = %d", rec.Code)
	}
	r.approvals.rows[1].Status = "pending"
	if rec := r.do(post("/tasks/t-m/resolve", askForm(s.csrf, 4, factoryd.ActDenyMerge+"/reject", "note", "not wanted")), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("reject = %d", rec.Code)
	}
	if rec := r.do(post("/approvals/3/approve", url.Values{"csrf": {s.csrf}, "scope": {"task"}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("resource approve = %d", rec.Code)
	}
	if got := r.interventions(t); len(got) != 0 {
		t.Fatalf("interventions = %v, want none", got)
	}
}

// TestPoolReadContract constructs the console via console.New, drives an
// authenticated HTTP board read with 2 sessions, 30 minutes and EUR 3
// drawn of the default pool, and asserts the HTML and the chat snapshot
// show the same projection's words.
func TestPoolReadContract(t *testing.T) {
	r := newRig(t)
	r.drawn = policy.Draw{Sessions: 2, AgentTime: 30 * time.Minute, EUR: 3}
	c, err := New(r.c.cfg)
	if err != nil {
		t.Fatalf("console.New: %v", err)
	}
	ck, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/?project=ai-software-factory-code", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("board = %d", rec.Code)
	}
	const words = "2 of 30 sessions, 30 min of 30 h agent time and 3.00 of 60.00 EUR drawn this UTC month"
	if body := rec.Body.String(); !strings.Contains(body, `<p class="trace">`+words+`</p>`) {
		t.Errorf("board HTML lacks %q", words)
	}
	preq := httptest.NewRequest(http.MethodGet, "/chat/ai-software-factory-code", nil).WithContext(context.WithValue(t.Context(), ctxKey{}, s))
	tn := &turn{c: c, r: preq,
		a: actor{s: &session{user: "sebastian"}, repository: "sf/code", via: factoryd.ViaChat},
		p: factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code", Agents: "coder"}}
	snap, err := tn.snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !strings.Contains(snap, "; pool: "+words) {
		t.Errorf("chat snapshot = %q; want it to contain %q", snap, words)
	}
}

// TestPoolReadMonth hands the projection an explicit November instant:
// PoolDrawn reads that month, the line names it, and a read that fails
// answers unreadable words, never a zero draw.
func TestPoolReadMonth(t *testing.T) {
	r := newRig(t)
	nov := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	var asked []string
	r.c.cfg.PoolDrawn = func(_ context.Context, repository string, month time.Time) (policy.Draw, error) {
		asked = append(asked, repository+" "+month.Format(time.RFC3339))
		return policy.Draw{Sessions: 1}, r.drawnErr
	}
	v, ok, err := r.ledger.CurrentPolicy(t.Context())
	if err != nil || !ok {
		t.Fatalf("CurrentPolicy = %v, %v", ok, err)
	}
	p := factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}
	pl := r.c.ProjectPool(t.Context(), v, p, nov)
	if !pl.Readable || pl.Month != "2026-11" || pl.Drawn != (policy.Draw{Sessions: 1}) || pl.Pool != policy.DefaultEscalation.Pool ||
		!slices.Equal(asked, []string{"sf/code 2026-11-15T12:00:00Z"}) {
		t.Errorf("November = %+v, asked %q; want 1 session of the default pool read for November", pl, asked)
	}
	r.drawnErr = errors.New("the store is down")
	pl = r.c.ProjectPool(t.Context(), v, p, nov)
	if want := "the pool is 30 sessions, 30 h of agent time and 60.00 EUR this UTC month, but what its cards drew could not be read"; pl.Readable || pl.Words != want {
		t.Errorf("unreadable = %+v; want %q", pl, want)
	}
}

func (s *fakeTasks) PlanClosed(_ context.Context, plan string) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, closed := s.planClosed[plan]
	return at, closed, nil
}

func (s *fakeTasks) PlanMerged(_ context.Context, plan string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.Parent == plan && t.Source == factoryd.SourcePlan && t.PlanKey != "" && t.RevertedAt == nil && (t.MergeCommit != "" || s.mergedRows[t.ID]) {
			return true, nil
		}
	}
	return false, nil
}

// A card waiting on a human is capped by the cap its ask's case names by
// its kind: a session cap's case a session cap, an agent time cap's an
// agent time cap, a plain ask none.
func TestCapFactsTakeTheCapFromTheAskKind(t *testing.T) {
	card := factoryd.Task{ID: "t1", Status: "waiting-human"}
	if f := capFactsFrom(card, 3, factoryd.CaseSessionCap, nil); !f.capped || f.timeCap {
		t.Errorf("a session cap's case: capped %v, timeCap %v; want capped, not time", f.capped, f.timeCap)
	}
	if f := capFactsFrom(card, 3, factoryd.CaseAgentTimeCap, nil); !f.capped || !f.timeCap {
		t.Errorf("an agent time cap's case: capped %v, timeCap %v; want both", f.capped, f.timeCap)
	}
	for name, kind := range map[string]factoryd.CaseKind{"a plain ask": factoryd.CaseOther, "an agent's ask": factoryd.CaseAgentEscalate, "no ask": ""} {
		if f := capFactsFrom(card, 3, kind, nil); f.capped {
			t.Errorf("%s is capped", name)
		}
	}
}

// A card face reads its cap through the console's own read of the board
// task: a board task whose ask's case is a session cap's caps it, one with
// no cap kind does not.
func TestCapFactsOfReadsTheAskKindOfTheBoardTask(t *testing.T) {
	r := newRig(t)
	card := factoryd.Task{ID: "t-n", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13}
	r.tasks.set("a plain ask", card)
	if f := r.c.capFactsOf(context.Background(), card); f.capped {
		t.Error("an ask whose case is no cap's is capped")
	}
	r.tasks.mu.Lock()
	r.tasks.tasks[0].AskKind = factoryd.CaseSessionCap
	r.tasks.mu.Unlock()
	if f := r.c.capFactsOf(context.Background(), card); !f.capped || f.timeCap {
		t.Errorf("the session cap's case: capped %v, timeCap %v; want a session cap", f.capped, f.timeCap)
	}
}

// The pulse's board text is read with no session. The card of a pending
// merge request on red checks stands in that text, and the read asks Forgejo
// nothing as a member, where the opened card of a logged-in human reads
// the head's checks again.
func TestThePulsesBoardTextShowsARedMergeRequestWithNoSession(t *testing.T) {
	r := newRig(t)
	r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{
		ID: 9, Kind: "merge", TaskID: "t-m", Project: "sf/code", PRNumber: 11, Status: "pending",
		Spec: json.RawMessage(`{"risk_class":"normal","red_checks":true,"head_sha":"deadbeef",` +
			`"verdict_summary":"the change is safe","recommendation":"Merge it.","why_human":["a human decides this merge"]}`),
	})
	req, rerr := http.NewRequestWithContext(context.WithValue(t.Context(), ctxKey{}, &session{}), http.MethodGet, "/", nil)
	if rerr != nil {
		t.Fatal(rerr)
	}
	text, err := r.c.boardText(req, projectRows()[0], actor{})
	if err != nil {
		t.Fatalf("the pulse's board read: %v", err)
	}
	// the request shows through its card, which stands in Needs you
	if !strings.Contains(text, "Needs you (1):\n  #9 t-m \"\" in-review") {
		t.Errorf("the pulse's board text lacks the card of the red merge request:\n%s", text)
	}
	if len(r.fg.calls) != 0 {
		t.Errorf("the pulse's read asked Forgejo as a member: %v", r.fg.calls)
	}
}

// rigCluster is the cluster store of the rig: the death records of
// rig.deaths and no incident.
type rigCluster struct {
	factoryd.ClusterStore
	r *rig
}

func (c rigCluster) SessionDeath(_ context.Context, taskID, sessionID string) (factoryd.DeathRecord, bool, error) {
	d, ok := c.r.deaths[[2]string{taskID, sessionID}]
	return d, ok, nil
}

func (rigCluster) PlatformIncidents(context.Context, time.Time, time.Time, int) ([]factoryd.PlatformIncident, error) {
	return nil, nil
}

// rigLive is the running sessions of rig.lives.
type rigLive struct{ r *rig }

func (l rigLive) LiveSession(_ context.Context, taskID string) (factoryd.LiveSession, bool, error) {
	s, ok := l.r.lives[taskID]
	return s, ok, nil
}

// fakeFacts stands for the label model: a text asks a question where it
// holds a question mark, and names several things where it holds two.
type fakeFacts struct{}

func (fakeFacts) TextFact(_ context.Context, _, purpose, text string) (bool, error) {
	switch purpose {
	case policy.PurposeAskedQuestion:
		return strings.Contains(text, "?"), nil
	case policy.PurposeSeveralAsks:
		return strings.Count(text, "?") > 1, nil
	}
	return false, fmt.Errorf("no fact under purpose %q", purpose)
}
