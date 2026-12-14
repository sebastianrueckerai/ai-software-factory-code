package planning_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func testMap() answers.MapAnswer {
	return answers.MapAnswer{
		Directories: []answers.DirNote{{Path: "internal/store", Role: "the Postgres store"}, {Path: "cmd/app", Role: "the binary"}},
		Conventions: []string{"tests sit beside the code"},
		Check:       "bash check changed",
		Memory:      []answers.Place{{Path: "internal/store/links.go", From: 10, To: 12, Excerpt: "func (s *Store) Link(id string) (Link, error) {\n\treturn s.read(id)\n}", Why: "the read the redirect calls"}},
	}
}

// fileMap files raw as the exploration session does, and reads back the
// memory the task holds.
func (w *world) fileMap(id string, raw any) ([]string, factoryd.CodeMemory, bool) {
	w.t.Helper()
	b, ok := raw.(json.RawMessage)
	if !ok {
		var err error
		if b, err = json.Marshal(raw); err != nil {
			w.t.Fatal(err)
		}
	}
	found, err := w.runner.FileAnswer(context.Background(), id, policy.ToolFileMap, b)
	if err != nil {
		w.t.Fatal(err)
	}
	m, held, err := w.pg.CodeMemory(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return found, m, held
}

// A sound file_map is the task's code memory, as filed; the session's end
// stamps the commit.
func TestFileMapStoresTheMemory(t *testing.T) {
	w := partsWorld(t)
	found, m, held := w.fileMap("t-plan", testMap())
	if len(found) != 0 || !held || !reflect.DeepEqual(m.MapAnswer, testMap()) {
		t.Fatalf("findings %q, held %v, memory %+v; want testMap", found, held, m)
	}
}

// The code memory stands beside the plan draft, not in it: a refused filing keeps the part
// alone in the draft, and the stored revision deletes the draft and leaves the memory.
func TestCodeMemoryOutlivesThePlanDraft(t *testing.T) {
	w := partsWorld(t)
	ctx := context.Background()
	if err := w.pg.SetCodeMemory(ctx, "t-plan", factoryd.CodeMemory{Head: "abc123", MapAnswer: testMap()}); err != nil {
		t.Fatal(err)
	}
	p := linkPlan()
	if res, err := w.filePart(stepSpec, p.spec); err != nil || len(res.Findings) != 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	dup := linkPlan().criteria
	dup.Criteria[1].ID = "links_crud"
	if res, err := w.filePart(stepCriteria, dup); err != nil || len(res.Findings) != 1 {
		t.Fatalf("a duplicate: %+v, %v", res, err)
	}
	if d, _, _ := w.pg.PlanDraft(ctx, "t-plan"); !strings.Contains(string(d.Plan), "links_crud") || strings.Contains(string(d.Plan), "Postgres store") {
		t.Fatalf("after a refusal: draft %s, want the parts and no memory", d.Plan)
	}
	if res, err := w.filePart(stepCriteria, p.criteria); err != nil || len(res.Findings) != 0 {
		t.Fatalf("criteria: %+v, %v", res, err)
	}
	if res, err := w.filePart(stepCards, p.cards); err != nil || res.Revision != 1 {
		t.Fatalf("cards: %+v, %v", res, err)
	}
	if _, ok, _ := w.pg.PlanDraft(ctx, "t-plan"); ok {
		t.Fatal("the revision left the draft")
	}
	if m, _, _ := w.pg.CodeMemory(ctx, "t-plan"); m.Head != "abc123" || !reflect.DeepEqual(m.MapAnswer, testMap()) {
		t.Fatalf("after the revision: memory %+v, want testMap at abc123", m)
	}
}

// remember adds a place to the memory the card reads: a plan's card adds to its plan's,
// a card without any memory starts its own, and a place without an excerpt is refused
// with the place named. A spec that names a site the memory lacks is refused.
func TestRememberAddsToTheMemoryTheCardReads(t *testing.T) {
	w := partsWorld(t)
	ctx := context.Background()
	w.fileMap("t-plan", testMap())
	w.fileFirstPath(linkPlan())
	card := w.create(kernel.Task{ID: "t-card", Kind: "agent", Status: "running", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "t-plan",
		PlanKey: "foundation", Repository: repo, IssueNumber: 10})
	lone := w.create(kernel.Task{ID: "t-lone", Kind: "agent", Status: "running", Track: policy.TrackDirect, Source: factoryd.SourceWebhook, Repository: repo, IssueNumber: 30})
	place := `{"path":"./web/app.js","from":4,"to":9,"excerpt":"function go() {}","why":"the click handler"}`
	for _, id := range []string{card.ID, lone.ID} {
		if found, err := w.runner.FileAnswer(ctx, id, policy.ToolRemember, json.RawMessage(place)); err != nil || len(found) != 0 {
			t.Fatalf("%s: remember = %q, %v", id, found, err)
		}
	}
	want := answers.Place{Path: "web/app.js", From: 4, To: 9, Excerpt: "function go() {}", Why: "the click handler"}
	if m, _, _ := w.pg.CodeMemory(ctx, "t-plan"); len(m.Memory) != 2 || m.Memory[0] != testMap().Memory[0] || m.Memory[1] != want {
		t.Errorf("the plan's memory = %+v, want its place and web/app.js", m.Memory)
	}
	if _, held, _ := w.pg.CodeMemory(ctx, card.ID); held {
		t.Error("the plan's card got a memory of its own")
	}
	if m, _, _ := w.pg.CodeMemory(ctx, lone.ID); len(m.Memory) != 1 || m.Memory[0] != want {
		t.Errorf("t-lone's memory = %+v, want web/app.js alone", m.Memory)
	}
	found, err := w.runner.FileAnswer(ctx, lone.ID, policy.ToolRemember, json.RawMessage(`{"path":"a.go","from":1,"to":2,"excerpt":"","why":"w"}`))
	if want := []string{"remember: the place a.go:1-2 has no excerpt: copy the lines of the range that matter"}; err != nil || !slices.Equal(found, want) {
		t.Errorf("an empty excerpt: %q, %v; want %q", found, err, want)
	}
}
