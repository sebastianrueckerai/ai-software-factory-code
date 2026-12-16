package session_test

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

// factoryd decides the look's bound and type on what the worker sends: a
// file one byte over 8 MiB, or text, is refused and no model is called.
func TestAWorkspaceFileOverTheLookBoundOrNoImageIsRefused(t *testing.T) {
	r := newImagelookRig(t)
	r.task("t-1", r.issue(nil))
	r.session("t-1")
	for path, want := range map[string]struct {
		code int
		body string
	}{
		"shots/huge.png":  {http.StatusRequestEntityTooLarge, "analyze_image: shots/huge.png is larger than 8 MiB: look at a smaller image"},
		"shots/notes.txt": {http.StatusUnsupportedMediaType, "analyze_image: shots/notes.txt is text/plain; charset=utf-8, not PNG, JPEG, WebP or GIF: name an image file of one of those types"},
	} {
		if code, body := r.look(`{"task_id":"t-1","path":"` + path + `"}`); code != want.code || body != want.body {
			t.Errorf("%s = %d %q, want %d %q", path, code, body, want.code, want.body)
		}
	}
	if got := len(r.vision.called()); got != 0 {
		t.Fatalf("vision calls = %d, want none", got)
	}
}
