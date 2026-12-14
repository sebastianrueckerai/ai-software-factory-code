package upkeep_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func imagelookOneImage(t *testing.T) *imagelookRig {
	r := newImagelookRig(t)
	r.task("t-1", r.issue([]forgetest.Asset{imagelookAsset("img1.png", imagelookUUIDA, 72)}))
	r.serve(imagelookUUIDA, imagelookPNG)
	return r
}

func TestACardImageThatIsNoPictureIsRefusedByItsType(t *testing.T) {
	r := imagelookOneImage(t)
	r.serve(imagelookUUIDA, []byte("<html>not a picture</html>"))
	code, body := r.look(`{"task_id":"t-1","card_image":"img1"}`)
	if want := "analyze_image: img1.png is text/html; charset=utf-8, not PNG, JPEG, WebP or GIF: name an image file of one of those types"; code != http.StatusUnsupportedMediaType || body != want {
		t.Fatalf("not an image = %d %q, want 415 %q", code, body, want)
	}
	if got := len(r.vision.called()); got != 0 {
		t.Fatalf("vision calls = %d, want none", got)
	}
}

func TestAVisionModelsRefusalIsNamedAndItsFailureAsksAgainShortly(t *testing.T) {
	r := imagelookOneImage(t)
	r.vision.set(func(v *imagelookVision) {
		v.err = &policy.Refusal{Decision: "refused_budget", Reason: "task t-1 has 0.000100 EUR left"}
	})
	code, body := r.look(`{"task_id":"t-1","card_image":"img1"}`)
	if want := "the look at img1.png was refused (refused_budget): task t-1 has 0.000100 EUR left"; code != http.StatusConflict || body != want {
		t.Fatalf("refused = %d %q, want 409 %q", code, body, want)
	}
	r.vision.set(func(v *imagelookVision) { v.err = errors.New("stream ended before [DONE]") })
	code, body = r.look(`{"task_id":"t-1","card_image":"img1"}`)
	if want := "the vision model did not answer on img1.png: try again shortly"; code != http.StatusBadGateway || body != want {
		t.Fatalf("vision error = %d %q, want 502 %q", code, body, want)
	}
}

func TestALookRequestNeedsATaskAndExactlyOneImageAndAnUnendedTaskThatNamesAVisionModel(t *testing.T) {
	r := imagelookOneImage(t)
	r.task("t-9", 0, func(t *kernel.Task) { t.Status = factoryd.FinalStatuses[0] })
	for in, want := range map[string]struct {
		code int
		body string
	}{
		`{"task_id":"t-1"}`:     {http.StatusBadRequest, "task_id and exactly one of path and card_image are required"},
		`{"card_image":"img1"}`: {http.StatusBadRequest, "task_id and exactly one of path and card_image are required"},
		`{"task_id":"t-1","path":"a.png","card_image":"img1"}`: {http.StatusBadRequest, "task_id and exactly one of path and card_image are required"},
		`{"task_id":"t-8","card_image":"img1"}`:                {http.StatusNotFound, "no task t-8"},
		`{"task_id":"t-9","card_image":"img1"}`:                {http.StatusConflict, "task t-9 is " + factoryd.FinalStatuses[0]},
	} {
		if code, body := r.look(in); code != want.code || body != want.body {
			t.Errorf("%s = %d %q, want %d %q", in, code, body, want.code, want.body)
		}
	}
	if code, body := r.look(`{"task_id":`); code != http.StatusBadRequest || !strings.HasPrefix(body, "body: ") {
		t.Errorf("a cut body = %d %q, want 400 starting body: ", code, body)
	}
	if code, body := r.look(`{"task_id":"t-1","ask":"` + strings.Repeat("x", 64<<10) + `","card_image":"img1"}`); code != http.StatusBadRequest || !strings.HasPrefix(body, "body: ") {
		t.Errorf("a body over 64 KiB = %d %.40q, want 400 starting body: ", code, body)
	}
}

func TestAClassThatNamesNoVisionModelRefusesTheLookBeforeReadingAnything(t *testing.T) {
	r := imagelookOneImage(t)
	coder := r.version.Document.Classes["coder"]
	coder.VisionModel = ""
	r.version.Document.Classes["coder"] = coder
	code, body := r.look(`{"task_id":"t-1","card_image":"img1"}`)
	if want := `the classes ["coder"] of task t-1 name no vision_model, which a look calls`; code != http.StatusConflict || body != want {
		t.Fatalf("no vision model = %d %q, want 409 %q", code, body, want)
	}
	if got := r.forgejoReads(); got != 0 {
		t.Fatalf("Forgejo was asked %d times", got)
	}
}
