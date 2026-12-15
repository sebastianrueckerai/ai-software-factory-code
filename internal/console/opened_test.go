package console

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// openedOf is the opened card of drawer body: its article.
func openedOf(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var out []*html.Node
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == "article" && hasClass(n, "opened") {
			out = append(out, n)
		}
	}
	if len(out) != 1 {
		t.Fatalf("the drawer holds %d opened cards:\n%s", len(out), body)
	}
	return out[0]
}

// answerPost is an answer's form on the opened card as its send posts
// it: where, the values it opens with (its hidden inputs and its fields'
// defaults), the column it moves the card to, and its button's label.
type answerPost struct {
	Action, To, Label string
	Values            url.Values
}

// answerForm is the form of answer key on drawer body.
func answerForm(t *testing.T, body, key string) answerPost {
	t.Helper()
	o := openedOf(t, body)
	for n := range o.Descendants() {
		if n.Type != html.ElementNode || n.Data != "form" || htmlAttr(n, "data-answer") != key {
			continue
		}
		p := answerPost{Action: htmlAttr(n, "action"), To: htmlAttr(n, "data-to"), Values: url.Values{}}
		for f := range n.Descendants() {
			if f.Type != html.ElementNode {
				continue
			}
			if hasClass(f, "pick") {
				p.Label = nodeText(f)
			}
			name := htmlAttr(f, "name")
			switch {
			case name == "":
			case f.Data == "input" && (htmlAttr(f, "type") == "checkbox" || htmlAttr(f, "type") == "radio"):
				if slices.ContainsFunc(f.Attr, func(a html.Attribute) bool { return a.Key == "checked" }) {
					p.Values.Add(name, htmlAttr(f, "value"))
				}
			case f.Data == "input":
				p.Values.Add(name, htmlAttr(f, "value"))
			case f.Data == "textarea":
				p.Values.Add(name, nodeText(f))
			case f.Data == "select":
				for op := range f.Descendants() {
					if op.Type == html.ElementNode && op.Data == "option" && slices.ContainsFunc(op.Attr, func(a html.Attribute) bool { return a.Key == "selected" }) {
						p.Values.Add(name, htmlAttr(op, "value"))
					}
				}
			}
		}
		return p
	}
	t.Fatalf("the opened card holds no answer %q:\n%s", key, body)
	return answerPost{}
}
