package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

// pressRefreshes reports whether rec answers an htmx press as it should:
// no content and the board-refresh trigger.
func pressRefreshes(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusNoContent && rec.Body.Len() == 0 && rec.Header().Get("HX-Trigger") == "board-refresh"
}

// A press answers at once: no content and the board-refresh trigger, so
// the board's re-render is the answer and the press never waits on the
// board's reads.
func TestPlanAnswerPressAnswersWithTheBoardAlone(t *testing.T) {
	r := newRig(t)
	questionsRig(r)
	ck, s := r.loggedIn(t)
	rec := r.do(htmxPost("/tasks/t-plan/plan/answer", url.Values{"csrf": {s.csrf}, "revision": {"2"}, "index": {"1"}, "answer": {"60 seconds"},
		"project": {"linkshort"}}), ck)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("answer = %d %q, want 204 with no body", rec.Code, rec.Body)
	}
	if rec.Header().Get("HX-Trigger") != "board-refresh" {
		t.Fatalf("HX-Trigger = %q, want board-refresh", rec.Header().Get("HX-Trigger"))
	}
	const comments = "/api/v1/repos/linkshort/linkshort/issues/1/comments"
	if r.fg.comments[comments] != "Answer 1: 60 seconds" || !slices.Contains(r.fg.calls, "SIGNAL plan_answered t-plan 2 1 by sebastian") {
		t.Fatalf("comment %q, calls %v, want the answer posted and signalled", r.fg.comments[comments], r.fg.calls)
	}
}

// A refused press names its refusal with its status; the board stays as
// it is.
func TestPlanAnswerPressRefusalNamesTheRefusal(t *testing.T) {
	r := newRig(t)
	questionsRig(r)
	ck, s := r.loggedIn(t)
	rec := r.do(htmxPost("/tasks/t-plan/plan/answer", url.Values{"csrf": {s.csrf}, "revision": {"2"}, "index": {"9"}, "answer": {"x"},
		"project": {"linkshort"}}), ck)
	if rec.Code != http.StatusConflict || rec.Body.String() != "Plan #1 revision 2 has no question 9.\n" {
		t.Fatalf("refusal = %d %q", rec.Code, rec.Body)
	}
}
