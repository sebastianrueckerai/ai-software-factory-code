package metrics_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Reviews that answered not reviewed: a replayed attempt adds no answer, each genuine round and head its own.
func TestNotReviewedAnswersCountOncePerAttemptOverTheGenuineAnswers(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc3"
	dCard(t, s, "t-r1", repo, "", 71)
	long := strings.Repeat("n", 600)
	if id := dReview(t, s, "t-r1", repo, "c1", 1, "", long, dDay(0)); id == 0 {
		t.Fatal("the first answer recorded no row")
	}
	if id := dReview(t, s, "t-r1", repo, "c2", 1, "", "the gateway refused the review call", dDay(3)); id == 0 {
		t.Fatal("the second answer recorded no row")
	}
	if id := dReview(t, s, "t-r1", repo, "c2", 1, "", "the gateway refused the review call", dDay(3).Add(time.Hour)); id != 0 {
		t.Fatalf("the re-answered round recorded %d, want 0: one round, one row", id)
	}
	dReview(t, s, "t-r1", repo, "c3", 1, "concerns", "", dDay(4))
	dReview(t, s, "t-r1", repo, "c4", 1, "", "outside", dEnd())
	dCard(t, s, "t-r2", repo, "", 72)
	dReview(t, s, "t-r2", repo, "c5", 1, "concerns", "", dDay(-8))
	dReview(t, s, "t-r2", repo, "c6", 1, "", "early", dDay(-33))
	dCard(t, s, "t-o", "sf/other3", "", 73)
	dReview(t, s, "t-o", "sf/other3", "c7", 1, "", "elsewhere", dDay(5))

	var reason string
	if err := s.DB().QueryRowContext(context.Background(),
		`SELECT detail->>'reason' FROM events WHERE kind = $1 AND repository = $2 AND detail->>'commit' = 'c1'`,
		factoryd.EventModelReview, repo).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if want := strings.Repeat("n", 500) + "…"; reason != want {
		t.Fatalf("the stored reason is %q, want the payload's bounded reason", reason)
	}

	r := dMetrics(t, s, repo)
	// not reviewed: c1 (Sep 28, bucket 5) and c2 (Oct 1, bucket 5) of 3 genuine answers; before the window c5
	// reviewed (a proven zero, Sep 20, bucket 3) and c6 unjudged (Aug 26, bucket 0)
	if got, want := r.DivideConquer.ReviewsNotReviewed, (factoryd.Figure{Value: 2, Has: true, PrevHas: true, Weeks: [7]float64{1, 0, 0, 0, 0, 2, 0}}); got != want {
		t.Fatalf("reviews not reviewed = %+v, want %+v", got, want)
	}
	if got, want := r.DivideConquer.ReviewEvidence.Answers, (factoryd.Figure{Value: 3, Has: true, Prev: 1, PrevHas: true, Weeks: [7]float64{1, 0, 0, 1, 0, 3, 0}}); got != want {
		t.Fatalf("review answers = %+v, want %+v", got, want)
	}

	// a second round of c2 and another head c8 each stay their own answer
	dReview(t, s, "t-r1", repo, "c2", 2, "approve", "", dDay(5))
	dReview(t, s, "t-r1", repo, "c8", 1, "", "malformed answer", dDay(7))
	again := dMetrics(t, s, repo)
	// not reviewed 3 of 5; c8 (Oct 5) in bucket 6, the approve (Oct 3) in bucket 5 as an answer
	if got, want := again.DivideConquer.ReviewsNotReviewed, (factoryd.Figure{Value: 3, Has: true, PrevHas: true, Weeks: [7]float64{1, 0, 0, 0, 0, 2, 1}}); got != want {
		t.Fatalf("reviews not reviewed = %+v, want %+v", got, want)
	}
	if got, want := again.DivideConquer.ReviewEvidence.Answers, (factoryd.Figure{Value: 5, Has: true, Prev: 1, PrevHas: true, Weeks: [7]float64{1, 0, 0, 1, 0, 4, 1}}); got != want {
		t.Fatalf("review answers = %+v, want %+v", got, want)
	}
	if got, want := again.DivideConquer.ReviewEvidence.Unknown, (factoryd.Figure{Has: true, PrevHas: true}); got != want {
		t.Fatalf("review unknown = %+v, want a measured zero", got)
	}
}

func TestARepositoryNoReviewCoversReadsUnknownNotZero(t *testing.T) {
	s := pgStore(t, dReset)
	r := dMetrics(t, s, "sf/dc-none3")
	if r.DivideConquer.ReviewsNotReviewed != (factoryd.Figure{}) || r.DivideConquer.ReviewEvidence != (factoryd.ReviewEvidence{}) {
		t.Fatalf("reviews without evidence = %+v %+v, want unknown", r.DivideConquer.ReviewsNotReviewed, r.DivideConquer.ReviewEvidence)
	}
}

// Only a genuine answer is evidence: a row without its identity or classification is a counted hole, never a success.
func TestAReviewRowWithoutIdentityOrClassificationIsUnknownEvidence(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc7"
	dCard(t, s, "t-ev1", repo, "", 74)
	if id := dReview(t, s, "t-ev1", repo, "k1", 1, "", "the gateway refused the review call", dDay(1)); id == 0 {
		t.Fatal("the genuine answer recorded no row")
	}
	// identity-less, however complete (Oct 2, bucket 5)
	if id := dRawReview(t, s, "t-ev1", repo, "k2", "1", false,
		map[string]any{"pr": 9, "commit": "k2", "round": 1, "model": "big", "verdict": "concerns"}, dDay(4)); id == 0 {
		t.Fatal("the identity-less answer recorded no row")
	}
	// keyed, classification never landed (Oct 7, bucket 6)
	dRawReview(t, s, "t-ev1", repo, "k3", "1", true, map[string]any{"pr": 9, "commit": "k3", "round": 1, "model": "big"}, dDay(9))
	// previous window, reviewed "maybe": ambiguous (Sep 20, bucket 3)
	dRawReview(t, s, "t-ev1", repo, "k4", "1", true,
		map[string]any{"pr": 9, "commit": "k4", "round": 1, "model": "big", "reviewed": "maybe"}, dDay(-8))
	// legacy before the previous window (Aug 29, bucket 0)
	dRawReview(t, s, "t-ev1", repo, "k5", "1", false,
		map[string]any{"pr": 9, "commit": "k5", "round": 1, "model": "big", "verdict": "approve"}, dDay(-30))
	dReview(t, s, "t-ev1", repo, "k6", 1, "approve", "", dEnd())
	dCard(t, s, "t-ev9", "sf/other7", "", 75)
	dReview(t, s, "t-ev9", "sf/other7", "k7", 1, "", "elsewhere", dDay(2))

	r := dMetrics(t, s, repo)
	// 1 genuine not-reviewed answer of 1 genuine; the previous window holds no genuine answer: unknown
	if got, want := r.DivideConquer.ReviewsNotReviewed, (factoryd.Figure{Value: 1, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 0}}); got != want {
		t.Fatalf("reviews not reviewed = %+v, want %+v", got, want)
	}
	// answers: window 1 genuine over 3 rows; previous 0 genuine over 1 row (a measured zero)
	if got, want := r.DivideConquer.ReviewEvidence.Answers, (factoryd.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 0}}); got != want {
		t.Fatalf("review answers = %+v, want %+v", got, want)
	}
	// holes: k2, k3 in the window; k4 before it; buckets 0 (k5), 3 (k4), 5 (k2), 6 (k3)
	if got, want := r.DivideConquer.ReviewEvidence.Unknown, (factoryd.Figure{Value: 2, Has: true, Prev: 1, PrevHas: true, Weeks: [7]float64{1, 0, 0, 1, 0, 1, 1}}); got != want {
		t.Fatalf("review unknown = %+v, want %+v", got, want)
	}
	o := dMetrics(t, s, "sf/other7")
	if got, want := o.DivideConquer.ReviewsNotReviewed, (factoryd.Figure{Value: 1, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 0}}); got != want || o.DivideConquer.ReviewEvidence.Answers.Value != 1 {
		t.Fatalf("other repository reviews = %+v %+v", got, o.DivideConquer.ReviewEvidence.Answers)
	}
}

func TestEveryAnswerJudgedIsAProvenZeroWithNoHole(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc-zero7"
	dCard(t, s, "t-zero7", repo, "", 76)
	dReview(t, s, "t-zero7", repo, "z1", 1, "approve", "", dDay(2))
	dReview(t, s, "t-zero7", repo, "z2", 1, "concerns", "", dDay(6))
	r := dMetrics(t, s, repo)
	if got := r.DivideConquer.ReviewsNotReviewed; got != (factoryd.Figure{Has: true}) {
		t.Fatalf("reviews of judged answers = %+v, want a measured zero", got)
	}
	// Sep 30 and Oct 4, both bucket 5
	want := factoryd.ReviewEvidence{Answers: factoryd.Figure{Value: 2, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 2, 0}}, Unknown: factoryd.Figure{Has: true}}
	if got := r.DivideConquer.ReviewEvidence; got != want {
		t.Fatalf("review evidence = %+v, want %+v", got, want)
	}
}
