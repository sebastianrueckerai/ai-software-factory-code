package cases

import (
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// FirstLineCut is the first line of s, cut to fit a digest line: for a text
// already scrubbed.
func FirstLineCut(s string) string { return textutil.Truncate(textutil.FirstLine(s), 120) }

// MinText says d in whole minutes, as the readout counts them: "14 min".
func MinText(d time.Duration) string {
	return fmt.Sprintf("%d min", int(d.Round(time.Minute)/time.Minute))
}
