package forge_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func labelNames(f *forgetest.Forgejo, full string) []string {
	var out []string
	for _, l := range f.Repo(full).Labels {
		out = append(out, l.Name)
	}
	slices.Sort(out)
	return out
}

func TestCreateLabelAndListLabelsAgree(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	ctx := context.Background()
	if err := c.CreateLabel(ctx, "sf", "r", "agent", "#ededed"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateLabel(ctx, "sf", "r", "human", "#c2e0c6"); err != nil {
		t.Fatal(err)
	}
	got, err := c.ListLabels(ctx, "sf", "r")
	if err != nil || len(got) != 2 || got[0].Name != "agent" || got[1].Name != "human" || got[0].ID == 0 || got[0].ID == got[1].ID {
		t.Errorf("ListLabels = %+v, %v; want agent then human with distinct ids", got, err)
	}
	if l := f.Repo("sf/r").Labels[1]; l.Color != "#c2e0c6" {
		t.Errorf("color sent = %q, want #c2e0c6", l.Color)
	}
	if err := c.CreateLabel(ctx, "sf", "r", "agent", "#ededed"); err == nil || !strings.Contains(err.Error(), "status 409") {
		t.Errorf("creating a label twice: %v, want a 409", err)
	}
}

func TestListLabelsReadsEveryPage(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	ctx := context.Background()
	f.MaxItems = 2
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		if err := c.CreateLabel(ctx, "sf", "r", n, "#ededed"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.ListLabels(ctx, "sf", "r")
	if err != nil || len(got) != 5 || got[4].Name != "e" {
		t.Errorf("ListLabels = %+v, %v; want five over pages of two, ending e", got, err)
	}
}

func TestEnsureLabelsCreatesOnlyTheMissingAndSaysSo(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	ctx := context.Background()
	for _, n := range []string{"agent", "state/queued"} {
		if err := c.CreateLabel(ctx, "sf", "r", n, "#ededed"); err != nil {
			t.Fatal(err)
		}
	}
	wanted := map[string]string{"agent": "#ededed", "state/queued": "#ededed", "human": "#c2e0c6", "bug": "#cf222e"}
	change, err := c.EnsureLabels(ctx, "sf", "r", wanted)
	if err != nil || change != "created bug, human" {
		t.Errorf("EnsureLabels = %q, %v; want \"created bug, human\"", change, err)
	}
	if got := labelNames(f, "sf/r"); !slices.Equal(got, []string{"agent", "bug", "human", "state/queued"}) {
		t.Errorf("labels = %v", got)
	}
	posts := 0
	for _, line := range f.Calls(http.MethodPost) {
		if strings.HasPrefix(line, "POST /api/v1/repos/sf/r/labels") {
			posts++
		}
	}
	if posts != 4 {
		t.Errorf("%d label posts, want 4 (the two seeded, then bug and human)", posts)
	}
	change, err = c.EnsureLabels(ctx, "sf", "r", wanted)
	if err != nil || change != kube.Unchanged {
		t.Errorf("second EnsureLabels = %q, %v; want Unchanged", change, err)
	}
}

func TestEnsureLabelsJoinsEveryCreateError(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.Fail("POST /api/v1/repos/sf/r/labels", http.StatusForbidden, `{"message":"nope"}`)
	change, err := c.EnsureLabels(context.Background(), "sf", "r", map[string]string{"agent": "#ededed", "human": "#c2e0c6"})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"label agent:", "label human:", "status 403"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if change != "created agent, human" {
		t.Errorf("change = %q, want it to name what it tried", change)
	}
}

func TestEnsureLabelsNamesTheRepositoryWhenTheListFails(t *testing.T) {
	_, c := newForge(t)
	change, err := c.EnsureLabels(context.Background(), "sf", "missing", map[string]string{"agent": "#ededed"})
	if err == nil || !strings.Contains(err.Error(), "forgejo ensure labels sf/missing:") || change != "" {
		t.Errorf("EnsureLabels = %q, %v", change, err)
	}
}

func TestEnsureProjectLabelsCreatesBootLabelsAndOnlyAPlanTracksPlanLabel(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/direct", nil)
	change, err := c.EnsureProjectLabels(ctx, "sf", "direct", policy.Tracks{})
	if err != nil || change == kube.Unchanged {
		t.Fatalf("EnsureProjectLabels = %q, %v", change, err)
	}
	direct := labelNames(f, "sf/direct")
	for name, color := range factoryd.BootLabels {
		if !slices.Contains(direct, name) {
			t.Errorf("boot label %s missing", name)
		}
		for _, l := range f.Repo("sf/direct").Labels {
			if l.Name == name && l.Color != color {
				t.Errorf("label %s has color %s, want %s", name, l.Color, color)
			}
		}
	}
	if slices.Contains(direct, factoryd.LabelPlan) {
		t.Error("a process without a plan track got the plan label")
	}
	if change, err := c.EnsureProjectLabels(ctx, "sf", "direct", policy.Tracks{}); err != nil || change != kube.Unchanged {
		t.Errorf("second run = %q, %v; want Unchanged", change, err)
	}

	newRepo(t, f, "sf/planned", nil)
	if _, err := c.EnsureProjectLabels(ctx, "sf", "planned", policy.Tracks{Plan: &policy.Track{}}); err != nil {
		t.Fatal(err)
	}
	planned := labelNames(f, "sf/planned")
	if !slices.Contains(planned, factoryd.LabelPlan) {
		t.Error("a process with a plan track lacks the plan label")
	}
	if extra := slices.DeleteFunc(slices.Clone(planned), func(n string) bool { return slices.Contains(direct, n) }); !slices.Equal(extra, []string{factoryd.LabelPlan}) {
		t.Errorf("the plan track adds %v, want just plan", extra)
	}
}

func TestBootLabelsNameTheStatesAGateAndTheIntakeUse(t *testing.T) {
	for _, name := range []string{"agent", "human", "bug", "improvement", "priority/p1", "priority/p2", "priority/p3", "severity/critical", "severity/high", "severity/medium", "severity/low", "state/queued", "state/running", "state/done", "state/failed", "state/in-review"} {
		if _, ok := factoryd.BootLabels[name]; !ok {
			t.Errorf("BootLabels lacks %s", name)
		}
	}
}

// BootLabels holds 27 names. A repository that already has agent and
// priority/p0, on two pages of two (agent, filler | priority/p0), gets the
// other 25 and no 409 for a label the second page held. Created names are
// reported sorted by byte order.
func TestBootLabelsCoverPriorityAndSeverityAcrossPages(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	for _, n := range []string{"agent", "filler", "priority/p0"} {
		if err := c.CreateLabel(ctx, "sf", "r", n, "#ededed"); err != nil {
			t.Fatal(err)
		}
	}
	f.MaxItems = 2
	change, err := c.EnsureLabels(ctx, "sf", "r", factoryd.BootLabels)
	if err != nil {
		t.Fatal(err)
	}
	want := "created " + strings.Join([]string{
		"bug", "human", "improvement", "noise", "priority/p1", "priority/p2", "priority/p3", "real", "routine",
		"severity/critical", "severity/high", "severity/low", "severity/medium",
		"state/closed", "state/done", "state/failed", "state/in-review", "state/queued", "state/refused", "state/running",
		"state/waiting-agent", "state/waiting-deps", "state/waiting-human", "state/waiting-image", "state/waiting-poster",
	}, ", ")
	if string(change) != want {
		t.Errorf("change = %q\nwant     %q", change, want)
	}
	if got := len(labelNames(f, "sf/r")); got != 28 {
		t.Errorf("%d labels, want 28 (27 boot labels and filler)", got)
	}
}

func issueWithLabels(t *testing.T, labels ...string) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.AddIssue("sf/r", f.BotUser, "t", "b", labels...)
	return f, c
}

func TestIssueLabelsListsNamesAndReplaceSetsExactlyThose(t *testing.T) {
	f, c := issueWithLabels(t, "agent", "state/queued")
	for _, n := range []string{"human", "bug"} {
		if err := c.CreateLabel(context.Background(), "sf", "r", n, "#ededed"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	got, err := c.IssueLabels(ctx, "sf", "r", 1)
	if err != nil || !slices.Equal(got, []string{"agent", "state/queued"}) {
		t.Errorf("IssueLabels = %v, %v", got, err)
	}
	if err := c.ReplaceIssueLabels(ctx, "sf", "r", 1, []string{"bug", "human"}); err != nil {
		t.Fatal(err)
	}
	if got := f.Issue("sf/r", 1).Labels; !slices.Equal(got, []string{"bug", "human"}) {
		t.Errorf("labels after replace = %v", got)
	}
	if err := c.ReplaceIssueLabels(ctx, "sf", "r", 1, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.IssueLabels(ctx, "sf", "r", 1); len(got) != 0 {
		t.Errorf("labels after an empty replace = %v", got)
	}
}

func TestIssueLabelsRefuseAnIssueThatIsNotThere(t *testing.T) {
	_, c := issueWithLabels(t)
	ctx := context.Background()
	if _, err := c.IssueLabels(ctx, "sf", "r", 9); err == nil {
		t.Error("IssueLabels of a missing issue returned no error")
	}
	if err := c.ReplaceIssueLabels(ctx, "sf", "r", 9, []string{"agent"}); err == nil {
		t.Error("ReplaceIssueLabels of a missing issue returned no error")
	}
	if err := c.ReplaceIssueLabels(ctx, "sf", "r", 1, []string{"nonexistent"}); err == nil || !strings.Contains(err.Error(), "status 422") {
		t.Errorf("replacing with a label the repository lacks: %v, want a 422", err)
	}
}

func TestSetStateLabelSwapsExactlyOneStateLabel(t *testing.T) {
	f, c := issueWithLabels(t, "agent", "state/queued")
	ctx := context.Background()
	if err := c.CreateLabel(ctx, "sf", "r", "state/running", "#ededed"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetStateLabel(ctx, "sf", "r", 1, "running"); err != nil {
		t.Fatal(err)
	}
	if got := f.Issue("sf/r", 1).Labels; !slices.Equal(got, []string{"agent", "state/running"}) {
		t.Errorf("labels = %v, want agent kept and state/running in place of state/queued", got)
	}
	if err := c.SetStateLabel(ctx, "sf", "r", 1, "running"); err != nil {
		t.Fatal(err)
	}
	if got := f.Issue("sf/r", 1).Labels; !slices.Equal(got, []string{"agent", "state/running"}) {
		t.Errorf("labels after the same state again = %v", got)
	}
}

func TestSetStateLabelOnAnIssueWithoutAStateAddsOne(t *testing.T) {
	f, c := issueWithLabels(t, "human")
	ctx := context.Background()
	if err := c.CreateLabel(ctx, "sf", "r", "state/done", "#ededed"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetStateLabel(ctx, "sf", "r", 1, "done"); err != nil {
		t.Fatal(err)
	}
	if got := f.Issue("sf/r", 1).Labels; !slices.Equal(got, []string{"human", "state/done"}) {
		t.Errorf("labels = %v", got)
	}
}

func TestSetStateLabelNamesTheIssueWhenItCannotRead(t *testing.T) {
	_, c := issueWithLabels(t)
	err := c.SetStateLabel(context.Background(), "sf", "r", 9, "done")
	if err == nil || !strings.Contains(err.Error(), "forgejo set state label sf/r#9:") {
		t.Errorf("error = %v", err)
	}
}

func TestSetStateLabelWithoutTheLabelInTheRepositoryIsRefused(t *testing.T) {
	_, c := issueWithLabels(t, "agent")
	if err := c.SetStateLabel(context.Background(), "sf", "r", 1, "never-created"); err == nil {
		t.Error("a state label the repository lacks was accepted")
	}
}

func TestLabelAdderIsTheLatestAdderOfAWantedLabelOtherThanSkip(t *testing.T) {
	f, c := issueWithLabels(t)
	f.AddUser("rita", "pw")
	f.AddUser("dave", "pw")
	f.Label("sf/r", 1, "rita", "human", true)
	f.Label("sf/r", 1, "dave", "bug", true)
	f.Label("sf/r", 1, f.BotUser, "human", true)
	f.Label("sf/r", 1, "rita", "other", true)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		labels []string
		skip   string
		want   string
	}{
		{"latest human adder past the skipped bot", []string{"human"}, f.BotUser, "rita"},
		{"nothing skipped", []string{"human"}, "", f.BotUser},
		{"two wanted labels, the later wins", []string{"human", "bug"}, f.BotUser, "dave"},
		{"a label nobody added", []string{"agent"}, f.BotUser, ""},
	} {
		got, err := c.LabelAdder(ctx, "sf", "r", 1, tc.labels, tc.skip)
		if err != nil || got != tc.want {
			t.Errorf("%s: LabelAdder = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestLabelAdderIgnoresRemovals(t *testing.T) {
	f, c := issueWithLabels(t)
	f.AddUser("rita", "pw")
	f.Label("sf/r", 1, "rita", "human", true)
	f.Label("sf/r", 1, "dave", "human", false)
	got, err := c.LabelAdder(context.Background(), "sf", "r", 1, []string{"human"}, f.BotUser)
	if err != nil || got != "rita" {
		t.Errorf("LabelAdder = %q, %v; want rita, the removal not counting", got, err)
	}
}

func TestLabelAdderPagesTheTimelineAndFailsOnAMissingIssue(t *testing.T) {
	f, c := issueWithLabels(t)
	f.AddUser("rita", "pw")
	f.MaxItems = 2
	for range 3 {
		f.Label("sf/r", 1, "rita", "human", true)
		f.Label("sf/r", 1, "rita", "human", false)
	}
	f.Label("sf/r", 1, "rita", "bug", true)
	got, err := c.LabelAdder(context.Background(), "sf", "r", 1, []string{"bug"}, "")
	if err != nil || got != "rita" {
		t.Errorf("LabelAdder past the first page = %q, %v; want rita", got, err)
	}
	if _, err := c.LabelAdder(context.Background(), "sf", "r", 9, []string{"bug"}, ""); err == nil {
		t.Error("LabelAdder of a missing issue returned no error")
	}
}

func TestIssueLabelsRefusesAMalformedAnswer(t *testing.T) {
	f, c := issueWithLabels(t)
	f.Fail("GET /api/v1/repos/sf/r/issues/1/labels", http.StatusOK, `{"not":"a list"}`)
	if _, err := c.IssueLabels(context.Background(), "sf", "r", 1); err == nil || !strings.Contains(err.Error(), "forgejo issue labels sf/r#1:") {
		t.Errorf("error = %v", err)
	}
}
