package freeze_test

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const (
	spokeLead   = "The provider's limit has held the "
	refusedHead = "Forgejo refused this card's issue"
)

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// onIssue matches the requests on issue n and its sub-paths.
func onIssue(n int64) func(*http.Request) bool {
	re := regexp.MustCompile(fmt.Sprintf(`/issues/%d(/|$)`, n))
	return func(r *http.Request) bool { return re.MatchString(r.URL.Path) }
}

// counted counts the requests pred matches and answers whether pred does.
func counted(n *int, pred func(*http.Request) bool) func(*http.Request) bool {
	return func(r *http.Request) bool {
		if pred(r) {
			*n++
			return true
		}
		return false
	}
}

// A filing that Forgejo refuses is told by its status. A 404, a 410 and a 422 are for good: the card is
// filed no more by the arms standing, and the class's next arm tries it again. Any other refusal or
// failure is tried again by every pass while the freeze stands: the first pass twice, as the row's arm
// and the standing freeze it becomes. Either way no other class stops, and a
// card files as soon as Forgejo takes it.
func TestAFilingForgejoRefusesIsTriedAgainByTheRuleOfItsStatus(t *testing.T) {
	for _, tc := range []struct {
		code      int
		forGood   bool
		retriesBy int
	}{{404, true, 1}, {410, true, 1}, {422, true, 1}, {403, false, 5}, {401, false, 5}, {500, false, 5}} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			r := newRig(t, "sf/acme")
			posts := 0
			r.fault.set(tc.code, counted(&posts, on("POST", "/issues")))
			r.frozen("sf/acme", "big", 5*time.Hour)
			for i := range 4 {
				r.at(time.Duration(i) * time.Minute)
				_ = r.pass()
			}
			if posts != tc.retriesBy || len(r.freezeCards("waiting-human")) != 0 {
				t.Fatalf("status %d: %d filings tried and %d cards, want %d tried and none", tc.code, posts, len(r.freezeCards("waiting-human")), tc.retriesBy)
			}
			r.fault.set(0, nil)
			r.at(5 * time.Minute)
			r.check()
			if tc.forGood {
				if len(r.freezeCards("waiting-human")) != 0 {
					t.Fatalf("a standing arm filed the card Forgejo refused for good")
				}
				r.frozen("sf/acme", "big", 5*time.Hour)
				r.check()
			}
			if got := r.freezeCards("waiting-human"); len(got) != 1 {
				t.Fatalf("cards %+v, want the one filed once Forgejo took it", got)
			}
		})
	}
}

// A card whose issue Forgejo refuses for good, when the card asks after waits.provider_limit, ends in one
// write: its face says so and names the reset and the start it held, a row names the cause, and the card
// filed in its place takes on the clock and the provider's words, and asks once on its own issue.
func TestAnAskForgejoRefusesForGoodEndsTheCardAndAReplacementAsksInItsPlace(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "w", "running", 2, "big")
	reset := r.now.Add(5 * time.Hour)
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	first := r.cardOf("sf/acme", "big")
	r.fault.set(404, onIssue(first.IssueNumber))
	r.at(31 * time.Minute)
	r.check()
	r.check()

	gone := r.card(first.ID)
	if gone.Status != "done" || !strings.Contains(gone.Objective, refusedHead) ||
		!strings.Contains(gone.Objective, "The class resets at "+stamp(reset)+" (the reset the provider named).") ||
		!strings.Contains(gone.Objective, "The freeze started at "+stamp(r.base)+".") {
		t.Fatalf("the given-up card is %s:\n%s", gone.Status, gone.Objective)
	}
	rows := events(t, r.s, first.ID, factoryd.EventFreezeIssueRefused)
	if len(rows) != 1 || rows[0].Detail["class"] != "big" || rows[0].Detail["issue"] != float64(first.IssueNumber) || rows[0].Detail["error"] == "" {
		t.Fatalf("the refusal's rows = %+v, want one naming class, issue and cause", rows)
	}
	waiting := r.freezeCards("waiting-human")
	if len(waiting) != 1 || waiting[0].ID == first.ID {
		t.Fatalf("waiting cards %+v, want the replacement alone", waiting)
	}
	next := waiting[0]
	for _, want := range []string{"Class: big", words, "The class resets at " + stamp(reset), "The freeze started at " + stamp(r.base) + ".", "2 cards of the class wait", spokeLead} {
		if !strings.Contains(next.Objective, want) {
			t.Errorf("the replacement lacks %q:\n%s", want, next.Objective)
		}
	}
	if n := r.count(next, spokeLead); n != 1 {
		t.Fatalf("the replacement asked %d times on its issue, want once", n)
	}
}

// When the replacement's filing fails too, the next pass files it on the given-up card's clock, and when
// the class resumes the given-up card's face forgets its reset, so a later freeze starts its own clock.
func TestAReplacementFiledLateTakesTheGivenUpCardsClockAndTheResumeEndsIt(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	first := r.cardOf("sf/acme", "big")
	posts := 0
	r.fault.set(404, func(req *http.Request) bool {
		if on("POST", "/issues")(req) {
			posts++
			return posts == 1
		}
		return onIssue(first.IssueNumber)(req)
	})
	r.at(31 * time.Minute)
	r.check()
	if got := r.freezeCards("waiting-human"); len(got) != 0 || r.card(first.ID).Status != "done" {
		t.Fatalf("after the refused refiling the waiting cards are %+v, want none", got)
	}
	r.at(35 * time.Minute)
	r.check()
	waiting := r.freezeCards("waiting-human")
	if len(waiting) != 1 || !strings.Contains(waiting[0].Objective, "The freeze started at "+stamp(r.base)+".") {
		t.Fatalf("the late replacement is %+v, want one that started with the freeze at %s", waiting, stamp(r.base))
	}
	r.at(60 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	if got := r.card(first.ID).Objective; strings.Contains(got, "The class resets at") || !strings.Contains(got, refusedHead) {
		t.Fatalf("the given-up card after the resume:\n%s\nwant its reset gone and its refusal kept", got)
	}
}

// A Forgejo that refuses an ask of a card without saying its issue is gone leaves the card: a 403 is tried
// again each pass and stops nothing, and a failure that is no refusal comes back from the pass until the
// ask posts. A face that fails to take the ask after its comment posted gets the ask on the next pass
// with no second comment.
func TestAnAskThatForgejoOrTheStoreStopsIsMadeOnceWhenItGoesThrough(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		wantErr bool
	}{{"a refusal", 403, false}, {"a failure", 500, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "sf/acme")
			r.frozen("sf/acme", "big", 5*time.Hour)
			r.check()
			card := r.cardOf("sf/acme", "big")
			posts := 0
			r.fault.set(tc.code, counted(&posts, on("POST", "/comments")))
			for i := range 3 {
				r.at(time.Duration(31+i) * time.Minute)
				if err := r.pass(); (err != nil) != tc.wantErr {
					t.Fatalf("pass %d error = %v, want error %v", i, err, tc.wantErr)
				}
			}
			if posts != 3 || r.count(card, spokeLead) != 0 || strings.Contains(r.card(card.ID).Objective, spokeLead) {
				t.Fatalf("%d tries, the ask on the issue %d times: want 3 tries and no ask said", posts, r.count(card, spokeLead))
			}
			r.fault.set(0, nil)
			r.at(40 * time.Minute)
			r.check()
			r.check()
			if r.count(card, spokeLead) != 1 || !strings.Contains(r.card(card.ID).Objective, spokeLead) {
				t.Fatalf("the ask on the issue %d times, on the face %v, want once and on it", r.count(card, spokeLead), strings.Contains(r.card(card.ID).Objective, spokeLead))
			}
		})
	}

	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.fail("FaceFreezeCard", 1)
	r.at(31 * time.Minute)
	if err := r.pass(); err == nil {
		t.Fatalf("the pass whose face write failed reported no error")
	}
	if r.count(card, spokeLead) != 1 || strings.Contains(r.card(card.ID).Objective, spokeLead) {
		t.Fatalf("after the lost face write: the ask on the issue %d times, on the face %v, want said once and not yet on the face", r.count(card, spokeLead), strings.Contains(r.card(card.ID).Objective, spokeLead))
	}
	r.check()
	if r.count(card, spokeLead) != 1 || !strings.Contains(r.card(card.ID).Objective, spokeLead) {
		t.Fatalf("the next pass left the ask %d times on the issue, on the face %v, want once and on it", r.count(card, spokeLead), strings.Contains(r.card(card.ID).Objective, spokeLead))
	}
}
