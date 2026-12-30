package planning_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
)

// A replan's record of an old card names what its timeline leaves open at
// the end: a finding a later review or gate run settled is not in it.
func TestAnOldCardsRecordNamesWhatIsStillOpen(t *testing.T) {
	overruled := carddigest.FindingID("rename the flag")
	kept := carddigest.FindingID("the port is fixed")
	for _, tc := range []struct {
		name                   string
		tl                     []string
		reviews, stages, notes []string
	}{
		{name: "the last review approves: the rounds before it are settled", tl: []string{
			`{"step":"model_review","verdict":"concerns","findings":["the port is fixed","the README lacks a link"]}`,
			`{"step":"stage_findings","stage":"review","round":1,"to":"agent","findings":["the port is fixed","the README lacks a link"]}`,
			`{"step":"model_review","verdict":"concerns","findings":["the port is fixed"]}`,
			`{"step":"stage_findings","stage":"review","round":2,"to":"agent","findings":["the port is fixed"]}`,
			`{"step":"model_review","verdict":"approve","summary":"good"}`,
		}, reviews: []string{"- round 3, approve: no finding is open"}},
		{name: "the last review keeps one and raises one; a review that did not run settles nothing", tl: []string{
			`{"step":"model_review","verdict":"concerns","findings":["the port is fixed","the README lacks a link"]}`,
			`{"step":"model_review","verdict":"concerns","findings":["the port is fixed","rename the flag","no test"]}`,
			`{"step":"finding_answer","finding":"` + kept + `","answer":"fixed","why":"it reads PORT now","by":"agent"}`,
			`{"step":"finding_answer","finding":"` + overruled + `","answer":"overruled","why":"keep it","by":"ana"}`,
			`{"step":"model_review","note":"no model review verdict: the call failed"}`,
		}, reviews: []string{
			"- round 2, concerns: the port is fixed (answered as fixed since, and no review ruled on that: it reads PORT now)",
			"- round 2, concerns: no test"}},
		{name: "an approval's overrule ends a finding", tl: []string{
			`{"step":"model_review","verdict":"concerns","findings":["no test"]}`,
			`{"step":"finding_adjudicated","finding":"no test","by":"ana","why":"fine"}`,
		}, reviews: []string{"- round 1, concerns: no finding is open"}},
		{name: "concerns without a finding are the summary", tl: []string{
			`{"step":"model_review","verdict":"concerns","summary":"the change misses the goal"}`,
		}, reviews: []string{"- round 1, concerns: the change misses the goal"}},
		{name: "a gate's later run without a finding settles its stage alone", tl: []string{
			`{"step":"checks","state":"failure","findings":["TestA fails"]}`,
			`{"step":"stage_findings","stage":"checks","round":1,"to":"agent","findings":["TestA fails"]}`,
			`{"step":"checks","state":"success","findings":null}`,
			`{"step":"gate_criteria","findings":["c1 failed","c2 failed"]}`,
			`{"step":"stage_findings","stage":"criteria","round":2,"to":"agent","findings":["c1 failed","c2 failed"]}`,
			`{"step":"checks","state":"success","findings":null}`,
			`{"step":"gate_criteria","findings":["c2 failed"]}`,
			`{"step":"stage_findings","stage":"criteria","round":3,"to":"agent","findings":["c2 failed"]}`,
			`{"step":"gate_criteria","start_failed":"no node"}`,
			`{"step":"gate_criteria","skipped":"no plan filed"}`,
		}, stages: []string{"- criteria, round 3: c2 failed"}},
		{name: "the criteria gate passed at last", tl: []string{
			`{"step":"stage_findings","stage":"criteria","round":1,"to":"agent","findings":["c1 failed"]}`,
			`{"step":"gate_criteria","findings":[]}`,
		}},
		{name: "a session's findings stand until the next one ends", tl: []string{
			`{"step":"session_end","session":"s1","outcome":"no_push"}`,
			`{"step":"stage_findings","stage":"supervisor:repetition","round":0,"attempt":1,"to":"agent","findings":["it repeats"]}`,
			`{"step":"session_end","session":"s2","outcome":"no_push"}`,
			`{"step":"stage_findings","stage":"session","round":0,"attempt":2,"to":"agent","findings":["no push"]}`,
		}, stages: []string{"- session, attempt 2: no push"}},
		{name: "the newest check-in and handover, and the sessions after them", tl: []string{
			`{"step":"checkin","reason":"add the link"}`,
			`{"step":"handover","handover":"the link is next"}`,
			`{"step":"session_start"}`,
			`{"step":"checkin","reason":"the port is next"}`,
			`{"step":"handover","handover":"read PORT"}`,
			`{"step":"session_start"}`,
			`{"step":"session_start"}`,
			`{"step":"checkin","reason":"on track"}`,
		}, notes: []string{"- check-in: on track", "- handover, 2 sessions started since: read PORT"}},
		{name: "a direct card's lines end where its planner's begin", tl: []string{
			`{"step":"stage_findings","stage":"criteria","round":1,"to":"agent","findings":["c1 failed"]}`,
			`{"step":"checkin","reason":"too large"}`,
			`{"step":"to_plan"}`,
			`{"step":"session_start"}`,
			`{"step":"checkin","reason":"the plan is done"}`,
		}, stages: []string{"- criteria, round 1: c1 failed"}, notes: []string{"- check-in: too large"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reviews, stages, notes := factoryd.OpenOfCard([]byte(strings.Join(tc.tl, "\n") + "\n"))
			for _, c := range []struct {
				of        string
				got, want []string
			}{{"reviews", reviews, tc.reviews}, {"stages", stages, tc.stages}, {"notes", notes, tc.notes}} {
				if !slices.Equal(c.got, c.want) {
					t.Errorf("%s = %q\nwant %q", c.of, c.got, c.want)
				}
			}
		})
	}
}
