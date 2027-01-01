package factoryd

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// effectFills are the effect lines the facts write, by answer key.
var effectFills = map[string]func(cases.Facts) string{
	cases.ActNote: waitEffect, cases.KeyPark: waitEffect,
	cases.ActContinue + "/" + cases.VariantOwnWords: func(f cases.Facts) string {
		if thinCase(f.Case) {
			return cardfaces.ThinAnswerEffect
		}
		return ""
	},
	cases.ActClose + "/" + cases.VariantDone: func(f cases.Facts) string { return cases.FactString(f.Case, "check") },
	cases.ActApproveMerge: func(f cases.Facts) string {
		if cases.ChoiceKind(f.Case.Kind) {
			return cardfaces.HumanMergeEffect("")
		}
		return ""
	},
	cases.ActClose: func(f cases.Facts) string {
		switch {
		case f.Kind == casekinds.CaseMonitorFlag && f.Final != "":
			return "Closes the card's issue."
		case cases.ChoiceKind(f.Case.Kind) && f.Waiters > 0:
			// the card ends closed (humanEnd), so its dependents ask first
			return "Ends the card and closes its issue. The cards that wait for it ask you first."
		case f.Card.ID != "" && f.Card.IssueNumber == 0:
			return "Ends the card. Nothing more runs."
		}
		return ""
	},
	cases.AnswerRevisePlan: func(f cases.Facts) string {
		if p, ok := cardfaces.PlanOn(f); ok {
			return cardfaces.AnotherRound(p.Round, " with your note")
		}
		return ""
	},
	cases.AnswerPlanChoice + "/" + cases.VariantOwnWords: func(f cases.Facts) string {
		if p, ok := cardfaces.PlanOn(f); ok {
			return cardfaces.AnotherRound(p.Round, " with your words")
		}
		return ""
	},
	cases.AnswerConfirmPlan: func(f cases.Facts) string {
		switch p, _ := cardfaces.PlanOn(f); {
		case p.Asks > 0:
			return "Answers other than the recommended choices go to the planner's next run."
		case len(p.OffMain) > 0:
			return "Reverts " + textutil.AndList(p.OffMain) + " from main, then the plan's cards start."
		}
		return ""
	},
	cases.ActRetry: func(f cases.Facts) string {
		if planFailed(f) {
			return "Starts the plan's last step again."
		}
		return ""
	},
	cases.ActClose + "/" + cases.VariantPlanWait: func(f cases.Facts) string {
		d := failedDep(f.CaseFacts)
		switch {
		case d == nil:
			return ""
		case planFailed(f):
			return "Ends the plan. Each card that waits for it then asks whether to start without it."
		case d.Title != "":
			return fmt.Sprintf("Ends %q. The plan goes on without it.", d.Title)
		case d.Issue != 0:
			return fmt.Sprintf("Ends #%d. The plan goes on without it.", d.Issue)
		}
		return ""
	},
	cases.ActExtend: func(f cases.Facts) string {
		return strings.TrimSpace("Gives the card more sessions' worth, and " + cardfaces.Onward(f, "it goes on") + ". " + cases.BoughtNothingLine(f))
	},
	cases.ActReplan: func(f cases.Facts) string {
		switch {
		case f.Planner:
			return "The planner plans this plan again."
		case f.Plan != "":
			return "The planner plans the whole plan again. This card stops. The plan's other running cards go on unless the new plan drops them."
		}
		return ""
	},
	cases.ActGrantCriteria: func(cases.Facts) string {
		return "Files one more card for the open promises, on the direct track's budget."
	},
	cases.ActRunCriteria: func(f cases.Facts) string {
		if f.Kind == casekinds.CaseMonitorFlag {
			return "Runs the plan's tests on this card's pull request and records each result."
		}
		return ""
	},
	cases.AnswerApprove: func(f cases.Facts) string {
		r := cardfaces.ResourceOf(f)
		if r.ServerType == "" {
			return ""
		}
		return fmt.Sprintf("Rents a %s server for %s at about %s EUR.", r.ServerType, cardfaces.SpanWords(time.Duration(r.LeaseMinutes)*time.Minute), textutil.EUR(r.ReservationEUR))
	},
}

// waitEffect is "Not now"'s effect: on a human's card, that it stays and
// what waits on it; at a cap, when the cap resets; on a notice, that it
// stays.
func waitEffect(f cases.Facts) string {
	if f.Card.Kind == "human" {
		return strings.TrimSpace("The card stays in Needs you. " + cases.FactString(f.Case, "waits"))
	}
	if when := cardfaces.CapReset(f); when != "" && cases.KindRow(f.Case.Kind).Question {
		return "The card waits, and the agent's question comes back to you when the limit resets on " + when + "."
	} else if when != "" {
		return "The card waits and goes on by itself when the limit resets on " + when + "."
	}
	if f.Kind == casekinds.CaseMonitorFlag {
		return "The notice stays on the card. Nothing else changes."
	}
	if p, _ := cardfaces.PlanOn(f); f.Case.Kind == casekinds.CasePlanConfirmation && p.HoldoutsOpen > 0 {
		return fmt.Sprintf("The plan's cards wait until its %s %s kept or dropped.", textutil.Plural(p.HoldoutsOpen, "extra promise", "extra promises"), cardfaces.IsAre(p.HoldoutsOpen))
	}
	if p, ok := cardfaces.PromiseOnFacts(f); ok {
		if state, _ := promiseState(f, p); state == cardfaces.StateRunning {
			return "The tests go on, and each result lands on its promise."
		}
	}
	switch {
	case f.Settled && f.ClosesItself:
		return "The plan closes by itself within minutes."
	case f.Settled:
		return "The plan stays open until someone closes it."
	}
	if asked, err := time.Parse(time.RFC3339, cases.FactString(f.Case, "asked_at")); err == nil && f.Case.Kind == casekinds.CaseAgentRequestInfo {
		return "The card keeps waiting for the author's answer until " + f.Say(asked.Add(activityio.InfoWait), kernel.LayoutWords) +
			", then its issue closes as not reproducible."
	}
	return ""
}

// CaseFaces are the faces of every case kind, ApprovalFaces those of
// every kind of approval request and FlagFaces those of every monitor
// flag. The init builds them with the helpers below.
var (
	CaseFaces     map[casekinds.CaseKind]cardfaces.FaceSpec
	ApprovalFaces map[string]cardfaces.FaceSpec
	FlagFaces     map[string]cardfaces.FaceSpec
)

// FaceSpecOf is the face spec of case c on facts f: a flag's own, an approval
// kind's own, else its kind's, and the face of an open problem for a kind
// with none.
func FaceSpecOf(c cases.Case, f cases.Facts) cardfaces.FaceSpec {
	switch {
	case c.Kind == casekinds.CaseMonitorFlag:
		if s, ok := FlagFaces[f.Flag]; ok {
			return s
		}
	case f.ApprovalKind != "":
		if s, ok := ApprovalFaces[f.ApprovalKind]; ok {
			return s
		}
	case cases.ChoiceKind(c.Kind):
		return cardfaces.HumanFace
	}
	if s, ok := CaseFaces[c.Kind]; ok {
		return s
	}
	return CaseFaces[casekinds.CaseOther]
}

func init() {
	capFace := func(ask string) cardfaces.FaceSpec {
		return cardfaces.FaceSpec{Ask: cases.Fixed(ask), Why: cardfaces.CapWhy, Story: workStory, Answers: cardfaces.Keys(cases.ActNote, cases.ActClose)}
	}
	work := func(s cardfaces.FaceSpec) cardfaces.FaceSpec {
		if s.Story == nil {
			s.Story = workStory
		}
		return s
	}
	limit := work(cardfaces.FaceSpec{Ask: cardfaces.LimitAsk, Why: cardfaces.LimitWhy, Answers: cases.LimitAnswers})
	modelStop := func(stop, why string) cardfaces.FaceSpec {
		ask := func(f cases.Facts) string {
			if len(holding(f, cases.ActHandover)) > 0 {
				return stop + " How should the card go on?"
			}
			return stop + " Try again, or end the card?"
		}
		return work(cardfaces.FaceSpec{Ask: ask, Why: cases.Fixed(why), Answers: func(f cases.Facts) []string {
			// a helper runs its report on its own model
			return slices.Concat([]string{cases.ActResume}, holding(f, cases.ActHandover), []string{cases.ActClose, cases.ActNote})
		}})
	}
	CaseFaces = map[casekinds.CaseKind]cardfaces.FaceSpec{
		casekinds.CaseSessionCap:   limit,
		casekinds.CaseAgentTimeCap: limit,
		casekinds.CaseBudgetFloor:  work(cardfaces.FaceSpec{Ask: cardfaces.BudgetFaceAsk, Why: cardfaces.BudgetWhy, Answers: cases.LimitAnswers}),
		casekinds.CaseDayCap:       capFace("The factory's spending limit for today is reached. Wait for it to reset, or end the card?"),
		casekinds.CaseMonthCap:     capFace("The factory's spending limit for this month is reached. Wait for it to reset, or end the card?"),
		casekinds.CaseProjectCap:   capFace("This project's spending limit for the month is reached. Wait for it to reset, or end the card?"),
		casekinds.CaseCheckinHuman: work(cardfaces.FaceSpec{Ask: cases.Fixed("The session's check found a question only you can settle. How should the card go on?"),
			Why:   cases.Fixed("A check during the session found a question that only a human can settle."),
			Story: reasonStory("The check"),
			Answers: func(f cases.Facts) []string {
				return slices.Concat([]string{cases.ActContinue}, holding(f, cases.ActDropPromise), []string{cases.ActReplan, cases.ActClose, cases.ActNote})
			}}),
		casekinds.CasePolicyClass: work(cardfaces.FaceSpec{Ask: cases.Fixed("The change touches files only a human may approve. How should the card go on?"),
			Why:     cases.Fixed("The factory's rules let only a human approve a change to these files."),
			Story:   reasonStory("The check"),
			Answers: cardfaces.Keys(cases.ActContinue, cases.ActReplan, cases.ActClose, cases.ActNote)}),
		casekinds.CaseCheckinShare: work(cardfaces.FaceSpec{Ask: cases.Fixed("The last session spent more than its share of the card's money. Give the card more room, or end it?"),
			Why: cases.Fixed("A session may spend only a share of the card's money before a human looks."), Answers: cardfaces.Keys(cases.ActExtend, cases.ActClose, cases.ActNote)}),
		casekinds.CaseCheckinFailed: work(cardfaces.FaceSpec{Ask: cases.Fixed("The factory's own check of the session failed, not the work. Run one more session?"),
			Why: cases.Fixed("The check that judges each session gave no answer, so the card stopped to be safe."), Answers: cardfaces.Keys(cases.ActResume, cases.ActClose, cases.ActNote)}),
		casekinds.CaseGateStop: work(cardfaces.FaceSpec{Ask: cardfaces.GateAsk, Why: cardfaces.GateWhy, Story: gateStory, Answers: gateAnswers, Suggest: gateSuggest}),
		casekinds.CaseFindingsRepeated: work(cardfaces.FaceSpec{Ask: func(f cases.Facts) string {
			if disputed(f) {
				return "The review kept a finding that was refuted with evidence. How should the card go on?"
			}
			return "The review keeps raising the same findings. How should the card go on?"
		},
			Why: func(f cases.Facts) string {
				if disputed(f) {
					return "The review and the refutation's evidence disagree, and only a human decides between them."
				}
				return "The review raised the same findings after each of the last sessions, so the card stopped."
			},
			Answers: cardfaces.Keys(cases.ActExtend, cases.ActReverify+"/"+cases.VariantOverrule, cases.ActSuccessor, cases.ActClose)}),
		casekinds.CaseDependencyFailed: work(cardfaces.FaceSpec{Ask: depFailedAsk, Why: depWhy, Answers: depFailedAnswers}),
		casekinds.CaseDependencyClosed: work(cardfaces.FaceSpec{Ask: depClosedAsk,
			Why: depWhy, Answers: func(f cases.Facts) []string {
				return append(holding(f, cases.ActRemoveDependency), cases.ActReplan, cases.ActClose)
			}}),
		casekinds.CaseWaitExpired: work(cardfaces.FaceSpec{Ask: cases.Fixed("The card's author has not answered its question. Go on without the answer, or end the card?"),
			Why: cases.Fixed("The card's question waited past its time limit without an answer."), Answers: cardfaces.Keys(cases.ActNote, cases.ActResume, cases.ActClose)}),
		casekinds.CasePodNeverStarted: modelStop("No machine could start the card's session.",
			"Several starts in a row waited for a machine with room, and no agent ran."),
		casekinds.CaseProviderRefused: modelStop("The model provider refused the card's last starts.",
			"The provider turned down the first call of several starts in a row."),
		casekinds.CasePlatformFault: modelStop("The platform ended the card's last sessions.",
			"The machines the card ran on ended several sessions in a row, not the card's own work."),
		casekinds.CaseNoAnswer: modelStop("The model gave no answer to the card's last starts.",
			"Several starts in a row ended without an answer from the model."),
		casekinds.CaseContentFilter: modelStop("The provider's content filter refused the session.",
			"The factory does not send a refused request again by itself."),
		casekinds.CaseImageWait: work(cardfaces.FaceSpec{Ask: cases.Fixed("The card waits for another card to add a tool it needs. Let it wait, or end it?"),
			Why: cases.Fixed("The card needs a tool that another card is still installing for it."), Answers: cardfaces.Keys(cases.ActNote, cases.ActClose)}),
		casekinds.CaseScreeningSuspect: work(cardfaces.FaceSpec{Ask: cases.Fixed("The screening found this issue unsafe for an agent. Let the agent work on it?"),
			Why:     cases.Fixed("A check of new issues found something an agent should not do without a human."),
			Story:   reasonStory("The screening"),
			Answers: cardfaces.Keys(cases.ActContinue, cases.ActClose)}),
		casekinds.CaseAgentEscalate: work(cardfaces.FaceSpec{Ask: cardfaces.UncheckedAsk(cardfaces.AgentAsk("The agent asked a question it cannot answer alone. How should it go on?")),
			Why:   cases.Fixed("The agent stopped because it needs a decision only a human can make."),
			Story: escalationStory,
			Answers: func(f cases.Facts) []string {
				say := cardfaces.SayKeys(f)
				if len(say) == 0 {
					// a question with no answers offered takes the human's words
					say = []string{cases.ActContinue + "/" + cases.VariantOwnWords}
				}
				return append(say, cases.ActNote, cases.ActClose)
			},
			Suggest: func(f cases.Facts) (string, string, string) {
				a, _ := cases.AskedOf(f.Case)
				return cardfaces.AgentPick(f, a.Choice), "the agent", a.Recommendation
			}}),
		casekinds.CaseAgentRequestInfo: work(cardfaces.FaceSpec{Ask: thinOr(cardfaces.ThinFaceAsk, cardfaces.UncheckedAsk(cardfaces.AgentAsk("The agent needs an answer to go on. What should it know?"))),
			Why: thinOr(cardfaces.ThinFaceWhy, cases.Fixed("The agent cannot go on without this answer.")), Story: infoStory,
			Answers: cardfaces.Keys(cases.ActContinue+"/"+cases.VariantOwnWords, cases.ActNote, cases.ActClose)}),
		casekinds.CasePlanQuestion:     cardfaces.PlanQuestionFace,
		casekinds.CasePlanConfirmation: planConfirmFace,
		casekinds.CaseMergeApproval:    cardfaces.MergeFace,
		casekinds.CasePlanCriteria:     criteriaFace,
		casekinds.CasePlanHeld:         heldPlanFace,
		casekinds.CaseHumanCard:        cardfaces.HumanFace,
		casekinds.CaseFactoryMonthCap:  cardfaces.HumanFace,
		casekinds.CaseProviderFreeze:   cardfaces.HumanFace,
		casekinds.CasePlatformDeaths:   cardfaces.HumanFace,
		casekinds.CaseProviderOutage:   cardfaces.HumanFace,
		casekinds.CaseWakeReply:        cardfaces.HumanFace,
		casekinds.CaseJudgmentBudget:   cardfaces.HumanFace,
		casekinds.CaseRedMain:          cardfaces.HumanFace,
		casekinds.CaseRollHeld:         cardfaces.HumanFace,
		casekinds.CaseConfigRefused:    cardfaces.HumanFace,
		casekinds.CaseOther: work(cardfaces.FaceSpec{Ask: unasked("This card waits for a human, but none of its questions is open. How should it go on?",
			func(f cases.Facts) string {
				if w := heldWait(f); w != "" {
					if past, ok := strings.CutPrefix(w, "waits "); ok && f.Case.Status != cases.CaseOpen {
						return "This card waited " + past + "."
					}
					return "This card " + w + "."
				}
				return "The card stopped on a problem it cannot fix by itself. How should it go on?"
			}),
			Why: unasked("The factory found the card waiting with nothing asked.", func(f cases.Facts) string {
				if heldWait(f) != "" {
					return "The card's gate runs these tests, and it runs again by itself once they are ready."
				}
				return cardfaces.StopWhy("The card stopped for a reason the factory has no rule for.")(f)
			}),
			Story: otherStory,
			Answers: func(f cases.Facts) []string {
				return slices.Concat([]string{cases.ActResume}, holding(f, cases.ActExtend), []string{cases.ActReplan, cases.ActClose, cases.ActNote})
			}}),
		casekinds.CaseArchitecture: work(cardfaces.FaceSpec{Ask: func(f cases.Facts) string {
			if f.Case.StateKey == ArchitectAuditKey {
				return "The architect gave no audit of the plan's end. How should this card switch the plan's structure rules on again?"
			}
			return cmp.Or(cases.FactString(f.Case, "ask"), "A structure rule refused this card again, and the architect gave no decision. How should the card go on?")
		},
			Why: func(f cases.Facts) string {
				switch {
				case f.Case.StateKey == ArchitectAuditKey:
					return "This card switches the plan's structure rules on again as the architect's audit says, and the architect gave none."
				case cases.FactString(f.Case, "ask") != "":
					return ""
				}
				return "The architect decides each structure rule this card breaks, and only a human decides what it does not."
			},
			Story: func(f cases.Facts) cardfaces.Story {
				return cardfaces.Story{Happened: cmp.Or(cases.FactString(f.Case, "details"), cases.EscalationQuestion(cases.FactString(f.Case, "reason")))}
			},
			Answers: func(f cases.Facts) []string {
				var keys []string
				for _, o := range cardfaces.StoredChoices(f.Case) {
					keys = append(keys, cases.ChoicePrefix+o.Value)
				}
				if len(keys) == 0 {
					keys = []string{cases.ActContinue + "/" + cases.VariantOwnWords, cases.ActClose, cases.ActNote}
				}
				return keys
			}}),
		casekinds.CaseRollRevert: {Ask: func(f cases.Facts) string {
			if f.NoKeep {
				return "The change did not hold, and its return did not end. Merge the revert once the cause is gone?"
			}
			return "The change did not hold, and the factory could not take it back. Merge the revert, or keep the change?"
		},
			Why: func(f cases.Facts) string {
				if f.NoKeep {
					return "The return of the old version began, so the change cannot stay. Remove what holds the return, then choose “Merge the revert”."
				}
				return "The cluster may still run versions that failed their test, and only a human decides whether they stay."
			},
			Story: func(f cases.Facts) cardfaces.Story {
				// whole: its end is the human's way on
				said, _, _ := strings.Cut(cmp.Or(cases.FactString(f.Case, "face"), cardfaces.ReasonText(f)), "\n\n")
				return cardfaces.Story{Reason: cardfaces.ReasonLine("The watch", said, false)}
			},
			Answers: func(f cases.Facts) []string {
				if f.NoKeep {
					return []string{cases.ActMergeRevert, cases.ActNote}
				}
				return []string{cases.ActMergeRevert, cases.ActKeepRoll, cases.ActNote}
			}},
		casekinds.CaseMonitorFlag: {Ask: cases.Fixed("The factory flagged something odd on this card. Is that fine?"),
			Why: cases.Fixed("The factory watches every card for signs that its work is stuck."), Answers: cardfaces.Keys(cases.ActSettle, cases.ActNote)},
	}
	ApprovalFaces = map[string]cardfaces.FaceSpec{
		kernel.ApprovalMerge:         cardfaces.MergeFace,
		kernel.ApprovalResource:      cardfaces.ResourceFace,
		kernel.ApprovalPlan:          planConfirmFace,
		kernel.ApprovalCriteria:      criteriaFace,
		kernel.ApprovalCriteriaRerun: criteriaFace,
	}
	FlagFaces = flagFaces()
}

// holding are those of keys whose answers can happen on f: the answers a
// kind offers only in some of its states.
func holding(f cases.Facts, keys ...string) []string {
	return slices.DeleteFunc(keys, func(key string) bool {
		a, ok := AnswerFor(key, f)
		return !ok || !cases.AnswerHolds(a, f)
	})
}

// workStory is the story of a stop on a work card, from its facts: the
// work it carries, what its sessions spent and what stopped it, and what
// is left of the work with what one more session costs.
func workStory(f cases.Facts) cardfaces.Story {
	return cardfaces.Story{Planned: cardfaces.PlannedLine(f), Happened: cardfaces.Both(cardfaces.SpentLine(f), stopSentence(f)), Left: cardfaces.Line(cardfaces.LeftLine(f))}
}

// stopSentence is the sentence that names the stop of f's kind with its
// numbers, else what the last session did to the findings.
func stopSentence(f cases.Facts) string {
	if s, ok := stopSentences[f.Kind]; ok {
		if l := s(f); l != "" {
			return l
		}
	}
	return cardfaces.ProgressLine(f)
}

// stopSentences are the stop sentences of the kinds whose stop is not the
// progress of the work.
var stopSentences = map[casekinds.CaseKind]func(cases.Facts) string{
	casekinds.CaseAgentTimeCap: cardfaces.TimeCapLine,
	casekinds.CaseDayCap:       cardfaces.CapLine("The factory's spending reached its limit%s for the day."),
	casekinds.CaseMonthCap:     cardfaces.CapLine("The factory's spending reached its limit%s for the month."),
	casekinds.CaseProjectCap:   cardfaces.CapLine("This project's spending reached its limit%s for the month."),
	casekinds.CaseCheckinHuman: cases.Fixed("The check of the last session handed the card to a human."),
	casekinds.CasePolicyClass:  cases.Fixed("The check of the last session found a change only a human may approve."),
	casekinds.CaseOther: unasked("The factory found no question of the card to ask again.", func(f cases.Facts) string {
		if heldWait(f) != "" {
			return ""
		}
		return "Its last session stopped on a problem that no rule of the factory covers."
	}),
	casekinds.CaseCheckinShare:     cardfaces.ShareLine,
	casekinds.CaseCheckinFailed:    cardfaces.CheckFailedLine,
	casekinds.CaseGateStop:         cardfaces.GateLine,
	casekinds.CaseDependencyClosed: depLine,
	casekinds.CaseDependencyFailed: depLine,
	casekinds.CasePodNeverStarted:  cardfaces.InARow,
	casekinds.CaseProviderRefused:  cardfaces.InARow,
	casekinds.CasePlatformFault:    platformLine,
	casekinds.CaseNoAnswer:         cardfaces.InARow,
	casekinds.CaseContentFilter:    cases.Fixed("The provider's content filter refused the request of the last session."),
	casekinds.CaseImageWait:        cardfaces.ImageWaitLine,
	casekinds.CaseScreeningSuspect: cases.Fixed("The screening stopped the new issue before an agent read it."),
	casekinds.CaseAgentRequestInfo: cases.Fixed("The agent asked the issue's author for an answer."),
}

// depLine names how the card the card waits for ended; the reference
// names its work.
func depLine(f cases.Facts) string {
	if d := failedDep(f.CaseFacts); planFailed(f) && d != nil && d.Why != "" {
		return fmt.Sprintf("The plan failed: %s.", strings.TrimSuffix(d.Why, "."))
	}
	if f.Kind == casekinds.CaseDependencyFailed && stageStranded(f) {
		return "Work of the plan's stage waits on its branch, and no card brings it to main."
	}
	kind := casekinds.CaseDependencyClosed
	if f.Kind == casekinds.CaseDependencyFailed {
		kind = casekinds.CaseDependencyFailed
	}
	d := tripDep(kind, f.CaseFacts)
	if d == nil || d.Issue == 0 {
		return ""
	}
	return fmt.Sprintf("#%d, which it waits for, %s.", d.Issue, cardfaces.EndedWords(d.Status))
}

// platformLine names the sessions in a row the platform ended and how it
// ended the last, the death the case's facts carry.
func platformLine(f cases.Facts) string {
	n, ok := sessionfacts.ToInt(f.Case.Facts[cases.FactInARow])
	if !ok {
		return ""
	}
	if f.Death == nil {
		return fmt.Sprintf("The platform ended %s in a row.", textutil.Plural(n, "session", "sessions"))
	}
	return fmt.Sprintf("The platform ended %s in a row; in the last one, %s.", textutil.Plural(n, "session", "sessions"), f.Death.Short())
}

// heldWait is what the case waits for while rung 0 holds it
// (cases.FactWaitsFor), or waited for once it ended there, "" for a case
// that is no such wait.
func heldWait(f cases.Facts) string {
	if f.Case.OwnerRung != 0 {
		return ""
	}
	return cases.FactString(f.Case, cases.FactWaitsFor)
}

// unasked is words on a case whose stop is the factory's own sentence that
// it asks again (askedAgainOf), which a card with no question to ask again
// stops on, else what other says.
func unasked(words string, other func(cases.Facts) string) func(cases.Facts) string {
	return func(f cases.Facts) string {
		if askedAgainOf(f.Case) != "" {
			return words
		}
		return other(f)
	}
}

// otherStory is the story of a stop the factory worded itself: its
// sentence, quoted whole, when the why line could not take it.
func otherStory(f cases.Facts) cardfaces.Story {
	s := workStory(f)
	if askedAgainOf(f.Case) == "" && cardfaces.WhyOf(cardfaces.ReasonText(f)) == "" {
		s.Reason = cardfaces.ReasonLine("The factory", cardfaces.ReasonText(f), false)
	}
	return s
}

// reasonStory is the story of a work card with the reason a model wrote
// for the stop, quoted whole under its writer: the why line stays the
// kind's own, and no format of the model's words decides whether a human
// reads them.
func reasonStory(writer string) func(cases.Facts) cardfaces.Story {
	return func(f cases.Facts) cardfaces.Story {
		s := workStory(f)
		s.Reason = cardfaces.ReasonLine(writer, cardfaces.ReasonText(f), false)
		return s
	}
}

// gateStory is a gate stop's story, with the reason of its stop quoted
// whole in it under its writer.
func gateStory(f cases.Facts) cardfaces.Story {
	s := workStory(f)
	// the supervisor's diagnosis of the trip is the supervisor's reason; a
	// stop in the factory's own words is the stop's
	writer := "The stop"
	if cases.FactString(f.Case, cases.FactDiagnosis) != "" {
		writer = "The gate supervisor"
	}
	s.Reason = cardfaces.ReasonLine(writer, cardfaces.ReasonText(f), false)
	return s
}

func gateAnswers(f cases.Facts) []string {
	keys := cardfaces.GateFaceAnswers(f.Gate, cardfaces.ReviewRefused(f))
	if len(holding(f, cases.ActRerunChecks)) == 0 {
		keys = slices.DeleteFunc(keys, func(key string) bool { return key == cases.ActRerunChecks })
	}
	return keys
}

// gateSuggest is the gate supervisor's recommendation: the answer its
// decision names, where the face holds it, with the recommendation's words
// as grounds; else its words alone, which lead no answer.
func gateSuggest(f cases.Facts) (key, by, grounds string) {
	a, _ := cases.AskedOf(f.Case)
	if key = a.Answer; !slices.Contains(gateAnswers(f), key) {
		key = ""
	}
	return key, "the gate supervisor", a.Recommendation
}

// failedDep is the failed dependency with no replacement the card waits
// for, nil for none.
func failedDep(f cases.CaseFacts) *cases.DepFact {
	return tripDep(casekinds.CaseDependencyFailed, f)
}

// planFailed says f is the case of a failed plan on itself: the plan's
// wait keyed by the plan (failedPlan).
func planFailed(f cases.Facts) bool {
	return cardfaces.PlanWait(f) && f.Case.StateKey == f.Card.ID
}

// stageStranded says f is the case of a plan whose stage no card brings to main
// (strandedStage): the card that was to do it did not fail.
func stageStranded(f cases.Facts) bool {
	return cardfaces.PlanWait(f) && !planFailed(f) && len(f.Dependencies) == 1 && f.Dependencies[0].Status != "failed"
}

func depFailedAsk(f cases.Facts) string {
	if planFailed(f) {
		return "This plan failed. Start its last step again, or end the plan?"
	}
	if stageStranded(f) {
		return "Work of this plan's stage is not on main, and no card brings it there. Send the plan back to the planner, or close it without that work?"
	}
	if cardfaces.PlanWait(f) {
		return "A card of this plan failed. Try it again, or end it so the plan goes on?"
	}
	switch retry, free := len(holding(f, cases.ActRetry)) > 0, len(holding(f, cases.ActRemoveDependency)) > 0; {
	case retry:
		return "A card this one waits for failed. How should this card go on?"
	case free:
		return "A card this one waits for failed for good. How should this card go on?"
	}
	return "A card this one waits for failed for good. Send this card back to the planner, or end it?"
}

func depClosedAsk(f cases.Facts) string {
	if len(holding(f, cases.ActRemoveDependency)) > 0 {
		return "A card this one waits for was closed. How should this card go on?"
	}
	return "A card this one waits for was closed. Send this card back to the planner, or end it?"
}

func depFailedAnswers(f cases.Facts) []string {
	if stageStranded(f) {
		return []string{cases.ActReplan, cases.ActClose}
	}
	if cardfaces.PlanWait(f) {
		return []string{cases.ActRetry, cases.ActClose + "/" + cases.VariantPlanWait}
	}
	return slices.Concat([]string{cases.ActRetry}, holding(f, cases.ActRemoveDependency), []string{cases.ActReplan, cases.ActClose})
}

func depWhy(f cases.Facts) string {
	kind := casekinds.CaseDependencyClosed
	if f.Kind == casekinds.CaseDependencyFailed {
		kind = casekinds.CaseDependencyFailed
	}
	d := tripDep(kind, f.CaseFacts)
	switch {
	case f.Kind == casekinds.CaseDependencyFailed && stageStranded(f):
		return fmt.Sprintf("#%d was to bring the stage from its branch to main. It ended, and main lacks some of that work or all of it.", f.Dependencies[0].Issue)
	case d == nil || d.Issue == 0:
		return "The card waits for another card that did not finish."
	case f.Kind == casekinds.CaseDependencyFailed && planFailed(f):
		return "The cards that wait for a plan start only once it is done."
	case cardfaces.PlanWait(f):
		return fmt.Sprintf("The plan cannot close while #%d stays %s.", d.Issue, d.Status)
	}
	return fmt.Sprintf("This card needs the work of #%d and cannot go on without it.", d.Issue)
}

// thinOr is thin for the case of factoryd's thin-issue request
// (thinAsked), else agent's words.
func thinOr(thin string, agent func(cases.Facts) string) func(cases.Facts) string {
	return func(f cases.Facts) string {
		if thinCase(f.Case) {
			return thin
		}
		return agent(f)
	}
}

// agentStory tells what the agent said before its question, or the
// question itself, whole, where the ask could not show it: the words are
// the agent's, and the face wraps them.
func agentStory(f cases.Facts) cardfaces.Story {
	s := workStory(f)
	if before, _ := cardfaces.AgentParts(f); before != "" {
		s.Happened = cardfaces.AgentWhole(f, cardfaces.AsksLead(f, sessionfacts.AgentAsks))
	}
	return s
}

// escalationStory is an escalation's story: the agent's question, and the
// reason it gave, the story of the escalation, quoted whole and never
// cut: the door bounds its length alone.
func escalationStory(f cases.Facts) cardfaces.Story {
	s := agentStory(f)
	a, _ := cases.AskedOf(f.Case)
	s.Reason = cardfaces.ReasonLine("The agent", a.Why, false)
	return s
}

// infoStory is a request for information's story: what the agent tried is
// its view, and what it still needs is its reason, both in its own words
// and quoted whole.
func infoStory(f cases.Facts) cardfaces.Story {
	s := workStory(f)
	a, typed := cases.AskedOf(f.Case)
	if !typed && !thinCase(f.Case) {
		// a request stored before the typed facts shows its stop whole
		s.Happened = cardfaces.AgentWhole(f, "")
		return s
	}
	if words := cardfaces.WriterWords(a.Tried); words != "" {
		s.View = "The agent's view: " + words
	}
	s.Reason = cardfaces.ReasonLine("The agent", a.Needs, a.PassedUnchecked("needs"))
	return s
}

// planConfirmFace is a plan confirmation's face: the confirmation itself,
// or a page of one extra promise its round proposed.
var planConfirmFace = cardfaces.FaceSpec{
	Ask: func(f cases.Facts) string {
		if h, ok := cardfaces.HoldoutOnFacts(f); ok {
			return holdoutAsk(f, h)
		}
		p, ok := cardfaces.PlanOn(f)
		if p.HoldoutsOpen > 0 {
			// a confirm waits until they are settled
			n := textutil.Plural(p.HoldoutsOpen, "extra promise", "extra promises")
			return cardfaces.FirstAsk(fmt.Sprintf("Does %s need changes before its %s %s settled?", askedPlan(f), n, cardfaces.IsAre(p.HoldoutsOpen)),
				fmt.Sprintf("Does this plan need changes before its %s %s settled?", n, cardfaces.IsAre(p.HoldoutsOpen)))
		}
		if !ok || len(p.Cards) == 0 {
			return cardfaces.FirstAsk("Confirm "+askedPlan(f)+" so its cards can start?", "Confirm this plan so its cards can start?")
		}
		what := textutil.Plural(len(p.Cards), "card", "cards")
		if len(p.Promises) > 0 {
			what += " and " + textutil.Plural(len(p.Promises), "promise", "promises")
		}
		ask, this := fmt.Sprintf("Confirm %s with %s", askedPlan(f), what), "Confirm this plan with "+what+"?"
		if p.Stages > 1 {
			ask = fmt.Sprintf("Confirm stage %d of %d of %s, with %s", p.Stage, p.Stages, askedPlan(f), what)
			this = fmt.Sprintf("Confirm stage %d of %d of this plan, with %s?", p.Stage, p.Stages, what)
		}
		if len(p.OffMain) > 0 {
			ask += ", and take " + textutil.AndList(p.OffMain) + " off main"
		}
		return cardfaces.FirstAsk(ask+"?", this)
	},
	Why: func(f cases.Facts) string {
		if _, ok := cardfaces.HoldoutOnFacts(f); ok {
			return "The plan's cards start only once each extra promise is kept or dropped."
		}
		if p, _ := cardfaces.PlanOn(f); p.HoldoutsOpen > 0 {
			return fmt.Sprintf("The plan's cards start only once its %s %s kept or dropped.", textutil.Plural(p.HoldoutsOpen, "extra promise", "extra promises"), cardfaces.IsAre(p.HoldoutsOpen))
		}
		return cardfaces.PlanConfirmWhy
	},
	Story: func(f cases.Facts) cardfaces.Story {
		if h, ok := cardfaces.HoldoutOnFacts(f); ok {
			return cardfaces.Story{Planned: "An extra promise is one the plan's own list missed, and a test the agent never sees checks it.",
				Happened: textutil.WordCut(strings.Join(strings.Fields("The extra promise: "+cases.EndSentence(h.Claim)+" Its test's inputs: "+cases.EndSentence(h.Inputs)+" Expected: "+cases.EndSentence(h.Expected)), " "), cardfaces.StoryMax),
				Left:     "Keeping it adds one more test, which the plan's last card must pass."}
		}
		p, _ := cardfaces.PlanOn(f)
		s := cardfaces.Story{Planned: cardfaces.Line(textutil.FirstSentence(strings.TrimSpace(p.Outcome)))}
		if len(p.Cards) > 0 {
			s.Happened = cmp.Or(cardfaces.Line("Its cards: "+textutil.AndList(p.Cards)+"."), fmt.Sprintf("It files %s, listed in the full brief.", textutil.Plural(len(p.Cards), "card", "cards")))
		}
		if len(p.Promises) > 0 {
			s.Left = cmp.Or(cardfaces.Line("It promises: "+strings.Join(p.Promises, " ")), fmt.Sprintf("It makes %s, listed in the full brief.", textutil.Plural(len(p.Promises), "promise", "promises")))
		}
		switch {
		case p.NotDone != "":
			s.View = cmp.Or(cardfaces.Line("The planner left undone: "+p.NotDone), "The planner left part of the ask undone: the plan's comment on its issue says what.")
		case len(p.OffMainWhys) > 0:
			s.View = cmp.Or(cardfaces.Line("The planner's view: "+strings.Join(p.OffMainWhys, " ")), "The planner's view: each card it takes off main has its reason in the full brief.")
		}
		s.Reason = intentLine(p.Intent, p.Change)
		return s
	},
	Answers: func(f cases.Facts) []string {
		if _, ok := cardfaces.HoldoutOnFacts(f); ok {
			return []string{cases.AnswerKeepHoldout, cases.AnswerDropHoldout}
		}
		if p, _ := cardfaces.PlanOn(f); p.HoldoutsOpen > 0 {
			return []string{cases.AnswerRevisePlan, cases.ActNote}
		}
		return []string{cases.AnswerConfirmPlan, cases.AnswerRevisePlan}
	},
}

// holdoutAsk is the ask of extra promise h's page: its claim quoted, with
// the plan named where the ask has room, else cut at a word to fit.
func holdoutAsk(f cases.Facts, h cardfaces.HoldoutFact) string {
	const open, end = "Keep the extra promise \u201c", "\u201d?"
	claim := strings.TrimRight(strings.Join(strings.Fields(h.Claim), " "), ".?! ")
	room := brief.AskMax - utf8.RuneCountInString(open+end) - 1
	return cardfaces.FirstAsk(open+claim+"\u201d for "+askedPlan(f)+"?", open+textutil.WordCut(claim, room)+end, "Keep this extra promise for "+askedPlan(f)+"?")
}

// askedPlan is the plan of card f as an ask names it: "plan “<name>”",
// else "this plan".
func askedPlan(f cases.Facts) string {
	name := planName(f.Card)
	if f.Card.Track != policy.TrackPlan {
		name = f.PlanName
	}
	if name == "" {
		return "this plan"
	}
	return "plan \u201c" + name + "\u201d"
}

// OnPromise is case c as the page of promise p: a case of a card whose
// plan holds criteria.
func OnPromise(c cases.Case, p cardfaces.PromiseFact) cases.Case {
	c.Facts = withFacts(c.Facts, map[string]any{"page_promise": p, "criteria": true})
	return c
}

// OnRun is case c of a criteria request with the newest run of its tests
// a human asked for.
func OnRun(c cases.Case, run cardfaces.RunFact) cases.Case {
	c.Facts = withFacts(c.Facts, map[string]any{"page_run": run})
	return c
}

// OnHoldout is case c as the page of extra promise h.
func OnHoldout(c cases.Case, h cardfaces.HoldoutFact) cases.Case {
	c.Facts = withFacts(c.Facts, map[string]any{"page_holdout": h})
	return c
}

// OnPlan is case c of a plan's question or confirmation with plan p.
func OnPlan(c cases.Case, p cardfaces.PlanFacts) cases.Case {
	c.Facts = withFacts(c.Facts, map[string]any{"page_plan": p})
	return c
}

// verdictLine is what judged an unmet promise said, from its row's
// evidence (criterionLine, judgeArtifact): a test's message without the
// test's name and path, a model's reason without its model and prompt. A
// human promise the review model judged says the model did.
func verdictLine(p cardfaces.PromiseFact) string {
	_, detail := GateEvidence(p.ID, p.Evidence)
	const model = "The model that judges it found it not met"
	head := map[string]string{plans.CriterionJudgement: model, plans.CriterionHuman: "A human judged it not met"}[p.Kind]
	if p.Source == CriteriaSourceJudgement {
		head = model
	}
	switch {
	case !cardfaces.GateKind(p.Kind):
		if i := strings.LastIndex(detail, " (model "); i > 0 {
			detail = detail[:i]
		}
	case strings.HasPrefix(detail, "no test ") || strings.Contains(detail, " ran no tests"):
		return "Its test was not found, so nothing checked it."
	default:
		head = "Its test ran and failed"
		if strings.Contains(detail, " skipped") {
			head = "Its test was skipped"
		}
		_, detail, _ = strings.Cut(detail, ": ")
	}
	if detail = strings.TrimSpace(detail); detail != "" {
		if l := cardfaces.Line(head + ": " + cases.EndSentence(detail)); l != "" {
			return l
		}
	}
	return head + "."
}

// criteriaFace is the face of a plan's criteria request, a page per open
// promise: a gap, whose promises are not met, or criteria never judged,
// whose promises no test checked. Each page tells what is true of its
// promise and offers what can happen to it: a verdict's line, the newest
// run of the tests a human asked for, or that no test exists for it.
var criteriaFace = cardfaces.FaceSpec{
	Ask: func(f cases.Facts) string {
		open, unchecked := len(cardfaces.PromisesOpen(f)), len(cardfaces.FactStrings(f.Case, "unchecked"))
		of, _ := sessionfacts.ToInt(f.Case.Facts["of"])
		if f.ApprovalKind != kernel.ApprovalCriteriaRerun {
			// a gap's promises with no result are not met either
			unchecked = 0
		}
		if f.Settled {
			return cardfaces.FirstAsk(fmt.Sprintf("Every promise of %s is met or dropped. Close it now?", askedPlan(f)), "Every promise of this plan is met or dropped. Close it now?")
		}
		plan := textutil.Capitalize(askedPlan(f))
		either := func(format string, args ...any) string {
			return cardfaces.FirstAsk(fmt.Sprintf(format, append([]any{plan}, args...)...), fmt.Sprintf(format, append([]any{"This plan"}, args...)...))
		}
		switch unmet := open - unchecked; {
		case unchecked > 0 && unmet == 0:
			return either("%s finished, but no test checked its %s. Settle each one.", textutil.Plural(open, "promise", "promises"))
		case unchecked > 0:
			return either("%s finished, but no test checked %s, and %d %s not met. Settle each one.", textutil.Plural(unchecked, "promise", "promises"), unmet, cardfaces.IsAre(unmet))
		case of == 0:
			return either("%s finished, but %s %s not met. Settle each one.", textutil.Plural(open, "promise", "promises"), cardfaces.IsAre(open))
		}
		return either("%s finished, but %d of %d promises %s not met. Settle each one.", open, of, cardfaces.IsAre(open))
	},
	Why: func(f cases.Facts) string {
		if f.Settled {
			return "Until it closes, the plan holds production deploys."
		}
		return cardfaces.UntilSettled(len(cardfaces.PromisesOpen(f)))
	},
	Story: func(f cases.Facts) cardfaces.Story {
		p, ok := cardfaces.PromiseOnFacts(f)
		if !ok {
			return cardfaces.Story{Happened: cardfaces.Line(cases.FactString(f.Case, "not_run"))}
		}
		s := cardfaces.Story{Planned: cardfaces.PromisedLine(p)}
		switch state, run := promiseState(f, p); state {
		case cardfaces.StateJudged:
			s.Happened = verdictLine(p)
		case cardfaces.StateHuman:
			s.Left = "No human judged it yet."
		case cardfaces.StateRunning:
			s.Happened, s.Left = fmt.Sprintf("The tests run now, as %s asked at %s.", cardfaces.AskedBy(run.By), f.Say(run.At, kernel.LayoutStamp)), "Each result lands on its promise."
		case cardfaces.StateNoRoom:
			s.Happened = fmt.Sprintf("The last card had no room under its spend limit for the tests %s asked for, so they did not run.", cardfaces.AskedBy(run.By))
			s.Left = "A new card brings a budget of its own."
		case cardfaces.StateCut:
			s.Happened = cardfaces.Line(fmt.Sprintf("The tests %s asked for at %s stopped before they finished: %s.", cardfaces.AskedBy(run.By), f.Say(run.At, kernel.LayoutStamp), cmp.Or(run.Why, "no reason was recorded")))
			s.Left = "No test checked it."
		case cardfaces.StateRanPast:
			s.Happened, s.Left = fmt.Sprintf("The tests ran at %s, but left no result for it.", f.Say(run.At, kernel.LayoutStamp)), "No test checked it."
		case cardfaces.StateRunnable:
			s.Happened, s.Left = cardfaces.Line(cases.FactString(f.Case, "not_run")), "No test checked it."
		case cardfaces.StateNoTest:
			s.Happened, s.Left = cardfaces.Line(cases.FactString(f.Case, "not_run")), "No test exists for it yet."
		case cardfaces.StateGapOpen:
			s.Happened = "No one judged it yet."
			if cardfaces.GateKind(p.Kind) {
				s.Happened = "No test checked it yet."
			}
		}
		return s
	},
	Answers: func(f cases.Facts) []string {
		p, ok := cardfaces.PromiseOnFacts(f)
		waive, human := cases.ActAnswerCriteria+"/waive", []string{cases.ActAnswerCriteria, cases.ActAnswerCriteria + "/not_met"}
		switch {
		case !ok && f.Settled:
			return []string{cases.AnswerClosePlan, cases.ActNote}
		case !ok && f.ApprovalKind == kernel.ApprovalCriteriaRerun && len(f.Runnable) > 0:
			return []string{cases.ActRunCriteria, waive}
		case !ok:
			return []string{cases.ActGrantCriteria, waive}
		}
		switch state, _ := promiseState(f, p); state {
		case cardfaces.StateHuman:
			return append(human, waive)
		case cardfaces.StateRunning:
			return []string{waive, cases.ActNote}
		case cardfaces.StateRunnable, cardfaces.StateCut, cardfaces.StateRanPast:
			return []string{cases.ActRunCriteria, waive}
		case cardfaces.StateJudged, cardfaces.StateGapOpen:
			if p.Kind == plans.CriterionHuman {
				return []string{cases.ActGrantCriteria, waive, cases.ActAnswerCriteria}
			}
		}
		return []string{cases.ActGrantCriteria, waive}
	},
}

// heldPlanFace is the ask of a plan a human closed, by its card or by its
// issue, while its promises were open: close it and drop them, or keep it
// open, holding production deploys. A close that drops none, as the tests on main met
// them all, takes no reason.
var heldPlanFace = cardfaces.FaceSpec{
	Ask: func(f cases.Facts) string {
		if cardfaces.DropsNone(f) {
			return cardfaces.FirstAsk(fmt.Sprintf("Close %s now?", askedPlan(f)), "Close this plan now?")
		}
		n := textutil.Plural(len(cardfaces.FactStrings(f.Case, "open")), "open promise", "open promises")
		return cardfaces.FirstAsk(fmt.Sprintf("Close %s and drop its %s?", askedPlan(f), n), fmt.Sprintf("Close this plan and drop its %s?", n))
	},
	Why: cases.Fixed("Until it closes, the plan holds production deploys."),
	Story: func(f cases.Facts) cardfaces.Story {
		promises := slices.Clone(cardfaces.FactStrings(f.Case, "promises"))
		for i, p := range promises {
			promises[i] = cases.EndSentence(p)
		}
		s := cardfaces.Story{Planned: cmp.Or(cardfaces.Line("The plan promised: "+strings.Join(promises, " ")), "The plan's open promises stand in its full brief."),
			Happened: "A human closed the plan while these promises were open."}
		switch met, open := len(cardfaces.FactStrings(f.Case, "met_on_main")), len(cardfaces.FactStrings(f.Case, "open")); {
		case met > 0 && met == open:
			s.Left = "The last run of the plan's tests on main met all of them, so closing drops none."
		case met > 0:
			s.Left = fmt.Sprintf("The last run of the plan's tests on main met %d of them, so closing drops only the other %d.", met, open-met)
		}
		return s
	},
	Answers: func(f cases.Facts) []string {
		if cardfaces.DropsNone(f) {
			return []string{cases.AnswerClosePlan, cases.ActSettle + "/" + cases.VariantKeepOpen}
		}
		return []string{cases.AnswerDropAndEnd, cases.ActSettle + "/" + cases.VariantKeepOpen}
	},
}

// HeldPlanComment is the words on the issue of plan t, held with its open
// promises (heldPlanFace): the ask, its why, what happened with each open
// promise on a line of its own, as the issue holds no full brief, what a
// close drops where the tests on main met some, and the answers an
// approver gives on the board.
func HeldPlanComment(c cases.Case, t kernel.Task) string {
	face := FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: t, Case: c})
	happened := strings.TrimSuffix(face.Story.Happened, ".") + ":"
	for _, p := range cardfaces.FactStrings(c, "promises") {
		happened += "\n- " + cases.EndSentence(p)
	}
	answers := "The answers on the board:"
	for _, a := range face.Answers {
		answers += "\n- " + a.Label + ": " + a.Effect
	}
	parts := []string{face.Ask + " " + face.Why, happened}
	if face.Story.Left != "" {
		parts = append(parts, face.Story.Left)
	}
	return strings.Join(append(parts, answers), "\n\n")
}

// promiseState is what is true of promise p on its page of request f, with
// the newest run of the plan's tests a human asked for when it decides: a
// run speaks only of a promise a run can check.
func promiseState(f cases.Facts, p cardfaces.PromiseFact) (int, cardfaces.RunFact) {
	run, asked := cardfaces.RunOn(f)
	switch {
	case p.Verdict != "":
		return cardfaces.StateJudged, run
	case f.ApprovalKind != kernel.ApprovalCriteriaRerun:
		return cardfaces.StateGapOpen, run
	case p.Kind == plans.CriterionHuman && !slices.Contains(f.Runnable, p.ID):
		return cardfaces.StateHuman, run
	case !slices.Contains(f.Runnable, p.ID):
		return cardfaces.StateNoTest, run
	case asked && (run.Outcome == gateAsked || run.Outcome == gateStarted):
		return cardfaces.StateRunning, run
	case asked && run.Outcome == gateNoRoom:
		return cardfaces.StateNoRoom, run
	case asked && run.Outcome == gateCut:
		return cardfaces.StateCut, run
	case asked && run.Outcome == gateDone:
		return cardfaces.StateRanPast, run
	}
	return cardfaces.StateRunnable, run
}

// The held-production ask's answers that name a replan: the value is the
// answer, a colon and the plan's id (ReplanChoice).
const (
	AnswerReplanOnTop = "replan_on_top"
	AnswerTakeOffMain = "take_off_main"
)

// choiceAnswer is the answer of a human card's stored choice valued value:
// the vocabulary's row its label names, else the row its value routes to,
// else the card's own words.
func choiceAnswer(value string, f cases.Facts) (cases.Answer, bool) {
	i := slices.IndexFunc(cardfaces.StoredChoices(f.Case), func(c cases.QuestionChoice) bool { return c.Value == value })
	if i < 0 {
		return cases.Answer{}, false
	}
	c := cardfaces.StoredChoices(f.Case)[i]
	key := ""
	for _, a := range cases.Vocabulary {
		if a.Label == c.Label && cases.ChoiceValue(a) == c.Value {
			key = a.Key()
		}
	}
	if a, ok := ArchitectOptionAnswer(f.Case, value, c.Label); ok && f.Case.Kind == casekinds.CaseArchitecture {
		return a, true
	}
	answer, target := cases.ChoiceTarget(c.Value)
	if answer == cases.AnswerSame {
		a, ok := AnswerFor(answer, f)
		a.Value, a.Label = value, c.Label
		return a, ok
	}
	switch v := c.Value; {
	case key != "":
	case v == cases.AnswerPark, v == AnswerKeepWaiting, v == AnswerHoldWait:
		key = cases.KeyPark
	case v == cases.AnswerDismiss:
		key = cases.ActClose + "/" + cases.VariantDismiss
	case v == cases.AnswerRetryRoll && f.Card.Source == kernel.SourceRollFailed:
		key = cases.ActRetry + "/" + cases.VariantRoll
	case strings.HasPrefix(v, AnswerReplanOnTop+":"):
		key = cases.ActReplan + "/" + cases.VariantHeld
	case strings.HasPrefix(v, AnswerTakeOffMain+":"):
		key = cases.ActReplan + "/" + cases.VariantOffMain
	case answer == cases.AnswerGo && target != "":
		key = answer
	case v == AnswerClose, v == cases.AnswerGo, v == cases.AnswerCheckAgain, v == cases.ActDeployNow:
		key = v
	case !cardfaces.Offerable(c.Label):
		return cases.Answer{}, false
	default:
		return cases.Answer{Action: v, Label: c.Label, Effect: "Posts these words as the answer and closes the card.", Value: v}, true
	}
	a, ok := AnswerFor(key, f)
	a.Value = value
	if plan := cardfaces.PlanRef.FindString(c.Label); plan != "" && a.Action == cases.ActReplan {
		words := cardfaces.HeldPlanWords(f.Case, plan)
		if owned := "the plan's merged cards"; strings.Contains(a.Effect, owned) {
			a.Effect = strings.Replace(a.Effect, owned, "the merged cards of "+words, 1)
		} else {
			a.Effect = strings.Replace(a.Effect, "the plan", words, 1)
		}
	}
	return a, ok
}

// flagStory is a flag's story: a wait on dependencies names what each
// dependency waits on as what is left.
func flagStory(f cases.Facts) cardfaces.Story {
	s := workStory(f)
	if cases.FactString(f.Case, "wait") != "dependency" {
		return s
	}
	var waits []string
	for _, d := range f.Dependencies {
		waits = append(waits, d.WaitSentence(f))
	}
	if l := cardfaces.Line(strings.Join(waits, " ")); l != "" {
		s.Left = l
	}
	return s
}

// redTwiceStory is flagStory with the tests that were not found, by
// promise, name and suite, and what their run said.
func redTwiceStory(f cases.Facts) cardfaces.Story {
	s := flagStory(f)
	if _, missing := cardfaces.RedTwice(f); len(missing) > 0 {
		s.Happened = textutil.WordCut("On two versions: "+strings.Join(missing, "; "), cardfaces.StoryMax)
	}
	return s
}

// disputed says the findings-repeated ask asks about findings the review
// kept against a refutation (cases.FactDisputed).
func disputed(f cases.Facts) bool { return f.Case.Facts[cases.FactDisputed] != nil }

func flagFaces() map[string]cardfaces.FaceSpec {
	const replanQuestion = "Send the plan back to the planner?"
	unjudged := "A check judges each session, and a session no check judged may have gone wrong unseen."
	out := map[string]cardfaces.FaceSpec{}
	for flag, ff := range map[string]cardfaces.FlagFace{
		"answer_changed_nothing": {Notice: true, Fact: cases.Fixed("This card's last answer changed nothing."),
			Why: "The card stopped again where it stopped before, and its other question asks how to go on."},
		"budget_moved_no_event": {Fact: cardfaces.BudgetMoved, Why: "Every change of a card's budget should leave a record."},
		"checkin_cut":           {Notice: true, Fact: cases.Fixed("This card's last session went unjudged because its check ended early."), Why: unjudged},
		"checkin_refused":       {Notice: true, Fact: cases.Fixed("This card's last session went unjudged because its check gave no answer."), Why: unjudged},
		"criterion_unproven": {Fact: cases.Fixed("A promise of the plan has no test result yet."), Why: "A plan closes only once each promise has a test result.",
			Fitting: cases.ActRunCriteria, Question: "Run the plan's tests now?"},
		"dependency_failed": {Fact: cases.Fixed("A card this one waits for failed."), Why: "This card cannot start while a card it waits for stays failed.",
			Fitting: cases.ActRetry, Question: "Try it again?"},
		"faced_unjudged": {Notice: true, Fact: cases.Fixed("This card's question reached a human before the factory's agents judged it."),
			Why: "The factory's agents judge each question first, and only a change to the factory's code repairs one that skipped them."},
		"grant_bought_nothing": {Notice: true, Fact: cases.Fixed("This card's last session, which a human or the project agent allowed, changed nothing."),
			Why: "The session pushed no change and moved no check, so another one may not help."},
		"issue_open_after_end": {Fact: cases.Fixed("This card ended, and its issue is still open."),
			Why:     "An open issue says the work is still to do, though no card works on it any more.",
			Fitting: cases.ActClose + "/" + cases.VariantIssue, Question: "Close the issue?", Settle: cases.ActSettle + "/" + cases.VariantOpen, Story: cardfaces.EndedStory},
		"opened_proof_changed": {Fact: cases.Fixed("A test of the plan changed after the plan was confirmed."),
			Why: "A plan's test should not change once the plan is confirmed.", Fitting: cases.ActReplan, Question: replanQuestion},
		"opened_proof_red_twice": {Fact: cardfaces.RedTwiceFact,
			Why: "A test that fails twice may test the wrong thing, and one not found twice was not written or has a name its suite's runner can never find.", Fitting: cases.ActReplan, Question: replanQuestion, Story: redTwiceStory},
		"proofs_missing": {Fact: cases.Fixed("The plan's promises have no tests yet."), Why: "A plan's promises need tests before its cards finish.",
			Fitting: cases.ActReplan, Question: replanQuestion},
		"proof_cannot_pass": {Fact: cardfaces.JudgedFact,
			Why: "A test that the plan's cards cannot make pass fails the plan's last card after its sessions are paid.", Fitting: cases.ActReplan, Question: replanQuestion,
			Also: []string{cases.ActDropPromise, cases.ActReturnTest}, Settle: cases.ActSettle + "/" + cases.VariantTests, Open: "How should the plan go on?", Story: cardfaces.JudgedStory, Suggest: cardfaces.JudgedView},
		"prover_refused_thrice": {Fact: cases.Fixed("No test could be written for one of the plan's promises."),
			Why: "The agent that writes the plan's tests refused this promise three times.", Fitting: cases.ActReplan, Question: replanQuestion},
		"queued_over_bound": {Fact: cardfaces.PassedOverFact, Why: "The queue starts a card once its issue is filed."},
		"review_refused_not_run": {Notice: true, Fact: cases.Fixed("This card cannot merge yet because the review did not run on its newest work."),
			Why: "The review must run on a card's newest work before the card merges."},
		"session_no_push": {Notice: true, Fact: cases.Fixed("This card's last sessions changed no code."),
			Why: "A session that changes no code spends money and moves the work no closer to done."},
		"wait_over_bound": {Fact: cardfaces.WaitedFact, Why: "A card that waits this long may be stuck.", Fitting: cases.ActSalvage, Question: "Rescue the work into a new card?"},
	} {
		offers := func(key string, f cases.Facts) bool {
			a, ok := AnswerFor(key, f)
			return key != "" && ok && cases.AnswerHolds(a, f)
		}
		fits := func(f cases.Facts) bool { return offers(ff.Fitting, f) }
		if ff.Story == nil {
			ff.Story = flagStory
		}
		out[flag] = cardfaces.FaceSpec{
			Ask: func(f cases.Facts) string {
				switch {
				case ff.Notice:
					return ff.Fact(f)
				case fits(f) && slices.ContainsFunc(ff.Also, func(key string) bool { return offers(key, f) }):
					return ff.Fact(f) + " " + ff.Open
				case fits(f):
					return ff.Fact(f) + " " + ff.Question
				}
				return ff.Fact(f) + " Is that fine?"
			},
			Why:     cases.Fixed(ff.Why),
			Story:   ff.Story,
			Suggest: ff.Suggest,
			Answers: func(f cases.Facts) []string {
				// a human overrules the review on any flag of a card whose
				// review findings stand
				var overrule []string
				if len(f.ReviewFindings) > 0 {
					overrule = []string{cases.ActReverify + "/" + cases.VariantOverrule}
				}
				if ff.Notice {
					return slices.Concat([]string{cases.ActSettle}, overrule, []string{cases.ActNote})
				}
				return slices.Concat(holding(f, append([]string{ff.Fitting}, ff.Also...)...), []string{cmp.Or(ff.Settle, cases.ActSettle)}, overrule, []string{cases.ActNote})
			},
		}
	}
	return out
}
