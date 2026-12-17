package factoryd

import (
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// HoldReason names the plans that hold production.
func HoldReason(groups []gateresults.Group) string {
	if len(groups) == 1 {
		return cardfaces.PlanWords(groups[0].Name, groups[0].Issue) + " is open on main"
	}
	plans := make([]string, len(groups))
	for i, g := range groups {
		plans[i] = strings.TrimPrefix(cardfaces.PlanWords(g.Name, g.Issue), "plan ")
	}
	return "plans " + textutil.AndList(plans) + " are open on main"
}
