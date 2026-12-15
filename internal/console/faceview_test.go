package console

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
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
