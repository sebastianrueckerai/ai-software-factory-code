// Package manual is the factory's one source for its own description:
// the loop sentence, the card states and the gates with their meanings,
// and the sandbox images.
// The project agent's manual, the worker sessions' manual tool and the
// message a card's first human message carries all read it here, so none
// of them can drift from the others.
package manual

import (
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Loop is what the factory does, in one sentence; callers add their own
// tail after it.
const Loop = "Signals and humans file cards; a card runs agent sessions in a sandbox; its pull request passes the gates (checks, policy, review, audit, approval), merges and deploys"

// Flow is the manual's picture of a card's way through its states.
const Flow = `issue, alert, roadmap item or a human's request
        |  intake: it becomes a card
        v
waiting-deps --> queued --> running --> in-review --> merged --> done
                              |  ^          |
                              v  |          v
                 a wait: waiting-human, waiting-agent,
                         waiting-image, waiting-poster

waiting-deps: only a card that depends on other cards starts here.
running: an agent session works in a sandbox and pushes a pull request.
in-review: the gates run in order. A gate's finding starts another session.
a wait: the card goes on when the answer, the judgment or the image is there.
failed, closed: the card ends without a merge.
`

// Plans is the manual's section on how a plan becomes a feature.
const Plans = `A feature is built from a plan card. A roadmap item makes one, and so does an issue with the label plan.

plan card --> spec, stages and criteria --> confirmation --> per stage: cards --> integration card --> stage gate --> next stage or plan closed

1. The planner reads the repository and writes the spec, the plan's stages in build order and the criteria. A criterion is one promise with an id. A test, a test suite, a model or a human settles it.
2. A human confirms the spec and its criteria. A card that finds one wrong raises a question and rewrites nothing. Only a replan or the turn of a later stage changes the criteria: a changed criterion files under a new id that replaces the old one, and a revision that changes them asks for confirmation again. A project on full auto confirms without a human.
3. The planner files the cards of one stage in dependency order: foundation cards first, the stage's integration card last. Every other card cites the criteria it works for.
4. A card writes the test of each test criterion it carries, under the name and in the suite the criterion gives; the card's issue says which card carries which test. The prover writes the tests of the extra promises a human kept, claims the criteria missed, and the tests that write the artifacts of the judgement and human criteria. No card's sandbox holds the prover's tests.
5. Each card runs as every card does. Before a card merges, the criteria gate runs on its head each test it carries that no other carrier of it still has to merge, and a missing or red test holds the merge. A merged card is evidence for its criteria, not the verdict.
6. On a stage's integration card every current test runs on the assembled feature. A green test meets its criterion. Any other test goes to the builder with its code and its output, and the builder fixes the work or the test.
7. Once every current criterion is met or waived, the next stage starts. After the last stage the plan closes.
`

// Images is the manual's section on sandbox images.
var Images = "A sandbox image is the sandbox base with the tools a project's cards need. " +
	fmt.Sprintf("A project declares at most %d in factory/images.yaml, and the factory builds, signs and pins each one. ", policy.MaxImages) +
	"A card names one in image, or runs the default: the project's image default where it is pinned, else the factory image. " +
	"A code session asks for a missing tool with request_tool, the project agent with request_image. " +
	"Either files a tool card that adds the tool to an image; a second ask for that image joins the open tool card while no session has started it. " +
	"A tool card's pull request merges by the project's merge rule and autonomy, as any card's does. " +
	"A card in waiting-image waits, at no cost, until the factory pins its image, after its tool card merges where it asked for a tool. " +
	"Then it restarts on the image; if no image comes, its next session is told why. After 24 hours of waiting it asks a human."

// Text is the manual a worker session reads: the loop, the card flow, the
// card states, the gates, how a plan becomes a feature, the sandbox images,
// and how it reaches a human.
func Text() string {
	var b strings.Builder
	b.WriteString(Loop + ".\n\nCard flow:\n" + Flow + "\nCard states:\n")
	for _, s := range Statuses {
		fmt.Fprintf(&b, "  %s: %s\n", s, StatusMeaning(s))
	}
	b.WriteString("\nGates:\n")
	for _, g := range Gates {
		fmt.Fprintf(&b, "  %s: %s\n", g, GateMeaning(g))
	}
	b.WriteString("\nPlans:\n" + Plans)
	b.WriteString("\nSandbox images:\n" + Images + "\n")
	b.WriteString("\nA writer of your project can message you through the card's chat. Ask for a decision with escalate; ask the issue's author with request_info. A code session asks to cut a card that is too big with request_cut. The project agent's ask tool questions the thread's human in place. The ask is open until the human presses a choice, a human writes in the thread, or a later ask replaces it. While it is open, a press of its bound choice runs the tool call the ask carries.\n")
	return b.String()
}
