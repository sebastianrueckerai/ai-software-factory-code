package workertest_test

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/workertest"
)

// post sends the fake one request as the session's client does: at
// 127.0.0.1 on the fake's port, with a bearer token.
func post(t *testing.T, s *workertest.Server, path, body string, want int) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(s.Port())+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		t.Errorf("%s: %d, want %d", path, res.StatusCode, want)
	}
}
func TestAFakeWorkerRecordsItsPostsAndAnswersTheirStatus(t *testing.T) {
	s := workertest.New(t)
	s.Answer(http.StatusForbidden)
	post(t, s, "/message", `{"step":"nudge","text":"hi","model":"factory/big","token":"tok"}`, http.StatusForbidden)
	post(t, s, "/brief", `{"id":"b1"}`, http.StatusForbidden)
	if posts := s.Posts(); len(posts) != 2 || posts[0] != "POST /message hitok" || posts[1] != "POST /brief " {
		t.Errorf("posts = %q, want the message then the brief", posts)
	}
	if steps := s.Steps(); len(steps) != 1 || steps[0] != "nudge" {
		t.Errorf("steps = %q, want nudge", steps)
	}
	if models := s.Models(); len(models) != 1 || models[0] != "factory/big" {
		t.Errorf("models = %q, want factory/big", models)
	}
	if briefs := s.Briefs(); len(briefs) != 1 || briefs[0] != `{"id":"b1"}` {
		t.Errorf("briefs = %q, want the raw body", briefs)
	}
	if auth := s.Auths(); len(auth) != 2 || auth[0] != "Bearer tok" {
		t.Errorf("auth = %q, want both bearers", auth)
	}
}

func TestAToolAskRecordsItsNameAndArgsAndTakesItsAnswer(t *testing.T) {
	s := workertest.New(t)
	s.Answer(http.StatusInternalServerError)
	s.OnTool(func(name string, args map[string]any) (int, string) {
		if name != "read_file" {
			t.Errorf("tool = %s, want read_file", name)
		}
		return http.StatusOK, `{"output":"a file","cut":false}`
	})
	post(t, s, "/tool", `{"name":"read_file","args":{"path":"a.go"}}`, http.StatusOK)
	if tools := s.Tools(); len(tools) != 1 || tools[0] != `read_file {"path":"a.go"}` {
		t.Errorf("tools = %q, want the recorded ask", tools)
	}
}

func TestAMessageWithATextItsStepCannotRenderIsRefused(t *testing.T) {
	s := workertest.New(t)
	post(t, s, "/message", `{"step":"no-such-step","text":"hello"}`, http.StatusBadRequest)
}

func TestAPushRunsItsHookAndASignalWaitsOnEachMessage(t *testing.T) {
	s := workertest.New(t)
	pushed := false
	s.OnPush(func() { pushed = true })
	post(t, s, "/push", `{"token":"t","name":"n"}`, http.StatusNoContent)
	if !pushed {
		t.Error("the push's hook did not run")
	}
	post(t, s, "/message", `{"step":"nudge","text":"one"}`, http.StatusNoContent)
	select {
	case <-s.MessageSeen():
	case <-time.After(time.Second):
		t.Fatal("the message gave no signal")
	}
}
