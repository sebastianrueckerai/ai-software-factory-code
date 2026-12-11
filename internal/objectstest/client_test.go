package objectstest_test

import (
	"io"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

// A request through OneShotClient leaves no connection open, so a bubble
// that made it ends; a client that keeps the connection alive would leave
// its idle goroutines blocked in the bubble.
func TestOneShotClientLeavesNoIdleConnectionInABubble(t *testing.T) {
	s := objectstest.New(t)
	synctest.Test(t, func(t *testing.T) {
		res, err := s.OneShotClient().Get(s.URL + "/bucket/none")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("status %d, want 403 for a request without a signature", res.StatusCode)
		}
	})
}
