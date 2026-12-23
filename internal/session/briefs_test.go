package session_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// briefAuth is the gateway's service-account check for a test: the bearer
// it maps is the session's token, the API server's signed identity.
type briefAuth map[string]gateway.Identity

func (a briefAuth) Authenticate(r *http.Request) (gateway.Identity, error) {
	if id, ok := a[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; ok {
		return id, nil
	}
	return gateway.Identity{}, errors.New("not a session's token")
}

// A worker's first turn reaches its card through the gateway on the
// session's own token: the gateway hands the text to factoryd's handler,
// which stores it as the session's number among the card's sessions.
func TestAWorkersBriefReachesItsCardThroughTheGateway(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-1", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/r", BudgetEUR: 2,
		Objective: "Count the skipped rows\n\nThe nightly report skips rows."}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.InsertSession(ctx, kernel.Session{ID: "s-1", TaskID: "t-1", Model: "factory/factory-main"}); err != nil {
		t.Fatal(err)
	}
	fd := httptest.NewServer(factoryd.SessionBriefHandler(w.pg.PGStore))
	t.Cleanup(fd.Close)
	gw := gateway.NewServer(gateway.ServerOptions{Auth: briefAuth{"jwt": {TaskID: "t-1", Session: "s-1"}},
		Briefs: &gateway.Factoryd{BaseURL: fd.URL, Token: "shared", HTTP: fd.Client()}})
	mux := http.NewServeMux()
	mux.Handle("POST /worker/session-brief", gw.Routes("test"))
	gwSrv := httptest.NewServer(mux)
	t.Cleanup(gwSrv.Close)

	const repoMap = "Repository map of the card's directories (guidance, not a boundary):\ncmd/report/: main.go"
	text := "Count the skipped rows\n\nWhy: The nightly report undercounts.\n\nFACTS: session 1 of 3\n\n" + repoMap + "\n\n" + worker.SandboxFacts(nil)
	req, err := http.NewRequest(http.MethodPost, gwSrv.URL+"/worker/session-brief", strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer jwt")
	res, err := fd.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("the gateway answered %d, want 204", res.StatusCode)
	}
	got, err := w.pg.SessionBriefs(ctx, "t-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Session != 1 || got[0].Brief != text || got[0].At.IsZero() {
		t.Fatalf("session briefs %+v, want session 1 holding the worker's text", got)
	}
}

// handInObjects holds one card's timeline, as the object store holds it.
type handInObjects map[string][]byte

func (o handInObjects) Get(_ context.Context, key string) ([]byte, error) { return o[key], nil }

// A worker's hand-in reads factoryd's refusal through the gateway on the
// session's own token: while a review finding has no answer the refusal
// names its id and answer_finding, and once it has one there is none.
func TestAWorkersHandInReachesFactorydThroughTheGateway(t *testing.T) {
	const finding = "cmd/report/main.go: the skipped rows are still not counted."
	id := carddigest.FindingID(finding)
	review := `{"step":"model_review","verdict":"concerns","findings":["` + finding + `"]}` + "\n"
	objects := handInObjects{"sessions/t-1/timeline.jsonl": []byte(review)}
	fd := httptest.NewServer(factoryd.HandInHandler(objects))
	t.Cleanup(fd.Close)
	gw := gateway.NewServer(gateway.ServerOptions{Auth: briefAuth{"jwt": {TaskID: "t-1", Session: "s-1"}},
		Briefs: &gateway.Factoryd{BaseURL: fd.URL, Token: "shared", HTTP: fd.Client()}})
	gwSrv := httptest.NewServer(gw.Routes("test"))
	t.Cleanup(gwSrv.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oc := &worker.Opencode{GatewayURL: gwSrv.URL, TokenFile: token}
	got, err := oc.FactoryHandIn(context.Background())
	want := "The review findings below have no answer, and the next review reads only the answers. Call answer_finding for each:\n- [" + id + "] " + finding
	if err != nil || got != want {
		t.Fatalf("hand-in %q, %v; want %q", got, err, want)
	}
	objects["sessions/t-1/timeline.jsonl"] = []byte(review + `{"step":"finding_answer","finding":"` + id + `","answer":"fixed","why":"the report counts them","by":"agent"}` + "\n")
	if got, err := oc.FactoryHandIn(context.Background()); err != nil || got != "" {
		t.Fatalf("hand-in after the answer %q, %v; want none", got, err)
	}
}
