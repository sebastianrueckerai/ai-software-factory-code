package console

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// labPull is the factory pull request of the lab's and the gallery's
// cards, and labPullHead its head, which the card's Merge it names.
const labPull, labPullHead = "/api/v1/repos/sf/code/pulls/14", "5b2e7d1c4a9f8e3b6d0c2a1f4e7b9d8c3a5f6e21"

// TestLab serves the console on a real port over the rig's fakes, seeded
// as one of labScenes, for scripts/console-lab. GET /lab/scenario/{name}
// seeds another scenario in place and names the running card the drawer
// shots open in X-Lab-Drawer; GET /lab/scenarios names them all. It ends
// once $CONSOLE_LAB_DIR/stop exists, or after an hour.
func TestLab(t *testing.T) {
	if os.Getenv("CONSOLE_LAB") != "1" {
		t.Skip("the screenshot lab runs with CONSOLE_LAB=1")
	}
	dir := cmp.Or(os.Getenv("CONSOLE_LAB_DIR"), "/tmp/claude-1000/console-lab")
	addr := cmp.Or(os.Getenv("CONSOLE_LAB_ADDR"), "127.0.0.1:8090")
	scenario := cmp.Or(os.Getenv("CONSOLE_LAB_SCENARIO"), "busy")
	// a writer's board redraws at a heartbeat, so a seed shows within a second
	was := heartbeat
	heartbeat = time.Second
	t.Cleanup(func() { heartbeat = was })

	r := newRig(t)
	r.c.cfg.Timelines = lockedObjects{r.objects}
	// the factory pull request's card reads the head its Merge it pins
	r.fg.setPullHead(labPull, labPullHead)
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		labObjects.RLock()
		files, ok := labFiles[req.URL.Path]
		labObjects.RUnlock()
		if !ok {
			r.fg.serve(w, req)
			return
		}
		if req.URL.Query().Get("page") != "1" {
			files = "[]"
		}
		io.WriteString(w, files)
	}))
	t.Cleanup(forgejo.Close)
	// the project's documents (roadmap 277): sf/docs over the lab's Forgejo,
	// the roadmap and the two plans it names; the writer token is minted,
	// as the factory mints its tokens, never a literal
	docsFake, docs := docsOver(t, forgejo.URL, labDocs)
	docsToken, _ := factoryd.NewReadToken()
	r.c.cfg.ForgejoURL, r.c.cfg.DocsToken = docs.URL, docsToken
	// the configuration tree, so the level control's write lands (C32)
	r.infra = withInfra(t, r)
	r.infra.files = map[string]string{"factory/projects/" + labCodeProject.Name + ".yaml": "repository: sf/code\nmerge_rule: human\n"}
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs", Confirm: []string{}}
	r.gateway = &chatGateway{t: t, lenient: true}
	model := httptest.NewServer(r.gateway)
	t.Cleanup(model.Close)
	r.c.cfg.Operator = &factoryd.OperatorModel{GatewayURL: model.URL, Token: "lab"}
	r.c.cfg.Steer = func(context.Context, string, string, string) error { return nil }
	// a decision stands as the approver's row of its criterion's kind on
	// the plan's integration card
	r.c.cfg.DecideCriterion = func(ctx context.Context, id, cid, verdict, by, reason string) error {
		_, p, _, err := r.c.planTable(ctx, id, 0)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(p.Criteria, func(c factoryd.PlanCriterion) bool { return c.ID == cid })
		if i < 0 {
			return factoryd.ErrNoCriterion
		}
		r.tasks.mu.Lock()
		defer r.tasks.mu.Unlock()
		for _, t := range r.tasks.tasks {
			if t.Parent == id && t.PlanKey == "integration" {
				r.tasks.criteria[t.ID] = append(r.tasks.criteria[t.ID], factoryd.CriterionVerdict{Criterion: cid, Verdict: verdict,
					Evidence: reason, Kind: p.Criteria[i].Kind, Source: factoryd.CriteriaSourceApprover, DecidedBy: by})
				return nil
			}
		}
		return factoryd.ErrNotFound
	}
	r.c.cfg.Kustomization = func(_ context.Context, namespace, _ string) (factoryd.FluxState, error) {
		if namespace == "demo-prod" {
			return factoryd.FluxState{Ready: "False",
				Message: "kustomization path not found: stat /tmp/kustomization-103304189/deploy/prod: no such file or directory"}, nil
		}
		return factoryd.FluxState{Ready: "True", Message: "Applied revision: deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456",
			Applied: "deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456"}, nil
	}
	// the messenger panel (roadmap 145): telegram connected, discord offered,
	// two levels the writer set and one left to its derived default
	r.c.cfg.Messengers = &Messengers{
		Store: &fakeMessengerStore{
			links:  []factoryd.MessengerLink{{Venue: factoryd.VenueTelegram, Address: "@sebastian", VenueUser: "42"}},
			levels: map[string]string{"demo-app/demo-app": factoryd.LevelAll, "sf/infra": factoryd.LevelOff},
		},
		TelegramName: "factorybot",
		Discord:      &DiscordConnect{AuthorizeURL: func(string) string { return "https://discord.example/oauth" }},
	}
	// the panel's and the tokens' POST routes mount in New, by the config
	c, err := New(r.c.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	r.ledger.briefs = map[string]string{labBump.Brief: labBumpBrief}
	ck, _ := r.loggedIn(t)

	var mu sync.RWMutex
	if _, err := r.labSeed(scenario); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	// the editor's slow save (the 2026-10-15 plan, item 7): commits take
	// ~1.8 s, so the saving… state and a second save queued behind it show;
	// ?on=0 sets the save quick again
	mux.HandleFunc("POST /lab/docs-slow", func(w http.ResponseWriter, req *http.Request) {
		slow := 1800 * time.Millisecond
		if req.URL.Query().Get("on") == "0" {
			slow = 0
		}
		docsFake.mu.Lock()
		docsFake.slow = slow
		docsFake.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// the model's slow answers: each call answers after ?ms, so a turn of
	// several tool calls runs long enough to write into; ?ms=0 sets it quick
	mux.HandleFunc("POST /lab/model-slow", func(w http.ResponseWriter, req *http.Request) {
		ms, _ := strconv.Atoi(req.URL.Query().Get("ms"))
		r.gateway.mu.Lock()
		r.gateway.slow = time.Duration(ms) * time.Millisecond
		r.gateway.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// the model's paced stream (the thinking-fold plan): each line of an
	// answer arrives ?ms apart, so a turn reasoning in the open can be
	// photographed mid-stream; ?ms=0 sets it unpaced
	mux.HandleFunc("POST /lab/model-line-slow", func(w http.ResponseWriter, req *http.Request) {
		ms, _ := strconv.Atoi(req.URL.Query().Get("ms"))
		r.gateway.mu.Lock()
		r.gateway.lineSlow = time.Duration(ms) * time.Millisecond
		r.gateway.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// an outside change of a document (items 5+6): master moves as if
	// committed by ?by at 14:08 — ?line names the line it changes, from
	// 1, else the file's last said one; ?text replaces that line, else it
	// appends to it — and the project's stream carries the doc_written
	// row the webhook intake raises for it, via webhook
	mux.HandleFunc("POST /lab/docs-change", func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		path := cmp.Or(q.Get("path"), "docs/roadmap.md")
		docsFake.mu.Lock()
		text, ok := docsFake.files[path]
		docsFake.mu.Unlock()
		if !ok {
			http.Error(w, "no such document: "+path, http.StatusNotFound)
			return
		}
		lines := strings.Split(text, "\n")
		n, _ := strconv.Atoi(cmp.Or(q.Get("line"), "0"))
		if n < 1 || n > len(lines) {
			for n = len(lines); n > 0 && strings.TrimSpace(lines[n-1]) == ""; n-- {
			}
		}
		if n < 1 {
			n = 1
		}
		lines[n-1] = cmp.Or(q.Get("text"), lines[n-1]+" Changed outside the console.")
		docsFake.outside(path, strings.Join(lines, "\n"), cmp.Or(q.Get("by"), "Sebastian"), "2026-10-15T14:08:00Z")
		docsFake.mu.Lock()
		head := versionSHA(docsFake.version)
		docsFake.mu.Unlock()
		r.events.Record(req.Context(), factoryd.Event{Repository: "sf/code", Kind: factoryd.EventDocWritten,
			Actor: cmp.Or(q.Get("by"), "Sebastian"), Via: factoryd.ViaWebhook,
			Detail: map[string]any{"path": path, "commit": head}})
		w.WriteHeader(http.StatusNoContent)
	})
	// the roll's gap: the router answers 503 to the event stream while the
	// console's pod stands between its old and its new one, which closes
	// the browser's EventSource for good. ?n arms n such answers, the state
	// a board sits in until it reopens its stream itself.
	var streamFails struct {
		sync.Mutex
		n int
	}
	mux.HandleFunc("POST /lab/stream-fail", func(w http.ResponseWriter, req *http.Request) {
		n, _ := strconv.Atoi(cmp.Or(req.URL.Query().Get("n"), "1"))
		streamFails.Lock()
		streamFails.n = n
		streamFails.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// a refused press (the card-room plan): Act refuses its next call with
	// ?text, as it refuses a press whose room changed, so the refusal
	// takes the console's own error path to the page
	mux.HandleFunc("POST /lab/act-refuse", func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		r.actErrs = map[int]error{len(r.acted) + 1: factoryd.ErrActRefused(req.URL.Query().Get("text"))}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /lab/scenario/{name}", func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		drawer, err := r.labSeed(req.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("X-Lab-Drawer", drawer)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /lab/scenarios", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(slices.Sorted(maps.Keys(labScenes)))
	})
	mux.HandleFunc("POST /lab/scene", func(w http.ResponseWriter, req *http.Request) {
		dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20))
		dec.DisallowUnknownFields()
		var j labSceneJSON
		if err := dec.Decode(&j); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if err := j.check(time.Now()); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("X-Lab-Drawer", r.seedScene(j.scene()))
		w.WriteHeader(http.StatusNoContent)
	})
	// the gallery: every entry's small card beside its opened card, each
	// entry seated on a rig of its own, rendered on the first read
	var gallery struct {
		sync.Mutex
		faces []galleryFace
	}
	mux.HandleFunc("GET /lab/gallery", func(w http.ResponseWriter, req *http.Request) {
		gallery.Lock()
		defer gallery.Unlock()
		if gallery.faces == nil {
			t.Run("gallery", func(t *testing.T) { gallery.faces = galleryPage(t) })
		}
		r.c.render(w, "gallery", gallery.faces)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		// the event stream stays open as long as its page; a seed must not wait for it
		if !strings.HasSuffix(req.URL.Path, "/events/stream") {
			mu.RLock()
			defer mu.RUnlock()
		} else {
			streamFails.Lock()
			fail := streamFails.n > 0
			if fail {
				streamFails.n--
			}
			streamFails.Unlock()
			if fail {
				http.Error(w, "no ready backends", http.StatusServiceUnavailable)
				return
			}
		}
		r.c.ServeHTTP(w, req)
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	stop := filepath.Join(dir, "stop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(stop)
	if err := os.WriteFile(filepath.Join(dir, "cookie.txt"), []byte(ck.Name+"="+ck.Value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("console lab: http://%s/ shows scenario %s; touch %s to stop\n", addr, scenario, stop)
	for end := time.Now().Add(time.Hour); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if _, err := os.Stat(stop); err == nil {
			return
		}
	}
}

// labScene is one moment of the code project, everything the fakes answer.
// drawer is the running card the drawer shots open, "" for none.
// labObjects serialises a seed's writes to the rig's objects against the
// reads of a stream, which re-renders the board while a scenario loads.
var labObjects sync.RWMutex

// lockedObjects is the rig's objects under labObjects.
type lockedObjects struct{ m fakeObjects }

func (o lockedObjects) Get(ctx context.Context, k string) ([]byte, error) {
	labObjects.RLock()
	defer labObjects.RUnlock()
	return o.m.Get(ctx, k)
}

func (o lockedObjects) Put(ctx context.Context, k string, b []byte) error {
	labObjects.Lock()
	defer labObjects.Unlock()
	return o.m.Put(ctx, k, b)
}

func (o lockedObjects) Delete(ctx context.Context, k string) error {
	labObjects.Lock()
	defer labObjects.Unlock()
	return o.m.Delete(ctx, k)
}

// labProject names the project a scene shows, its repository and the
// member who views it.
type labProject struct{ Name, Repository, Login string }

type labScene struct {
	project labProject
	// projects, config, monthCap and prFiles replace the Go-coded scenes'
	// project rows, ai-software-factory-code's configuration, its month cap
	// and the lab's pull request files
	projects []factoryd.Project
	config   *policy.ProjectConfig
	monthCap float64
	prFiles  map[string]string
	// remote is the mirror's remote, "" for the code project's
	remote string
	tasks  []factoryd.BoardTask
	// chain are the chain rows the scene's pull requests carry
	chain     map[string]factoryd.ChainFacts
	deps      map[string][]string
	plans     map[string][]factoryd.PlanRevision
	questions map[string][]factoryd.PlanQuestion
	// criteria are the criteria verdict rows by task
	criteria  map[string][]factoryd.CriterionVerdict
	approvals []factoryd.ApprovalRequest
	// briefs are the texts each card's sessions got, by task id
	briefs    map[string][]factoryd.SessionBrief
	objects   map[string]string
	events    []factoryd.Event
	chat      []factoryd.ChatMessage
	proposals []factoryd.ChatProposal
	// replies are the model's scripted answers, one per chat turn
	replies []labReply
	// usedProposals are the scene's proposals the member already pressed,
	// their do- row among the chat's
	usedProposals []factoryd.ChatProposal
	// attachments are the conversation's image rows, their bytes in objects
	attachments      []factoryd.ChatAttachment
	spend, chatSpend float64
	// today is the factory's enforced spend this UTC day, holds included,
	// 0 for the ledger's own day; dayHit says the gateway refused a call
	// at the day cap
	today  float64
	dayHit bool
	// dayReset is a human's reset of the day's count in force, nil for
	// none; backstop is LiteLLM's own budget, nil for one never read
	dayReset  *policy.CapReset
	backstop  *factoryd.Backstop
	github    string
	alerts    []factoryd.Alert
	resources []cloudres.Resource
	drawer    string

	// premiumCap is budget.premium_month_eur, 0 for none, premium the
	// premium count and premiumReset its reset in force, nil for none
	premiumCap, premium float64
	premiumReset        *policy.CapReset

	// autonomy is the project's autonomy level for the scene (roadmap
	// 239); empty: manual.
	autonomy string
	// seen are the member's seen markers by thread, the rows up to which
	// they read it; working the threads with a turn in flight
	seen    map[int64]int64
	working []int64
	// summaries are the compacted threads' summaries by thread
	summaries map[int64]factoryd.ThreadSummary
	// inbox is the member's inbox thread, 0 for one the list makes; open
	// the thread the chat opens, 0 for the last message's
	inbox, open int64
	// archived are the member's archived threads
	archived []int64
	// routines are the code project's routines as its board shows them
	// at the design round's time routinesAt, which now stands for, and
	// runs their runs by routine, newest first (C16)
	routines   []factoryd.RoutineView
	runs       map[string][]factoryd.RoutineRun
	routinesAt time.Time
	// metrics is the figures the project's metrics page answers (round
	// 13, C30); zero: every figure absent
	metrics factoryd.MetricsReport
	// costs is the costs page's ledger; nil gets labCosts of spend
	costs *policy.Costs
	// chatTokens are the human's chat tokens on the Notifications page
	chatTokens []factoryd.ChatToken
	// cases are the cases at the human by card, and steps theirs by case id
	cases map[string][]factoryd.Case
	steps map[int64][]factoryd.CaseStep
	asks  map[int64]factoryd.CaseAsk
	// room are the room facts factoryd reads for a card (RoomFacts), by
	// card, where its live ask's facts do not stand for them
	room map[string]factoryd.CaseFacts
}

var labScenes = map[string]func(now time.Time) labScene{"busy": busyScene, "idle": idleScene, "fire": fireScene, "quiet": quietScene,
	"assisted": assistedScene, "threads": threadsScene, "compacted": compactedScene, "poke": pokeScene, "escalation": escalationScene,
	"history": historyScene, "wake": wakeScene, "stopped": stoppedScene, "thinking": thinkingScene, "metrics": metricsScene, "tokens": tokensScene, "criteria": criteriaScene,
	"human": humanScene, "document": documentScene, "cases": casesScene, "planslots": planSlotsScene,
	"closed-asks": closedAsksScene, "room-ahead": roomAheadScene, "room-money": roomMoneyScene, "room-chat": roomChatScene}

// threadsScene is the busy board with sebastian's four threads: the open
// one on the session store, a planning thread with a turn in flight, a
// costs thread whose answer Sebastian has not read, and yesterday's export
// thread (roadmap 239's second thread and unread badge).
func threadsScene(now time.Time) labScene {
	s := busyScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.chat = []factoryd.ChatMessage{
		{Conversation: 1, Role: "user", Content: "Export the project to GitHub in pull request mode.", At: ago(26 * time.Hour)},
		{Conversation: 1, Role: "assistant", Content: "The export runs in pull request mode once the mirror is set.", At: ago(26*time.Hour - time.Minute)},
		{Conversation: 2, Role: "user", Content: "Give the costs page a from and a to date.", At: ago(50 * time.Minute)},
		{Conversation: 2, Role: "assistant", Content: "Filed the costs card with the acceptance criteria from your words; it waits on the ledger read.", At: ago(41 * time.Minute)},
		{Conversation: 3, Role: "user", Content: "Plan the members page: who is on the project, their roles, invite by Forgejo login.", At: ago(9 * time.Minute)},
		{Conversation: 4, Role: "user", Content: "Why is the session store card waiting?", At: ago(6 * time.Minute)},
		{Conversation: 4, Role: "assistant", Content: "It asked which store the session table should use: the plan named Postgres, the brief allows SQLite for a single replica.", At: ago(6*time.Minute - 20*time.Second)},
	}
	s.proposals = nil
	s.seen = map[int64]int64{1: 2, 2: 3, 3: 5, 4: 7}
	s.working = []int64{3}
	return s
}

// pokeScene is the threads scene with the inbox: the question on #603
// and the merge of #612 read, and the factory's poke on #600's end
// arriving while the session store thread is open, so the inbox row and
// the tab title carry its badge; yesterday's export thread is archived
// (roadmap 239, C14).
func pokeScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.inbox, s.open = 5, 4
	s.chat = append(s.chat,
		s.poke(603, ago(28*time.Minute), factoryd.Event{Kind: factoryd.EventQuestionAsked, Detail: map[string]any{
			"question": "Which store keeps the nightly board snapshots?", "choices": []any{"Postgres", "SQLite", "Ask the author"}}}),
		factoryd.ChatMessage{Conversation: 5, Role: "user", Content: "Postgres", At: ago(20 * time.Minute)},
		factoryd.ChatMessage{Conversation: 5, Role: "assistant", Kind: factoryd.MessagePoke, TaskID: labID(603), At: ago(20 * time.Minute),
			Content: "Answered #603 with “Postgres”; the card goes on."},
		s.poke(606, ago(12*time.Minute), factoryd.Event{Kind: factoryd.EventQuestionAsked, Detail: s.mergeFaceRow(606, map[string]any{"approval": float64(1), "pr": float64(612), "class": "high"})}),
		s.poke(600, ago(time.Minute), factoryd.Event{Kind: factoryd.EventTaskEnded, Detail: map[string]any{"state": "done"}}))
	s.seen[5] = int64(len(s.chat) - 1)
	s.archived = []int64{1}
	return s
}

// poke is the inbox row of the factory's poke e on the scene's card of
// issue n at at, as the Poker writes it.
func (s labScene) poke(n int64, at time.Time, e factoryd.Event) factoryd.ChatMessage {
	i := slices.IndexFunc(s.tasks, func(t factoryd.BoardTask) bool { return t.IssueNumber == n })
	if i < 0 {
		panic(fmt.Sprintf("lab: no card #%d", n))
	}
	t := s.tasks[i].Task
	e.TaskID, e.Repository = t.ID, t.Repository
	m, ok := factoryd.PokeOf(e, t, factoryd.Task{})
	if !ok {
		panic(fmt.Sprintf("lab: no poke of %s on #%d", e.Kind, n))
	}
	m.Conversation, m.At = 5, at
	return m
}

// mergeFaceRow is the ask row the face of a merge case on the scene's card
// of issue n writes as it reaches the human, facts its request's.
func (s labScene) mergeFaceRow(n int64, facts map[string]any) map[string]any {
	i := slices.IndexFunc(s.tasks, func(t factoryd.BoardTask) bool { return t.IssueNumber == n })
	if i < 0 {
		panic(fmt.Sprintf("lab: no card #%d", n))
	}
	t := s.tasks[i].Task
	same := func(s string) string { return s }
	c := factoryd.Case{TaskID: t.ID, Repository: t.Repository, Kind: factoryd.CaseMergeApproval, Status: factoryd.CaseAtHuman, Facts: facts}
	face := factoryd.FaceRow(c, t, factoryd.FactsOf(c), "", nil, same, same)
	ask, _ := face["ask"].(string)
	b, err := json.Marshal(factoryd.AskRow(c, t, "", ask, 0, face, nil, nil, same))
	var row map[string]any
	if err == nil {
		err = json.Unmarshal(b, &row)
	}
	if err != nil {
		panic(fmt.Sprintf("lab: the merge face of #%d: %v", n, err))
	}
	return row
}

// escalationScene is the busy board at autonomy autonomous with the
// inbox, which the human opens by its row: the agent's own start with
// its decider line, then the question on #603 as the inbox's escalation,
// its choices once in the answer row between the log and the box
// (roadmap 239, C14). A later ask, already settled by the human's press,
// sits over the escalation: the row must still offer the escalation, not
// fall silent on it. #597 failed a minute ago, its poke the one unread
// row, its "Try the failed card again" and "Not now" a press whose turn
// the agent answers.
func escalationScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.autonomy, s.inbox, s.open = policy.AutonomyAutonomous, 5, 4
	failed := slices.IndexFunc(s.tasks, func(t factoryd.BoardTask) bool { return t.IssueNumber == 597 })
	end := ago(time.Minute)
	s.tasks[failed].FinishedAt = &end
	s.chat = append(s.chat,
		factoryd.ChatMessage{Conversation: 5, Role: "assistant", Kind: factoryd.MessagePoke, TaskID: labID(617), At: ago(40 * time.Minute),
			Content: `Started #617 "Chat form: center the Send button next to the two-row textarea".`, Decider: "autonomous level · started by the agent"},
		s.poke(603, ago(28*time.Minute), factoryd.Event{Kind: factoryd.EventQuestionAsked, Detail: map[string]any{
			"question": "Which store keeps the nightly board snapshots?", "why": "Postgres shares the factory's backups, and SQLite keeps them beside the export and off the cluster.",
			"choices": []any{"Postgres", "SQLite", "Ask the author"}}}),
		factoryd.ChatMessage{Conversation: 5, Role: "assistant", Kind: factoryd.MessageAsk, At: ago(20 * time.Minute),
			Content: "One snapshot a night, or one an hour?", Choices: []string{"One a night", "One an hour"}},
		factoryd.ChatMessage{Conversation: 5, Role: "user", Content: "One a night", At: ago(18 * time.Minute)},
		s.poke(597, end, factoryd.Event{Kind: factoryd.EventTaskEnded, Detail: map[string]any{"state": "failed", "reason": "the session spent its 2.00 EUR budget before the checks passed"}}))
	s.seen[5] = int64(len(s.chat) - 1)
	s.replies = []labReply{{{Say: "#597 stays failed: nothing retries it, and its card keeps the reason."}}}
	return s
}

// wakeScene is the threads scene at autonomous with one wake turn in the
// inbox, which the human opens by its row (the main agent concept): the
// factory woke the agent on #603's ask; the turn's rows are one row that
// folds to one line, what the turn means for the human and the card it
// looked at, and opens on a click.
func wakeScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.autonomy, s.inbox, s.open = policy.AutonomyAutonomous, 5, 4
	s.chat = append(s.chat,
		factoryd.ChatMessage{Conversation: 5, Role: "user", BirthKind: "wake_ask", At: ago(15 * time.Minute),
			Content: "Wake: 1 ask waits for a human: #603.\n#603: Which store keeps the nightly board snapshots?", Cards: []string{labID(603)}},
		factoryd.ChatMessage{Conversation: 5, Role: "assistant", At: ago(15*time.Minute - 30*time.Second), ToolCalls: []factoryd.ChatToolCall{{
			ID: "call_w", Name: "card", Arguments: `{"task_id":"#603"}`,
			Result: "#603 asks which store keeps the nightly board snapshots; the plan names Postgres."}}},
		factoryd.ChatMessage{Conversation: 5, Role: "assistant", At: ago(15*time.Minute - 45*time.Second),
			Content: "Both stores hold the snapshots: the plan names Postgres, the brief allows SQLite for one replica. The night read is small; either keeps it."})
	s.seen[5] = int64(len(s.chat))
	return s
}

// documentScene is the threads scene with the open thread's latest answer
// naming the build plan and the next turn scripted to show it (roadmap
// 280): the answer's path renders as the link that opens the plan, and
// the turn's show_doc opens it in the document view.
func documentScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.chat = append(slices.Clone(s.chat),
		factoryd.ChatMessage{Conversation: 4, Role: "user", Content: "Show me the backlog plan.", At: ago(4 * time.Minute)},
		factoryd.ChatMessage{Conversation: 4, Role: "assistant", At: ago(4*time.Minute - 30*time.Second),
			Content: "The backlog plan is docs/plans/2026-09-24-build-plan.md."},
	)
	s.open, s.seen[4] = 4, int64(len(s.chat))
	s.replies = []labReply{
		{{Call: [][2]string{{ToolSchemaName, `{"name":"show_doc"}`}, {"show_doc", `{"path":"docs/plans/2026-09-24-build-plan.md"}`}}}},
		{{Say: "The build plan is open in your document view."}},
	}
	return s
}

// compactedScene is the threads scene with the open thread compacted: its
// first turns fold behind one line, the summary turn and the last two
// turns follow (roadmap 239, C14).
func compactedScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	earlier := []factoryd.ChatMessage{
		{Conversation: 4, Role: "user", Content: "Which cards wait on the session store?", At: ago(40 * time.Minute)},
		{Conversation: 4, Role: "assistant", Content: "Two: the login redirect (#8) and the remember-me box (#11).", At: ago(40*time.Minute - 15*time.Second)},
		{Conversation: 4, Role: "user", Content: "Hold #11 until the store is settled.", At: ago(38 * time.Minute)},
		{Conversation: 4, Role: "assistant", Content: "#11 waits until the store is settled.", At: ago(38*time.Minute - 10*time.Second)},
	}
	s.chat = append(slices.Clone(s.chat[:5]), append(earlier, s.chat[5:]...)...)
	s.summaries = map[int64]factoryd.ThreadSummary{4: {Text: "Sebastian asked which cards wait on the session store: the login redirect (#8) and the remember-me box (#11). #11 waits until the store is settled.", Upto: 9}}
	s.seen[4] = 11
	return s
}

// stoppedScene is the threads scene with the planning thread's turn
// stopped: the partial answer stays, cut mid-sentence under the grey
// stopped mark, the factory's stop row names the member, and no turn
// runs (the 2026-10-31 stop plan).
func stoppedScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.chat = append(slices.Clone(s.chat),
		factoryd.ChatMessage{Conversation: 3, Role: "assistant", Cut: true,
			Content: "The members page lists who is on the project: their logins, roles and", At: ago(8 * time.Minute)},
		factoryd.ChatMessage{Conversation: 3, Role: "assistant", Kind: factoryd.MessageStop,
			Content: "Stopped by sebastian.", At: ago(8*time.Minute - 2*time.Second)},
	)
	s.working, s.open, s.seen[3] = nil, 3, 9
	return s
}

// thinkingScene is the threads scene with the model's next answer
// scripted to reason in the open (the thinking-fold plan): reasoning
// chunks pace the stream, so the lab can photograph the fold mid-turn.
func thinkingScene(now time.Time) labScene {
	s := threadsScene(now)
	s.replies = []labReply{{
		{Think: "The member asks what is open. The board has two cards in flight. "},
		{Think: "One waits on the human; the build of the other still runs. "},
		{Say: "Two cards are open. "},
		{Think: "Keep it short. "},
		{Say: "The rest waits on you."},
	}}
	return s
}

// tokensScene is the threads scene with sebastian's two chat tokens,
// claude-laptop used four minutes ago and nightly-ci never, and the
// laptop's thread open: claude-laptop asks twice, then sebastian answers
// from the browser, so a token's rows stand beside a browser row.
func tokensScene(now time.Time) labScene {
	s := threadsScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s.chat = append(slices.Clone(s.chat),
		factoryd.ChatMessage{Conversation: 6, Role: "user", Token: "claude-laptop", At: ago(12 * time.Minute),
			Content: "What does #606 still wait on?"},
		factoryd.ChatMessage{Conversation: 6, Role: "assistant", Token: "claude-laptop", At: ago(12*time.Minute - 20*time.Second),
			Content: "One check: the e2e job fails on the drawer test since #612 moved the textarea to two rows."},
		factoryd.ChatMessage{Conversation: 6, Role: "user", Token: "claude-laptop", At: ago(5 * time.Minute),
			Content: "Which line of the test fails?"},
		factoryd.ChatMessage{Conversation: 6, Role: "assistant", Token: "claude-laptop", At: ago(5*time.Minute - 15*time.Second),
			Content: "drawer.spec.ts:88 expects Send centred on the textarea. It sits 4 px low at 1440."},
		factoryd.ChatMessage{Conversation: 6, Role: "user", At: ago(2 * time.Minute),
			Content: "Leave #606 to its session. I look at it after lunch."},
		factoryd.ChatMessage{Conversation: 6, Role: "assistant", At: ago(2*time.Minute - 10*time.Second),
			Content: "#606 stays with its session until you look."})
	s.open, s.seen[6] = 6, int64(len(s.chat))
	created := ago(3 * 24 * time.Hour)
	s.chatTokens = []factoryd.ChatToken{
		{ID: 1, Login: "sebastian", Repository: "sf/code", Name: "claude-laptop", Conversation: 6, Created: created,
			Expires: created.AddDate(0, 0, 30), LastUsed: ago(4 * time.Minute)},
		{ID: 2, Login: "sebastian", Repository: "sf/code", Name: "nightly-ci", Created: ago(26 * time.Hour),
			Expires: ago(26*time.Hour).AddDate(0, 0, 7)},
	}
	return s
}

// assistedScene is the factory's own code at autonomy assisted: the
// agent filed the login card itself (its applied filing in the chat, the
// event naming it the decider, the inbox's poke with its decider line),
// one card works, two queued cards wait, and the board head's selector
// shows the level.
func assistedScene(now time.Time) labScene {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	running := factoryd.BoardTask{Task: factoryd.Task{ID: "t-a1", Kind: "agent", Status: "running", Gate: factoryd.GateSession, Track: policy.TrackDirect,
		Process: "spec", Repository: "sf/code", IssueNumber: 7, Size: "small", BudgetEUR: 2, SpentEUR: 0.31, CreatedAt: ago(40 * time.Minute),
		Objective: "Speed up the find box.\n\nAcceptance:\n- The find answers in under 100 ms\n"}}
	moved := factoryd.BoardTask{Task: factoryd.Task{ID: "t-a2", Kind: "agent", Status: "queued", Track: policy.TrackDirect,
		Process: "spec", Repository: "sf/code", IssueNumber: 8, Size: "small", BudgetEUR: 2, CreatedAt: ago(30 * time.Minute),
		Objective: "Fix the login redirect.\n\nAcceptance:\n- A signed-in human lands on the board\n"}}
	waiting := factoryd.BoardTask{Task: factoryd.Task{ID: "t-a3", Kind: "agent", Status: "queued", Track: policy.TrackDirect,
		Process: "spec", Repository: "sf/code", IssueNumber: 9, Size: "small", CreatedAt: ago(2 * time.Hour),
		Objective: "Trim the roll notes.\n\nAcceptance:\n- The roll comment fits on one line\n"}}
	msgs := []factoryd.ChatMessage{
		{Role: "user", Content: "File the login redirect fix; it is small.", At: ago(9 * time.Minute)},
		{Role: "assistant", At: ago(9*time.Minute - 5*time.Second), ToolCalls: []factoryd.ChatToolCall{{
			ID: "call_1", Name: "new_card", Arguments: `{"title":"Fix the login redirect","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","acceptance":["A signed-in human lands on the board"],"track":"direct","track_reason":"a small, clear fix","size":"small"}`,
			ReadAt: ago(9*time.Minute - 5*time.Second), Result: "Filed sf/code#8 on track direct."}}},
		{Role: "assistant", At: ago(9*time.Minute - 3*time.Second), Content: "#8 is queued for a work slot; #7 runs its session. The ready check passed: criteria, size, budget and room."},
		{Conversation: 2, Role: "assistant", Kind: factoryd.MessagePoke, TaskID: "t-a2", At: ago(9*time.Minute - 4*time.Second),
			Content: `Started #8 "Fix the login redirect".`, Decider: "assisted level · started by the agent"},
	}
	events := []factoryd.Event{
		{Kind: factoryd.EventCardFiled, TaskID: "t-a2", IssueNumber: 8, Actor: "sebastian", Via: factoryd.ViaChat, At: ago(9 * time.Minute),
			Detail: map[string]any{"track": "direct", "reason": "a small, clear fix", "title": "Fix the login redirect", "autonomy": "assisted", "merge_rule": "human", "decider": "agent",
				"chat_task": factoryd.ChatTaskID("ai-software-factory-code", now)}},
	}
	return labScene{autonomy: policy.AutonomyAssisted, tasks: []factoryd.BoardTask{running, moved, waiting}, inbox: 2, open: 1,
		chat: msgs, events: events, spend: 1.2, chatSpend: 0.18, drawer: "t-a1"}
}

// labDocs are the code project's documents in the lab's sf/docs: the
// roadmap with its rounds and the plans they name, linked the way the
// repository links them (roadmap 277).
var labDocs = map[string]string{
	"docs/roadmap.md": "# The roadmap\n\n" +
		"The factory builds itself in rounds; a round ends with its cards merged and its live check run.\n\n" +
		"## The rounds\n\n" +
		"- **5. The documents in the screen.** Sources: docs/plans/2026-10-15-documents-in-the-screen.md. Where it stands: in progress.\n" +
		"- **4. The chat beside the board.** Sources: docs/plans/2026-09-24-build-plan.md. Where it stands: done.\n\n" +
		"The [build plan](plans/2026-09-24-build-plan.md) and the [documents plan](plans/2026-10-15-documents-in-the-screen.md) hold each round's cards; the architecture lives on the [wiki](https://example.com/wiki).\n",
	"docs/plans/2026-09-24-build-plan.md": "# The build plan\n\n" +
		"Four cards: the event stream, the board, the drawer, the chat.\n\n" +
		"The board polls nothing; the stream pushes every change. Back to the [roadmap](../roadmap.md).\n",
	"docs/plans/2026-10-15-documents-in-the-screen.md": "# The documents in the screen\n\n" +
		"The documents read in the drawer over the board, never over the chat.\n\n" +
		"1. The read: rendering, the endpoint, the drawer's mode\n" +
		"2. The write: the editor, the indicator\n" +
		"3. The backlog: the pull\n\n" +
		"Back to the [roadmap](../roadmap.md).\n",
}

// labPRFiles are the lab's pull requests' changed files by Forgejo path.
var labPRFiles = map[string]string{
	"/api/v1/repos/sf/code/pulls/609/files": `[{"filename":"internal/console/static/console.css","status":"modified","additions":64,"deletions":21},` +
		`{"filename":"internal/console/templates/board.html","status":"modified","additions":3,"deletions":2},` +
		`{"filename":"internal/console/face_test.go","status":"modified","additions":48,"deletions":0},` +
		`{"filename":"internal/console/static/theme.js","status":"modified","additions":4,"deletions":1}]`,
	"/api/v1/repos/sf/code/pulls/622/files": `[{"filename":"internal/factoryd/pulse.go","status":"modified","additions":37,"deletions":9},` +
		`{"filename":"internal/factoryd/pulse_test.go","status":"modified","additions":81,"deletions":4}]`,
}

// labSeed replaces what every fake answers with scenario name's data and
// answers the card its drawer shots open.
func (r *rig) labSeed(name string) (string, error) {
	scene, ok := labScenes[name]
	if !ok {
		return "", fmt.Errorf("no scenario %q: busy, idle, fire, quiet, assisted, threads, compacted, poke, escalation, history, wake, stopped, thinking, metrics, tokens, criteria, human, document, cases, planslots, room-ahead, room-money or room-chat", name)
	}
	return r.seedScene(scene(time.Now())), nil
}

// labCodeProject is the project every Go-coded scene shows.
var labCodeProject = labProject{"ai-software-factory-code", "sf/code", "sebastian"}

// labFiles are the changed files of the pull requests the lab's Forgejo
// answers, by path; a seed replaces them.
var labFiles = labPRFiles

// labLabels are the labels of a scene's repository.
var labLabels = []factoryd.RepoLabel{{ID: 1, Name: "agent"}, {ID: 2, Name: "human"}, {ID: 3, Name: "backlog"}, {ID: 4, Name: "plan"}}

// labProjects are the project rows of the Go-coded scenes.
func labProjects() []factoryd.Project {
	rows := slices.DeleteFunc(projectRows(), func(p factoryd.Project) bool { return p.Name == "gone" })
	rows[0].Process, rows[0].Tracks = "spec", testProcesses()["spec"].Tracks
	// demo-app's staging is deployed, its prod never had a green build (roadmap 257)
	demo := &rows[slices.IndexFunc(rows, func(p factoryd.Project) bool { return p.Name == "demo-app" })]
	demo.Environments = append(demo.Environments, factoryd.Environment{Namespace: "demo-prod", Path: "deploy/prod"})
	return rows
}

// seedScene replaces what every fake answers with scene s's data and
// answers the card its drawer shots open.
func (r *rig) seedScene(s labScene) string {
	now := time.Now()
	project := cmp.Or(s.project, labCodeProject)
	if r.gateway != nil {
		r.gateway.script(project.Name, s.replies)
	}
	repository, login := project.Repository, project.Login
	r.projects.rows = s.projects
	if r.projects.rows == nil {
		r.projects.rows = labProjects()
	}
	config := s.config
	if config == nil {
		config = &policy.ProjectConfig{Repository: repository, MergeRule: "human", Objects: "seed",
			Agents: "coder", Process: "spec", Namespaces: []string{"factory"}}
	}
	if r.infra != nil {
		// the scene's project file on infra's main, so the level control's pick commits it as on the factory's
		file := fmt.Sprintf("repository: %s\nmerge_rule: %s\n", config.Repository, config.MergeRule)
		if config.Autonomy != "" {
			file += "autonomy: " + config.Autonomy + "\n"
		}
		r.infra.mu.Lock()
		r.infra.files["factory/projects/"+project.Name+".yaml"] = file
		r.infra.mu.Unlock()
	}
	r.ledger.mu.Lock()
	r.ledger.files = map[string]policy.ProjectConfig{project.Name: *config}
	r.ledger.monthCaps = map[string]float64{project.Name: cmp.Or(s.monthCap, 120)}
	r.ledger.premiumCap, r.ledger.premium = s.premiumCap, s.premium
	r.ledger.mu.Unlock()
	r.repoWriters[repository] = []string{login}
	r.forgetWriters()
	labObjects.Lock()
	labFiles = s.prFiles
	if labFiles == nil {
		labFiles = labPRFiles
	}
	labObjects.Unlock()
	r.tasks.mu.Lock()
	r.tasks.tasks, r.tasks.chain, r.tasks.deps, r.tasks.plans, r.tasks.questions = s.tasks, s.chain, s.deps, s.plans, s.questions
	r.tasks.criteria = s.criteria
	r.tasks.mu.Unlock()
	r.openCases, r.caseSteps, r.caseAsks, r.briefs, r.roomFacts = s.cases, s.steps, s.asks, s.briefs, s.room
	// the lab's intake: an issue filed on the repository is the card after
	// the scene's highest, in the lane its labels ask for
	var highest int64
	for _, t := range s.tasks {
		highest = max(highest, t.IssueNumber)
	}
	r.fg.mu.Lock()
	r.fg.scene = repository
	r.fg.file = func(issue map[string]any) int64 {
		highest++
		var names []string
		ids, _ := issue["labels"].([]any)
		for _, id := range ids {
			if i := slices.IndexFunc(labLabels, func(l factoryd.RepoLabel) bool { return float64(l.ID) == id }); i >= 0 {
				names = append(names, labLabels[i].Name)
			}
		}
		p := r.projects.rows[slices.IndexFunc(r.projects.rows, func(p factoryd.Project) bool { return p.Repository == repository })]
		title, _ := issue["title"].(string)
		body, _ := issue["body"].(string)
		t := factoryd.Task{ID: labID(highest), Kind: "agent", Process: p.Process, Repository: repository, IssueNumber: highest,
			Objective: factoryd.IssueObjective(title, body), Source: "webhook", Author: login, AuthorWriter: true, CreatedAt: time.Now()}
		switch track := factoryd.IssueTrack(names, p.Tracks); track {
		case factoryd.LabelHuman:
			t.Kind, t.Status = "human", "waiting-human"
		case "":
			return highest // an interest, no card
		default:
			t.Status, t.Track = "queued", track
		}
		r.tasks.mu.Lock()
		r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: t})
		r.tasks.mu.Unlock()
		return highest
	}
	r.fg.mu.Unlock()
	r.approvals.mu.Lock()
	r.approvals.rows = s.approvals
	r.approvals.mu.Unlock()
	labObjects.Lock()
	clear(r.objects)
	for k, v := range s.objects {
		r.objects[k] = []byte(v)
	}
	labObjects.Unlock()
	// the fake answers a card's newest event by its place in the rows
	slices.SortStableFunc(s.events, func(a, b factoryd.Event) int { return a.At.Compare(b.At) })
	r.events.mu.Lock()
	r.events.rows = nil
	for i, e := range s.events {
		e.ID, e.Repository = int64(i+1), repository
		r.events.rows = append(r.events.rows, e)
	}
	r.events.next = int64(len(s.events))
	r.events.mu.Unlock()
	r.chat.mu.Lock()
	r.chat.msgs, r.chat.started, r.chat.proposals, r.chat.next = map[string][]factoryd.ChatMessage{}, nil, nil, int64(len(s.chat))
	r.chat.titles, r.chat.seen, r.chat.cleared, r.chat.summaries, r.chat.compacts =
		nil, map[string]int64{}, map[string]int64{}, map[string]factoryd.ThreadSummary{}, map[string]int{}
	r.chat.inboxes, r.chat.archived, r.chat.now = nil, map[string]bool{}, time.Now
	for _, n := range s.archived {
		r.chat.archived[fmt.Sprint(repository, " ", login, " ", n)] = true
	}
	if s.inbox > 0 {
		r.chat.inboxes = map[string]factoryd.ChatConversation{repository + " " + login: {Number: s.inbox, Title: factoryd.InboxTitle,
			State: factoryd.ThreadActive, Inbox: true, FirstAt: now.Add(-time.Hour), LastAt: now.Add(-time.Hour)}}
	}
	for i, m := range s.chat {
		m.ID, m.Conversation = int64(i+1), cmp.Or(m.Conversation, 1)
		r.chat.msgs[repository+" "+login] = append(r.chat.msgs[repository+" "+login], m)
	}
	for n, upto := range s.seen {
		r.chat.seen[fmt.Sprint(repository, " ", login, " ", n)] = upto
	}
	for n, sum := range s.summaries {
		r.chat.summaries[fmt.Sprint(repository, " ", login, " ", n)] = sum
		r.chat.compacts[fmt.Sprint(repository, " ", login, " ", n)] = 1
	}
	if len(s.chat) > 0 {
		r.chat.started = map[string]int64{repository + " " + login: cmp.Or(s.open, s.chat[len(s.chat)-1].Conversation)}
	}
	for _, p := range s.proposals {
		r.chat.proposals = append(r.chat.proposals, &fakeProposal{ChatProposal: p})
	}
	for _, p := range s.usedProposals {
		// the press sits 16 min back, whatever its row says: only the fact
		// of a press renders, never its time
		r.chat.proposals = append(r.chat.proposals, &fakeProposal{ChatProposal: p, used: now.Add(-16 * time.Minute)})
	}
	r.chat.atts = nil
	for _, a := range s.attachments {
		r.chat.atts = append(r.chat.atts, storedAttachment{repository: repository, login: login, a: a})
	}
	r.chat.spend = []spendRow{{repository, now, s.spend - s.chatSpend, false}, {repository, now, s.chatSpend, true}}
	r.chat.mu.Unlock()
	r.chatTokens.mu.Lock()
	r.chatTokens.rows = slices.Clone(s.chatTokens)
	r.chatTokens.mu.Unlock()
	r.mirrors.mu.Lock()
	r.mirrors.rows = map[string]factoryd.Mirror{}
	if s.github != "" {
		r.mirrors.rows[project.Name+" "+factoryd.MirrorExport] = factoryd.Mirror{Project: project.Name,
			Direction: factoryd.MirrorExport, Remote: cmp.Or(s.remote, "sebastianrueckerai/ai-software-factory-code"), State: s.github,
			Mode: factoryd.ModePullRequests, Since: now.AddDate(0, 0, -9)}
	}
	r.mirrors.mu.Unlock()
	if s.costs != nil {
		r.ledger.costs = *s.costs
	} else {
		r.ledger.costs = labCosts(now, s.spend, s.tasks)
	}
	r.ledger.enforced.Day, r.ledger.enforced.DayHit, r.ledger.enforced.DayReset = 0, s.dayHit, s.dayReset
	r.ledger.enforced.PremiumReset = s.premiumReset
	caps := &fakeCaps{}
	for _, reset := range []*policy.CapReset{s.dayReset, s.premiumReset} {
		if reset != nil {
			caps.resets = append(caps.resets, *reset)
		}
	}
	r.c.cfg.Caps, r.c.cfg.Backstop = caps, nil
	if b := s.backstop; b != nil {
		r.c.cfg.Backstop = func(context.Context) (factoryd.Backstop, error) { return *b, nil }
	}
	if s.today > 0 {
		r.ledger.enforced.Day = s.today
		for _, d := range r.ledger.costs.Days {
			if d.Day == now.UTC().Format(policy.DateLayout) {
				r.ledger.enforced.Day -= d.Total
			}
		}
	}
	r.figures.SetMetrics(s.metrics)
	r.c.cfg.Hold = func(_ context.Context, repository string) (factoryd.Hold, error) {
		if repository != project.Repository {
			return factoryd.Hold{}, nil
		}
		return factoryd.Hold{Since: time.Now().Add(-7 * time.Hour), Groups: []factoryd.Group{
			{Plan: "t-pl", Issue: 12, Name: "link shortener", Children: map[string]int{"merged": 2, "done": 1, "queued": 2}}}}, nil
	}
	r.alerts.rows = s.alerts
	r.resources.rows = s.resources
	r.resources.use = map[string]cloudres.EnvelopeUse{repository: {OpenServers: 1, MonthEUR: 0.43}}
	standing := "demo-app/demo-app"
	if project != labCodeProject {
		standing = repository
	}
	r.resources.standing = map[string]cloudres.StandingUse{standing: {Count: 1, MonthlyEUR: 5.99}}
	// the cluster's nightly backup and dump, last run at their latest
	// 02:00 and 02:30 UTC; the dump's last run failed
	nightly := func(minute int) time.Time {
		t := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 2, minute, 0, 0, time.UTC)
		if t.After(now) {
			t = t.AddDate(0, 0, -1)
		}
		return t
	}
	r.c.cfg.Jobs = fakeJobs{rows: []factoryd.CronJobState{
		{Kind: factoryd.KindScheduledBackup, Namespace: "platform", Name: "sf-cluster-daily", Schedule: "0 0 2 * * *", LastScheduled: nightly(0)},
		{Kind: factoryd.KindCronJob, Namespace: "forgejo", Name: "forgejo-dump", Schedule: "30 2 * * *", LastScheduled: nightly(30),
			LastSuccessful: nightly(30).AddDate(0, 0, -1)},
	}}
	r.routines.mu.Lock()
	r.routines.views, r.routines.runs, r.routines.skips, r.routines.ran = slices.Clone(s.routines), map[string][]factoryd.RoutineRun{}, nil, nil
	for name, runs := range s.runs {
		r.routines.runs[project.Name+"/"+name] = runs
	}
	// a Skip once moves the routine's next run on, as factoryd's views do,
	// and its undo puts the scene's view back
	r.routines.onSkip = func(_, name string, skip bool) {
		i := slices.IndexFunc(r.routines.views, func(v factoryd.RoutineView) bool { return v.Routine.Name == name })
		if i < 0 {
			return
		}
		v := &r.routines.views[i]
		if !skip {
			*v = s.routines[i]
			return
		}
		v.State.SkipNext, v.State.SkipBy = true, login
		if every := v.Routine.MergesEvery(); every > 0 {
			v.MergesLeft += every
			v.NextWords = fmt.Sprintf("after %d more merges", v.MergesLeft)
			return
		}
		labNext(v, now, s.routinesAt, s.routinesAt.Add(v.Next.Sub(now)-30*time.Second))
	}
	r.routines.mu.Unlock()
	r.c.turns = newTurnGate()
	for _, n := range s.working {
		r.c.turns.enter(threadKey(repository, login, n))
	}
	if p, ok := r.ledger.files[project.Name]; ok {
		p.Autonomy = cmp.Or(s.autonomy, policy.AutonomyManual)
		r.ledger.files[project.Name] = p
	}
	r.c.mu.Lock()
	r.c.checks = nil
	r.c.mu.Unlock()
	// a wake, stored as no row: the open boards read the scene at once,
	// an empty one too, whose heartbeat redraws no board
	r.events.bus.Publish(factoryd.Event{Repository: repository})
	return s.drawer
}

// labCosts is the ledger of the 14 days to now: total spread over them by
// fixed weights, each split into the ledger's kinds, and each card's
// spend on its model and its review.
func labCosts(now time.Time, total float64, tasks []factoryd.BoardTask) policy.Costs {
	weights := []float64{3.1, 4.9, 2.4, 1.0, 5.7, 6.1, 4.0, 3.6, 7.5, 5.2, 2.9, 4.7, 6.0, 4.4}
	var sum float64
	for _, w := range weights {
		sum += w
	}
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	c := policy.Costs{From: now.AddDate(0, 0, -13).UTC().Format(policy.DateLayout), To: now.UTC().Format(policy.DateLayout)}
	left := total
	for i, w := range weights {
		eur := round(total * w / sum)
		if i == len(weights)-1 {
			eur = round(left)
		}
		left -= eur
		model, tool, resource := round(eur*0.86), round(eur*0.02), round(eur*0.07)
		c.Days = append(c.Days, policy.DayCost{Day: now.AddDate(0, 0, i-13).UTC().Format(policy.DateLayout), Total: eur,
			ByKind: map[string]float64{policy.KindModel: model, policy.KindTool: tool, policy.KindResource: resource,
				policy.KindSettlement: round(eur - model - tool - resource)}})
	}
	for _, bt := range tasks {
		if bt.SpentEUR == 0 {
			continue
		}
		review := round(bt.SpentEUR * 0.12)
		c.Tasks = append(c.Tasks, policy.TaskCost{TaskID: bt.ID, EUR: bt.SpentEUR, Lines: []policy.CostLine{
			{Kind: policy.KindModel, Ref: cmp.Or(bt.ModelAlias, "small"), EUR: bt.SpentEUR - review},
			{Kind: policy.KindModel, Ref: "review/review", EUR: review}}})
	}
	slices.SortFunc(c.Tasks, func(a, b policy.TaskCost) int { return cmp.Compare(b.EUR, a.EUR) })
	return c
}

// labID is issue's task id, stable across scenarios.
func labID(issue int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprint("lab ", issue)))
	return "t-" + hex.EncodeToString(sum[:6])
}

// labCard is issue's card of the code project, filed age before now with
// its issue's title and body as factoryd builds the objective; one that
// has had a session ran it on small.
func labCard(now time.Time, issue int64, status, track string, age time.Duration, title, body string) factoryd.Task {
	alias := "small"
	if slices.Contains([]string{"queued", "waiting-deps", "closed"}, status) {
		alias = ""
	}
	return factoryd.Task{ID: labID(issue), Kind: "agent", Status: status, Track: track, Process: "spec", Repository: "sf/code",
		IssueNumber: issue, Objective: title + "\n\n" + body, Source: "webhook", Author: "sebastian", AuthorWriter: true,
		RiskClass: "standard", BudgetEUR: 2, ModelAlias: alias, CreatedAt: now.Add(-age)}
}

// finished ends t d before now after spending eur.
func finished(t factoryd.Task, now time.Time, d time.Duration, eur float64) factoryd.Task {
	end := now.Add(-d)
	t.FinishedAt, t.SpentEUR = &end, eur
	return t
}

func labEvent(issue int64, kind, actor, via string, at time.Time, detail map[string]any) factoryd.Event {
	return factoryd.Event{At: at, TaskID: labID(issue), IssueNumber: issue, Kind: kind, Actor: actor, Via: via, Detail: detail}
}

// labStatus is factoryd's row of issue's card entering status and gate.
func labStatus(issue int64, status, gate string, at time.Time) factoryd.Event {
	d := map[string]any{"status": status}
	if gate != "" {
		d["gate"] = gate
	}
	return labEvent(issue, factoryd.EventTaskStatus, factoryd.FactoryDecider, factoryd.ViaFactoryd, at, d)
}

// jsonl is rows as JSON lines, a timeline or a transcript.
func jsonl(rows ...map[string]any) string {
	var b strings.Builder
	for _, row := range rows {
		line, _ := json.Marshal(row)
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// checksStep is a checks step of four jobs ending at end; failed names the
// job that failed, "" for none.
func checksStep(start, end time.Time, failed string) map[string]any {
	var jobs []any
	state := "success"
	for _, name := range []string{"test", "vet", "lint", "acceptance"} {
		st := "success"
		if name == failed {
			st, state = "failure", "failure"
		}
		jobs = append(jobs, map[string]any{"name": name, "status": st, "queue_s": 12, "run_s": 140})
	}
	return map[string]any{"step": "checks", "time": stamp(end), "started": stamp(start), "state": state, "jobs": jobs}
}

// pushedTimeline is a card's timeline: one session on alias from start
// that pushed, and checks with failed ("" for none) judging that push.
func pushedTimeline(start time.Time, alias, failed string) []map[string]any {
	checks := checksStep(start.Add(19*time.Minute+10*time.Second), start.Add(26*time.Minute), failed)
	checks["commit"] = "4be1c07"
	return []map[string]any{
		{"step": "intake", "time": stamp(start.Add(30 * time.Second)), "started": stamp(start), "source": "webhook"},
		{"step": "session_start", "time": stamp(start.Add(time.Minute)), "session": "s-1", "model": alias, "attempt": 1},
		{"step": "session_end", "time": stamp(start.Add(19 * time.Minute)), "session": "s-1", "started": stamp(start.Add(time.Minute)),
			"attempt": 1, "outcome": "pushed"},
		{"step": "pushed", "time": stamp(start.Add(19*time.Minute + 5*time.Second)), "session": "s-1", "commit": "4be1c07"},
		checks,
	}
}

// labMonthTurn is when LiteLLM resets the backstop's spend under its
// budget_duration of 1mo: the next UTC month's start after now.
func labMonthTurn(now time.Time) time.Time {
	y, m, _ := now.UTC().Date()
	return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
}

func busyScene(now time.Time) labScene {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	s := labScene{drawer: labID(606), github: "1 open pull request", spend: 61.40, chatSpend: 3.85, today: 17,
		dayReset:   &policy.CapReset{ID: 1, Cap: policy.CapDay, At: now.UTC().Truncate(24 * time.Hour).Add(14*time.Hour + 2*time.Minute), Login: "sebastian", BeforeEUR: 19.62},
		backstop:   &factoryd.Backstop{SpendUSD: 1238.59, MaxUSD: 1875, ResetAt: labMonthTurn(now)},
		premiumCap: 50, premium: 12.40,
		premiumReset: &policy.CapReset{ID: 2, Cap: policy.CapPremium, At: now.UTC().Truncate(24 * time.Hour).Add(9*time.Hour + 15*time.Minute), Login: "sebastian", BeforeEUR: 50},
		objects:      map[string]string{}, questions: map[string][]factoryd.PlanQuestion{}}

	merge := labCard(now, 607, "in-review", "direct", 3*time.Hour, "Chat proposals survive a restart: keep them in Postgres",
		"The proposals live in the console's memory, so a restart between a proposal and its Do it loses it. Store them in a table "+
			"with their expiry and purge the old ones in the settlement pass.")
	merge.PRNumber, merge.Gate, merge.GateSince, merge.SpentEUR, merge.ModelAlias = 612, factoryd.GateApproval, at(25*time.Minute), 1.31, "big"
	s.objects["sessions/"+merge.ID+"/timeline.jsonl"] = jsonl(pushedTimeline(merge.CreatedAt, "big", "")...)

	esc := factoryd.BoardTask{Task: labCard(now, 603, "waiting-human", "direct", 95*time.Minute, "Board export: keep the nightly snapshots",
		"Write the board to a JSON snapshot every night so a lost database still leaves the cards. Keep 30 snapshots."),
		Escalation: factoryd.AgentAsks + "Which store keeps the nightly board snapshots? Postgres shares the factory's backups; " +
			"SQLite keeps them beside the export and off the cluster.",
		EscalatedAt: ago(28 * time.Minute), Choices: []string{"Postgres", "SQLite", "Ask the author"}, AskCase: 41}
	esc.SpentEUR, esc.Usage.Attempts = 0.64, 1

	plan := labCard(now, 558, "waiting-human", "plan", 64*time.Minute, "Console: a project's activity feed",
		"Show each project's events as a feed beside the board: who did what, by which way, when.\nThe feed reads the events table; no new store.\n"+
			"A writer filters it by card and by kind.\nIt pages back 500 rows at most.\nAcceptance: the feed shows a steer within a second of its row.")
	plan.BudgetEUR, plan.SpentEUR, plan.ModelAlias, plan.PlanName = 5, 0.38, "big", "activity feed"
	planJSON, _ := json.Marshal(factoryd.Plan{Summary: "Four cards: the feed's read model first, then the page and the filters side by side, then the live rows.",
		Cards: []factoryd.PlanCard{
			{Key: "feed-read", Role: factoryd.RoleFoundation, Title: "Events: a paged read of a project's feed", Size: "small"},
			{Key: "feed-page", Role: factoryd.RoleFeature, Title: "Console: the feed page beside the board", Size: "medium", DependsOn: []string{"feed-read"}},
			{Key: "feed-filters", Role: factoryd.RoleFeature, Title: "Feed filters: by card and by kind", Size: "small", DependsOn: []string{"feed-read"}},
			{Key: "feed-live", Role: factoryd.RoleIntegration, Title: "Live rows: the stream appends to the feed", Size: "medium",
				DependsOn: []string{"feed-page", "feed-filters"}},
		}})
	const planSHA = "9f1c2be07d4a6c31e8b5f0a2d9c47e1186b3fa0c25d7e94b1a60c8f3d2e5b7a9"
	s.plans = map[string][]factoryd.PlanRevision{plan.ID: {{TaskID: plan.ID, Revision: 1, Plan: planJSON, SHA256: planSHA, CreatedAt: ago(12 * time.Minute)}}}
	s.questions[plan.ID+" 1"] = []factoryd.PlanQuestion{{Text: "How far back does the feed page by default?", Choices: []string{"One day", "One week", "The 500 newest rows"}}}

	drawer := labCard(now, 606, "running", "direct", 72*time.Minute, "Console polish: clamp board chip objectives, theme the scrollbar",
		"Long objectives push the chips off the card; clamp them at three lines. Theme every scrollbar with the page's colours.")
	drawer.PRNumber, drawer.Gate, drawer.GateSince, drawer.SpentEUR, drawer.ModelAlias = 609, factoryd.GateSession, at(37*time.Minute), 1.72, "big"
	tl := pushedTimeline(drawer.CreatedAt, "small", "acceptance")
	s2 := ago(37 * time.Minute)
	tl = append(tl, map[string]any{"step": "session_start", "time": stamp(s2), "session": "s-2", "model": "big", "attempt": 2},
		// the runner's check-in decision beside its supervisor-trip alert
		// 40: redirect, the trip's guidance its alert carries as diagnosis
		map[string]any{"step": "checkin", "time": stamp(s2.Add(time.Minute)), "session": "s-2", "detector": "no_write",
			"trip": "no write in 8 min", "digest": "read console.css twice, wrote nothing", "decision": "redirect",
			"guidance": "stop rereading console.css; run the failing acceptance test", "reason": "", "called": true})
	s.objects["sessions/"+drawer.ID+"/timeline.jsonl"] = jsonl(tl...)
	said := func(d time.Duration, text string) map[string]any {
		return map[string]any{"time": stamp(s2.Add(d)), "kind": "model_call", "detail": map[string]any{"text": text, "cost": 0.02}}
	}
	s.objects["sessions/"+drawer.ID+"/s-2.jsonl"] = jsonl(
		said(40*time.Second, "The acceptance job failed on TestDrawerObjective: the clamp cuts the objective at two lines and the test reads three. "+
			"Reading internal/console/static/console.css first."),
		map[string]any{"time": stamp(s2.Add(55 * time.Second)), "kind": "tool_call", "detail": map[string]any{"tool": "read"}},
		said(4*time.Minute, "The clamp sits on `.card .title` and on the drawer's headline alike. I scope it to the board's chips and leave the drawer unclamped."),
		said(23*time.Minute, "Running go test ./internal/console -run 'TestDrawer|TestCardFace'."),
		said(31*time.Minute, "Both pass. Next: the scrollbar colours for the dark and the light theme."),
	)

	run2 := labCard(now, 611, "running", "direct", 22*time.Minute, "Live check 3.11: split pre-check runs on the parent diff",
		"The split's pre-check reads the child's diff, so a split card fails a check its parent passed. Run it on the parent's diff.")
	run2.Gate, run2.GateSince, run2.SpentEUR = factoryd.GateSession, at(21*time.Minute), 0.41
	run3 := labCard(now, 614, "running", "direct", 47*time.Minute, "Fresh-context and aged-read acceptance tests, the five defects fixed",
		"Add the acceptance tests for a fresh context and an aged read, and fix the five defects the review found.")
	run3.Gate, run3.GateSince, run3.SpentEUR = factoryd.GateSession, at(9*time.Minute), 0.93

	backlog := labCard(now, 598, "queued", "direct", 50*time.Hour, "README.md: extend the intro",
		"Say in the first paragraph what the factory is for and who runs it.")
	deps := factoryd.BoardTask{Task: labCard(now, 616, "waiting-deps", "direct", 70*time.Minute, "Board export: a download button on the costs page",
		"Offer the newest snapshot as a download beside the costs table."), WaitingOn: "#603, #611"}
	queued := factoryd.BoardTask{Task: labCard(now, 617, "queued", "direct", 40*time.Minute, "Chat form: center the Send button next to the two-row textarea",
		"The Send button sits at the textarea's top edge; center it on the two rows."), Dependencies: []factoryd.DepFact{{TaskID: labID(611), Issue: 611, Status: "running"}, {TaskID: labID(614), Issue: 614, Status: "running"}}}
	planOpen := factoryd.BoardTask{Task: labCard(now, 537, "waiting-deps", "plan", 8*time.Hour, "Costs: a per-model spend table",
		"Break the costs page's spend down by model, with a cap line per model."), WaitingOn: "#533"}
	planOpen.PlanName = "quota guard"
	child := func(issue int64, status, key, title string, age time.Duration) factoryd.Task {
		k := labCard(now, issue, status, "direct", age, title, fmt.Sprintf("Card %s of plan #531, filed for sebastian. Written by the planner.", key))
		k.Source, k.Parent, k.PlanKey = factoryd.SourcePlan, labID(531), key
		return k
	}
	// the chat's set_dependency proposal joins #617 to #606, which one plan's cards may do
	for _, c := range []struct {
		t   *factoryd.Task
		key string
	}{{&drawer, "drawer-polish"}, {&queued.Task, "drawer-send"}} {
		c.t.Source, c.t.Parent, c.t.PlanKey = factoryd.SourcePlan, labID(531), c.key
	}
	review := labCard(now, 601, "in-review", "direct", 4*time.Hour, "Pulse: recompute on a card's status change",
		"The pulse recomputes every ten minutes; a card that fails waits that long to show. Recompute on each task_status row, at most once a minute.")
	review.PRNumber, review.Gate, review.GateSince, review.SpentEUR = 605, factoryd.GateMergeQueue, at(8*time.Minute), 0.87
	s.objects["sessions/"+review.ID+"/timeline.jsonl"] = jsonl(pushedTimeline(review.CreatedAt, "small", "")...)

	planDone := finished(labCard(now, 531, "done", "plan", 30*time.Hour, "Console: the card drawer",
		"Open a card beside the board with its overview, its activity, its files and its session."), now, 26*time.Hour, 0.52)
	planDone.BudgetEUR, planDone.ModelAlias, planDone.PlanName = 5, "big", "card chips"
	planClosed := finished(labCard(now, 527, "closed", "plan", 4*24*time.Hour, "Console: the pulse strip",
		"Show the factory's pulse as a strip above the board."), now, 3*24*time.Hour, 0)
	exported := finished(labCard(now, 596, "done", "direct", 9*time.Hour, "Chat: the Undo of a move restores the lane",
		"An undone move leaves the card in ready; put it back where it was."), now, 7*time.Hour, 0.33)
	exported.GitHubPR, exported.GitHubPRURL, exported.GitHubPRState = 14, "https://github.com/sebastianrueckerai/ai-software-factory-code/pull/14", "open"
	failed := finished(labCard(now, 597, "failed", "direct", 6*time.Hour, "Gateway: retry a 529 from the provider with backoff",
		"An overloaded provider answers 529; retry it twice with backoff before the session ends."), now, 5*time.Hour, 2.00)
	failed.ModelAlias = "big"
	closed := finished(labCard(now, 590, "closed", "direct", 5*24*time.Hour, "Board: drag cards between lanes",
		"Drag a card from the backlog into ready."), now, 20*time.Hour, 0)

	s.tasks = []factoryd.BoardTask{{Task: merge}, esc, {Task: plan}, {Task: drawer}, {Task: run2}, {Task: run3}, {Task: backlog}, deps, queued,
		{Task: child(533, "queued", "drawer-files", "Drawer: the Files tab lists the pull request's changes", 26*time.Hour)},
		{Task: review}, {Task: planDone},
		{Task: finished(child(532, "done", "drawer-overview", "Drawer: the Overview tab", 26*time.Hour), now, 22*time.Hour, 0.29)},
		{Task: finished(child(534, "done", "drawer-chat", "Drawer: the session's chat", 26*time.Hour), now, 19*time.Hour, 0.61)},
		{Task: exported},
		{Task: finished(labCard(now, 600, "done", "direct", 5*time.Hour, "Costs: the day cap line under the table",
			"Show today's spend against the day cap under the costs table."), now, 3*time.Hour, 0.18)},
		{Task: finished(child(535, "failed", "drawer-activity", "Drawer: the Activity tab", 26*time.Hour), now, 18*time.Hour, 1.12)},
		{Task: failed}, {Task: closed}, {Task: planClosed}, planOpen,
	}
	s.deps = map[string][]string{labID(617): {labID(611), labID(614)}, labID(616): {labID(603), labID(611)}}

	mergeSpec, _ := json.Marshal(map[string]any{
		"risk_class": "high", "migration": true, "migrations": []string{"internal/factoryd/migrations/0031_chat_proposals.sql"},
		"verdict_summary": "Moves the proposals into a table with an expiry index; the settlement pass purges them.",
		"review": map[string]any{"verdict": "approve", "summary": "Moves the proposals into a table with an expiry index; the settlement pass purges them.",
			"findings": []string{"chat.go: the purge deletes without a batch limit; fine at today's volume"}},
		"head_sha": "b7e04c19d2a3", "recommendation": "Merge it: the migration only adds a table and an index, and the acceptance test restarts the console between a proposal and its Do it.",
		"why_human": []string{"the project's merge rule is human", "risk class high is requires_approval",
			"migration: schema migration, human review required: internal/factoryd/migrations/0031_chat_proposals.sql"},
		"audit": map[string]any{"verdict": "findings", "model": "big", "deployment": "zai/glm-5.3", "findings": []map[string]any{
			{"item": "token stored in clear", "file": "internal/factoryd/chat.go", "line": 268,
				"why": "the proposal row keeps its token unhashed; a database reader could replay a Do it within its 30 minutes"}}},
	})
	s.approvals = []factoryd.ApprovalRequest{
		{ID: 51, Kind: factoryd.ApprovalMerge, TaskID: merge.ID, Project: "sf/code", PRNumber: 612, Status: "pending", Spec: mergeSpec, CreatedAt: ago(25 * time.Minute)},
		{ID: 52, Kind: factoryd.ApprovalPlan, TaskID: plan.ID, Project: "sf/code", Status: "pending",
			Spec: json.RawMessage(`{"revision":1,"sha256":"` + planSHA + `"}`), CreatedAt: ago(12 * time.Minute)},
	}

	s.events = []factoryd.Event{
		labEvent(603, factoryd.EventQuestionAsked, factoryd.FactoryDecider, factoryd.ViaFactoryd, ago(28*time.Minute),
			map[string]any{"question": "Which store keeps the nightly board snapshots?", "choices": esc.Choices}),
		labStatus(606, "running", factoryd.GateSession, s2),
		labEvent(606, factoryd.EventCardSteered, "sebastian", factoryd.ViaButton, ago(17*time.Minute),
			map[string]any{"text": "Keep the clamp CSS-only; the drawer shows the whole objective."}),
		labStatus(607, "in-review", factoryd.GateApproval, ago(25*time.Minute)),
		labStatus(611, "running", factoryd.GateSession, ago(21*time.Minute)),
		labEvent(611, factoryd.EventCardSteered, "sebastian", factoryd.ViaChat, ago(3*time.Minute),
			map[string]any{"text": "Compare against the parent's merge base, not main."}),
		labStatus(614, "running", factoryd.GateSession, ago(9*time.Minute)),
		labEvent(616, factoryd.EventDependencySet, "sebastian", factoryd.ViaChat, ago(26*time.Minute), nil),
		labEvent(617, factoryd.EventCardRetried, "sebastian", factoryd.ViaButton, ago(12*time.Minute), map[string]any{"replacement": 618}),
		labStatus(533, "queued", "", ago(24*time.Minute)),
		labStatus(601, "in-review", factoryd.GateMergeQueue, ago(8*time.Minute)),
		labEvent(598, factoryd.EventCardFiled, "sebastian", factoryd.ViaChat, ago(50*time.Hour), nil),
	}

	s.chat, s.proposals, s.usedProposals = busyChat(now, drawer, queued.Task, factoryd.CardTitle)
	// img1 of the image exchange: row 13's screenshot, its bytes in the
	// object store under the attachments' own key
	shot := labShot()
	s.attachments = []factoryd.ChatAttachment{{ID: 901, Conversation: 1, MessageID: 13, Name: "img1", FileName: "run.png",
		ContentType: "image/png", Bytes: int64(len(shot)), At: now.Add(-4 * time.Minute)}}
	s.objects["attachments/1/901"] = shot
	s.alerts = []factoryd.Alert{
		{ID: 41, Kind: factoryd.AlertInfoRequest, Source: "agent", TaskID: esc.ID, RaisedAt: ago(28 * time.Minute)},
		{ID: 40, Kind: factoryd.AlertSupervisorTrip, Source: "no_write", TaskID: drawer.ID, RaisedAt: ago(58 * time.Minute),
			ResolvedAt: at(57 * time.Minute), Verdict: factoryd.VerdictReal, ResolvedBy: "checkin",
			Detail: map[string]any{"action": "redirect", "diagnosis": "stop rereading console.css; run the failing acceptance test"}},
		{ID: 39, Kind: factoryd.AlertGateBound, Source: "WaitChecks", TaskID: review.ID, RaisedAt: ago(3 * time.Hour), BoundS: 600,
			ResolvedAt: at(170 * time.Minute), Verdict: factoryd.VerdictNoise, ResolvedBy: "supervisor",
			Detail: map[string]any{"action": "wait", "diagnosis": "the runner queue held two jobs; both started"}},
		{ID: 37, Kind: factoryd.AlertMonthCap, Source: "50", RaisedAt: ago(4 * 24 * time.Hour), Fingerprint: now.UTC().Format("2006-01") + "/50"},
	}
	lease := now.Add(2 * time.Hour).Truncate(time.Minute)
	s.resources = []cloudres.Resource{
		{ID: 70, Kind: "firewall", Repo: "sf/code", OwnerRef: run3.ID, HoldID: 12, State: "live", LeaseExpires: lease, CreatedAt: ago(8 * time.Minute)},
		{ID: 71, Kind: "server", Repo: "sf/code", OwnerRef: run3.ID, HoldID: 12, State: "live", Size: "cx23", Address: "203.0.113.24",
			LeaseExpires: lease, PricePerHourEUR: 0.0072, AccruedEUR: 0.0072, Purpose: "acceptance run against a fresh Postgres", MonthlyEUR: 4.99,
			CreatedAt: ago(8 * time.Minute)},
		{ID: 64, Kind: "server", Repo: "demo-app/demo-app", OwnerRef: labID(480), HoldID: 9, State: "live", Size: "cx23",
			Lifetime: cloudres.LifetimeStanding, PromotedBy: "sebastian", MonthlyEUR: 5.99, CreatedAt: ago(9 * 24 * time.Hour)},
		{ID: 58, Kind: "server", Repo: "sf/code", OwnerRef: labID(571), HoldID: 7, State: "deleted", Size: "cx33", ReleasedBy: "sebastian",
			LeaseExpires: ago(68 * time.Hour), PricePerHourEUR: 0.0144, AccruedEUR: 0.0576, CreatedAt: ago(72 * time.Hour)},
	}
	s.addRoutines(now, false)
	return s
}

// labShot is the failing acceptance run's screenshot, one PNG the whole
// lab shares: a dark terminal, its error bar in red at the foot.
var labShot = sync.OnceValue(func() string {
	const w, h = 320, 200
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill := func(r image.Rectangle, c color.RGBA) { draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src) }
	fill(image.Rect(0, 0, w, h), color.RGBA{R: 0x17, G: 0x1a, B: 0x21, A: 0xff})
	for y := 20; y < h-32; y += 22 {
		fill(image.Rect(12, y, w-24, y+9), color.RGBA{R: 0x24, G: 0x2a, B: 0x35, A: 0xff})
	}
	fill(image.Rect(0, h-24, w, h), color.RGBA{R: 0xd6, G: 0x4a, B: 0x5a, A: 0xff})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.String()
})

// busyChat is sebastian's conversation in the busy scenario: roadmap 300
// filed as a card — an ask pressed, a refused Do it that self-corrects
// with its acceptance tests — then a question the agent answers after
// reading #606, two proposals for #606's session and #617, and a pasted
// screenshot the agent reads by tool, its ask still open.
func busyChat(now time.Time, running, queued factoryd.Task, title func(factoryd.Task) string) ([]factoryd.ChatMessage, []factoryd.ChatProposal, []factoryd.ChatProposal) {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	ref := func(t factoryd.Task) string { return fmt.Sprintf("#%d %s %q", t.IssueNumber, t.ID, title(t)) }
	tellArgs := fmt.Sprintf(`{"task_id":%q,"text":"Keep the drawer's objective unclamped; clamp only the board's chips."}`, running.ID)
	depArgs := fmt.Sprintf(`{"task_id":%q,"depends_on":%q}`, queued.ID, running.ID)
	const fileTitle = "Plan: Documents in the conversation (roadmap 300)"
	const fileBody = "Drag the documents into the chat and read them by tool"
	noTests := `{"title":"` + fileTitle + `","body":"` + fileBody + `","track":"plan","track_reason":"a feature that needs a plan","size":"medium"}`
	withTests := noTests[:len(noTests)-1] + `,"acceptance":["the chat shows the documents a member sends","the agent reads them by tool"]}`
	proposals := []factoryd.ChatProposal{
		{Token: "labTell606xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", Kind: "proposal", Repository: "sf/code", Login: "sebastian", Tool: "tell_card",
			Args: json.RawMessage(tellArgs), ExpiresAt: now.Add(30 * time.Minute),
			Description: "Tell a card, " + ref(running) + ", text Keep the drawer's objective unclamped; clamp only the board's chips. → its session reads the message (" +
				fmt.Sprintf("#%d", running.IssueNumber) + " running, event card_steered)"},
		{Token: "labDepend617xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", Kind: "proposal", Repository: "sf/code", Login: "sebastian", Tool: "set_dependency",
			Args: json.RawMessage(depArgs), ExpiresAt: now.Add(30 * time.Minute),
			Description: "Set a dependency, " + ref(queued) + ", depends on " + ref(running)},
	}
	used := []factoryd.ChatProposal{
		{Token: "labFile300NoAcceptancexxxxxxxxxxxxxxxxxx", Kind: "proposal", Repository: "sf/code", Login: "sebastian", Tool: "new_card",
			Args: json.RawMessage(noTests), ExpiresAt: now.Add(30 * time.Minute),
			Description: "File a card, title " + fileTitle + ", body " + fileBody + ", track plan, track_reason a feature that needs a plan, size medium"},
	}
	filed := factoryd.ChatProposal{Token: "labFile300WithTestsxxxxxxxxxxxxxxxxxxxxxx", Kind: "proposal", Repository: "sf/code", Login: "sebastian",
		Tool: "new_card", Args: json.RawMessage(withTests), ExpiresAt: now.Add(30 * time.Minute),
		Description: "File a card, title " + fileTitle + ", body " + fileBody + ", track plan, track_reason a feature that needs a plan, size medium, " +
			"acceptance the chat shows the documents a member sends; the agent reads them by tool"}
	proposals = append(proposals, filed)
	call := func(p factoryd.ChatProposal, id string, read time.Time) factoryd.ChatToolCall {
		return factoryd.ChatToolCall{ID: id, Name: p.Tool, Arguments: string(p.Args), ReadAt: read, Proposal: p.Token,
			Result: "Proposed to sebastian: " + strings.TrimSuffix(p.Description, ".") + ". Nothing runs until they press Do it."}
	}
	ask := func(id, question string, choices []string, at time.Time) factoryd.ChatMessage {
		args, _ := json.Marshal(map[string]any{"question": question, "choices": choices})
		return factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: question, Choices: choices, At: at,
			ToolCalls: []factoryd.ChatToolCall{{ID: id, Name: "ask", Arguments: string(args), ReadAt: at,
				Result: "Asked the human. This turn ends. The ask is open until the human presses a choice, a human writes in this thread, or a later ask replaces it."}}}
	}
	msgs := []factoryd.ChatMessage{
		{Role: "user", Content: "File roadmap 300 as a card", At: ago(18 * time.Minute)},
		ask("call_300a", "One card, or one per deliverable?", []string{"One card", "One per deliverable"}, ago(18*time.Minute-9*time.Second)),
		{Role: "user", Content: "One card", At: ago(17 * time.Minute)},
		{Role: "assistant", At: ago(16*time.Minute - 40*time.Second),
			ToolCalls: []factoryd.ChatToolCall{call(used[0], "call_300b", ago(16*time.Minute-40*time.Second))}},
		// the pressed Do it that the ready check refused, and the turn it
		// fed: the filing again, now with its acceptance tests
		{Role: "assistant", At: ago(16*time.Minute - 20*time.Second), ToolCalls: []factoryd.ChatToolCall{
			{ID: "do-" + used[0].Token[:12], Name: "new_card", Arguments: noTests, ReadAt: ago(16*time.Minute - 20*time.Second),
				Result: "Refused: The ready check refuses the filing: card " + fileTitle + ": 0 acceptance tests, want 1 to 10"}}},
		{Role: "assistant", At: ago(15*time.Minute - 50*time.Second), Content: "The ready check wants acceptance tests on a plan card. " +
			"This filing carries two; it waits for your click.",
			ToolCalls: []factoryd.ChatToolCall{call(filed, "call_300c", ago(15*time.Minute-50*time.Second))}},
		{Role: "user", Content: "What is #606 stuck on, and can it finish under its budget?", At: ago(14 * time.Minute)},
		{Role: "assistant", At: ago(14*time.Minute - 4*time.Second), ToolCalls: []factoryd.ChatToolCall{{ID: "call_1", Name: "card",
			Arguments: fmt.Sprintf(`{"task_id":%q}`, running.ID), ReadAt: ago(14*time.Minute - 4*time.Second),
			Result: ref(running) + ": running, gate session for 23 min, session 2 on big\nspent 1.72 of 2.00 EUR\n" +
				"PR #609: checks 3/4, acceptance failed (TestDrawerObjective)"}}},
		{Role: "assistant", At: ago(14*time.Minute - 9*time.Second), Content: "#606 is in its second session. The first pushed PR #609, then the " +
			"**acceptance** job failed: the clamp cuts the objective at two lines and `TestDrawerObjective` reads three.\n\n" +
			"It has spent 1.72 of its 2.00 EUR, so this session is its last under the budget."},
		{Role: "user", Content: "Tell it to keep the drawer unclamped, and hold #617 until #606 is done.", At: ago(12 * time.Minute)},
		{Role: "assistant", At: ago(12*time.Minute - 6*time.Second), ToolCalls: []factoryd.ChatToolCall{
			call(proposals[0], "call_2", ago(12*time.Minute-6*time.Second)), call(proposals[1], "call_3", ago(12*time.Minute-6*time.Second))}},
		{Role: "assistant", At: ago(12*time.Minute - 8*time.Second), Content: "Both wait for your click: the message reaches #606's session at its next step, " +
			"and #617 stays queued until #606 is done."},
		{Role: "user", Content: "The failing run is img1: the acceptance job's screenshot. What broke?", At: ago(4 * time.Minute)},
		{Role: "assistant", At: ago(3*time.Minute - 50*time.Second), Content: "The screenshot shows the failure the session reported: the clamp, " +
			"one CSS rule on the board's chips. Where it lands is yours to say.",
			ToolCalls: []factoryd.ChatToolCall{{ID: "call_301a", Name: "analyze_image",
				Arguments: `{"name":"img1","ask":"What does the failing run show?"}`, ReadAt: ago(3*time.Minute - 50*time.Second),
				Result: "img1 (run.png): The clamp cuts the card's objective at two lines; TestDrawerObjective reads three."}}},
		ask("call_301b", "The fix is one rule: where does it land?", []string{"In #606's session", "A fresh session"}, ago(2*time.Minute-9*time.Second)),
	}
	return msgs, proposals, used
}

// labMonday is the routines round's Monday (C16, design/rounds/04-routines/
// routines.js) at 06:00, when the weekly bump's run 15 is due, on 2026's
// calendar. A scene with the routines stands for a moment of it: their
// runs read as the round's dates, and every age counts back from now.
var labMonday = time.Date(2026, 10, 12, 6, 0, 0, 0, time.UTC)

// labBumpBrief is the weekly bump's brief, routines/weekly-bump.md.
const labBumpBrief = "The factory pins every outside input of its builds and its cluster: nothing moves until this card moves it. " +
	"Bump each to the newest release of its line in one pull request: the outside images and charts in upstream-images.txt, " +
	"the Debian snapshot, the PostgreSQL versions, the Go toolchain, the downloaded tools."

// The round's four routines of the code project: its weekly bump, the
// factory's template pass, a dependency update and an audit.
var (
	labBump = policy.Routine{Name: "weekly-bump", Title: "Update the fixed versions of outside software every week", Why: "Outside software held at one version misses its makers' fixes, so each week an agent updates it and the checks prove the update.",
		Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}}, Files: policy.FilesHuman,
		Brief: "routines/weekly-bump.md", WhileOpen: policy.WhileOpenHold, Missed: policy.MissedFileOnce, Tell: policy.TellInbox}
	labTemplatePass = policy.Routine{Name: "template-pass", Title: "Template pass", Schedule: []policy.Trigger{{Cron: "3 * * * *"},
		{On: policy.OnConfigurationVersion}}, Files: policy.FilesPullRequest, Pass: policy.PassTemplate, WhileOpen: policy.WhileOpenFold, Tell: policy.TellQuiet}
	labDeps = policy.Routine{Name: "dependency-update", Title: "Dependency update", Why: "Outside libraries fall behind their fixes unless someone updates them.",
		Schedule: []policy.Trigger{{Cron: "0 6 * * 4"}},
		Files:    policy.FilesAgent, Tell: policy.TellQuiet}
	labAudit = policy.Routine{Name: "audit", Title: "Audit", Schedule: []policy.Trigger{{Merges: 20}}, Files: policy.FilesAgent}
)

// labNext sets v's next run to its first cron run after the design time
// from, worded as factoryd's views word it at the design time at, which
// now stands for. It comes half a minute later, so a page loaded within
// that half minute still reads "in 20 min". A routine without a cron
// trigger keeps its own.
func labNext(v *factoryd.RoutineView, now, at, from time.Time) {
	next, ok := v.Routine.NextCron(from, time.UTC)
	if !ok {
		return
	}
	// soon as factoryd's views have it: under an hour away, the run after
	// a day or more later, 23 h across the spring's clock change
	after, more := v.Routine.NextCron(next, time.UTC)
	v.Next, v.Soon, v.NextLayout = now.Add(next.Sub(at)+30*time.Second), next.Sub(at) < time.Hour && (!more || after.Sub(next) >= 23*time.Hour), "Mon 15:04"
	if next.Sub(at) >= 7*24*time.Hour {
		v.NextLayout = "Mon 2 Jan 15:04"
	}
	v.NextWords = next.Format(v.NextLayout)
}

// addRoutines gives s the round's routines, their runs and the cards
// they filed: #781, and #779 of the dependency update in Done. Due is
// Monday 05:40: the weekly bump files in 20 minutes, its last card #781
// done. Held is 06:00: run 15 is held, as #781 of run 14 is still open in
// Needs you.
func (s *labScene) addRoutines(now time.Time, held bool) {
	at := labMonday.Add(-20 * time.Minute)
	if held {
		at = labMonday
	}
	s.routinesAt = at
	run := func(rt policy.Routine, n int, trigger string, due time.Time, took time.Duration, outcome, note string, issue int64) factoryd.RoutineRun {
		r := factoryd.RoutineRun{Project: labCodeProject.Name, Routine: rt.Name, Run: n, Due: due, Started: due, Ended: due.Add(took), Trigger: trigger,
			Outcome: outcome, Note: note, Issue: issue}
		if issue > 0 {
			r.TaskID = labID(issue)
		}
		return r
	}
	week := func(n int) time.Time { return labMonday.AddDate(0, 0, 7*(n-15)) }
	thursday := labMonday.AddDate(0, 0, -4)
	s.runs = map[string][]factoryd.RoutineRun{
		labBump.Name: {
			run(labBump, 14, "cron", week(14), 51*time.Hour, "done", "", 781),
			run(labBump, 13, "cron", week(13), 33*time.Hour, "done", "", 742),
			run(labBump, 12, "cron", week(12), 146*time.Hour, "closed", "", 701),
			run(labBump, 11, "cron", week(11), 0, "skipped", "skipped once by sebastian", 0),
			run(labBump, 10, "cron", week(10), 4*time.Hour, "done", "", 655),
			run(labBump, 9, "cron", week(9), 25*time.Hour, "done", "", 630),
		},
		labTemplatePass.Name: {
			run(labTemplatePass, 1312, "cron", labMonday.Add(-57*time.Minute), 40*time.Second, "no change", "", 0),
			run(labTemplatePass, 1311, "cron", labMonday.Add(-117*time.Minute), 38*time.Second, "no change", "", 0),
		},
		labDeps.Name: {
			run(labDeps, 9, "cron", thursday, 26*time.Hour, "done", "", 779),
			run(labDeps, 8, "cron", thursday.AddDate(0, 0, -7), 5*time.Hour, "done", "", 741),
		},
		labAudit.Name: {run(labAudit, 4, "merges", labMonday.AddDate(0, 0, -12).Add(8*time.Hour+20*time.Minute), 100*time.Minute, "done", "", 702)},
	}
	s.runs[labDeps.Name][0].CostEUR, s.runs[labAudit.Name][0].CostEUR = 0.94, 1.37

	card := func(rt policy.Routine, r factoryd.RoutineRun, status, title, body string) factoryd.Task {
		track := policy.TrackDirect
		if rt.Files == policy.FilesHuman {
			// a human card's body ends in the line factoryd files it with
			track, body = "", body+"\n\n"+fmt.Sprintf("%s%s · run %d", factoryd.RoutineProvenance, rt.Name, r.Run)
		}
		t := labCard(now, r.Issue, status, track, at.Sub(r.Started), title, body)
		t.Source, t.Author, t.AuthorWriter = factoryd.SourceRoutine, "factory-agent", false
		if rt.Files == policy.FilesHuman {
			t.Kind, t.BudgetEUR, t.ModelAlias = "human", 0, ""
		}
		if !r.Ended.IsZero() {
			t = finished(t, now, at.Sub(r.Ended), r.CostEUR)
		}
		return t
	}
	bump, status781 := s.runs[labBump.Name], "done"
	if held {
		bump[0].Outcome, bump[0].Ended, status781 = "filed", time.Time{}, "waiting-human"
	}
	k781 := card(labBump, bump[0], status781, "Update the fixed versions of outside software every week", labBumpBrief)
	s.tasks = append(s.tasks, factoryd.BoardTask{Task: k781}, factoryd.BoardTask{Task: card(labDeps, s.runs[labDeps.Name][0], "done",
		"Dependency update: go.mod and package.json, patch and minor", "Update the dependencies and run the tests.")})
	var open *factoryd.Task
	if held {
		s.runs[labBump.Name] = append([]factoryd.RoutineRun{run(labBump, 15, "cron", labMonday, 0, "held", "held: #781 is still open", 0)}, bump...)
		open = &k781
	}

	view := func(rt policy.Routine, st factoryd.RoutineState) factoryd.RoutineView {
		v := factoryd.RoutineView{Project: labCodeProject.Name, Routine: rt, State: st, Column: "queued", Last: s.runs[rt.Name][0]}
		labNext(&v, now, at, at)
		if every := rt.MergesEvery(); every > 0 {
			v.MergesLeft = every - st.Merges
			v.NextWords = fmt.Sprintf("after %d more merges", v.MergesLeft)
		}
		return v
	}
	b := view(labBump, factoryd.RoutineState{Project: labCodeProject.Name, Routine: labBump.Name, Runs: s.runs[labBump.Name][0].Run})
	b.Open, b.Held = open, held
	s.routines = []factoryd.RoutineView{b,
		view(labTemplatePass, factoryd.RoutineState{Routine: labTemplatePass.Name, Runs: 1312}),
		view(labDeps, factoryd.RoutineState{Project: labCodeProject.Name, Routine: labDeps.Name, Runs: 9}),
		view(labAudit, factoryd.RoutineState{Project: labCodeProject.Name, Routine: labAudit.Name, Merges: 14, Runs: 4}),
	}
}

func idleScene(now time.Time) labScene {
	s := labScene{spend: 144.16, chatSpend: 6.14}
	done := []struct {
		issue int64
		title string
		age   time.Duration
		eur   float64
	}{
		{618, "Console polish: clamp board chip objectives, theme the scrollbar", 3 * time.Hour, 1.64},
		{617, "Chat form: center the Send button next to the two-row textarea", 5 * time.Hour, 0.41},
		{614, "Fresh-context and aged-read acceptance tests, the five defects fixed", 9 * time.Hour, 1.97},
		{611, "Live check 3.11: split pre-check runs on the parent diff", 14 * time.Hour, 0.88},
		{609, "README.md: extend the intro", 20 * time.Hour, 0.12},
		{607, "Chat proposals survive a restart: keep them in Postgres", 26 * time.Hour, 1.31},
		{606, "Pulse: recompute on a card's status change", 30 * time.Hour, 0.87},
		{603, "Board export: keep the nightly snapshots", 34 * time.Hour, 1.12},
		{601, "Costs: the day cap line under the table", 40 * time.Hour, 0.18},
		{600, "Chat: the Undo of a move restores the lane", 46 * time.Hour, 0.33},
		{597, "Gateway: retry a 529 from the provider with backoff", 52 * time.Hour, 2.00},
		{596, "Drawer: the session's chat", 60 * time.Hour, 0.61},
	}
	for i, d := range done {
		status := "done"
		if i == 10 {
			status = "failed"
		}
		k := finished(labCard(now, d.issue, status, "direct", d.age+50*time.Minute, d.title, "Done as the issue asks."), now, d.age, d.eur)
		s.tasks = append(s.tasks, factoryd.BoardTask{Task: k})
	}
	s.tasks = append([]factoryd.BoardTask{
		{Task: labCard(now, 455, "queued", "direct", 53*time.Hour, "Live check: close (Stage 16, 3.4)",
			"Close the stage's live check once the restart round has run.")},
		{Task: labCard(now, 178, "queued", "direct", 347*time.Hour, "Console: show the configuration version",
			"Show the commit of the configuration in force in the console's footer.")},
	}, s.tasks...)
	s.alerts = []factoryd.Alert{
		{ID: 62, Kind: factoryd.AlertMonthCap, Source: "100", RaisedAt: now.Add(-20 * time.Hour), Fingerprint: now.UTC().Format("2006-01") + "/100"},
		{ID: 55, Kind: factoryd.AlertMonthCap, Source: "80", RaisedAt: now.Add(-3 * 24 * time.Hour), Fingerprint: now.UTC().Format("2006-01") + "/80"},
		{ID: 37, Kind: factoryd.AlertMonthCap, Source: "50", RaisedAt: now.Add(-7 * 24 * time.Hour), Fingerprint: now.UTC().Format("2006-01") + "/50"},
	}
	return s
}

// criteriaScene is a plan every card of which ended with three test criteria
// partial: its criteria gap card holds a reviewer's long evidence, one
// unbroken file::test name in it, and asks on a page per promise.
func criteriaScene(now time.Time) labScene {
	plan := labCard(now, 1344, "done", "plan", 30*time.Hour, "Metrics: divide and conquer", "Twelve panels on the metrics page.")
	plan.PlanName = "divide and conquer"
	found := labCard(now, 1345, "done", "direct", 29*time.Hour, "Metrics: the panels' read model", "The figures behind the panels.")
	integ := labCard(now, 1346, "done", "direct", 28*time.Hour, "Metrics: the panels on the page", "Render the twelve panels.")
	found.Parent, found.Source, found.PlanKey = plan.ID, factoryd.SourcePlan, "foundation"
	integ.Parent, integ.Source, integ.PlanKey = plan.ID, factoryd.SourcePlan, "integration"
	criteria := []factoryd.PlanCriterion{
		{ID: "size_bound_escape", Kind: factoryd.CriterionTest, Claim: "the panel counts the cards over their size bound",
			Inputs: "a card over its bound, one unsized and one with no bound", Expected: "1 over, the unsized card counted as large"},
		{ID: "window_and_existing_figures", Kind: factoryd.CriterionTest, Claim: "the new panels keep the page's window and its old figures",
			Inputs: "GET /metrics for the last week", Expected: "twelve panels and the old figures unchanged"},
		{ID: "ledger_retry_integrity", Kind: factoryd.CriterionTest, Claim: "a retried session spends once in the ledger",
			Inputs: "one session answered twice", Expected: "one spend row"},
	}
	planJSON, _ := json.Marshal(factoryd.Plan{Summary: "Two cards: the read model, then the page.", Criteria: criteria,
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: factoryd.RoleFoundation, Title: "Metrics: the panels' read model", Size: "medium"},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "Metrics: the panels on the page", Size: "medium", DependsOn: []string{"foundation"}},
		}})
	// the gate ran at main's head for the plan as it stands, so the review's
	// rows judge main
	marks := []string{found.ID + ":done", integ.ID + ":done"}
	slices.Sort(marks)
	ran := labEvent(1344, factoryd.EventCriteriaGateRun, "factoryd", factoryd.ViaFactoryd, now.Add(-5*time.Minute),
		map[string]any{"task": integ.ID, "pr": 0, "cards": "rev 0 " + strings.Join(marks, " "), "outcome": "ran"})
	return withRequestCases(labScene{
		tasks:  []factoryd.BoardTask{{Task: plan}, {Task: found}, {Task: integ}},
		events: []factoryd.Event{ran},
		plans:  map[string][]factoryd.PlanRevision{plan.ID: {{TaskID: plan.ID, Revision: 0, Plan: planJSON, SHA256: "sha-lab", CreatedAt: now.Add(-30 * time.Hour)}}},
		criteria: map[string][]factoryd.CriterionVerdict{integ.ID: {
			{Criterion: "size_bound_escape", Verdict: "partial", Kind: factoryd.CriterionTest, Source: "review",
				Evidence: "acceptance/divide_size_sessions_test.go adds the named proof using authenticated real-console HTML with both fake figures and actual PGStore. It seeds no missing-bound or unsized cases."},
			{Criterion: "window_and_existing_figures", Verdict: "partial", Kind: factoryd.CriterionTest, Source: "review",
				Evidence: "acceptance/divide_review_planning_test.go::TestDivideConquerMetricsCompatibility checks the heading, twelve mproof markers, proof labels, unauthenticated denial and the default UTC range. However, acceptance/divide_rig_test.go::accPanelsReport leaves legacy figures unset."},
			{Criterion: "ledger_retry_integrity", Verdict: "partial", Kind: factoryd.CriterionTest, Source: "review",
				Evidence: "acceptance/divide_ledger_test.go adds the named test, but exercises only SettleSpendFinal, SessionAnswered starts and AutoMergeNote readings."},
		}},
		approvals: []factoryd.ApprovalRequest{{ID: 1040, Kind: factoryd.ApprovalCriteria, TaskID: plan.ID, Project: "sf/code", Status: "pending",
			Reason: "criteria not met once every card of the plan ended: size_bound_escape, window_and_existing_figures, ledger_retry_integrity",
			Spec:   json.RawMessage(`{"revision":0,"task":"` + integ.ID + `"}`), CreatedAt: now.Add(-3 * time.Minute)}},
	})
}

// withRequestCases is scene s with the case each of its pending requests
// opens, as openRequestCase opens it, so its card asks on its pages.
func withRequestCases(s labScene) labScene {
	s.cases = map[string][]factoryd.Case{}
	for _, a := range s.approvals {
		k, err := factoryd.RequestCase(a)
		if err != nil {
			panic(err)
		}
		k.ID, k.Status = 7000+a.ID, factoryd.CaseAtHuman
		s.cases[a.TaskID] = append(s.cases[a.TaskID], k)
	}
	return s
}

// humanScene is humanRig's board, pages_ok's artifact one unbroken line
// of 300 characters, its human promises each asking on its page.
func humanScene(time.Time) labScene {
	s := humanBoard()
	s.objects[factoryd.ArtifactKey("t-int", "pages_ok")] = pagesOK(strings.Repeat("smallmediumlarge", 19)[:300])
	return withRequestCases(s)
}

// historyScene is the idle board after a busy week: 320 more cards
// finished, one every 30 minutes, every seventh failed, more than the
// Done column reads at once.
func historyScene(now time.Time) labScene {
	s := idleScene(now)
	titles := []string{"Board: keep the column's scroll across a swap", "Gateway: log the provider's request id",
		"Costs: the week's total under the table", "Drawer: link the pull request's checks", "Chat: the thread list's unread dot",
		"Intake: refuse an issue without a body", "Pulse: name the oldest waiting card", "Alerts: group a flapping rule's alerts"}
	for i := range 320 {
		status := "done"
		if i%7 == 6 {
			status = "failed"
		}
		age := time.Duration(i+1) * 30 * time.Minute
		s.tasks = append(s.tasks, factoryd.BoardTask{Task: finished(labCard(now, int64(1319-i), status, "direct", age+40*time.Minute,
			titles[i%len(titles)], "Done as the issue asks."), now, age, 0.25)})
	}
	return s
}

func fireScene(now time.Time) labScene {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	s := labScene{drawer: labID(620), spend: 97.30, chatSpend: 3.20, today: 20, dayHit: true, backstop: &factoryd.Backstop{SpendUSD: 1875, MaxUSD: 1875, ResetAt: labMonthTurn(now)},
		objects: map[string]string{}}

	stale := labCard(now, 619, "running", "direct", 90*time.Minute, "Load test: the event stream under 200 followers",
		"Open 200 followers on one project's stream and measure the heartbeat's board reads.")
	stale.Gate, stale.GateSince, stale.SpentEUR = factoryd.GateSession, at(41*time.Minute), 0.88
	s.objects["sessions/"+stale.ID+"/timeline.jsonl"] = jsonl(map[string]any{"step": "session_start", "time": stamp(ago(41 * time.Minute)),
		"session": "s-1", "model": "small", "attempt": 1})

	near := labCard(now, 620, "running", "direct", 65*time.Minute, "Pulse: name the failed cards first",
		"A pulse that lists a failure after the running cards hides it; name failed cards first.")
	near.PRNumber, near.Gate, near.GateSince, near.SpentEUR, near.ModelAlias = 622, factoryd.GateSession, at(14*time.Minute), 1.95, "big"
	tl := pushedTimeline(near.CreatedAt, "small", "test")
	tl = append(tl, map[string]any{"step": "session_start", "time": stamp(ago(14 * time.Minute)), "session": "s-2", "model": "big", "attempt": 2})
	s.objects["sessions/"+near.ID+"/timeline.jsonl"] = jsonl(tl...)
	s.objects["sessions/"+near.ID+"/s-2.jsonl"] = jsonl(
		map[string]any{"time": stamp(ago(13 * time.Minute)), "kind": "model_call", "detail": map[string]any{"text": "The test job failed on TestPulseOrder: the failed card comes second. Sorting the bullets by state first."}},
		map[string]any{"time": stamp(ago(5 * time.Minute)), "kind": "model_call", "detail": map[string]any{"text": "1.95 of 2.00 EUR spent; I push this fix and stop here."}},
	)

	refused := func(d time.Duration) string {
		return jsonl(
			map[string]any{"step": "session_start", "time": stamp(ago(d + 2*time.Minute)), "session": "s-1", "model": "big", "attempt": 1},
			map[string]any{"step": "session_end", "time": stamp(ago(d)), "session": "s-1", "attempt": 1, "outcome": "provider_refused"},
			map[string]any{"step": factoryd.StepProviderRefused, "time": stamp(ago(d)), "status": 429, "reason": "budget exhausted", "backoff_s": 120},
		)
	}
	wait1 := labCard(now, 615, "running", "direct", 25*time.Minute, "Gateway: count the provider's 429s per model",
		"Count each refusal per model alias so the pulse can name a provider that is down.")
	wait1.Gate, wait1.GateSince, wait1.SpentEUR, wait1.ModelAlias = factoryd.GateProvider, at(2*time.Minute), 0.06, "big"
	s.objects["sessions/"+wait1.ID+"/timeline.jsonl"] = refused(2 * time.Minute)
	wait2 := labCard(now, 621, "running", "direct", 18*time.Minute, "Review: retry the review on a provider refusal",
		"A refused review call fails the gate; retry it after the provider's backoff.")
	wait2.Gate, wait2.GateSince, wait2.SpentEUR, wait2.ModelAlias = factoryd.GateProvider, at(1*time.Minute), 0.02, "big"
	s.objects["sessions/"+wait2.ID+"/timeline.jsonl"] = refused(time.Minute)

	capped := factoryd.BoardTask{Task: labCard(now, 610, "waiting-human", "direct", 5*time.Hour, "Board export: import a snapshot back",
		"Read a nightly snapshot back into an empty database; every card keeps its lane and its accent."),
		Escalation: "the session cap is reached: every finding sent to the agent so far goes to a human\n\n" +
			"- acceptance: TestExportRoundTrip fails on the second import\n- review: the importer drops a card's accent",
		EscalatedAt: ago(12 * time.Minute), AskCase: 66}
	capped.SpentEUR, capped.ModelAlias, capped.Usage.Attempts = 1.48, "big", 3

	queued := factoryd.BoardTask{Task: labCard(now, 623, "waiting-deps", "direct", 50*time.Minute, "Board export: document the snapshot format",
		"Describe the snapshot's JSON in docs/export.md."), WaitingOn: "#610"}
	f1 := finished(labCard(now, 604, "failed", "direct", 4*time.Hour, "Export: GitHub pull requests for merged cards",
		"Open a GitHub pull request for every card merged since the export's last run."), now, 70*time.Minute, 2.00)
	f1.ModelAlias = "big"
	f2 := finished(labCard(now, 609, "failed", "direct", 3*time.Hour, "Fresh-context and aged-read acceptance tests",
		"Add the acceptance tests for a fresh context and an aged read."), now, 35*time.Minute, 1.21)
	done := finished(labCard(now, 602, "done", "direct", 7*time.Hour, "Costs: the day cap line under the table",
		"Show today's spend against the day cap under the costs table."), now, 6*time.Hour, 0.18)
	s.tasks = []factoryd.BoardTask{capped, {Task: stale}, {Task: near}, {Task: wait1}, {Task: wait2}, queued, {Task: f1}, {Task: f2}, {Task: done}}
	s.addRoutines(now, true)

	monthly := 8.99
	s.approvals = []factoryd.ApprovalRequest{{ID: 67, Kind: factoryd.ApprovalResource, TaskID: stale.ID, Project: "sf/code", Status: "pending",
		MonthlyEUR: &monthly, CreatedAt: ago(38 * time.Minute),
		Reason: "load test (beyond the envelope: a lease of 300 minutes exceeds the envelope's 4 h)",
		Spec: json.RawMessage(`{"server_type":"cx33","purpose":"load test of the event stream","lease_minutes":300,"volume_gb":0,"location":"fsn1",` +
			`"reservation_eur":0.072,"hourly_eur":0.0144,"beyond_envelope":["a lease of 300 minutes exceeds the envelope's 4 h"]}`)}}
	s.events = []factoryd.Event{
		labStatus(619, "running", factoryd.GateSession, ago(41*time.Minute)),
		labStatus(620, "running", factoryd.GateSession, ago(14*time.Minute)),
		labEvent(620, factoryd.EventCardSteered, "sebastian", factoryd.ViaButton, ago(4*time.Minute), map[string]any{"text": "Push what you have."}),
		labStatus(615, "running", factoryd.GateProvider, ago(2*time.Minute)),
		labStatus(621, "running", factoryd.GateProvider, ago(time.Minute)),
		labEvent(610, factoryd.EventQuestionAsked, factoryd.FactoryDecider, factoryd.ViaFactoryd, ago(12*time.Minute), nil),
		labEvent(623, factoryd.EventDependencySet, "sebastian", factoryd.ViaButton, ago(20*time.Minute), nil),
		labStatus(604, "failed", "", ago(70*time.Minute)),
		labStatus(609, "failed", "", ago(35*time.Minute)),
	}
	s.alerts = []factoryd.Alert{
		{ID: 66, Kind: factoryd.AlertInfoRequest, Source: "cap", TaskID: capped.ID, RaisedAt: ago(12 * time.Minute)},
		{ID: 65, Kind: factoryd.AlertSupervisorTrip, Source: "same_failure", TaskID: f2.ID, RaisedAt: ago(50 * time.Minute),
			ResolvedAt: at(49 * time.Minute), Verdict: factoryd.VerdictReal, ResolvedBy: "supervisor",
			Detail: map[string]any{"action": "fail", "diagnosis": "the same assertion failed in three sessions"}},
		{ID: 64, Kind: factoryd.AlertMonthCap, Source: "80", RaisedAt: ago(5 * time.Hour), Fingerprint: now.UTC().Format("2006-01") + "/80"},
	}
	return s
}

func quietScene(now time.Time) labScene {
	s := labScene{drawer: labID(624), spend: 4.10, chatSpend: 0.40, objects: map[string]string{}}
	run := labCard(now, 624, "running", "direct", 16*time.Minute, "README.md: extend the intro",
		"Say in the first paragraph what the factory is for and who runs it.")
	run.Gate, run.GateSince, run.SpentEUR = factoryd.GateSession, &run.CreatedAt, 0.22
	s.objects["sessions/"+run.ID+"/timeline.jsonl"] = jsonl(map[string]any{"step": "session_start", "time": stamp(now.Add(-15 * time.Minute)),
		"session": "s-1", "model": "small", "attempt": 1})
	s.objects["sessions/"+run.ID+"/s-1.jsonl"] = jsonl(map[string]any{"time": stamp(now.Add(-14 * time.Minute)), "kind": "model_call",
		"detail": map[string]any{"text": "Reading README.md and docs/overview.md first."}})
	roll := labCard(now, 626, "running", "direct", 9*time.Minute, "roll 5e1f0a2: factoryd, gateway, worker, ci-runner", "Roll the merged changes.")
	roll.Source = factoryd.SourceRoll
	merged := finished(labCard(now, 623, "merged", "direct", 2*time.Hour, "Footer: link the licence", "Link the licence in the footer."), now, time.Hour, 0.12)
	merged.PRNumber = 623
	// the chain carries #625's change: its face names the run, its
	// Activity tab reads it (C38)
	carry := finished(labCard(now, 625, "merged", "direct", 40*time.Minute, "Console: the chain's steps on the card",
		"A merged card's face names the run that carries its change; its Activity tab reads the chain behind it."), now, 20*time.Minute, 0.15)
	carry.PRNumber = 625
	covered := finished(labCard(now, 622, "done", "direct", 4*time.Hour, "Chat form: center the Send button next to the two-row textarea",
		"The Send button sits at the textarea's top edge; center it on the two rows."), now, 3*time.Hour, 0.41)
	covered.PRNumber = 622
	s.tasks = []factoryd.BoardTask{{Task: run}, {Task: roll}, {Task: merged, ChainState: "success", RollID: roll.ID, RollIssue: 626},
		{Task: carry, ChainState: "pending", ChainRun: 3251},
		{Task: covered, ChainState: "success", ChainRun: 3248, ChainGreen: 3248, ChainGreenAt: now.Add(-3*time.Hour + 25*time.Minute)},
		{Task: finished(labCard(now, 621, "done", "direct", 6*time.Hour, "Costs: the day cap line under the table",
			"Show today's spend against the day cap under the costs table."), now, 5*time.Hour, 0.18)},
		{Task: finished(labCard(now, 620, "done", "direct", 9*time.Hour, "Console: show the configuration version",
			"Show the commit of the configuration in force in the console's footer."), now, 8*time.Hour, 0.33)},
	}
	s.chain = map[string]factoryd.ChainFacts{"sf/code 625": {CarryRun: 3251, CarryStatus: "pending",
		CarryAt: now.Add(-14 * time.Minute), HeadRun: 3260, HeadStatus: "success", HeadAt: now.Add(-10 * time.Minute)}}
	s.config = &policy.ProjectConfig{Repository: "sf/code", MergeRule: "human", Objects: "seed",
		Agents: "coder", Process: "spec", Namespaces: []string{"factory"},
		Chain: policy.ChainConfig{Requires: []string{"factory/roll"}}}
	s.events = []factoryd.Event{labStatus(624, "running", factoryd.GateSession, now.Add(-3*time.Minute))}
	return s
}

// TestLabMetricsScene pins the deck's demo rows the metrics scenario
// seeds (round 13, C30): every value, its move, and the shape of its
// weeks as the deck's spark words read.
func TestLabMetricsScene(t *testing.T) {
	scene, ok := labScenes["metrics"]
	if !ok {
		t.Fatal("labScenes lacks a metrics scenario")
	}
	s := scene(time.Now())
	m := s.metrics
	if m.Repository != "sf/code" {
		t.Fatalf("repository = %q, want sf/code", m.Repository)
	}
	if !m.From.AddDate(0, 0, 27).Equal(m.To) {
		t.Errorf("window %s to %s, want 28 days", m.From, m.To)
	}
	for _, c := range []struct {
		name        string
		fig         factoryd.Figure
		value, prev float64
		first, last float64
	}{
		{"deploys", m.Deploys, 23, 21, 16, 23},
		{"lead time", m.LeadTime, 12000000, 13500000, 16800000, 12000000},
		{"card cycle", m.CardCycle, 21900000, 19500000, 18600000, 21900000},
		{"throughput", m.Throughput, 31, 25, 21, 31},
		{"change failure", m.ChangeFailure, 0.06, 0.08, 0.11, 0.06},
		{"time to restore", m.TimeToRestore, 34200000, 37800000, 44400000, 34200000},
		{"spend", m.Spend, 87.4, 82.6, 61.2, 87.4},
		{"per card", m.PerCard, 2.6, 2.9, 3.4, 2.6},
		{"interventions", m.Interventions, 1.4, 1.7, 1.9, 1.4},
		{"human-blocked", m.HumanBlocked, 0.18, 0.22, 0.24, 0.18},
		{"review acceptance", m.ReviewAcceptance, 0.824, 0.794, 0.74, 0.824},
	} {
		if !c.fig.Has || !c.fig.PrevHas {
			t.Errorf("%s: has %v/%v, want both", c.name, c.fig.Has, c.fig.PrevHas)
		}
		if c.fig.Value != c.value || c.fig.Prev != c.prev {
			t.Errorf("%s = %v from %v, want %v from %v", c.name, c.fig.Value, c.fig.Prev, c.value, c.prev)
		}
		if c.fig.Weeks[0] != c.first || c.fig.Weeks[6] != c.last {
			t.Errorf("%s weeks run %v..%v, want %v..%v", c.name, c.fig.Weeks[0], c.fig.Weeks[6], c.first, c.last)
		}
	}
	// the deck's flat sparks seed equal weeks: a one-unit wiggle on small
	// counts swings the whole band under the widen rule and reads as motion
	for _, c := range []struct {
		name  string
		fig   factoryd.Figure
		value float64
	}{
		{"tokens / card", m.TokensPerCard, 84000},
		{"escalations", m.Escalations, 5},
	} {
		if !c.fig.Has || c.fig.PrevHas {
			t.Errorf("%s: has %v, prevHas %v, want a value with no move", c.name, c.fig.Has, c.fig.PrevHas)
		}
		if c.fig.Value != c.value {
			t.Errorf("%s = %v, want %v", c.name, c.fig.Value, c.value)
		}
		if c.fig.Weeks[0] != c.fig.Weeks[6] {
			t.Errorf("%s: a flat spark runs %v..%v", c.name, c.fig.Weeks[0], c.fig.Weeks[6])
		}
	}
	if !m.SelfDeploys.Has || !m.SelfDeploys.PrevHas || m.SelfDeploys.Value != 2 || m.SelfDeploys.Prev != 1 {
		t.Errorf("self-deploys = %v from %v (has %v, prevHas %v), want 2 from 1", m.SelfDeploys.Value, m.SelfDeploys.Prev, m.SelfDeploys.Has, m.SelfDeploys.PrevHas)
	}
	if m.SelfDeploys.Weeks[0] == m.SelfDeploys.Weeks[6] {
		t.Error("self-deploys: the deck's low ticks read as a flat line")
	}
	if !m.RevertedRefiled.Has || m.RevertedRefiled.Reverted != 2 || m.RevertedRefiled.Refiled != 1 {
		t.Errorf("reverted · refiled = %v · %v (has %v)", m.RevertedRefiled.Reverted, m.RevertedRefiled.Refiled, m.RevertedRefiled.Has)
	}
	if len(m.ModelSpend) != 2 || m.ModelSpend[0] != (factoryd.MixShare{Alias: "big", Share: 89}) || m.ModelSpend[1] != (factoryd.MixShare{Alias: "small", Share: 11}) {
		t.Fatalf("model spend = %+v", m.ModelSpend)
	}
	d := m.DiffSize
	if !d.Has || d.Files != 9 || d.Insertions != 240 || d.Deletions != 95 {
		t.Errorf("diff size = %v", d)
	}
	if c := m.ChatWork; c.Calls != 312 || c.Minutes != 41 || c.PrevCalls != 274 {
		t.Errorf("chat tool work = %v", c)
	}
}

// metricsScene is the busy board with the project's metrics page seeded
// by the deck's demo rows (round 13, C30).
func metricsScene(now time.Time) labScene {
	s := busyScene(now)
	s.metrics = labMetricsReport(now)
	return s
}

// labMetricsReport is the deck's demo report: every figure of the five
// sections, its weeks traced as the deck's spark words read, the / week
// rows' moves week-over-week (the deck's demo moves were invented). The
// flat sparks seed equal weeks — a one-unit wiggle on small counts
// swings the whole band under the widen rule and reads as motion.
func labMetricsReport(now time.Time) factoryd.MetricsReport {
	move := func(value, prev float64, weeks [7]float64) factoryd.Figure {
		return factoryd.Figure{Value: value, Prev: prev, Has: true, PrevHas: true, Weeks: weeks}
	}
	flat := func(value float64) factoryd.Figure {
		return factoryd.Figure{Value: value, Has: true, Weeks: [7]float64{value, value, value, value, value, value, value}}
	}
	return factoryd.MetricsReport{
		Repository:    "sf/code",
		From:          now.AddDate(0, 0, -27),
		To:            now,
		Deploys:       move(23, 21, [7]float64{16, 17, 15, 18, 19, 21, 23}),
		LeadTime:      move(12000000, 13500000, [7]float64{16800000, 16200000, 15600000, 15000000, 13800000, 12900000, 12000000}),
		CardCycle:     move(21900000, 19500000, [7]float64{18600000, 19200000, 20100000, 19800000, 21000000, 21600000, 21900000}),
		Throughput:    move(31, 25, [7]float64{21, 23, 25, 26, 28, 29, 31}),
		ChangeFailure: move(0.06, 0.08, [7]float64{0.11, 0.10, 0.09, 0.08, 0.07, 0.06, 0.06}),
		RevertedRefiled: factoryd.RevertedRefiled{Reverted: 2, Refiled: 1, Prev: [2]float64{2, 1}, Has: true,
			Weeks: [7]float64{2, 2, 2, 2, 2, 2, 2}},
		TimeToRestore: move(34200000, 37800000, [7]float64{44400000, 42000000, 40200000, 38400000, 36600000, 35400000, 34200000}),
		Spend:         move(87.4, 82.6, [7]float64{61.2, 68.4, 74.9, 71.8, 79.2, 82.6, 87.4}),
		PerCard:       move(2.6, 2.9, [7]float64{3.4, 3.3, 3.1, 3.0, 2.9, 2.7, 2.6}),
		TokensPerCard: flat(84000),
		ModelSpend:    []factoryd.MixShare{{Alias: "big", Share: 89}, {Alias: "small", Share: 11}},
		ServedBy: []factoryd.MixShare{
			{Alias: "zai/glm-5.3", Share: 71},
			{Alias: "dashscope/qwen3.8-max", Share: 18},
			{Alias: "zai/glm-5.3-flash", Share: 9},
			{Alias: "other", Share: 2},
		},
		Interventions:  move(1.4, 1.7, [7]float64{1.9, 1.8, 1.7, 1.6, 1.5, 1.5, 1.4}),
		Escalations:    flat(5),
		EscalatedShare: move(0.16, 0.19, [7]float64{0.23, 0.22, 0.21, 0.20, 0.19, 0.18, 0.16}),
		CasesPerCard:   move(1.6, 1.9, [7]float64{2.1, 2.0, 2.0, 1.9, 1.8, 1.7, 1.6}),
		CasesByRung:    factoryd.CasesByRung{Rung: [4]float64{0.4, 0.2, 0.15, 0.2}, Withdrawn: 0.05, Prev: [5]float64{0.3, 0.2, 0.2, 0.25, 0.05}, Has: true, Weeks: [7]float64{0.7, 0.7, 0.72, 0.74, 0.75, 0.75, 0.75}},
		HumanWait:      move(5400000, 7200000, [7]float64{9000000, 8400000, 7800000, 7200000, 6600000, 6000000, 5400000}),
		CaseMoney:      factoryd.CaseMoneyFigure{AfterEUR: 1.2, ResolveEUR: 0.8, Prev: [2]float64{1.5, 0.9}, Has: true, PrevHas: true},
		ToolSpend:      move(0.42, 0.37, [7]float64{0.28, 0.31, 0.35, 0.33, 0.36, 0.37, 0.42}),
		ToolMix: []factoryd.MixShare{
			{Alias: "web_scrape", Share: 61},
			{Alias: "web_search", Share: 35},
			{Alias: "fal_run", Share: 4},
		},
		HumanBlocked:     move(0.18, 0.22, [7]float64{0.24, 0.23, 0.22, 0.21, 0.20, 0.19, 0.18}),
		ReviewAcceptance: move(0.824, 0.794, [7]float64{0.74, 0.76, 0.77, 0.78, 0.79, 0.80, 0.824}),
		SelfDeploys:      move(2, 1, [7]float64{1, 2, 1, 1, 2, 1, 2}),
		DiffSize: factoryd.DiffSize{Files: 9, Insertions: 240, Deletions: 95, Prev: [3]float64{9, 240, 95}, Has: true,
			Weeks: [7]float64{9, 9, 9, 9, 9, 9, 9}},
		ChatWork: factoryd.ChatWork{Calls: 312, Minutes: 41, PrevCalls: 274, PrevMinutes: 36,
			Weeks: [7]float64{238, 251, 262, 274, 288, 299, 312}},
	}
}

func TestSeedSceneProject(t *testing.T) {
	r := newRig(t)
	t.Cleanup(func() { labFiles = labPRFiles })
	now := time.Now()
	cfg := policy.ProjectConfig{Repository: "nord/booking", MergeRule: "auto"}
	s := labScene{project: labProject{"nord-booking", "nord/booking", "maria"}, remote: "nord/booking-mirror", github: "in sync",
		projects: []factoryd.Project{{Name: "nord-booking", Repository: "nord/booking"}}, config: &cfg, monthCap: 40,
		prFiles: map[string]string{"/p": "x"},
		events:  []factoryd.Event{labEvent(1, factoryd.EventTaskStatus, "factory", factoryd.ViaFactoryd, now.Add(-time.Minute), nil)},
		chat:    []factoryd.ChatMessage{{Role: "user", Content: "hello", At: now.Add(-time.Minute)}}}
	r.seedScene(s)
	if got := r.events.rows[0].Repository; got != "nord/booking" {
		t.Fatalf("event repository %q, want nord/booking", got)
	}
	if _, ok := r.chat.msgs["nord/booking maria"]; !ok {
		t.Fatalf("chat keyed %v, want nord/booking maria", slices.Collect(maps.Keys(r.chat.msgs)))
	}
	if got := r.ledger.files["nord-booking"]; got.MergeRule != "auto" || len(r.ledger.files) != 1 {
		t.Fatalf("ledger files %v, want only nord-booking with merge rule auto", r.ledger.files)
	}
	if len(r.projects.rows) != 1 || r.projects.rows[0].Name != "nord-booking" {
		t.Fatalf("projects %v, want the scene's one", r.projects.rows)
	}
	if got := r.ledger.monthCaps["nord-booking"]; got != 40 {
		t.Fatalf("month cap %v, want 40", got)
	}
	if got := labFiles["/p"]; got != "x" || len(labFiles) != 1 {
		t.Fatalf("pull request files %v, want only /p", labFiles)
	}
	if got := r.repoWriters["nord/booking"]; !slices.Equal(got, []string{"maria"}) {
		t.Fatalf("writers %v, want maria", got)
	}
	if got := r.mirrors.rows["nord-booking "+factoryd.MirrorExport].Remote; got != "nord/booking-mirror" {
		t.Fatalf("mirror remote %q, want nord/booking-mirror", got)
	}
	if _, ok := r.resources.standing["nord/booking"]; !ok {
		t.Fatalf("standing keyed %v, want nord/booking", slices.Collect(maps.Keys(r.resources.standing)))
	}

	r.seedScene(labScene{github: "in sync"})
	if len(r.projects.rows) != len(labProjects()) {
		t.Fatalf("empty scene: %d projects, want %d", len(r.projects.rows), len(labProjects()))
	}
	if got := r.ledger.monthCaps["ai-software-factory-code"]; got != 120 {
		t.Fatalf("empty scene: month cap %v, want 120", got)
	}
	if len(labFiles) != len(labPRFiles) {
		t.Fatalf("empty scene: %d pull request files, want %d", len(labFiles), len(labPRFiles))
	}
	if got := r.repoWriters["sf/code"]; !slices.Equal(got, []string{"sebastian"}) {
		t.Fatalf("empty scene: writers %v, want sebastian", got)
	}
	if got := r.mirrors.rows["ai-software-factory-code "+factoryd.MirrorExport].Remote; got != "sebastianrueckerai/ai-software-factory-code" {
		t.Fatalf("empty scene: mirror remote %q", got)
	}
	if _, ok := r.resources.standing["demo-app/demo-app"]; !ok {
		t.Fatalf("empty scene: standing keyed %v", slices.Collect(maps.Keys(r.resources.standing)))
	}
}

// No scene seeds the inbox as the human's current thread, a state the
// store's check forbids: the page lands on a thread of their own, and a
// scene shows the inbox the way a human opens it, by its row.
func TestLabScenesLandOnAThreadOfTheirOwn(t *testing.T) {
	r := newRig(t)
	t.Cleanup(func() { labFiles = labPRFiles })
	for name, scene := range labScenes {
		s := scene(time.Now())
		r.seedScene(s)
		p := cmp.Or(s.project, labCodeProject)
		k := p.Repository + " " + p.Login
		if in, ok := r.chat.inboxes[k]; ok && r.chat.started[k] == in.Number {
			t.Errorf("the %s scene seeds the inbox, thread %d, as current", name, in.Number)
		}
	}
}

// The busy scene's drawer card 606 carries its session supervisor's
// check-in: the Activity tab shows the redirect its no_write trip's alert
// is resolved by. The plan children of plan #531 show their objective's
// headline as their title, their key on the plan chip; no face shows a
// bare key.
func TestBusySceneCheckinAndChildTitles(t *testing.T) {
	r := newRig(t)
	r.seedScene(busyScene(time.Now()))
	ck, _ := r.loggedIn(t)
	activity := drawer(t, r, ck, labID(606), "activity")
	if want := `<td>checkin</td><td><strong>redirect</strong>: stop rereading console.css; run the failing acceptance test</td>`; !strings.Contains(activity, want) {
		t.Errorf("card 606's activity lacks %s:\n%s", want, activity)
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for _, tc := range []struct {
		issue int64
		title string
	}{
		{533, "Drawer: the Files tab lists the pull request&#39;s changes"},
		{532, "Drawer: the Overview tab"},
		{534, "Drawer: the session&#39;s chat"},
		{535, "Drawer: the Activity tab"},
	} {
		if got := titleOf(t, body, labID(tc.issue)); got != tc.title {
			t.Errorf("child #%d's title %q, want its headline %q", tc.issue, got, tc.title)
		}
	}
	// the three children in play (#606, #617, #533) name the plan as their
	// place, a link that opens the plan's card
	for _, issue := range []int64{606, 617, 533} {
		if face := faceOf(t, body, labID(issue)); !strings.Contains(face, `<span class="it place"><a class="ref-link" href="#card=ai-software-factory-code/531">card chips</a>`) {
			t.Errorf("child #%d does not name plan #531 as its place:\n%s", issue, face)
		}
	}
	for _, key := range []string{"drawer-files", "drawer-overview", "drawer-chat", "drawer-activity"} {
		if n := strings.Count(body, ">"+key+"</a>") + strings.Count(body, ">"+key+"</strong>"); n != 0 {
			t.Errorf("%d faces title child %s by its bare key", n, key)
		}
	}
}

// TestLabDocumentScene pins the document scenario (roadmap 280): seeding
// lands the open thread whose latest answer names the build plan, a
// driven turn on its scripted reply calls show_doc on the plan — the
// block, then the plan's view event — and the scenario list names it.
func TestLabDocumentScene(t *testing.T) {
	r := newRig(t)
	withDocs(t, r, labDocs)
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs", Confirm: []string{}}
	g := &chatGateway{t: t, lenient: true}
	model := httptest.NewServer(g)
	t.Cleanup(model.Close)
	r.c.cfg.Operator = &factoryd.OperatorModel{GatewayURL: model.URL, Token: "lab"}
	r.gateway = g
	if _, err := r.labSeed("document"); err != nil {
		t.Fatalf("labSeed(document): %v", err)
	}
	msgs := r.chat.msgs["sf/code sebastian"]
	if len(msgs) == 0 || msgs[len(msgs)-1].Content != "The backlog plan is docs/plans/2026-09-24-build-plan.md." {
		t.Fatalf("the open thread's latest answer does not name the plan: %+v", msgs)
	}
	ck, s := r.loggedIn(t)
	_, ev, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"open it"}})
	at := slices.IndexFunc(ev, func(e string) bool {
		return strings.HasPrefix(e, "tool ") && strings.Contains(e, `"duration_ms":0,"name":"show_doc"`)
	})
	if at < 0 {
		t.Fatalf("the turn holds no show_doc block:\n%s", strings.Join(ev, "\n"))
	}
	if !strings.Contains(ev[at], "docs/plans/2026-09-24-build-plan.md is open in your document view.") {
		t.Errorf("the block's result does not name the open:\n%s", ev[at])
	}
	if at+1 >= len(ev) || ev[at+1] != `view {"doc":"docs/plans/2026-09-24-build-plan.md"}` {
		t.Errorf("the plan's view event does not follow the block:\n%s", strings.Join(ev, "\n"))
	}
	if _, err := r.labSeed("nonsense"); err == nil || !strings.Contains(err.Error(), "document") {
		t.Errorf("the scenario list does not name document: %v", err)
	}
}

// casesScene is the busy board with the Needs you column as cases: #603
// holds four cases at the human, #610 one, and #611 waits at the month
// cap, whose Not now names the cap's turn.
func casesScene(now time.Time) labScene {
	s := busyScene(now)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	capped := factoryd.BoardTask{Task: labCard(now, 610, "waiting-human", "direct", 3*time.Hour, "Board export: import a snapshot back",
		"Read a snapshot written by the export and restore its cards."), Escalation: "the card used its 3 sessions", EscalatedAt: ago(12 * time.Minute),
		Choices: []string{"Grant one session", "Back to the planner", "Close the card"}, QuestionComment: 1105,
		Question: &factoryd.HumanQuestion{Ask: "#610 used its 3 sessions, and 2 findings are still open.", Choices: []factoryd.QuestionChoice{
			{Value: "grant", Label: "Grant one session"}, {Value: "park", Label: "Back to the planner"}, {Value: "close", Label: "Close the card"}}}}
	capped.SpentEUR = 1.48
	monthCap := factoryd.BoardTask{Task: labCard(now, 611, "waiting-human", "direct", 2*time.Hour, "Costs page: a from and a to date",
		"Give the costs page a from and a to date, both UTC days, both included."),
		Escalation: "the month cap cannot fund a call: Reset the month's count in the console's status panel, or raise the month cap in policy.yaml by a commit, " +
			"and answer, or wait for the next UTC month and answer.", EscalatedAt: ago(40 * time.Minute)}
	monthCap.SpentEUR = 0.92
	s.tasks = append(s.tasks, capped, monthCap)
	// card #603's question is its newest case's: the budget floor's
	for i := range s.tasks {
		if s.tasks[i].ID == labID(603) {
			s.tasks[i].QuestionComment = 1104
			s.tasks[i].Question = &factoryd.HumanQuestion{Ask: "The card's budget cannot fund the next session.", Choices: []factoryd.QuestionChoice{
				{Value: "fund", Label: "Fund the card"}, {Value: "park", Label: "Park it"}, {Value: "close", Label: "Close the card"}}}
		}
	}
	at := func(id int64, task string, kind factoryd.CaseKind, d time.Duration, problem string) factoryd.Case {
		return factoryd.Case{ID: id, TaskID: task, Repository: "sf/code", Kind: kind, Status: factoryd.CaseAtHuman, Problem: problem, OpenedAt: ago(d), CommentID: 1000 + id}
	}
	capCase := at(105, labID(610), factoryd.CaseSessionCap, 12*time.Minute, "#610 used its 3 sessions, and 2 findings are still open.")
	capCase.Money = &factoryd.CaseMoney{Kind: "session_cap", BudgetEUR: 2, SpentEUR: 1.48, Buys: "one more session"}
	s.cases = map[string][]factoryd.Case{
		labID(603): {
			at(101, labID(603), factoryd.CaseAgentEscalate, 95*time.Minute, "Which store keeps the nightly board snapshots?"),
			at(102, labID(603), factoryd.CaseSessionCap, 70*time.Minute, "#603 used its 3 sessions."),
			at(103, labID(603), factoryd.CaseGateStop, 40*time.Minute, "The checks wait stopped on a pending run."),
			at(104, labID(603), factoryd.CaseBudgetFloor, 28*time.Minute, "The card's budget cannot fund the next session."),
		},
		labID(610): {capCase},
		labID(611): {at(106, labID(611), factoryd.CaseMonthCap, 40*time.Minute, "The factory's month cap is reached.")},
	}
	s.steps = map[int64][]factoryd.CaseStep{
		105: {
			{CaseID: 105, Rung: 1, Outcome: factoryd.StepHandedUp, Found: "Two findings stand: the importer drops a card's accent and TestExportRoundTrip fails on the second import. Both sit in one function.",
				Decision: "handover", Grounds: "the review's two findings are real and one session fixes both", StartedAt: ago(20 * time.Minute)},
			{CaseID: 105, Rung: 2, Outcome: factoryd.StepHandedUp, Decision: "handover", Grounds: "a fresh session with the two findings as its brief fixes both", StartedAt: ago(14 * time.Minute)},
			{CaseID: 105, Rung: 3, StartedAt: ago(12 * time.Minute)},
		},
	}
	s.asks = map[int64]factoryd.CaseAsk{
		105: {At: ago(12 * time.Minute), Detail: map[string]any{
			"info":           "Three sessions fixed the reader and the lanes. TestExportRoundTrip still fails on the second import. One more session costs about 0.50 EUR.",
			"recommendation": "handover: a fresh session with the two findings as its brief fixes both", "recommended_by": "the factory agent"}},
		104: {At: ago(28 * time.Minute), Detail: map[string]any{"info": "The card has spent 0.64 EUR of its 2.00 EUR budget."}},
	}
	return s
}

// closedAsksScene is the threads scene with four cards whose ask at a
// human the factory closed: #640 runs on and says why until its next step,
// its ask in the inbox settled with the reason, #641 is the month cap's
// human card the watcher closed, #642 a human card a human's answer
// closed, #643 an agent card that moved on through two statuses before it
// finished. Done holds #643, #641 and #642 on top, newest first.
func closedAsksScene(now time.Time) labScene {
	s := threadsScene(now)
	s.inbox, s.open = 5, 4
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	var said factoryd.Moments
	reason := "the month cap's count was reset at " + said.Say(ago(30*time.Minute), factoryd.LayoutClock) + " by sebastian"
	withdrawn := func(issue int64, d time.Duration) factoryd.Event {
		return labEvent(issue, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, factoryd.ViaFactoryd, ago(d),
			map[string]any{"reason": reason, "moments": said})
	}
	since := ago(28 * time.Minute)
	run := labCard(now, 640, "running", "direct", 3*time.Hour, "Costs page: a from and a to date",
		"Give the costs page a from and a to date, both UTC days, both included.")
	run.Gate, run.GateSince, run.SpentEUR = factoryd.GateSession, &since, 0.92
	capCard := finished(labCard(now, 641, "done", "direct", 4*time.Hour, "The month cap cannot fund a call",
		"Reset the month's count, or raise the cap."), now, 20*time.Minute, 0)
	capCard.Kind, capCard.Source, capCard.BudgetEUR, capCard.ModelAlias = "human", factoryd.SourceMonthCap, 0, ""
	answered := finished(labCard(now, 642, "done", "direct", 5*time.Hour, "Which store keeps the nightly snapshots?",
		"Pick the store."), now, time.Hour, 0)
	answered.Kind, answered.BudgetEUR, answered.ModelAlias = "human", 0, ""
	moved := finished(labCard(now, 643, "done", "direct", 6*time.Hour, "Board export: document the snapshot format",
		"Describe the snapshot's JSON in docs/export.md."), now, 10*time.Minute, 0.61)
	s.tasks = append(s.tasks, factoryd.BoardTask{Task: run}, factoryd.BoardTask{Task: capCard}, factoryd.BoardTask{Task: answered}, factoryd.BoardTask{Task: moved})
	asked := map[string]any{"question": "The factory's spending limit for this month is reached. Wait for it to reset, or end the card?",
		"why": "Reset the month's count in the status panel to resume it sooner, or it resumes when the month turns."}
	s.chat = append(s.chat, s.poke(640, ago(90*time.Minute), factoryd.Event{Kind: factoryd.EventQuestionAsked, Detail: asked}))
	s.seen[5] = int64(len(s.chat))
	s.events = append(s.events, labEvent(640, factoryd.EventQuestionAsked, factoryd.FactoryDecider, factoryd.ViaFactoryd, ago(90*time.Minute), asked),
		withdrawn(640, 29*time.Minute), labStatus(640, "running", factoryd.GateSession, ago(28*time.Minute)),
		withdrawn(641, 29*time.Minute), labStatus(641, "done", "", ago(20*time.Minute)),
		labEvent(642, factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaButton, ago(70*time.Minute), map[string]any{"answer": "Postgres"}),
		labStatus(642, "done", "", ago(time.Hour)),
		withdrawn(643, 50*time.Minute), labStatus(643, "running", factoryd.GateSession, ago(49*time.Minute)),
		labStatus(643, "done", "", ago(10*time.Minute)))
	return s
}

// planSlotsScene is the busy board whose plan #558 holds three open
// questions, each with the planner's recommended answer, and its
// confirmation: one row of Needs you, four slots.
func planSlotsScene(now time.Time) labScene {
	s := busyScene(now)
	id := labID(558)
	s.questions[id+" 1"] = []factoryd.PlanQuestion{
		{Text: "How far back does the feed page by default?", Choices: []string{"One day", "One week", "The 500 newest rows"}, Recommended: "The 500 newest rows",
			Grounds: "the feed reads one table, and a row bound keeps its page the same size on a quiet and a busy day"},
		{Text: "Does the feed show a steer's text or only that a steer happened?", Choices: []string{"The text", "Only that it happened"}, Recommended: "The text",
			Grounds: "the project's writers already see the text on the card"},
		{Text: "Who may filter the feed by card?", Choices: []string{"Every writer", "Approvers only"}, Recommended: "Every writer",
			Grounds: "the filter reads rows a writer may already open"},
		{Kind: factoryd.QuestionConfirmation, Text: "Confirmation of the spec and the criteria of plan revision 1."},
	}
	var p factoryd.Plan
	_ = json.Unmarshal(s.plans[id][0].Plan, &p)
	p.Spec = &factoryd.Spec{Outcome: "A writer opens the feed beside the board and sees who did what, by which way and when, with a steer showing within a second of its row."}
	s.plans[id][0].Plan, _ = json.Marshal(p)
	s.asks = map[int64]factoryd.CaseAsk{}
	for i := range 3 {
		s.asks[int64(500+i)] = factoryd.CaseAsk{At: now.Add(-12 * time.Minute), Detail: map[string]any{}}
	}
	return s
}

// labRoomCard is the quiet board's card issue in status, 3 sessions in 42
// minutes for 3.60 EUR of budget, under a spend limit of 8.00 EUR, and
// the quiet board with its spend: a session's worth is 14 minutes and
// 1.20 EUR, from its 3 sessions.
func labRoomCard(now time.Time, issue int64, status, title, body string, budget float64) (labScene, factoryd.Task) {
	s := quietScene(now)
	k := labCard(now, issue, status, "direct", 3*time.Hour, title, body)
	k.BudgetEUR, k.SpentEUR, k.CeilingEUR, k.Usage.Attempts, k.Usage.AgentTime = budget, 3.60, 8, 3, 42*time.Minute
	s.spend += k.SpentEUR
	s.drawer = k.ID
	return s, k
}

// labRoomFacts are card k's room facts in a room scene: its record's, under
// sessionCap sessions and capMin minutes of agent time, the gate reserve
// of 0.30 EUR, the next session's floor of 0.50 EUR, and the project's
// month of 120.00 EUR less the scene's spend.
func labRoomFacts(s labScene, k factoryd.Task, sessionCap int, capMin float64) factoryd.CaseFacts {
	return factoryd.CaseFacts{Attempts: k.Usage.Attempts, AgentTimeS: k.Usage.AgentTime.Seconds(), SpentEUR: k.SpentEUR, BudgetEUR: k.BudgetEUR,
		LeftEUR: k.Left(), ReserveEUR: 0.30, CeilingEUR: k.CeilingEUR, SessionCap: sessionCap, AgentTimeCapS: capMin * 60, FloorEUR: 0.50,
		MonthLeftEUR: 120 - s.spend, Running: k.Status == "running"}
}

// roomAheadScene is the quiet board with #640 running ahead of time, as
// the spec's first row holds it: 1 start, 18 of 60 minutes and 2.40 - 0.30
// = 2.10 EUR left of its 6.00. Its Give more room at 1 aims at a room of
// 2: 1 start, 2 x 14 - 18 = 10 minutes and 2 x 1.20 - 2.10 = 0.30 EUR; at
// 2, 2 starts, 24 minutes and 1.50 EUR. #643 runs beside it with money for
// 1 more: 3 sessions in 42 minutes for 2.40 EUR of 4.70, so a session's
// worth is 14 minutes and 0.80 EUR, and 1 start, 18 minutes and 2.30 -
// 0.30 = 2.00 EUR are left. The project has 120.00 - 10.10 = 109.90 EUR.
func roomAheadScene(now time.Time) labScene {
	s, k := labRoomCard(now, 640, "running", "Board export: stream the snapshot to the bucket",
		"Write the nightly snapshot to the object store as it is read, so a large board needs no temporary file.", 6)
	k.Gate, k.GateSince = factoryd.GateSession, &k.CreatedAt
	e := labCard(now, 643, "running", "direct", 2*time.Hour, "Board export: name each snapshot by its night",
		"Name each nightly snapshot by the night it was written, so a restore finds the one it needs.")
	e.BudgetEUR, e.SpentEUR, e.CeilingEUR, e.Usage.Attempts, e.Usage.AgentTime = 4.70, 2.40, 8, 3, 42*time.Minute
	e.Gate, e.GateSince = factoryd.GateSession, &e.CreatedAt
	s.spend += e.SpentEUR
	s.tasks = append([]factoryd.BoardTask{{Task: k}, {Task: e}}, s.tasks...)
	s.room = map[string]factoryd.CaseFacts{k.ID: labRoomFacts(s, k, 4, 60), e.ID: labRoomFacts(s, e, 4, 60)}
	return s
}

// roomMoneyScene is the quiet board with #641 at the money stop, as the
// spec's last row holds it: 2 starts and 30 of 72 minutes left, but 0.70 -
// 0.30 = 0.40 EUR left of its 4.30, under the 0.50 EUR a session opens
// with. Its Give more room at 1, the money ticked, adds 1.20 - 0.40 = 0.80
// EUR and nothing else.
func roomMoneyScene(now time.Time) labScene {
	s, k := labRoomCard(now, 641, "waiting-human", "Board export: keep the nightly snapshots",
		"Write the board to a JSON snapshot every night so a lost database still leaves the cards. Keep 30 snapshots.", 4.30)
	s.tasks = append([]factoryd.BoardTask{{Task: k, Escalation: "the card's budget cannot fund the next session", EscalatedAt: now.Add(-9 * time.Minute), QuestionComment: 1141}}, s.tasks...)
	f := labRoomFacts(s, k, 5, 72)
	f.Kind = factoryd.CaseBudgetFloor
	b, _ := json.Marshal(f)
	var facts map[string]any
	_ = json.Unmarshal(b, &facts)
	s.cases = map[string][]factoryd.Case{k.ID: {{ID: 141, TaskID: k.ID, Repository: "sf/code", Kind: factoryd.CaseBudgetFloor, Status: factoryd.CaseAtHuman,
		Problem: "The card's budget cannot fund the next session.", OpenedAt: now.Add(-9 * time.Minute), CommentID: 1141, Facts: facts}}}
	return s
}

// roomChatScene is the quiet board with the human card the chat's spent
// budget files: the chat spent its 5.00 EUR this month, and the card asks
// for money for the chat. The chat's facts hold its money, none left, and
// the project's month of 120.00 - 4.10 = 115.90 EUR.
func roomChatScene(now time.Time) labScene {
	s := quietScene(now)
	chat := factoryd.Task{ID: factoryd.ChatTaskID("ai-software-factory-code", now), Kind: factoryd.KindChat, Status: "running", Repository: "sf/code",
		BudgetEUR: 5, SpentEUR: 5}
	q := factoryd.ChatBudgetQuestion(chat)
	k := labCard(now, 642, "waiting-human", "direct", 2*time.Hour, q.Ask, q.Why)
	k.Kind, k.Source, k.Parent, k.BudgetEUR, k.ModelAlias = "human", factoryd.SourceChatBudget, chat.ID, chat.BudgetEUR, ""
	s.tasks = append([]factoryd.BoardTask{{Task: k, Escalation: q.Ask, EscalatedAt: now.Add(-2 * time.Hour), Question: &q}, {Task: chat}}, s.tasks...)
	s.room = map[string]factoryd.CaseFacts{chat.ID: {BudgetEUR: chat.BudgetEUR, SpentEUR: chat.SpentEUR, LeftEUR: chat.Left(), MonthLeftEUR: 120 - s.spend}}
	s.drawer = k.ID
	return s
}
