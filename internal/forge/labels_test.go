package forge_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func labelNames(f *forgetest.Forgejo, full string) []string {
	var out []string
	for _, l := range f.Repo(full).Labels {
		out = append(out, l.Name)
	}
	slices.Sort(out)
	return out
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

func issueWithLabels(t *testing.T, labels ...string) (*forgetest.Forgejo, *forge.Forgejo) {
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
