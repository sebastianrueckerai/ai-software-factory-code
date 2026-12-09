package factoryd

import (
	"flag"
	"os"
	"testing"
	"time"
)

// The package's tests run past the go tool's default ten-minute alarm in one binary. This holds
// the alarm at the suite bound the repository's make test passes, and never lowers a longer one
// a caller asked for.
func TestMain(m *testing.M) {
	flag.Parse()
	if d, err := time.ParseDuration(flag.Lookup("test.timeout").Value.String()); err == nil && d < 30*time.Minute {
		flag.Set("test.timeout", "30m0s")
	}
	os.Exit(m.Run())
}
