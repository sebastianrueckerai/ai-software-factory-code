package console

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// nodeText is the text n shows.
func nodeText(n *html.Node) string {
	var b strings.Builder
	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func hasClass(n *html.Node, name string) bool {
	return slices.Contains(strings.Fields(htmlAttr(n, "class")), name)
}

// within says whether n sits inside an element that match holds for,
// short of stop.
func within(n, stop *html.Node, match func(*html.Node) bool) bool {
	for p := n.Parent; p != nil && p != stop; p = p.Parent {
		if p.Type == html.ElementNode && match(p) {
			return true
		}
	}
	return false
}

// smallCard is the board's small card of card id on the code project.
func smallCard(t *testing.T, r *rig, ck *http.Cookie, id string) string {
	t.Helper()
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
	return faceOf(t, body, id)
}

// A card in review whose gate's runner pod waits for a node says so on its
// small card in the words of a session's wait, as a session's queued card
// does.
func TestAnInReviewCardWhoseGatePodWaitsForANodeShowsThatWait(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	const line = "waits until the factory has room"
	for _, status := range []string{"queued", "in-review"} {
		r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-w", Kind: "agent", Status: status, Gate: gateresults.GateCriteria, Repository: "sf/code", IssueNumber: 38,
			Objective: "Build the board", PRNumber: 9, CreatedAt: time.Now()}})
		if _, err := r.pg.DB().Exec(`UPDATE tasks SET queue_reason = $2, queue_factory = true WHERE id = $1`, "t-w", line); err != nil {
			t.Fatal(err)
		}
		want := `<span class="it waits">` + line + `</span>`
		if face := smallCard(t, r, ck, "t-w"); !strings.Contains(face, want) {
			t.Errorf("the %s card's face lacks %s:\n%s", status, want, face)
		}
	}
}
