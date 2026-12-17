package factoryd

import (
	"time"
)

// IntakeRow is a repository's intake switch row: its closed flag, who
// set it and when, for the board's switch line.
type IntakeRow struct {
	Closed bool
	By     string
	At     time.Time
}
