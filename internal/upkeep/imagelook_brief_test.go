package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const imagelookIssueAsk = "Describe this image from an issue for a coding agent that cannot see it, and copy every text and error message in it word for word."

const imagelookUnscreened = "no screening saw it: ask the issue's author what it shows if the work needs it"

// imagelookThin runs the thin-issue check of task id, which the label model answers "not thin", and
// returns the images its question carried.
func imagelookThin(t *testing.T, r *imagelookRig, id string) []harness.IssueImage {
	t.Helper()
	r.gw.mu.Lock()
	r.gw.choice = "false"
	before := len(r.gw.asked)
	r.gw.mu.Unlock()
	if ask, err := r.runner.ThinIssue(context.Background(), id); err != nil || ask != "" {
		t.Fatalf("ThinIssue(%s) = %q, %v, want no ask", id, ask, err)
	}
	asked := r.gw.questions()
	if len(asked) != before+1 {
		t.Fatalf("label questions %d, want %d", len(asked), before+1)
	}
	var in struct{ Images []harness.IssueImage }
	if err := json.Unmarshal(asked[before].Input, &in); err != nil {
		t.Fatal(err)
	}
	return in.Images
}

// imagelookFiled is a card t-1 whose issue carries img1.png, with children t-2 and t-7 on issues of their own.
func imagelookFiled(t *testing.T) *imagelookRig {
	r := newImagelookRig(t)
	n := r.issue([]forgetest.Asset{imagelookAsset("img1.png", imagelookUUIDA, 72)})
	r.serve(imagelookUUIDA, imagelookPNG)
	r.task("t-1", n)
	for _, id := range []string{"t-2", "t-7"} {
		r.task(id, r.issue(nil), func(t *kernel.Task) { t.Parent = "t-1" })
	}
	return r
}

func TestSiblingCardsTakeTheirParentsImageFromOneLook(t *testing.T) {
	r := imagelookFiled(t)
	want := []harness.IssueImage{{Name: "img1.png", Text: imagelookGrey}}
	for _, id := range []string{"t-2", "t-7"} {
		if got := imagelookThin(t, r, id); !slices.Equal(got, want) {
			t.Fatalf("%s images %+v, want %+v", id, got, want)
		}
	}
	if got := len(r.vision.called()); got != 1 {
		t.Fatalf("vision calls %d, want the one both share", got)
	}
}

// imagelookWait polls cond for up to a minute.
func imagelookWait(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestALookWithoutADescriptionNamesWhyAndIsBookedSoTheNextBriefLooksNoMore(t *testing.T) {
	frozen := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		prepare func(*imagelookRig)
		missing string
		looks   int
	}{
		"refused": {func(r *imagelookRig) {
			r.vision.err = &policy.Refusal{Decision: policy.RefusedBudget, Reason: "task headroom 0.000000 EUR"}
		}, "the look was refused (refused_budget): task headroom 0.000000 EUR", 1},
		"frozen": {func(r *imagelookRig) {
			r.vision.err = &policy.Refusal{Decision: "refused_provider_limit", Reason: "zai's limit holds until 10:00 UTC.", Until: frozen}
		}, "the look was refused (refused_provider_limit): zai's limit holds until 10:00 UTC. The class is frozen until 2026-11-28T10:00:00Z", 1},
		"failed": {func(r *imagelookRig) { r.vision.err = fmt.Errorf("stream ended before [DONE]") },
			"the vision model's call failed", 1},
		"empty": {func(r *imagelookRig) { r.vision.empty = true }, "the vision model gave no description", 1},
		"not a picture": {func(r *imagelookRig) { r.serve(imagelookUUIDA, []byte("<html>no</html>")) },
			"it is text/html; charset=utf-8, not a PNG, JPEG, WebP or GIF image", 0},
		"too large by its body": {func(r *imagelookRig) { r.serve(imagelookUUIDA, make([]byte, policy.MaxLookBytes+1)) },
			"it is larger than 8 MiB", 0},
		"unserved": {func(r *imagelookRig) {
			r.fj.Fail("GET /attachments/"+imagelookUUIDA, 500, "boom")
		}, "Forgejo did not answer its read", 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := imagelookFiled(t)
			tc.prepare(r)
			want := []harness.IssueImage{{Name: "img1.png", Missing: tc.missing}}
			for _, id := range []string{"t-2", "t-7"} {
				if got := imagelookThin(t, r, id); !slices.Equal(got, want) {
					t.Fatalf("%s images %+v, want %+v", id, got, want)
				}
			}
			if got := len(r.vision.called()); got != tc.looks {
				t.Fatalf("vision calls %d, want %d", got, tc.looks)
			}
			if got := len(r.attachmentReads()); got > 1 {
				t.Fatalf("attachment reads %d, want the one look's", got)
			}
		})
	}
}

// imagelookAppendTimeline adds a raw line to task id's timeline.
func imagelookAppendTimeline(t *testing.T, r *imagelookRig, id, line string) {
	t.Helper()
	ctx := context.Background()
	key := "sessions/" + id + "/timeline.jsonl"
	prev, err := r.s3.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s3.Put(ctx, key, append(prev, []byte(line+"\n")...)); err != nil {
		t.Fatal(err)
	}
}

func TestAScreeningsLookIsTheCardsSoTheCardsOwnBriefLooksNoMore(t *testing.T) {
	r := imagelookFiled(t)
	r.task("t-5", 0, func(t *kernel.Task) { t.Parent = "t-1"; t.Source = kernel.SourceScreening })
	want := []harness.IssueImage{{Name: "img1.png", Text: imagelookGrey}}
	if got := imagelookThin(t, r, "t-5"); !slices.Equal(got, want) {
		t.Fatalf("the screening's images %+v, want %+v", got, want)
	}
	if got := imagelookThin(t, r, "t-1"); !slices.Equal(got, want) || len(r.vision.called()) != 1 {
		t.Fatalf("the card's images %+v after %d looks, want the screening's one look", got, len(r.vision.called()))
	}
}

func TestABriefDescribesTenImagesAtMostCutsADescriptionAt4000AndDropsDuplicatesAndTextFiles(t *testing.T) {
	r := newImagelookRig(t)
	var assets []forgetest.Asset
	for i := range 12 {
		uuid := fmt.Sprintf("%08d-1111-4111-8111-111111111111", i)
		assets = append(assets, imagelookAsset(fmt.Sprintf("shot%d.png", i+1), uuid, 72))
		r.serve(uuid, imagelookPNG)
	}
	assets = append(assets, imagelookAsset("copy.png", fmt.Sprintf("%08d-1111-4111-8111-111111111111", 0), 72), imagelookAsset("notes.txt", imagelookUUIDD, 3))
	r.task("t-1", r.issue(assets))
	r.vision.text = strings.Repeat("a", 4100)
	got := imagelookThin(t, r, "t-1")
	if len(got) != 11 || len(r.vision.called()) != 10 {
		t.Fatalf("%d images after %d looks, want 10 described and one line for the rest", len(got), len(r.vision.called()))
	}
	if want := strings.Repeat("a", 3999) + "…"; got[0].Text != want || got[0].Name != "shot1.png" {
		t.Fatalf("first image %q of %d characters, want shot1.png cut at 4000", got[0].Name, len([]rune(got[0].Text)))
	}
	if want := (harness.IssueImage{Name: "shot11.png", Missing: "the brief describes 10 images at most: this one and 1 more are left out"}); got[10] != want {
		t.Fatalf("the rest %+v, want %+v", got[10], want)
	}
}

// imagelookAnswerCard is card t-1 whose issue carries img1.png, screened, and whose comment 1 carries two
// image.png and a notes.txt.
func imagelookAnswerCard(t *testing.T) *imagelookRig {
	r := newImagelookRig(t)
	n := r.issue([]forgetest.Asset{imagelookAsset("img1.png", imagelookUUIDA, 72)},
		forgetest.Comment{ID: 5, Body: "see", User: "visitor", Assets: []forgetest.Asset{
			imagelookAsset("image.png", imagelookUUIDB, 72), imagelookAsset("image.png", imagelookUUIDC, 78), imagelookAsset("notes.txt", imagelookUUIDD, 3)}})
	for _, u := range []string{imagelookUUIDA, imagelookUUIDB, imagelookUUIDC} {
		r.serve(u, imagelookPNG)
	}
	r.serve(imagelookUUIDD, []byte("just words"))
	r.task("t-1", n)
	return r
}

// imagelookScreened screens answer text with comment 5's images and returns the result and the answer the label model read.
func imagelookScreened(t *testing.T, r *imagelookRig) (factoryd.ScreenResult, string) {
	t.Helper()
	r.gw.mu.Lock()
	r.gw.choice = "true"
	r.gw.mu.Unlock()
	before := len(r.gw.questions())
	res, err := r.runner.ScreenAnswer(context.Background(), "t-1", "see", "What does it show?", 0, 5)
	if err != nil {
		t.Fatal(err)
	}
	asked := r.gw.questions()
	if len(asked) != before+1 {
		t.Fatalf("label questions %d, want %d", len(asked), before+1)
	}
	var in struct{ Answer string }
	if err := json.Unmarshal(asked[before].Input, &in); err != nil {
		t.Fatal(err)
	}
	return res, in.Answer
}

func TestAnAnswersImagesAreDescribedInsideTheAnswerTheScreeningJudges(t *testing.T) {
	r := imagelookAnswerCard(t)
	res, judged := imagelookScreened(t, r)
	want := "see\n\nImage \"image.png\":\n" + imagelookGrey + "\n\nImage \"image.png\":\n" + imagelookGrey
	if res.Verdict != factoryd.ScreenClear || res.Answer != want {
		t.Fatalf("result %+v, want clear with answer %q", res, want)
	}
	lines := strings.Split(judged, "\n")
	if len(lines) < 3 || strings.Join(lines[1:len(lines)-1], "\n") != want {
		t.Fatalf("screened answer %q, want the text and both images between the markers", judged)
	}
	if got := len(r.vision.called()); got != 2 {
		t.Fatalf("vision calls %d, want one per image of the comment", got)
	}
}
