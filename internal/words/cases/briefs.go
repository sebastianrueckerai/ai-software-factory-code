package cases

import (
	"cmp"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
)

// BriefFacts are the plain names a Go-filed card's brief is written from:
// Name what the card is about and Of where it is, each "" where its source
// names none, and Why the why line a routine's file holds. A name is a
// word a human reads, never an id.
type BriefFacts struct{ Name, Of, Why string }

// SourceBriefs are the briefs of the cards Go code files, by source: the
// title, the why line and the summary, written at filing and stored; the
// filer adds the card's text. A human card's title is its ask, its why
// line the question's why, and it needs no summary.
var SourceBriefs = map[string]func(BriefFacts) brief.Text{
	policy.SourceToolRequest: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Add " + f.Name + " to the image " + f.Of,
			Why: "A card needs " + f.Name + " in its sandbox, and the image " + f.Of + " lacks it.",
			Summary: "It adds " + f.Name + " to the image " + f.Of + " in the project's images file. The factory then builds the image, signs it and pins it, " +
				"and the card that asked runs on it. The image's build checks the change."}
	},
	kernel.SourceRoll: func(f BriefFacts) brief.Text {
		title := "Deploy the new images " + f.Name
		if utf8.RuneCountInString(title) > brief.TitleMax {
			title = fmt.Sprintf("Deploy the %d new images", strings.Count(f.Name, ", ")+1)
		}
		return brief.Text{Title: title,
			Why: "Main published new images, and the cluster runs the old ones until they are deployed.",
			Summary: "It points the image digests under k8s/ at the images main published and merges the change. " +
				"Flux deploys it, and the card ends once every image runs live."}
	},
	kernel.SourceRollRefused: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Fix the signing of the images " + f.Name + ", then close this card",
			Why: "The factory deploys only images signed with its key, so these images stay off the cluster."}
	},
	kernel.SourceRollFailed: func(f BriefFacts) brief.Text {
		return brief.Text{Title: f.Name + " " + RollAskMarker + ". Try the roll again?",
			Why: "Main's newest images are not live, and every card merged since waits on a green chain."}
	},
	kernel.SourceMainFix: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Fix the failing " + checksOf(f.Name) + " on main",
			Why: "Main fails the " + checksOf(f.Name) + ", so the merge queue stays paused until main is green.",
			Summary: "A fix from main's head, or the revert of the commit that broke main, that makes the " + checksOf(f.Name) + " pass. " +
				"The card merges ahead of the queue, and main's next green run ends the pause."}
	},
	kernel.SourceRerun: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Re-run the " + checksOf(f.Name) + " on main after a lost runner",
			Why: "A lost runner, not the code, turned main red."}
	},
	kernel.SourceStillRed: func(BriefFacts) brief.Text {
		return brief.Text{Title: "Main stays red after its repair card. How should it go on?",
			Why: "The merge queue stays paused until main is green, and its repair card did not make it green."}
	},
	kernel.SourceRevert:      planRevert,
	kernel.SourceGroupRevert: planRevert,
	kernel.SourceChainRepair: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Repair the deploy chain of " + f.Name,
			Why: "The deploy chain of " + f.Name + " is red, and merged cards wait for a green chain to cover them.",
			Summary: "A fix from main's head that turns the chain green. The chain runs again on the fix, " +
				"and a green chain ends every wait."}
	},
	kernel.SourceChainStall: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "The deploy chain of " + f.Name + " stalled. How should it go on?",
			Why: "The chain has been pending past its stall bound, and merged cards wait on it."}
	},
	kernel.SourceAlert: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Look into the alert " + f.Name + " on " + f.Of,
			Why: "The alert " + f.Name + " fires on " + f.Of + " and may point at a fault there.",
			Summary: "The agent reads the alert, finds the cause and fixes it, or shows that the alert is noise. " +
				"The alert resolves once the fault is gone."}
	},
	kernel.SourceGitHubSync: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Bring in the changes from GitHub for " + f.Name,
			Why: "Someone committed to the project on GitHub, and the factory's copy lacks the change.",
			Summary: "A pull request that brings the GitHub branch's commits into the project. " +
				"The project's checks run on it, and its merge brings the change in."}
	},
	kernel.SourceSchemaCopy: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Copy the changed schemas to " + f.Name,
			Why: "A new build changed the configuration schemas, and their copies in " + f.Name + " no longer match.",
			Summary: "A pull request that writes the changed schemas into their copies. " +
				"The policy check runs on it, and its merge makes the copies match the build."}
	},
	kernel.SourceFollowFailed: func(f BriefFacts) brief.Text {
		return brief.Text{Title: FollowMarker + "part " + f.Name + " failed. Try it again?",
			Why: "The part " + f.Name + " stays behind the upstream lists, and its moves wait for this card."}
	},
	kernel.SourceFollow: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Merge the follow routine's move of part " + f.Name + "?",
			Why: "The part " + f.Name + " runs behind the upstream lists, and its lane is one a human merges.",
			Summary: "A pull request that moves the part's references to the versions of the lists. " +
				"The project's checks ran on it, and a human merges it or closes it."}
	},
	kernel.SourceTemplateUpdate: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Update the project from its template " + f.Name,
			Why: "The template " + f.Name + " changed since the project took it, and the project lacks the changes.",
			Summary: "A pull request that applies the template's later changes to the project's files. " +
				"The project's checks run on it before it merges."}
	},
	kernel.SourceRulesSwitch: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Switch off structure rules for the plan " + f.Name,
			Why: "The plan " + f.Name + " breaks these structure rules on purpose, and its cards wait until they are off.",
			Summary: "A pull request that adds the plan to the rule file's list of rules that are off. " +
				"The project's checks run on it, and its merge lets the plan's cards start."}
	},
	kernel.SourceRulesStuck: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Switch the structure rules of the plan " + f.Name + " by hand?",
			Why: "The factory could not switch the plan's structure rules by itself, and the plan waits for them."}
	},
	kernel.SourceImageRemoval: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Remove the unused image " + f.Name,
			Why: "No card ran on the image " + f.Name + " for 30 days, and its builds and pin cost space.",
			Summary: "It deletes the image's entry from the project's images file and changes nothing else. " +
				"The factory's check runs on the change, and after the merge the factory unpins the image."}
	},
	kernel.SourceScreening: func(BriefFacts) brief.Text {
		return brief.Text{Title: "Screen the issue before an agent works on it",
			Why: "An issue from outside the project could ask an agent for something unsafe.",
			Summary: "A model reads the issue and answers whether an agent may work on it. " +
				"Its report goes on the issue, and the card starts or waits on a human by its answer."}
	},
	kernel.SourceProver: func(BriefFacts) brief.Text {
		return brief.Text{Title: "Write the tests that prove the plan's criteria",
			Why: "The plan's criteria need proofs written apart from the cards that build the work.",
			Summary: "A model writes a test for each of the plan's criteria and files them on main. " +
				"factoryd runs them after the cards merge, and each criterion stands on its test."}
	},
	// Name is the UTC month, 2006-01
	kernel.SourceChatBudget: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "The chat's budget for " + MonthWords(f.Name) + " is spent. Add money to it?",
			Why: "Until it is raised, the project agent judges no stopped card, so every stop comes to you."}
	},
	// Of is the spend at which LiteLLM's outer guard refused under the cap
	// of Name, "" when the cap itself is reached
	kernel.SourceMonthCap: func(f BriefFacts) brief.Text {
		if f.Of != "" {
			return brief.Text{Title: "LiteLLM's outer guard refused model calls at " + f.Of + ", below the month cap of " + f.Name,
				Why: "The guard behind the cap refuses the calls the cap still allows, until its own limit is raised."}
		}
		return brief.Text{Title: "This month's spending reached the factory's limit of " + f.Name,
			Why: "The gateway refuses every further model call until a human resets the month's count in the status panel or the UTC month turns."}
	},
	kernel.SourceFreezeCard: func(f BriefFacts) brief.Text {
		return brief.Text{Title: kernel.FreezeCardTitle(f.Name),
			Why: "Every model call of the class is refused until the provider's limit resets, so its cards wait."}
	},
	kernel.SourcePlatformDeaths: func(BriefFacts) brief.Text {
		return brief.Text{Title: "The platform keeps ending the factory's work. Check the nodes.",
			Why: "A fix of the nodes needs their admin key, which no agent holds, so only a human can make it."}
	},
	kernel.SourceProviderOutage: func(BriefFacts) brief.Text {
		return brief.Text{Title: "The model provider refuses the project agent's calls. Check the provider.",
			Why: "While the provider refuses its calls, no stopped card of the project is judged, so the asks that wait on it come to you through this card alone."}
	},
	// Name is the gate's project, Of the question that answered yes
	kernel.SourceReadGate: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "The gate of " + f.Name + " may " + f.Of + ". Find the grant and remove it.",
			Why: "A gate reads its own project's namespaces alone, so a right beyond them is a grant nobody made on purpose."}
	},
	kernel.SourceAnswerRepair: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Fix the " + f.Name + " step's answers, then close this card",
			Why: "No rung of the step's answer ladder gave an answer of its shape, so the step goes on without one."}
	},
	kernel.SourceConfig: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Fix the rejected configuration in " + f.Name + " and push",
			Why: "The factory refused the newest configuration, so the version before it stays in force."}
	},
	kernel.SourceProductionHeld: func(f BriefFacts) brief.Text {
		return brief.Text{Title: "Deploys of " + f.Name + " to production wait for an open plan. How should they go on?",
			Why: "While a plan is open on main, no merge goes to production, so a half-built feature never goes live."}
	},
	kernel.SourceRoutine: func(f BriefFacts) brief.Text {
		return brief.Text{Title: f.Name,
			Why: cmp.Or(f.Why, "The routine "+f.Of+" files this card on its schedule."),
			Summary: "The agent works the routine's brief and opens one pull request. " +
				"The card's checks and its review judge the work before it merges."}
	},
	kernel.SourceAdapt: func(f BriefFacts) brief.Text {
		return brief.Text{Title: f.Name,
			Why: cmp.Or(f.Why, "The routine "+f.Of+" tried the move alone, and its checks failed."),
			Summary: "The branch holds the move. A session changes the code until the checks pass, and a push that changes a pin file is refused. " +
				"A card that stays red closes, and main keeps the old version."}
	},
	kernel.SourceBump: func(f BriefFacts) brief.Text {
		return brief.Text{Title: f.Name,
			Why: cmp.Or(f.Why, "The routine "+f.Of+" files this card on its schedule."),
			Summary: "The factory's update moved units in this card's pull request. Its checks and review judge it, and no agent works on it. " +
				"When a check still fails after one re-run, the factory closes the pull request."}
	},
}

// checksOf names the checks names lists, "check X" or "checks X, Y".
func checksOf(names string) string {
	if strings.Contains(names, ", ") {
		return "checks " + names
	}
	return "check " + names
}

// FollowMarker starts the ask of a failure card, which a standing question
// finds.
const FollowMarker = "The follow move of "

// planRevert is the brief of a plan's revert, its pull request's card or
// the agent card of one whose plain git revert conflicts.
func planRevert(f BriefFacts) brief.Text {
	// the plan's name is text an agent wrote, and the title reaches Forgejo
	return brief.Text{Title: "Revert plan " + sanitize.Outbound(f.Name, nil) + " from main",
		Why: "The plan's merges left main broken, so its cards come off main together.",
		Summary: "It reverts the plan's merge commits from main, newest first, and changes nothing else. " +
			"The project's checks run on the revert before it merges."}
}
