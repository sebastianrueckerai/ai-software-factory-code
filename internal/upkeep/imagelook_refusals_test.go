package upkeep_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func imagelookOneImage(t *testing.T) *imagelookRig {
	r := newImagelookRig(t)
	r.task("t-1", r.issue([]forgetest.Asset{imagelookAsset("img1.png", imagelookUUIDA, 72)}))
	r.serve(imagelookUUIDA, imagelookPNG)
	return r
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
