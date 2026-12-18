package factoryd

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// CursorOf is the cursor of t, the last card of a page.
func CursorOf(t kernel.Task) Cursor { return Cursor{At: arrival(t), ID: t.ID} }

// arrival is when finished card t arrived in its column, as the console
// orders it: its finish stamp, else its filing.
func arrival(t kernel.Task) time.Time {
	if t.FinishedAt != nil {
		return *t.FinishedAt
	}
	return t.CreatedAt
}
