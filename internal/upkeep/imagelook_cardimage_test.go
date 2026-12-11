package upkeep_test

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// imagelookCard is a card whose issue carries img1.png and whose comment carries two image.png and a notes.txt:
// task t-1 on it, and t-2, a child of t-1 on an issue without images.
func imagelookCard(t *testing.T) (r *imagelookRig, n int64) {
	r = newImagelookRig(t)
	n = r.issue([]forgetest.Asset{imagelookAsset("img1.png", imagelookUUIDA, 72)},
		forgetest.Comment{ID: 5, Body: "see", User: "visitor", Assets: []forgetest.Asset{
			imagelookAsset("image.png", imagelookUUIDB, 72), imagelookAsset("image.png", imagelookUUIDC, 78), imagelookAsset("notes.txt", imagelookUUIDD, 3)}})
	r.serve(imagelookUUIDA, imagelookPNG)
	r.serve(imagelookUUIDB, imagelookPNG)
	r.serve(imagelookUUIDC, imagelookGIF)
	r.serve(imagelookUUIDD, []byte("just words"))
	r.task("t-1", n)
	r.task("t-2", r.issue(nil), func(t *factoryd.Task) { t.Parent = "t-1" })
	return r, n
}

func TestACardImageNamedByItsTextIsLookedAtOnTheCardsTaskWithTheAskPassedOn(t *testing.T) {
	r, _ := imagelookCard(t)
	code, body := r.look(`{"task_id":"t-1","card_image":"img1","ask":"is the button blue?"}`)
	if code != http.StatusOK || body != `{"text":"img1.png: a login form, the button grey"}` {
		t.Fatalf("look = %d %s", code, body)
	}
	calls := r.vision.called()
	if len(calls) != 1 || calls[0].Task != "t-1" || calls[0].Alias != "vision" || calls[0].Thread != "" || calls[0].Ask != "is the button blue?" ||
		calls[0].Type != "image/png" || !bytes.Equal(calls[0].Image, imagelookPNG) {
		t.Fatalf("vision calls = %+v", calls)
	}
	if got, want := r.attachmentReads(), []string{imagelookUUIDA + " basic " + imagelookBot}; !slices.Equal(got, want) {
		t.Fatalf("attachment reads = %q, want %q", got, want)
	}
}

func TestACommentImageIsNamedByItsLinkAndANameTwoImagesShareRefusesNamingTheirLinks(t *testing.T) {
	r, _ := imagelookCard(t)
	code, body := r.look(`{"task_id":"t-1","card_image":"![image](/attachments/` + imagelookUUIDC + `)"}`)
	calls := r.vision.called()
	if code != http.StatusOK || body != `{"text":"image.png: a login form, the button grey"}` || len(calls) != 1 || calls[0].Type != "image/gif" {
		t.Fatalf("by link = %d %s, vision %+v", code, body, calls)
	}
	links := "/attachments/" + imagelookUUIDB + ", /attachments/" + imagelookUUIDC
	code, body = r.look(`{"task_id":"t-1","card_image":"image.png"}`)
	if want := "2 images on card sf/app#1 are named image.png: name one by its link, " + links; code != http.StatusConflict || body != want {
		t.Fatalf("shared name = %d %q, want 409 %q", code, body, want)
	}
	if got := len(r.vision.called()); got != 1 {
		t.Fatalf("vision calls = %d, want the one by link", got)
	}
}

func TestANameNoImageHasRefusesNamingTheCardsImagesAndLeavesTheTextFileOut(t *testing.T) {
	r, n := imagelookCard(t)
	list := "img1.png, image.png (/attachments/" + imagelookUUIDB + "), image.png (/attachments/" + imagelookUUIDC + ")"
	for _, ref := range []string{"img9", "notes.txt"} {
		code, body := r.look(`{"task_id":"t-1","card_image":"` + ref + `"}`)
		if want := fmt.Sprintf("no image %s on card sf/app#%d: its images are %s", ref, n, list); code != http.StatusNotFound || body != want {
			t.Fatalf("%s = %d %q, want 404 %q", ref, code, body, want)
		}
	}
	if got := len(r.vision.called()); got != 0 {
		t.Fatalf("vision calls = %d, want none", got)
	}
}

func TestAPlansCardFindsTheImageItsParentsIssueWasFiledWith(t *testing.T) {
	r, _ := imagelookCard(t)
	code, body := r.look(`{"task_id":"t-2","card_image":"img1.png"}`)
	calls := r.vision.called()
	if code != http.StatusOK || body != `{"text":"img1.png: a login form, the button grey"}` || len(calls) != 1 || calls[0].Task != "t-2" {
		t.Fatalf("look = %d %s, vision %+v", code, body, calls)
	}
}

func TestAChildCardsRefusalNamesItsOwnIssueAndListsItsParentsImages(t *testing.T) {
	r, _ := imagelookCard(t)
	code, body := r.look(`{"task_id":"t-2","card_image":"nope"}`)
	if want := "no image nope on card sf/app#2: its images are img1.png, image.png (/attachments/" + imagelookUUIDB + "), image.png (/attachments/" + imagelookUUIDC + ")"; code != http.StatusNotFound || body != want {
		t.Fatalf("look = %d %q, want 404 %q", code, body, want)
	}
}

func TestACardWithoutImagesAndATaskWithoutAnIssueRefuseWithAWorkspaceFileInstead(t *testing.T) {
	r := newImagelookRig(t)
	r.task("t-1", r.issue(nil))
	r.task("t-2", 0)
	code, body := r.look(`{"task_id":"t-1","card_image":"img1"}`)
	if want := "card sf/app#1 carries no image: a workspace file is looked at with path"; code != http.StatusNotFound || body != want {
		t.Fatalf("no images = %d %q, want 404 %q", code, body, want)
	}
	code, body = r.look(`{"task_id":"t-2","card_image":"img1"}`)
	if want := "task t-2 has no issue, so no card image: look at a workspace file with path"; code != http.StatusConflict || body != want {
		t.Fatalf("no issue = %d %q, want 409 %q", code, body, want)
	}
}

func TestAnImageLargerThanTheLookTakesRefusesByItsListedSizeAndByItsBody(t *testing.T) {
	r := newImagelookRig(t)
	r.task("t-1", r.issue([]forgetest.Asset{imagelookAsset("big.png", imagelookUUIDA, 9<<20), imagelookAsset("lie.png", imagelookUUIDB, 72)}))
	r.serve(imagelookUUIDB, bytes.Repeat([]byte{1}, 8<<20+1))
	for _, name := range []string{"big", "lie"} {
		code, body := r.look(`{"task_id":"t-1","card_image":"` + name + `"}`)
		if want := "analyze_image: " + name + ".png on card sf/app#1 is larger than 8 MiB: look at a smaller image"; code != http.StatusRequestEntityTooLarge || body != want {
			t.Fatalf("%s = %d %q, want 413 %q", name, code, body, want)
		}
	}
	if got, want := r.attachmentReads(), []string{imagelookUUIDB + " basic " + imagelookBot}; !slices.Equal(got, want) {
		t.Fatalf("attachment reads = %q, want only the one whose listed size was small, %q", got, want)
	}
}

func TestACommentsOverOneMiBRefuseTheirImagesAndAFailingForgejoAsksAgainShortly(t *testing.T) {
	r := newImagelookRig(t)
	r.task("t-3", r.issue(nil, forgetest.Comment{ID: 9, Body: strings.Repeat("x", 1<<20), User: "visitor"}))
	r.task("t-4", r.issue(nil))
	r.fj.Fail("GET /api/v1/repos/sf/app/issues/2", http.StatusInternalServerError, `{"message":"boom"}`)
	code, body := r.look(`{"task_id":"t-3","card_image":"img1"}`)
	if want := "the comments of card sf/app#1 are over 1 MiB, so their images are not read: look at an image of the issue itself or a workspace file"; code != http.StatusConflict || body != want {
		t.Fatalf("long comments = %d %q, want 409 %q", code, body, want)
	}
	code, body = r.look(`{"task_id":"t-4","card_image":"img1"}`)
	if want := "Forgejo did not answer the read of img1: try again shortly"; code != http.StatusBadGateway || body != want {
		t.Fatalf("Forgejo failing = %d %q, want 502 %q", code, body, want)
	}
}
