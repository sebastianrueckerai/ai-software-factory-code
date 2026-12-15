package acceptance

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// accInfraFile is the code project's file on the configuration
// repository's main.
const accInfraFile = "factory/projects/" + accProjectName + ".yaml"

// accPoolBase is the project file a policy PR wrote, commented, with an
// escalation pool that sets its sessions and leaves its money to the
// policy.
const accPoolBase = "# the code project\nrepository: sf/code\nmerge_rule: human\nbudget:\n  month_eur: 600\n  task_max_eur: 5\n" +
	"escalation:\n  # the pool every extend and fund draws from, which a policy PR writes\n  pool:\n    sessions: 30\n"

// accPoolHead is accPoolBase with the pool's money at EUR 10.
const accPoolHead = accPoolBase + "    eur: 10\n"

// accPoolLanded is accPoolHead after a set of EUR 12: only the pool's
// money moved, the comment and every other key stand.
const accPoolLanded = accPoolBase + "    eur: 12\n"

// proposePool has the human ask and the agent call set_pool with args;
// it answers the proposal's token.
func proposePool(t *testing.T, r *AcceptanceRig, path string, ck *http.Cookie, csrf, args string) string {
	t.Helper()
	r.Reply([]string{fetchCall(1, "set_pool", args)})
	code, body := postChat(t, r, path, ck, url.Values{"message": {"please change the pool"}, "csrf": {csrf}})
	if code != http.StatusOK {
		t.Fatalf("POST the chat = %d:\n%s", code, body)
	}
	return poolToken(t, eventsOf(t, body))
}

// pressPoolRaw presses the proposal's Do it with body as the request's
// whole body; it answers the press's status and body, so a refusal is
// read as the typed outcome the press answered, not as a stream.
func pressPoolRaw(t *testing.T, r *AcceptanceRig, path string, ck *http.Cookie, csrf, token, body string) (int, string) {
	t.Helper()
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path+"/proposals/"+token, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	req.AddCookie(ck)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// landedPress asserts the successful press's stream structurally: the
// tool block of the write that happened before the stream opened, the
// applied line and done — the tool's name, arguments and result whole,
// its duration a number the test never pins to zero.
func landedPress(t *testing.T, what, body, args, words string) {
	t.Helper()
	var kinds []string
	var tool struct {
		Name       string          `json:"name"`
		Arguments  json.RawMessage `json:"arguments"`
		Result     string          `json:"result"`
		DurationMS *int64          `json:"duration_ms"`
	}
	var applied map[string]string
	for _, msg := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		line := strings.Split(msg, "\n")
		if len(line) < 2 || !strings.HasPrefix(line[0], "event: ") {
			t.Fatalf("%s holds a stream block of no event: %q", what, msg)
		}
		data := strings.TrimPrefix(line[1], "data: ")
		switch kind := strings.TrimPrefix(line[0], "event: "); kind {
		case "tool":
			if err := json.Unmarshal([]byte(data), &tool); err != nil {
				t.Fatalf("%s's tool block %q: %v", what, data, err)
			}
		case "applied":
			if err := json.Unmarshal([]byte(data), &applied); err != nil {
				t.Fatalf("%s's applied line %q: %v", what, data, err)
			}
		}
		kinds = append(kinds, strings.TrimPrefix(line[0], "event: "))
	}
	equal(t, what+"'s events", kinds, []string{"tool", "applied", "done"})
	var want, got bytes.Buffer
	if err := json.Compact(&want, []byte(args)); err != nil {
		t.Fatalf("the expected arguments %s: %v", args, err)
	}
	if err := json.Compact(&got, tool.Arguments); err != nil {
		t.Fatalf("the tool block's arguments %s: %v", tool.Arguments, err)
	}
	if tool.Name != "set_pool" || tool.Result != words || tool.DurationMS == nil || *tool.DurationMS < 0 || want.String() != got.String() {
		t.Fatalf("%s's tool block = %s %s %v (arguments %s), want set_pool on %s answering %s",
			what, tool.Name, tool.Result, tool.DurationMS, got.String(), args, words)
	}
	equal(t, what+"'s applied line", applied, map[string]string{"tool": "set_pool", "result": words})
}

// poolWrites answers the writes the fake saw: commits, pull requests and
// merges together.
func poolWrites(r *AcceptanceRig) int {
	return len(r.InfraCommits()) + len(r.InfraPulls()) + len(r.InfraMerges())
}

// accB64 is text as the console posts it in a file change.
func accB64(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

// accDatabase is a database of the test's own on the suite's throwaway
// Postgres, its name prefix and the process's count: created empty and
// dropped at the test's end, so no parallel test and no rerun under
// -count meets its rows.
func accDatabase(t *testing.T, prefix string) string {
	t.Helper()
	return schematest.Scratch(t, fmt.Sprintf("%s_%d", prefix, accDatabases.Add(1)))
}

// accReceiptStore opens the real store on a database of the test's own
// (accDatabase), and a plain database handle on the same DSN, to read
// the seeded records back as anyone can.
func accReceiptStore(t *testing.T, name string) (*factoryd.PGStore, *sql.DB) {
	t.Helper()
	dsn := accDatabase(t, name)
	s, err := factoryd.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return s, db
}

// agentCall has the model call tool with args on the human's next
// message, unconfirmed at this autonomy, and answers the streamed
// events; the model's closing reply follows the call.
func agentCall(t *testing.T, r *AcceptanceRig, path string, ck *http.Cookie, csrf, tool, args, closing string) []string {
	t.Helper()
	r.Reply([]string{fetchCall(1, tool, args)}, []string{Say(closing)})
	code, body := postChat(t, r, path, ck, url.Values{"message": {"the card waits on money"}, "csrf": {csrf}})
	if code != http.StatusOK {
		t.Fatalf("POST the chat = %d:\n%s", code, body)
	}
	return eventsOf(t, body)
}

// lastToolRow answers the last tool row the human's chat stored.
func lastToolRow(t *testing.T, r *AcceptanceRig, login, tool string) factoryd.ChatToolCall {
	t.Helper()
	rows := r.ToolCalls("sf/code", login)
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Name == tool {
			return rows[i]
		}
	}
	t.Fatalf("the chat stored no %s row: %+v", tool, rows)
	return factoryd.ChatToolCall{}
}

func newAccFreezeForgejo(t *testing.T) (*forge.Forgejo, *accFreezeForgejo) {
	t.Helper()
	fj := &accFreezeForgejo{labels: map[int64][]string{}, patches: map[int64]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fj.mu.Lock()
		defer fj.mu.Unlock()
		if u, p, ok := r.BasicAuth(); !ok || u != "factory-agent" || p != "bot-pw" {
			t.Errorf("%s %s not as the bot", r.Method, r.URL.Path)
			http.Error(w, "who", http.StatusUnauthorized)
			return
		}
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/", 6) // repos, owner, name, rest...
		if len(parts) < 3 || parts[0] != "repos" {
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		base := "/api/v1/repos/" + parts[1] + "/" + parts[2]
		rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, base), "/")
		var n int64
		switch {
		case r.Method == http.MethodGet && rest == "issues":
			// the search of open issues: none stranded
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && rest == "issues":
			var in struct{ Title, Body string }
			_ = json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.nextNum++
			num := fj.nextNum
			fj.issues = append(fj.issues, in.Title+"\n\n"+in.Body)
			fj.labels[num] = nil
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d}`, num) // #nosec G104 -- test stub
		case r.Method == http.MethodGet && strings.HasSuffix(rest, "/dependencies"):
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasSuffix(rest, "/comments"):
			out := []map[string]any{}
			for _, c := range fj.comments {
				if body, ok := strings.CutPrefix(c, fmt.Sprintf("#%s ", strings.TrimSuffix(strings.TrimSuffix(rest, "/comments"), "/"))); ok {
					out = append(out, map[string]any{"body": body, "user": map[string]string{"login": "factory-agent"}})
				}
			}
			_ = json.NewEncoder(w).Encode(out) // #nosec G104 -- test stub
		case r.Method == http.MethodPost && strings.HasSuffix(rest, "/comments"):
			var in struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			issue := strings.TrimSuffix(strings.TrimSuffix(rest, "/comments"), "/")
			fj.comments = append(fj.comments, "#"+issue+" "+in.Body)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":1}`) // #nosec G104 -- test stub
		case r.Method == http.MethodPut && strings.HasSuffix(rest, "/labels"):
			var in struct{ Labels []string }
			_ = json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fmt.Sscanf(rest, "issues/%d/labels", &n)
			fj.labels[n] = in.Labels
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPatch && rest != "":
			var in struct{ State string }
			_ = json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fmt.Sscanf(rest, "issues/%d", &n)
			fj.patches[n] = in.State
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`) // #nosec G104 -- test stub
		case r.Method == http.MethodGet && rest != "":
			fmt.Sscanf(rest, "issues/%d", &n)
			state := "open"
			if fj.patches[n] == "closed" {
				state = "closed"
			}
			fmt.Fprintf(w, `{"state":%q}`, state)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return &forge.Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}, fj
}

// plFreezeCard reads the class's freeze card off the store, the waiting
// one first; ok is false while none stands.
func plFreezeCard(ctx context.Context, t *testing.T, s *factoryd.PGStore) (kernel.Task, bool) {
	t.Helper()
	for _, status := range []string{"waiting-human", "done"} {
		cards, err := s.ListTasksByStatus(ctx, status)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cards {
			if c.Source == kernel.SourceFreezeCard {
				return c, true
			}
		}
	}
	return kernel.Task{}, false
}

// plFreezeCards counts the store's freeze-card rows.
func plFreezeCards(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM tasks WHERE source = $1`, kernel.SourceFreezeCard).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// plFrozenVersion is the park rig's version as the gateway loads it, the
// provider named: the coder class runs on zai, whose words read
// Asia/Singapore, and its briefs and check-ins call small, the alias the
// gateway prices.
func plFrozenVersion(r *parkRig) policy.Tree {
	tree := r.version.Tree
	doc := tree.Document
	doc.Classes = maps.Clone(doc.Classes)
	coder := doc.Classes[policy.ClassCoder]
	coder.Models, coder.SupervisorModel, coder.CheckinModel, coder.Provider = []string{"small"}, "small", "small", "zai"
	doc.Classes[policy.ClassCoder] = coder
	doc.ProviderLimits = map[string]policy.ProviderLimit{"zai": {TZ: "Asia/Singapore"}}
	doc.Prices.MaxOutputTokens = map[string]int{"small": 32768}
	doc.Version = 1
	doc.Risk = policy.Risk{Classes: []policy.RiskClass{{Name: "normal", Outcome: policy.OutcomeRequiresApproval}}, Default: "normal"}
	doc.EnvelopeDefault = policy.Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23"}, MaxCount: 2, MaxLeaseHours: 4}
	tree.Document = doc
	return tree
}

// accFreezeForgejo is the fake Forgejo of the freeze-card proofs: issues
// created, commented, labelled, opened and closed, every call counted —
// the watcher's whole human surface, read back through its slices.
type accFreezeForgejo struct {
	mu       sync.Mutex
	issues   []string // title\n\nbody, in filing order
	comments []string // "#n body"
	labels   map[int64][]string
	patches  map[int64]string // issue -> the state the last patch asked
	nextNum  int64
}

// poolToken answers the set_pool proposal the turn's stream carries.
func poolToken(t *testing.T, events []string) string {
	t.Helper()
	for _, e := range events {
		if !strings.HasPrefix(e, "proposal ") {
			continue
		}
		var p struct {
			ID   string `json:"id"`
			Tool string `json:"tool"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(e, "proposal ")), &p); err != nil {
			t.Fatalf("the proposal event %q: %v", e, err)
		}
		if p.Tool == "set_pool" {
			return p.ID
		}
	}
	t.Fatalf("the stream holds no set_pool proposal:\n%v", events)
	return ""
}

// accDatabases counts the databases this process made.
var accDatabases atomic.Int64

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s =\n%#v\nwant\n%#v", what, got, want)
	}
}
