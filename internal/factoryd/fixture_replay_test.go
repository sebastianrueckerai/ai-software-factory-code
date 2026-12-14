package factoryd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// replayCoverage maps every stuck point (S) and incident (I) of the card flow
// registers to what proves its construct: a fixture file, the name of an
// existing test, or "open: <reason>".
var replayCoverage = map[string]string{
	"I1":  "internal/planning TestFilePartRefileOfTheNewestRevisionIsANoopEvenWhenItsHashDrifted",
	"I2":  "open: declined, the ask quotes the refusal instead",
	"I3":  "internal/factoryd/pg TestOneSendCarriesTheDecisionTheRoomAndTheNote",
	"I4":  "internal/console TestChatCarriesAQuestionAStopOrAFailureLeftUnanswered",
	"I5":  "internal/factoryd/pg TestIdenticalPlanRefileResolvesItsCase",
	"I6":  "internal/session TestAHandUpForAHumansApprovalNeedsAPathThePolicyReserves",
	"I7":  "internal/facefixtures TestBudgetFloorWithFindingsAsksOnce",
	"I8":  "internal/workflow TestVerifyReturnsTheAdoptedHead",
	"I9":  "internal/workflow TestThreeSessionsWithNoModelAnswerAskAHuman",
	"I10": "internal/console TestChatModelRefusal",
	"I11": "internal/console TestMonthMeterReadsTheEnforcedSpend",
	"I12": "internal/freeze TestTheOuterGuardsCardSaysToRaiseMaxBudgetAndMasksTheRefusal",
	"I13": "internal/gates TestAReviewThatCannotAnswerIsANoteOnThePullRequestAndTheCard",
	"I14": "internal/console TestChatCompactionHalvesAnEmptySummariser",
	"I15": "internal/roll TestAGreenRunEndsAnAgentRevertThatDidNotMerge",
	"I16": "internal/planning TestImpassePassSendsAFailedCardWithLiveDependentsToItsPlanner",
	"I17": "internal/facefixtures TestBudgetFloorWithFindingsAsksOnce",
	"I18": "internal/workflow TestFinishClosesEveryOpenAlertOfTheCardAndKeepsTheJudgedOnes",
	"I19": "internal/console TestMCPDoorAdmitsAWriterOfTheProjectAlone",
	"I20": "internal/policy TestLoaderCanonicalisesPolicyChatAndClassTools",
	"S1":  "open: a wait at the human has no clock, by decision",
	"S2":  "open: a wait at the human has no clock, by decision",
	"S3":  "internal/freeze TestAWakeSignalsEveryCardAliveCapWaitHoldsOnce",
	"S4":  "open: the plan wait has no clock, by decision; a batch fixture takes a plan's question",
	"S5":  "open: no fix is built, a human-lane card has no workflow; TestRollHeldCaseHoldsThePlansStates holds a roll's case, not this",
	"S6":  "internal/ladder TestADependencyStopRetriesOnceThenHandsUp",
	"S7":  "open: the impasse's refusal is tested for its words, not for the dependents it leaves waiting, and no fix is built",
	"S8":  "internal/factoryd/pg TestACardWaitingOnAPlanAtTheHumanOpensOneCaseNamingThePlansAsk",
	"S9":  "internal/planning TestImpassePassSendsAFailedCardWithLiveDependentsToItsPlanner",
	"S10": "open: by design, a merged dependency waits for its green chain run",
	"S11": "internal/planning TestAPlansFailedLeafIsACaseAtTheHumanUntilRetryOrClose",
	"S12": "internal/workflow TestTheSuccessorAnswerContinuesTheCard",
	"S13": "internal/planning TestTheHealPassSignalsAWaitingCardWhoseWaitWouldEnd",
	"S14": "internal/workflow TestAResumedCardWaitsForASlotAtTheWorkBound",
	"S15": "internal/factoryd/pg TestCountAdmittedFreesTheApprovalAndDependencyWaits",
	"S16": "internal/engine TestAFixForwardCardStartsPastAFullBound",
	"S17": "internal/factoryd/pg TestAPlanRowWithNoIssueAgesIntoOneQueuedOverBoundCaseThatRung2Closes",
	"S18": "internal/console TestAFacePressAnswersAsItsAnswer",
	"S19": "internal/workflow TestTheSessionCapCardListsEachFindingOnceAndAsksOnce",
	"S20": "internal/workflow TestARestartedRunFormsTheDeadlockAskAtTheSecondEqualStop",
	"S21": "internal/session TestAMomentsCallsAreBookedOnTheProjectsChatTask",
	"S22": "internal/session TestAHandUpForAHumansApprovalNeedsAPathThePolicyReserves",
	"S23": "internal/planning TestReportSessionRefusesAnOpeningTheBudgetCannotPay",
	"S24": "open: by decision, a done integration card re-runs no review",
	"S25": "internal/factoryd/pg TestRung2ProposesAtAssistedAndManual",
	"S26": "internal/metrics TestARunPastItsBoundIsCancelledLoggedAndFlaggedLate",
	"S27": "internal/factoryd/workflow TestALiveHistoryWithARenamedActivityFailsTheReplay",
	"S28": "internal/workflow TestARunRestartedAtClosingFinishesWithTheEndItStored",
	"S29": "open: TestCaseSignalsWaitInTheStoreUntilASendDelivers proves a case's signal, not a signal to a completed workflow, which is dropped",
	"S30": "internal/intake TestTheHealPassRecordsAnUntrustedCloseOnce",
	"S31": "internal/workflow TestAnEscalatedOrUnansweredGateAsksAHuman",
	"S32": "open: no fix, an Escalate that cannot post for 24 hours still ends its card failed; TestAFailedFaceAtTheDueKeepsTheWake proves the ladder's wake, not that",
	"S33": "internal/policy TestLoaderCanonicalisesPolicyChatAndClassTools",
	"S34": "open: the planner's read set is a hand step on the infra tree",
	"S35": "internal/factoryd/workflow TestLiveHistoriesReplayUnchanged",
	"S36": "internal/planning TestRequestPlanCarriesTheRaisesOfTheCardItContinues",
	"S37": "open: the card size and its budget move are gone; a card's budget is its track's from filing",
	"S38": "internal/planning TestReplanChildRefusalOfAFailedCardSaysRetryOrClose",
	"S39": "open: dormant under the shipped process",
}

// registerProblems is every way rows breaks the register's rules for ids: a
// row per id and no other, and a proof that is "open: <reason>", a fixture
// file, a test name declared in this package's test files, or a package
// path from the module root and a test name declared in that package's.
func registerProblems(rows map[string]string, ids []string) []string {
	declared := regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	read := map[string]map[string]bool{}
	testsOf := func(dir string) (map[string]bool, error) {
		if tests, ok := read[dir]; ok {
			return tests, nil
		}
		files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
		if err != nil || len(files) == 0 {
			return nil, fmt.Errorf("no test files in %s", dir)
		}
		tests := map[string]bool{}
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			for _, m := range declared.FindAllSubmatch(src, -1) {
				tests[string(m[1])] = true
			}
		}
		read[dir] = tests
		return tests, nil
	}
	var out []string
	for _, id := range ids {
		proof, ok := rows[id]
		pkg, name, other := strings.Cut(proof, " ")
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s is in no row of the register", id))
		case strings.HasPrefix(proof, "open: "):
		case strings.HasPrefix(proof, "testdata/fixtures/"):
			if _, err := os.Stat(proof); err != nil {
				out = append(out, fmt.Sprintf("%s names the fixture %s: %v", id, proof, err))
			}
		case other:
			tests, err := testsOf(filepath.Join("..", "..", pkg))
			if err != nil {
				out = append(out, fmt.Sprintf("%s names the package %s: %v", id, pkg, err))
			} else if !tests[name] {
				out = append(out, fmt.Sprintf("%s names the test %s, which no test file of %s declares", id, name, pkg))
			}
		default:
			tests, err := testsOf(".")
			if err != nil {
				out = append(out, err.Error())
			} else if !tests[proof] {
				out = append(out, fmt.Sprintf("%s names the test %s, which no test file declares", id, proof))
			}
		}
	}
	if len(rows) != len(ids) {
		out = append(out, fmt.Sprintf("the register has %d rows, want %d: a row names no stuck point or incident", len(rows), len(ids)))
	}
	return out
}

func registerIDs() []string {
	var ids []string
	for n := 1; n <= 39; n++ {
		ids = append(ids, fmt.Sprintf("S%d", n))
	}
	for n := 1; n <= 20; n++ {
		ids = append(ids, fmt.Sprintf("I%d", n))
	}
	return ids
}

func TestReplayCoverageNamesEveryStuckPointAndIncident(t *testing.T) {
	for _, p := range registerProblems(replayCoverage, registerIDs()) {
		t.Error(p)
	}
}

// A row naming a test that no test file declares, in this package or in
// another, a package without test files and a fixture that is gone are all
// refused.
func TestReplayCoverageRefusesAMissingTest(t *testing.T) {
	rows := map[string]string{}
	for id, proof := range replayCoverage {
		rows[id] = proof
	}
	rows["S1"] = "TestNoSuchTestAnywhere"
	rows["S2"] = "internal/console TestNoSuchTestAnywhere"
	rows["S3"] = "internal/nosuchpackage TestChatModelRefusal"
	rows["S4"] = "testdata/fixtures/none.json"
	rows["I1"] = "internal/policy TestChatModelRefusal"
	got := strings.Join(registerProblems(rows, registerIDs()), "\n")
	for _, want := range []string{
		"S1 names the test TestNoSuchTestAnywhere, which no test file declares",
		"S2 names the test TestNoSuchTestAnywhere, which no test file of internal/console declares",
		"S3 names the package internal/nosuchpackage: no test files in ../../internal/nosuchpackage",
		"S4 names the fixture testdata/fixtures/none.json",
		"I1 names the test TestChatModelRefusal, which no test file of internal/policy declares",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the register's refusals lack %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n") + 1; n != 5 {
		t.Errorf("the register refused %d things, want the 5 planted:\n%s", n, got)
	}
}
