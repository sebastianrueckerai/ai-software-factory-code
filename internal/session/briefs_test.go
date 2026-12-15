package session_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// A session's text is stored as its number among its card's sessions, oldest
// first. The same text again is the same store. Another text for a session that
// has one is refused, and so is a session of another card or none.
func TestStoreSessionBriefNumbersTheCardsSessions(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	for _, id := range []string{"t-1", "t-2"} {
		if err := w.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/r", BudgetEUR: 2, Objective: "Fix it"}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Hour)
	for i, sess := range []factoryd.Session{{ID: "s-a", TaskID: "t-1"}, {ID: "s-9", TaskID: "t-2"}, {ID: "s-b", TaskID: "t-1"}} {
		sess.CreatedAt = at.Add(time.Duration(i) * time.Minute)
		if err := w.pg.InsertSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	store := func(task, session, text string) (int, error) {
		t.Helper()
		return w.pg.StoreSessionBrief(ctx, task, session, text)
	}
	if n, err := store("t-1", "s-b", "second text"); n != 2 || err != nil {
		t.Fatalf("t-1's second session = %d, %v; want 2", n, err)
	}
	if n, err := store("t-1", "s-a", "first text"); n != 1 || err != nil {
		t.Fatalf("t-1's first session = %d, %v; want 1", n, err)
	}
	if n, err := store("t-1", "s-b", "second text"); n != 2 || err != nil {
		t.Fatalf("the same text again = %d, %v; want 2 stored once", n, err)
	}
	var stored factoryd.ErrSessionBriefStored
	if _, err := store("t-1", "s-b", "a rebuilt text"); !errors.As(err, &stored) || err.Error() != "session 2 of t-1 stored the text it got already" {
		t.Fatalf("another text = %v, want the refusal", err)
	}
	for _, other := range []string{"s-9", "s-gone"} {
		if _, err := store("t-1", other, "text"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("session %s for t-1 = %v, want not found", other, err)
		}
	}
	got, err := w.pg.SessionBriefs(ctx, "t-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Session != 1 || got[0].Brief != "first text" || got[1].Session != 2 || got[1].Brief != "second text" {
		t.Fatalf("t-1's briefs %+v, want 1 and 2 with their first texts", got)
	}
	if got, err := w.pg.SessionBriefs(ctx, "t-2"); len(got) != 0 || err != nil {
		t.Fatalf("t-2's briefs %+v, %v; want none", got, err)
	}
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
	if err := w.pg.InsertSession(ctx, factoryd.Session{ID: "s-1", TaskID: "t-1", Model: "factory/factory-main"}); err != nil {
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
