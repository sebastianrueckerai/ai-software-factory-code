package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const bumpKey = "ai-software-factory-code/weekly-bump"

func getPage(r *rig, ck *http.Cookie, path string) *httptest.ResponseRecorder {
	return r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
}

// The routine's drawer is its project's writers', as a card's drawer
// is; a reader's ghost has no door to it. A routine or a project there
// is none of is 404.
func TestRoutineDrawerNeedsAMember(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{weeklyBump()}
	const path = "/routines/" + bumpKey + "/drawer"

	ak, _ := r.readerOfCode(t, "anna")
	if rec := getPage(r, ak, path); rec.Code != http.StatusForbidden {
		t.Fatalf("anna, who does not write the project, = %d:\n%s", rec.Code, rec.Body)
	}
	if g := ghostIn(t, col(t, getPage(r, ak, codeBoard).Body.String(), "Queued"), "weekly-bump"); strings.Contains(g, "data-routine") || strings.Contains(g, "<button") {
		t.Fatalf("a reader's ghost opens a drawer:\n%s", g)
	}

	ck, _ := r.as(t, "sebastian")
	if rec := getPage(r, ck, path); rec.Code != http.StatusOK {
		t.Fatalf("a writer = %d:\n%s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/routines/ai-software-factory-code/nightly/drawer", "/routines/nowhere/weekly-bump/drawer"} {
		if rec := getPage(r, ck, p); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d", p, rec.Code)
		}
	}
}

// An event routine's next run has no time: its Next row is blank, as its
// schedule names the event.
func TestRoutineDrawerOfAnEventRoutine(t *testing.T) {
	r := newRig(t)
	rt := policy.Routine{Name: "push-report", Title: "Push report", Files: policy.FilesReport, Schedule: []policy.Trigger{{On: policy.OnPushMain}}}
	r.routines.views = []factoryd.RoutineView{{Project: "ai-software-factory-code", Routine: rt, NextWords: rt.Words(), Column: "queued"}}
	ck, _ := r.loggedIn(t)
	d := getPage(r, ck, "/routines/ai-software-factory-code/push-report/drawer").Body.String()
	for _, want := range []string{
		`<p class="drawer-facts">routine · on each push to main · report</p>`,
		"<dt>Schedule</dt><dd>on each push to main</dd>\n<dt>Next</dt><dd class=\"muted\">—</dd>\n",
	} {
		if !strings.Contains(d, want) {
			t.Fatalf("the event routine's drawer lacks\n%s\n%s", want, d)
		}
	}
}

// An act pressed in the drawer answers the drawer on its tab, read again after the
// act. A pending Skip turns the act into its undo, which posts undo=1.
func TestRoutineDrawerActsAnswerTheDrawer(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{soonBump()}
	r.routines.onSkip = func(_, _ string, skip bool) {
		v := &r.routines.views[0]
		v.State.SkipNext, v.Next, v.NextWords, v.NextLayout = true, time.Now().Add(7*24*time.Hour+20*time.Minute+30*time.Second), "Mon 26 Oct 06:00", "Mon 2 Jan 15:04"
		if !skip {
			*v = soonBump()
		}
	}
	ck, s := r.loggedIn(t)
	rec := r.do(htmxPost("/routines/"+bumpKey+"/skip", url.Values{"csrf": {s.csrf}, "from": {"drawer"}, "tab": {"overview"}, "project": {"ai-software-factory-code"}}), ck)
	d := rec.Body.String()
	for _, want := range []string{
		`<div class="drawer-content" data-routine-drawer="` + bumpKey + `:overview">`,
		`<div id="drawer-panel" class="drawer-body" role="tabpanel">`,
		"<dt>Next</dt><dd>skipped once · next " + string(moment(r.routines.views[0].Next, "Mon 2 Jan 15:04 MST")) + " · in 7 d</dd>\n",
		`<input type="hidden" name="from" value="drawer"><input type="hidden" name="tab" value="overview"><input type="hidden" name="undo" value="1">` + "\n" +
			`<button type="submit" class="pick">Undo the skip</button>`,
	} {
		if rec.Code != http.StatusOK || !strings.Contains(d, want) {
			t.Fatalf("the drawer's skip = %d, lacks\n%s\n%s", rec.Code, want, d)
		}
	}
	if strings.Contains(d, `id="board"`) || strings.Contains(d, `class="note"`) {
		t.Fatalf("the drawer's skip answers the board or a note:\n%s", d)
	}

	// the undo from the Runs tab answers the Runs tab, its acts on it
	rec = r.do(htmxPost("/routines/"+bumpKey+"/skip", url.Values{"csrf": {s.csrf}, "from": {"drawer"}, "tab": {"runs"}, "undo": {"1"},
		"project": {"ai-software-factory-code"}}), ck)
	d = rec.Body.String()
	for _, want := range []string{
		`<div class="drawer-content" data-routine-drawer="` + bumpKey + `:runs">`,
		`<input type="hidden" name="from" value="drawer"><input type="hidden" name="tab" value="runs">` + "\n" +
			`<button type="submit" class="pick">Skip the next run</button>`,
	} {
		if rec.Code != http.StatusOK || !strings.Contains(d, want) {
			t.Fatalf("the undo from the Runs tab = %d, lacks\n%s\n%s", rec.Code, want, d)
		}
	}
	if r.routines.skips[bumpKey] != "" || r.routines.views[0].State.SkipNext {
		t.Fatalf("the undo left the skip: %v %+v", r.routines.skips, r.routines.views[0].State)
	}
	// a tab the drawer lacks answers the Overview
	if d := r.do(htmxPost("/routines/"+bumpKey+"/skip", url.Values{"csrf": {s.csrf}, "from": {"drawer"}, "tab": {"nope"}}), ck).Body.String(); !strings.Contains(d, `data-routine-drawer="`+bumpKey+`:overview"`) {
		t.Fatalf("an unknown tab:\n%s", d)
	}
	if ghost := r.do(htmxPost("/routines/"+bumpKey+"/skip", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck); !pressRefreshes(ghost) {
		t.Fatalf("the ghost's skip = %d, want the board's refresh alone:\n%s", ghost.Code, ghost.Body)
	}
}
