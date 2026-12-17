package factoryd

import (
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// Hold is what holds a project's production now: the groups open on main,
// since the clock's start. DeployNow is the commit an approver's Deploy
// now released, DeployAt its press, zero when no window stands.
type Hold struct {
	Since     time.Time
	Groups    []gateresults.Group
	DeployNow string
	DeployAt  time.Time
}

func (h Hold) Held() bool { return len(h.Groups) > 0 }

// HoldReason names the plans that hold production.
func HoldReason(groups []gateresults.Group) string {
	if len(groups) == 1 {
		return PlanWords(groups[0].Name, groups[0].Issue) + " is open on main"
	}
	plans := make([]string, len(groups))
	for i, g := range groups {
		plans[i] = strings.TrimPrefix(PlanWords(g.Name, g.Issue), "plan ")
	}
	return "plans " + textutil.AndList(plans) + " are open on main"
}
