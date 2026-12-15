package projects_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// templateCards are the ids of pull request #1's cards, newest first.
func (r *templateRig) cards() []string {
	r.t.Helper()
	cards, err := r.pg.TasksByPR(context.Background(), templateRepo, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	return ids
}

func (r *templateRig) task(id string) kernel.Task {
	r.t.Helper()
	task, ok, err := r.pg.Task(context.Background(), id)
	if err != nil || !ok {
		r.t.Fatalf("task %s: %v %v", id, ok, err)
	}
	return task
}

func TestTheOpeningPassFilesACardForTheOpenedPullRequestAndStartsItsRun(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	cards := r.cards()
	if len(cards) != 1 {
		t.Fatalf("cards %v, want the opening pass's one", cards)
	}
	row := r.task(cards[0])
	if row.Source != kernel.SourceTemplateUpdate || row.PRNumber != 1 || row.IssueNumber != 2 || row.Repository != templateRepo ||
		row.Status != "queued" || row.Track != "direct" || row.Process != "" {
		t.Fatalf("stored row = %+v, want a queued direct-track card with no process of pull request #1 and issue #2", row)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{row.ID}) {
		t.Fatalf("started %v, want the card's run", got)
	}
	is := r.fj.Issue(templateRepo, 2)
	if is == nil || is.Title != "Update the project from its template ts-go" ||
		!strings.HasPrefix(is.Body, "Why: The template ts-go changed since the project took it, and the project lacks the changes.\n\n") ||
		!strings.Contains(is.Body, "factoryd opened pull request #1 (Template update) for template ts-go") ||
		!strings.Contains(is.Body, "The card's merge merges the pull request.") {
		t.Fatalf("issue %+v", is)
	}
	if want := []string{"improvement", "state/queued"}; !slices.Equal(is.Labels, want) {
		t.Errorf("labels %v, want %v", is.Labels, want)
	}
}
