package facefixtures_test

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var digits = regexp.MustCompile(`\d+`)

// Over every gallery fixture that holds an ask, the factory's words show no machine
// artefact. That covers the comment that asks, the comment each answer posts, and every
// refusal Act's table gives, for a human and for an agent.
func TestTheFactorysWordsOnAnAskShowNoMachineArtefact(t *testing.T) {
	seen := map[string]bool{}
	check := func(where, text string, faultsOf func(string) []string) {
		key := digits.ReplaceAllString(text, "N")
		if text == "" || seen[key] {
			return
		}
		seen[key] = true
		if faults := faultsOf(text); len(faults) > 0 {
			t.Errorf("%s: %q\n\t%s", where, text, strings.Join(faults, " "))
		}
	}
	for _, fx := range facefixtures.All() {
		if fx.Case == nil {
			continue
		}
		c, where := *fx.Case, fx.Group+"/"+fx.Kind
		face := factoryd.FaceKeys(factoryd.FaceOf(c, factoryd.Facts{CaseFacts: fx.Facts, Card: fx.Task, Case: c}))
		check(where+", the ask's comment", factoryd.IssueAsk(face)+"\n\n"+factoryd.TripNext(c), facefixtures.HumanFaults)
		card := "#" + strconv.FormatInt(fx.Task.IssueNumber, 10)
		for _, a := range factoryd.Actions {
			check(where+", the comment of "+a.Name, factoryd.AnswerComment(fx.Task, "sebastian", factoryd.Resolution{Action: a.Name}), facefixtures.HumanFaults)
			for rung := range 4 {
				in := factoryd.ActInput{TaskID: fx.Task.ID, CaseID: c.ID, By: "sebastian", Via: kernel.ViaChat, Rung: rung, Res: factoryd.Resolution{Action: a.Name}}
				refusal, faultsOf := factoryd.ActRefusal(fx.Facts, in, card), facefixtures.TextFaults
				if rung == 3 {
					if factoryd.LabelOf(a.Name) == "" {
						continue // an answer with no label has no button
					}
					in.Via = kernel.ViaButton
					refusal, faultsOf = factoryd.ForHuman(factoryd.ActRefusal(fx.Facts, in, card)), facefixtures.HumanFaults
				}
				check(where+", the refusal of "+a.Name+" by "+in.Via+" at rung "+strconv.Itoa(rung), refusal, faultsOf)
			}
		}
	}
}
