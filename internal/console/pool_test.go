package console

import (
	"time"
)

// noDraws is the pool's words of a project with no draws this month under
// the default pool.
const noDraws = "0 of 30 sessions, 0 h of 30 h agent time and 0.00 of 60.00 EUR drawn this UTC month"

// defaultPoolRead is the settings and policy reads' pool line over the
// fixtures' loaded policy for a project with no draws: the identity and
// this UTC month with the default pool's three parts.
func defaultPoolRead() string {
	return "Pool (policy version 4 (commit c9d98bb), " + time.Now().UTC().Format("2006-01") + " UTC): " + noDraws
}
