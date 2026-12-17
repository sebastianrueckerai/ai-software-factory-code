package factoryd

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// Release is the stored state of a project's production hold, its row of
// releases.
type Release struct {
	Repository string
	// AsksAt is when the project's CI last asked /release (zero: never);
	// HeldSince the hold's clock (zero: not held); AskedAt the hold's last
	// ask.
	AsksAt, HeldSince, AskedAt time.Time
	// ToldHeld is the newest commit a promote job was told held; DeployNow
	// the commit an approver's Deploy now released.
	ToldHeld, DeployNow string
}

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

// fixSources are the sources of the cards that fix production: one merged
// while held asks a person at once.
var fixSources = []string{kernel.SourceAlert, kernel.SourceMainFix, kernel.SourceChainRepair}

const releaseColumns = `repository, asks_at, held_since, asked_at, told_held, deploy_now`

func scanRelease(scan func(dest ...any) error) (Release, error) {
	var r Release
	var asks, held, asked sql.NullTime
	err := scan(&r.Repository, &asks, &held, &asked, &r.ToldHeld, &r.DeployNow)
	r.AsksAt, r.HeldSince, r.AskedAt = asks.Time, held.Time, asked.Time
	return r, err
}

// heldAsRead is the releases write's guard: the row still holds the hold
// its fact ($2) ends, or no clock yet; a write with no fact is unguarded.
const heldAsRead = `($2::timestamptz IS NULL OR releases.held_since IS NULL OR releases.held_since = $2::timestamptz)`

// ErrHoldMoved refuses a release whose hold changed after it was read:
// another pass or press ended or restarted it. Read the hold again.
var ErrHoldMoved = errors.New("the production hold changed since it was read; read it again")
