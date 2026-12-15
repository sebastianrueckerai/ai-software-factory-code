package upkeep_test

import (
	"bytes"
	"net/http"
	"slices"
	"testing"
)

func TestAWorkspaceFileIsReadFromTheSessionsPodWithItsMessageBearerAndNotFromForgejo(t *testing.T) {
	r := newImagelookRig(t)
	r.task("t-1", r.issue(nil))
	r.session("t-1")
	code, body := r.look(`{"task_id":"t-1","path":"shots/home.png","ask":"the header's colour"}`)
	if code != http.StatusOK || body != `{"text":"shots/home.png: a login form, the button grey"}` {
		t.Fatalf("look = %d %s", code, body)
	}
	calls := r.vision.called()
	if len(calls) != 1 || calls[0].Task != "t-1" || calls[0].Alias != "vision" || calls[0].Ask != "the header's colour" || calls[0].Type != "image/png" || !bytes.Equal(calls[0].Image, imagelookPNG) {
		t.Fatalf("vision calls = %+v", calls)
	}
	if got, want := r.worker.received(), []string{`/image Bearer msg-tok {"path":"shots/home.png"}`}; !slices.Equal(got, want) {
		t.Fatalf("worker received %q, want %q", got, want)
	}
	if got := r.forgejoReads(); got != 0 {
		t.Fatalf("a workspace look asked Forgejo %d times", got)
	}
}

func TestAWorkersRefusalIsPassedOnWithItsStatusAndAWorkerOfAnOlderSessionIsNamed(t *testing.T) {
	r := newImagelookRig(t)
	r.task("t-1", r.issue(nil))
	r.session("t-1")
	for path, want := range map[string]struct {
		code int
		body string
	}{
		"old.png":        {http.StatusConflict, "task t-1's session runs a worker without the workspace read: its next session has it"},
		"shots/none.png": {http.StatusNotFound, "no file shots/none.png in the workspace"},
		"/etc/hostname":  {http.StatusForbidden, "/etc/hostname is outside the workspace"},
	} {
		if code, body := r.look(`{"task_id":"t-1","path":"` + path + `"}`); code != want.code || body != want.body {
			t.Errorf("%s = %d %q, want %d %q", path, code, body, want.code, want.body)
		}
	}
	if got := len(r.vision.called()); got != 0 {
		t.Fatalf("vision calls = %d, want none", got)
	}
}
