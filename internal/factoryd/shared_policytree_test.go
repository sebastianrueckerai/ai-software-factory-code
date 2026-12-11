package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

const testPolicyYAML = `version: 1
budget:
  task_default_eur: 2
  plan_eur: 2
  task_max_eur: 5
  day_eur: 20
  month_eur: 50
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
limits: {sessions: 3, agent_time: 10m, supervisor_calls: 3, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder:
    session: code
    models: [small, big]
    tools: {}
    review_model: big
    supervisor_model: supervisor
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768, operator: 32768, pulse: 32768}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`

const testProcessYAML = `tracks:
  direct: {class: coder}
merge: {queue: none}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: review, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`

// testFiles is a configuration tree with policyYAML as its policy.yaml.
func testFiles(policyYAML string) map[string][]byte {
	return map[string][]byte{
		"policy.yaml":                []byte(policy.Header("policy.yaml") + "\n" + policyYAML),
		"processes/maintenance.yaml": []byte(policy.Header("processes/maintenance.yaml") + "\n" + testProcessYAML),
		"projects/ai-software-factory-infra.yaml": []byte(policy.Header("projects/ai-software-factory-infra.yaml") +
			"\nrepository: sf/ai-software-factory-infra\nmerge_rule: human\nobjects: seed\nagents: none\ntokens: {read: forgejo-config}\n"),
	}
}

// testTree is testFiles(policyYAML) parsed; it panics on an invalid one.
func testTree(policyYAML string) policy.Tree {
	t, err := policy.ParseTree(testFiles(policyYAML))
	if err != nil {
		panic(err)
	}
	return t
}

// memPolicy is the in-memory PolicyStore: versions keyed by commit, in
// order.
type memPolicy struct {
	mu       sync.Mutex
	versions []policy.Version
	current  int64
	records  int
	costs    [][2]time.Time
	sweeps   int
	cards    []OpenCard
}

func (m *memPolicy) OpenCardsByTrack(context.Context) ([]OpenCard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.cards), nil
}

func (m *memPolicy) SweepHolds(context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweeps++
	return 0, nil
}

func (m *memPolicy) RecordPolicy(_ context.Context, commit string, tree policy.Tree) (policy.Version, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records++
	for _, v := range m.versions {
		if v.Commit == commit {
			m.current = v.ID
			return v, false, nil
		}
	}
	v := policy.Version{ID: int64(len(m.versions) + 1), Commit: commit, Tree: tree, LoadedAt: time.Now()}
	m.versions = append(m.versions, v)
	m.current = v.ID
	return v, true, nil
}

func (m *memPolicy) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == 0 {
		return policy.Version{}, false, nil
	}
	return m.versions[m.current-1], true, nil
}

func (m *memPolicy) PolicyVersion(_ context.Context, id int64) (policy.Version, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id < 1 || id > int64(len(m.versions)) {
		return policy.Version{}, false, nil
	}
	return m.versions[id-1], true, nil
}

func (m *memPolicy) DaySpend(context.Context, time.Time) (float64, error) { return 0, nil }

func (m *memPolicy) PremiumMonthSpend(context.Context, time.Time) (float64, error) {
	return 0, nil
}

func (m *memPolicy) Costs(_ context.Context, from, to time.Time) (policy.Costs, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.costs = append(m.costs, [2]time.Time{from, to})
	return policy.Costs{From: from.Format(policy.DateLayout), To: to.Format(policy.DateLayout)}, nil
}

// memSource is a branch of commits of the configuration tree; failing
// makes every read fail, as an unreachable Forgejo would.
type memSource struct {
	mu      sync.Mutex
	head    string
	commits map[string]map[string][]byte
	failing bool
	reads   int
}

func (s *memSource) push(commit string, files map[string][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commits == nil {
		s.commits = map[string]map[string][]byte{}
	}
	s.head, s.commits[commit] = commit, files
}

func (s *memSource) Head(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing || s.head == "" {
		return "", errors.New("forgejo unreachable")
	}
	return s.head, nil
}

func (s *memSource) Files(_ context.Context, commit string) (map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.failing {
		return nil, errors.New("forgejo unreachable")
	}
	return maps.Clone(s.commits[commit]), nil
}

// infraForgejo is sf/ai-software-factory-infra: main at commit c9 with
// factory/ (policy.yaml, processes/, projects/, schema/) next to k8s/,
// readable with the config token only; issues filed by the bot.
func infraForgejo(t *testing.T, files map[string][]byte) (*Forgejo, *alertForgejo) {
	t.Helper()
	fj := &alertForgejo{labels: map[int64][]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fj.mu.Lock()
		defer fj.mu.Unlock()
		const repo = "/api/v1/repos/sf/ai-software-factory-infra"
		path := strings.TrimPrefix(r.URL.Path, repo+"/")
		if r.Method == http.MethodGet && path == "issues" {
			// the open issues, one page
			var open []map[string]any
			for i, is := range fj.issues {
				if n := int64(41 + i); r.URL.Query().Get("page") == "1" && !slices.Contains(fj.closed, n) {
					title, body, _ := strings.Cut(is, "\n\n")
					open = append(open, map[string]any{"number": n, "title": title, "body": body, "user": map[string]string{"login": "factory-agent"}})
				}
			}
			json.NewEncoder(w).Encode(append([]map[string]any{}, open...)) // #nosec G104 -- test stub
			return
		}
		if r.Method == http.MethodGet && (fmtScan(path, "issues/%d/comments", new(int64)) || fmtScan(path, "issues/%d/dependencies", new(int64))) {
			io.WriteString(w, `[]`)
			return
		}
		if r.Method == http.MethodGet {
			if r.Header.Get("Authorization") != "token cfg-tok" {
				t.Errorf("GET %s without the config token", r.URL.Path)
			}
			switch {
			case path == "branches/main":
				io.WriteString(w, `{"commit":{"id":"c9"}}`)
			case path == "git/trees/c9" && r.URL.Query().Get("recursive") == "false":
				io.WriteString(w, `{"total_count":3,"tree":[{"path":"README.md","type":"blob","sha":"r"},{"path":"factory","type":"tree","sha":"f1"},{"path":"k8s","type":"tree","sha":"k"}]}`)
			case path == "git/trees/f1" && r.URL.Query().Get("recursive") == "true":
				var entries []string
				for _, name := range []string{"policy.yaml", "processes", "processes/maintenance.yaml", "projects", "projects/ai-software-factory-infra.yaml", "schema", "schema/policy.schema.json"} {
					typ, mode := "blob", "100644"
					if !strings.Contains(name, ".") {
						typ, mode = "tree", "040000"
					}
					entries = append(entries, fmt.Sprintf(`{"path":%q,"type":%q,"mode":%q,"sha":"x"}`, name, typ, mode))
				}
				fmt.Fprintf(w, `{"total_count":%d,"tree":[%s]}`, len(entries), strings.Join(entries, ","))
			case strings.HasPrefix(path, "raw/factory/") && r.URL.Query().Get("ref") == "c9":
				b, ok := files[strings.TrimPrefix(path, "raw/factory/")]
				if !ok {
					t.Errorf("read of %s", path)
					http.NotFound(w, r)
				}
				w.Write(b)
			default:
				t.Errorf("unexpected GET %s", r.URL)
				http.NotFound(w, r)
			}
			return
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "factory-agent" || p != "bot-pw" {
			t.Errorf("%s %s not as the bot", r.Method, r.URL.Path)
		}
		var n int64
		switch {
		case r.Method == http.MethodPost && path == "issues" && fj.failNext > 0:
			fj.failNext--
			http.Error(w, "down", http.StatusInternalServerError)
		case r.Method == http.MethodPost && fmtScan(path, "issues/%d/comments", &n):
			var in struct{ Body string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.comments = append(fj.comments, fmt.Sprintf("#%d %s", n, in.Body))
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodPatch && fmtScan(path, "issues/%d", &n) && fj.failClose > 0:
			fj.failClose--
			http.Error(w, "down", http.StatusInternalServerError)
		case r.Method == http.MethodPatch && fmtScan(path, "issues/%d", &n):
			fj.closed = append(fj.closed, n)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && path == "issues":
			var in struct{ Title, Body string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.issues = append(fj.issues, in.Title+"\n\n"+in.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d}`, 40+len(fj.issues))
		case r.Method == http.MethodPut && fmtScan(path, "issues/%d/labels", &n):
			var in struct{ Labels []string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.labels[n] = in.Labels
			io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, PublicURL: "https://git.example", BotUser: "factory-agent", BotPassword: "bot-pw"}, fj
}
