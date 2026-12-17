package session_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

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
func imagelookScreened(t *testing.T, r *imagelookRig) (activityio.ScreenResult, string) {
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
	if res.Verdict != activityio.ScreenClear || res.Answer != want {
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
