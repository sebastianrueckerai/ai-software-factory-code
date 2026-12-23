package factoryd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

type taskStore struct {
	Store
	t kernel.Task
}

func (s taskStore) Task(context.Context, string) (kernel.Task, bool, error) { return s.t, true, nil }

// syncUpdater runs SyncWithMain on a pull request, behind main, whose head
// is on headRepo, and answers the Authorization header of the update call.
func syncUpdater(t *testing.T, source, headRepo string) (auth string, err error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/acme/app/branches/main":
			w.Write([]byte(`{"commit":{"id":"main2"}}`))
		case "/api/v1/repos/acme/app/pulls/13":
			head := map[string]any{"ref": "factory/template-update", "sha": "h1", "repo": map[string]string{"full_name": headRepo}}
			json.NewEncoder(w).Encode(map[string]any{"number": 13, "merge_base": "main1", "head": head})
		case "/api/v1/repos/acme/app/pulls/13/update":
			auth = r.Header.Get("Authorization")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	f := &forge.Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw", ProjectsToken: "projects-tok"}
	base := &runnerBase{store: taskStore{t: kernel.Task{ID: "t1", Source: source, Repository: "acme/app", PRNumber: 13}}, forgejo: f, cfg: RunnerConfig{ProjectsUser: "factory-projects"}}
	base.flow = &flow{runnerBase: base}
	_, err = base.flow.SyncWithMain(context.Background(), "t1", 13, "h1")
	return auth, err
}

func TestSyncWithMainUpdatesAsTheOwnerOfTheHeadsFork(t *testing.T) {
	// the template update's head is factory-projects' fork: its token, "token projects-tok"
	auth, err := syncUpdater(t, kernel.SourceTemplateUpdate, "factory-projects/app")
	if err != nil || auth != "token projects-tok" {
		t.Fatalf("template update: auth %q, err %v; want the projects user's token", auth, err)
	}
	// an ordinary card's head is the bot's fork: basic auth of factory-agent
	auth, err = syncUpdater(t, "", "factory-agent/app")
	if want := "Basic ZmFjdG9yeS1hZ2VudDpib3QtcHc="; err != nil || auth != want {
		t.Fatalf("ordinary card: auth %q, err %v; want %q", auth, err, want)
	}
}

func TestSyncWithMainRefusesAHeadOnAForeignFork(t *testing.T) {
	auth, err := syncUpdater(t, kernel.SourceFollow, "someone/app")
	if auth != "" || err == nil {
		t.Fatalf("foreign fork: auth %q, err %v; want no update call and an error", auth, err)
	}
}
