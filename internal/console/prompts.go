package console

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// agentFacts are the project agent's facts of its system prompt: the
// project, the human it works for, the autonomy level and the thread's
// summary, the same from turn to turn of a thread.
type agentFacts struct {
	Project, Human, Level string
	Summary               string
}

func agentText(f agentFacts) (string, error) {
	return withSummary(agentIdentity(f)+startLine(f), f.Summary), nil
}

// readText is the facts of the read of a wake's text and of a plan
// question's wake: the agent's, less the line on starting work, which
// neither does.
func readText(f agentFacts) (string, error) {
	return withSummary(agentIdentity(f), f.Summary), nil
}

func withSummary(text, summary string) string {
	if summary != "" {
		text += "\n\nThis thread before its recent turns, summarised:\n" + summary
	}
	return text
}

// agentNow is a turn's last message: the time at the turn's start, now,
// the project's status as the turn read it, and the thread's open
// question.
func agentNow(at time.Time, now, question string) string {
	text := "The project now:\nIt is " + saidAt(at) + ".\n" + now
	if question != "" {
		text += "\n\nA human asked a question the reply before this one may not have answered:\n" + question + "\nAnswer it in this reply if it still stands."
	}
	return text
}

// agentIdentity is the project, the human, the autonomy and how a card is
// named.
func agentIdentity(f agentFacts) string {
	return "Project: " + f.Project + "\nHuman: " + f.Human + "\nAutonomy: " + f.Level +
		"\nA card is named to the human by its title with its issue number, as #12."
}

// startLine is the line on starting and filing work, which stands only
// above manual.
func startLine(f agentFacts) string {
	if f.Level == policy.AutonomyManual {
		return ""
	}
	return "\nAt assisted and above you start and file ready work yourself."
}

func init() {
	prompts.RegisterFacts("project-agent", agentText)
	prompts.RegisterStep("project-agent", []string{"console.(*turn).run"},
		agentFacts{Project: "app", Human: "sebastian", Level: policy.AutonomyManual})
	prompts.RegisterFacts(readStep, readText)
	prompts.RegisterStep(readStep, []string{"console.(*turn).run"},
		agentFacts{Project: "app", Human: "sebastian", Level: policy.AutonomyAssisted})
	prompts.RegisterFacts(planQuestionStep, readText)
	prompts.RegisterStep(planQuestionStep, []string{"console.(*turn).run"},
		agentFacts{Project: "app", Human: "sebastian", Level: policy.AutonomyAutonomous})
	prompts.RegisterStep("title", []string{"console.(*Console).nameThread"}, factoryd.TitlePrompt)
	prompts.RegisterStep("compact", []string{"console.(*turn).compact"}, "")
	prompts.RegisterStep("research", []string{"console.(*turn).research"}, "")
}
