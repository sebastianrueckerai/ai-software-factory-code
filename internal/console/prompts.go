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
	text := agentIdentity(f)
	if f.Summary != "" {
		text += "\n\nThis thread before its recent turns, summarised:\n" + f.Summary
	}
	return text, nil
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
// named; the line on starting and filing work stands only above manual.
func agentIdentity(f agentFacts) string {
	text := "Project: " + f.Project + "\nHuman: " + f.Human + "\nAutonomy: " + f.Level +
		"\nA card is named to the human by its title with its issue number, as #12."
	if f.Level != policy.AutonomyManual {
		text += "\nAt assisted and above you start and file ready work yourself."
	}
	return text
}

func init() {
	prompts.RegisterFacts("project-agent", agentText)
	prompts.RegisterStep("project-agent", []string{"console.(*turn).run"},
		agentFacts{Project: "app", Human: "sebastian", Level: policy.AutonomyManual})
	prompts.RegisterStep("title", []string{"console.(*Console).nameThread"}, factoryd.TitlePrompt)
	prompts.RegisterStep("compact", []string{"console.(*turn).compact"}, "")
	prompts.RegisterStep("research", []string{"console.(*turn).research"}, "")
}
