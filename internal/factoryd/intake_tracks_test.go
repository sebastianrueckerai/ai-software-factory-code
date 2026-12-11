package factoryd

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Intake's track rule is the same for every process. Human wins, then agent or bug asks for direct,
// then plan for plan where the process has a plan track. Backlog, improvement and a missing
// plan track file no card. No track label files a direct card whose track is open where the
// process has a plan track: the track step decides it.
func TestIntakeTrackRule(t *testing.T) {
	for _, tc := range []struct {
		labels            []string
		maintenance, spec string
		open              bool // open on spec; maintenance has no plan track, so never open
	}{
		{nil, "direct", "direct", true},
		{[]string{"question", "priority/p1"}, "direct", "direct", true},
		{[]string{"bug"}, "direct", "direct", false},
		{[]string{"agent"}, "direct", "direct", false},
		{[]string{"plan"}, "", "plan", false},
		{[]string{"backlog"}, "", "", false},
		{[]string{"improvement"}, "", "", false},
		{[]string{"improvement", "bug"}, "direct", "direct", false},
		{[]string{"backlog", "agent"}, "direct", "direct", false},
		{[]string{"plan", "agent"}, "direct", "direct", false},
		{[]string{"plan", "backlog"}, "", "plan", false},
		{[]string{"human"}, "human", "human", false},
		{[]string{"human", "agent"}, "human", "human", false},
		{[]string{"human", "plan"}, "human", "human", false},
		{[]string{"state/queued"}, "direct", "direct", true},
	} {
		if got, open := IssueTrack(tc.labels, maintenanceTracks); got != tc.maintenance || open {
			t.Errorf("maintenance %q = %q open %v, want %q, not open", tc.labels, got, open, tc.maintenance)
		}
		if got, open := IssueTrack(tc.labels, specTracks); got != tc.spec || open != tc.open {
			t.Errorf("spec %q = %q open %v, want %q open %v", tc.labels, got, open, tc.spec, tc.open)
		}
	}
}

// A report task is told by its source: a plan's card has a parent too and
// runs the lifecycle, and RunReport refuses it.
func TestChildReportDetection(t *testing.T) {
	for _, tc := range []struct {
		task Task
		want bool
	}{
		{Task{Parent: "t-p", Source: SourceScreening}, true},
		{Task{Parent: "t-plan", Source: "plan"}, false},
		{Task{Source: "webhook"}, false},
	} {
		if got := tc.task.Report(); got != tc.want {
			t.Errorf("%+v: Report = %v, want %v", tc.task, got, tc.want)
		}
	}
	child := Task{ID: "t1", Kind: "agent", Status: "queued", Repository: "demo-app/demo-app", IssueNumber: 3, Parent: "t-plan", Source: "plan",
		Track: "direct", Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}}
	r, _, _ := newActivityRunner(t, child, &prForgejo{})
	_, err := execActivity(t, r, ActivityRunReport, "t1", "m", int64(0))
	if err == nil || !strings.Contains(err.Error(), "task t1 is no report task") {
		t.Fatalf("RunReport on a plan's card: %v", err)
	}
}

// labelsForgejo is a repository's labels: it answers the labels step's
// reads and records every write in order.
type labelsForgejo struct {
	labels []RepoLabel
	calls  []string // "METHOD path body"
}

func (lf *labelsForgejo) srv(t *testing.T) *Forgejo {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		const base = "/api/v1/repos/sf/r"
		if r.Method == http.MethodGet && r.URL.Path == base+"/labels" {
			items := make([]string, len(lf.labels))
			for i, l := range lf.labels {
				b, _ := json.Marshal(l)
				items[i] = string(b)
			}
			servePage(w, r, 50, items...)
			return
		}
		lf.calls = append(lf.calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, base)+" "+strings.TrimSpace(string(body)))
		if r.Method != http.MethodPost || r.URL.Path != base+"/labels" {
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			return
		}
		var l RepoLabel
		json.Unmarshal(body, &l) // #nosec G104 -- test stub
		l.ID = int64(100 + len(lf.labels))
		lf.labels = append(lf.labels, l)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
}

// The labels step creates BootLabels and the track labels of the
// project's process where missing: plan only where the process has a
// plan track.
func TestProjectLabelsFollowTheTracks(t *testing.T) {
	ctx := context.Background()
	all := func(extra ...string) []RepoLabel {
		var out []RepoLabel
		for i, name := range slices.Sorted(maps.Keys(BootLabels)) {
			out = append(out, RepoLabel{ID: int64(10 + i), Name: name})
		}
		for i, name := range extra {
			out = append(out, RepoLabel{ID: int64(5 + i), Name: name})
		}
		return out
	}
	lf := &labelsForgejo{labels: all("backlog")}
	change, err := lf.srv(t).EnsureProjectLabels(ctx, "sf", "r", specTracks)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`POST /labels {"color":"#5319e7","name":"plan"}`}; !slices.Equal(lf.calls, want) || change != "created plan" {
		t.Fatalf("calls = %q, change %q", lf.calls, change)
	}
	lf = &labelsForgejo{labels: all("backlog")}
	if change, err = lf.srv(t).EnsureProjectLabels(ctx, "sf", "r", maintenanceTracks); err != nil || change != Unchanged || len(lf.calls) != 0 {
		t.Fatalf("maintenance: %q, %v, calls %q", change, err, lf.calls)
	}
}
