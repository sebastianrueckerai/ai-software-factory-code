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

plan card --> spec and criteria --> confirmation --> cards --> integration card --> plan closed

1. The planner reads the repository and writes the spec: the outcome, a glossary and the criteria. A criterion is one promise with an id. A test, a test suite, a model or a human settles it.
2. A human confirms the spec and its criteria. Then they are fixed. A card that finds one wrong raises a question and rewrites nothing. A project on full auto confirms without a human.
3. The planner files the cards in dependency order: foundation cards first, the integration card last. Every other card cites the criteria it works for. A plan holds its work in stages: each stage has its own cards and integration card, and its gate runs every criterion of the plan.
4. The prover writes one test for each criterion. No card's sandbox holds these tests.
5. Each card runs as every card does. A merged card is evidence for its criteria, not the verdict.
6. On the integration card every test runs on the assembled feature. A green test meets its criterion. Any other test goes to the builder with its code and its output, and the builder fixes the work or the test.
7. The plan closes when every criterion is met or waived.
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
