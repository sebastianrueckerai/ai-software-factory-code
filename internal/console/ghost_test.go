package console

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const codeBoard = "/?project=ai-software-factory-code"

// ghostIn is the ghost article of routine name on the code project's board.
func ghostIn(t *testing.T, section, name string) string {
	t.Helper()
	i := strings.Index(section, `data-ghost="ai-software-factory-code/`+name+`"`)
	if i < 0 {
		t.Fatalf("ghost %s missing:\n%s", name, section)
	}
	start := strings.LastIndex(section[:i], "<article")
	return section[start : i+strings.Index(section[i:], "</article>")]
}

// soonBump is the weekly bump 20 minutes before its run, its last card
// #781 done two days after it was filed.
func soonBump() factoryd.RoutineView {
	v := weeklyBump()
	v.Next, v.Soon, v.NextWords, v.NextLayout = time.Now().Add(20*time.Minute+30*time.Second), true, "Mon 06:00", "Mon 15:04"
	filed := time.Now().Add(-7 * 24 * time.Hour)
	v.Last = factoryd.RoutineRun{Project: v.Project, Routine: v.Routine.Name, Run: 14, Started: filed, Ended: filed.Add(50 * time.Hour),
		Trigger: "cron", TaskID: "t-781", Issue: 781, Outcome: "done"}
	return v
}

// audit is an agent routine every 20 merges at 14 of them.
func audit() factoryd.RoutineView {
	return factoryd.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "audit", Title: "Audit", Files: policy.FilesAgent, Schedule: []policy.Trigger{{Merges: 20}}},
		State:   factoryd.RoutineState{Project: "ai-software-factory-code", Routine: "audit", Merges: 14}, MergesLeft: 6,
		NextWords: "after 6 more merges", Column: "queued"}
}

// Every routine stands as a ghost at the foot of Queued, after the lane's real cards, which alone make
// the count. Needs-you holds only the filed card of a run that waits on the human.
func TestBoardPlacesGhostsAtTheFootOfTheirLane(t *testing.T) {
	r := newRig(t)
	// the bump's last run filed #781, which still waits on the human
	bump := soonBump()
	bump.Last.Outcome, bump.Last.Ended = "filed", time.Time{}
	r.routines.views = []factoryd.RoutineView{audit(), bump}
	r.tasks.set("which store?",
		kernel.Task{ID: "t-603", Status: "waiting-human", Repository: "sf/code", IssueNumber: 603, Track: policy.TrackDirect},
		kernel.Task{ID: "t-455", Status: "queued", Repository: "sf/code", IssueNumber: 455, Track: policy.TrackDirect},
		kernel.Task{ID: "t-792", Status: "queued", Repository: "sf/code", IssueNumber: 792, Track: policy.TrackDirect, Source: kernel.SourceRoutine},
		kernel.Task{ID: "t-781", Status: "waiting-human", Repository: "sf/code", IssueNumber: 781, Source: kernel.SourceRoutine})
	ck, s := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ck).Body.String()

	needs, queued := col(t, body, "Needs you"), col(t, body, "Queued")
	bumpG := ghostIn(t, queued, "weekly-bump")
	// needs-you holds the bump's filed, waiting card and no ghost; the
	// preview queues behind the lane's cards, the dated bump first
	if strings.Contains(needs, "data-ghost=") || !strings.Contains(needs, `data-card="t-781"`) {
		t.Fatalf("Needs you holds more or less than the bump's filed card:\n%s", needs)
	}
	if bumpAt, auditAt := strings.Index(queued, `data-ghost="ai-software-factory-code/weekly-bump"`), strings.Index(queued, `data-ghost="ai-software-factory-code/audit"`); bumpAt < 0 || auditAt < bumpAt || bumpAt < strings.LastIndex(queued, "data-card=") {
		t.Fatalf("Queued does not end in the bump's ghost, then the audit's:\n%s", queued)
	}
	for _, want := range []string{
		`<article class="card face ghost"`,
		`<button type="button" class="open" data-routine="ai-software-factory-code/weekly-bump"><span class="visually-hidden">Open the routine Weekly bump</span></button>`,
		`<p class="para"><span class="glyph" aria-hidden="true">↻</span> <strong class="title">Weekly bump</strong>.</p>`,
		`<p class="foot"><span class="it">every Monday 06:00</span> <span class="it soon">` + string(moment(bump.Next, "Mon 15:04 MST")) + ` · in 20 min · human card</span> ` +
			`<span class="it">last run <a class="ref-link" href="#card=ai-software-factory-code/781">#781</a> <span class="ref-of">(needs you)</span></span></p>`,
	} {
		if !strings.Contains(bumpG, want) {
			t.Fatalf("the bump's ghost lacks %s:\n%s", want, bumpG)
		}
	}
	// the small ghost holds no button of its own: its acts are its drawer's
	if strings.Contains(bumpG, "<form") {
		t.Fatalf("the ghost holds a form:\n%s", bumpG)
	}
	routine := r.do(httptest.NewRequest(http.MethodGet, "/routines/ai-software-factory-code/weekly-bump/drawer", nil), ck).Body.String()
	for _, want := range []string{`<button type="submit" class="pick">Skip the next run</button>`, `<button type="submit" class="pick">Run it now</button>`, `name="csrf" value="` + s.csrf + `"`} {
		if !strings.Contains(routine, want) {
			t.Fatalf("the routine's drawer lacks %s:\n%s", want, routine)
		}
	}
	if strings.Contains(bumpG, "data-card") || strings.Contains(bumpG, `class="count"`) {
		t.Fatalf("a ghost reads as a card:\n%s", bumpG)
	}

	a := ghostIn(t, queued, "audit")
	for _, want := range []string{`<span class="it">every 20 merges</span>`, `<span class="it">after 6 more merges</span>`} {
		if !strings.Contains(a, want) {
			t.Fatalf("the audit's ghost lacks %s:\n%s", want, a)
		}
	}
	if strings.Contains(a, "last ") {
		t.Fatalf("a routine that never ran names a last run:\n%s", a)
	}
	if !strings.Contains(queued, `Queued <span class="count">2</span>`) {
		t.Fatalf("Queued's count is not its two cards:\n%s", queued)
	}

	if !strings.Contains(body, `<span class="cell routine">↻ bump in 20 min</span>`) {
		t.Fatal("the strip names no run under an hour away")
	}
	if !strings.Contains(body, `<details class="col-menu routines-ctl"><summary aria-label="Routines on the board" title="Routines on the board">↻ routines</summary>`) {
		t.Fatal("the board's head has no routines control")
	}
	// t-781 waits on a human: Needs you shows its ask, its place in its band
	for id, place := range map[string]string{"t-792": `<span class="it place">↻ routine</span>`, "t-781": `<span class="place">↻ routine</span>`} {
		if !strings.Contains(faceOf(t, body, id), place) {
			t.Fatalf("%s's place names no routine:\n%s", id, faceOf(t, body, id))
		}
	}
	if strings.Contains(faceOf(t, body, "t-455"), "↻") {
		t.Fatal("a card no routine filed names one")
	}
	// the find matches the place's word
	found := col(t, r.do(httptest.NewRequest(http.MethodGet, codeBoard+"&q=routine", nil), ck).Body.String(), "Queued")
	if !strings.Contains(found, `data-card="t-792"`) || strings.Contains(found, `data-card="t-455"`) {
		t.Fatalf("the find of routine:\n%s", found)
	}
}

// A routine the tree no longer has leaves the board: no ghost, no cell,
// no control.
func TestBoardShowsNoGhostForARemovedRoutine(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{soonBump()}
	ck, _ := r.loggedIn(t)
	if body := r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ck).Body.String(); !strings.Contains(body, "data-ghost=") {
		t.Fatal("no ghost before the removal")
	}
	r.routines.views = nil
	body := r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ck).Body.String()
	for _, gone := range []string{"data-ghost=", "cell routine", "routines-ctl", "ghosts-hidden"} {
		if strings.Contains(body, gone) {
			t.Fatalf("the removed routine leaves %s", gone)
		}
	}
}

// A human who reads the project but does not write it sees the ghosts
// without acts.
func TestGhostsForAReader(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{audit(), soonBump()}
	ak, _ := r.readerOfCode(t, "anna")
	rec := r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ak)
	if rec.Code != http.StatusOK {
		t.Fatalf("anna's board = %d", rec.Code)
	}
	g := ghostIn(t, col(t, rec.Body.String(), "Queued"), "weekly-bump")
	if strings.Contains(g, `class="acts"`) || strings.Contains(g, "/skip") || strings.Contains(g, "/run") {
		t.Fatalf("a reader is offered the acts:\n%s", g)
	}
}

// A pending Skip once leads the ghost's next line, which names the run
// after the skipped one, and the routine's act becomes the undo, posting
// undo=1; the undo clears the skip and the ghost reads as before.
func TestGhostShowsAPendingSkip(t *testing.T) {
	r := newRig(t)
	bump := weeklyBump()
	bump.State.SkipNext, bump.State.SkipBy = true, "sebastian"
	r.routines.views = []factoryd.RoutineView{bump}
	r.routines.onSkip = func(_, _ string, skip bool) { r.routines.views[0].State.SkipNext = skip }
	ck, s := r.loggedIn(t)
	g := ghostIn(t, col(t, r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ck).Body.String(), "Queued"), "weekly-bump")
	if !strings.Contains(g, `<span class="it">skipped once · next <time datetime="2026-10-20T06:00:00Z" data-layout="Mon 2 Jan 15:04 MST">Tue 20 Oct 08:00 CEST</time> · in `) {
		t.Fatalf("the skipped ghost does not say so:\n%s", g)
	}
	acts := func() string {
		return r.do(httptest.NewRequest(http.MethodGet, "/routines/ai-software-factory-code/weekly-bump/drawer", nil), ck).Body.String()
	}
	if d := acts(); !strings.Contains(d, `<input type="hidden" name="undo" value="1">`) ||
		!strings.Contains(d, `<button type="submit" class="pick">Undo the skip</button>`) || strings.Contains(d, "Skip the next run") {
		t.Fatalf("the skipped routine's drawer lacks its Undo the skip, or offers Skip the next run:\n%s", d)
	}
	rec := r.do(htmxPost("/routines/ai-software-factory-code/weekly-bump/skip", url.Values{"csrf": {s.csrf}, "undo": {"1"}, "project": {"ai-software-factory-code"}}), ck)
	g = ghostIn(t, col(t, r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ck).Body.String(), "Queued"), "weekly-bump")
	if !pressRefreshes(rec) || strings.Contains(g, "skipped once") || !strings.Contains(acts(), ">Skip the next run</button>") || r.routines.skips[bumpKey] != "" {
		t.Fatalf("the undo = %d, skips %v:\n%s", rec.Code, r.routines.skips, g)
	}
}
