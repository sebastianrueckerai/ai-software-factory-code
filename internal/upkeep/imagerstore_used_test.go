package upkeep_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const imagerstoreRepo = "demo/app"

var imagerstoreSince = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func imagerstoreCard(t *testing.T, s *factoryd.PGStore, id, repository, image, ranOn, status string, created time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := s.CreateTask(ctx, kernel.Task{ID: id, Status: status, Repository: repository, Objective: id, Image: image, Track: "direct", CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if ranOn != "" {
		if err := s.SetTaskImage(ctx, id, "git.example.org/"+ranOn+"@sha256:"+strings.Repeat("a", 64), nil); err != nil {
			t.Fatal(err)
		}
	}
}

func imagerstoreUsed(t *testing.T, s *factoryd.PGStore, repository, image, store string) bool {
	t.Helper()
	ok, err := s.ImageUsed(context.Background(), repository, image, store, imagerstoreSince)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestImagerstoreAnImageNoCardNamesOrRanOnIsUnused(t *testing.T) {
	s := newImagerstore(t)
	if imagerstoreUsed(t, s, imagerstoreRepo, "browser", "sf/sandbox-demo.browser") {
		t.Fatal("used with no card")
	}
}

func TestImagerstoreAnUnfinishedCardNamingTheImageUsesItHoweverOld(t *testing.T) {
	s := newImagerstore(t)
	imagerstoreCard(t, s, "t-plan", imagerstoreRepo, "video", "", "waiting-deps", imagerstoreSince.Add(-40*24*time.Hour))
	if !imagerstoreUsed(t, s, imagerstoreRepo, "video", "sf/sandbox-demo.video") {
		t.Fatal("a card waiting since 40 days names the image, so it is used")
	}
}

func TestImagerstoreAnUnfinishedCardThatRanOnABuildOfTheImageUsesIt(t *testing.T) {
	s := newImagerstore(t)
	imagerstoreCard(t, s, "t-ran", imagerstoreRepo, "", "sf/sandbox-demo.browser", "running", imagerstoreSince)
	if !imagerstoreUsed(t, s, imagerstoreRepo, "browser", "sf/sandbox-demo.browser") {
		t.Fatal("a card whose digest is <host>/<store>@... is a use")
	}
}

func TestImagerstoreACardFinishedBeforeTheCutoffDoesNotUseTheImage(t *testing.T) {
	s := newImagerstore(t)
	before := imagerstoreSince.Add(-time.Second)
	imagerstoreCard(t, s, "t-old", imagerstoreRepo, "browser", "sf/sandbox-demo.browser", "done", before)
	if imagerstoreUsed(t, s, imagerstoreRepo, "browser", "sf/sandbox-demo.browser") {
		t.Fatal("finished one second before the cutoff: unused")
	}
}

func TestImagerstoreACardFinishedAtOrAfterTheCutoffUsesTheImage(t *testing.T) {
	s := newImagerstore(t)
	imagerstoreCard(t, s, "t-edge", imagerstoreRepo, "browser", "", "failed", imagerstoreSince)
	if !imagerstoreUsed(t, s, imagerstoreRepo, "browser", "sf/sandbox-demo.browser") {
		t.Fatal("finished exactly at the cutoff: used")
	}
	imagerstoreCard(t, s, "t-late", imagerstoreRepo, "", "sf/sandbox-demo.video", "done", imagerstoreSince.Add(24*time.Hour))
	if !imagerstoreUsed(t, s, imagerstoreRepo, "video", "sf/sandbox-demo.video") {
		t.Fatal("finished after the cutoff, ran on the build: used")
	}
}

func TestImagerstoreACardOfAnotherRepositoryOrImageOrStoreDoesNotUseIt(t *testing.T) {
	s := newImagerstore(t)
	now := imagerstoreSince.Add(time.Hour)
	imagerstoreCard(t, s, "t-elsewhere", "other/app", "browser", "sf/sandbox-demo.browser", "running", now)
	imagerstoreCard(t, s, "t-sibling", imagerstoreRepo, "browser2", "sf/sandbox-demo.browser2", "running", now)
	if imagerstoreUsed(t, s, imagerstoreRepo, "browser", "sf/sandbox-demo.browser") {
		t.Fatal("a card of another repository, and one on browser2 (whose digest holds .browser2@, not .browser@), do not use browser")
	}
}
