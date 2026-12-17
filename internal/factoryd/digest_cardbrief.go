package factoryd

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// continuesLine is the line a card that continues another opens its text
// with.
var continuesLine = regexp.MustCompile(`^Continues #\d+\.(?:\n\n|$)`)

// ContinuesBody is the full text of a card that continues card old, a
// successor, a retry, a hand-over or a restarted plan: "Continues #N."
// first, then old's own text without the line it opened with when it
// continued another card. A card with no issue, factoryd's own human card
// before its face, gives its text alone.
func ContinuesBody(old kernel.Task) string {
	_, body, _ := strings.Cut(old.Objective, "\n\n")
	body = continuesLine.ReplaceAllString(body, "")
	if old.IssueNumber == 0 {
		return body
	}
	return alerts.IssueObjective(fmt.Sprintf("Continues #%d.", old.IssueNumber), body)
}

// refuseBrief answers a writer's call the door refused: a 400 whose
// HeaderDecision tells the gateway it is the door's, with the lines.
func refuseBrief(w http.ResponseWriter, no *brief.Refusal) {
	w.Header().Set(gateway.HeaderDecision, gateway.RefusedBrief)
	http.Error(w, no.Error(), http.StatusBadRequest)
}

// WithBriefDocs is ctx for a writer's filing on repository, whose
// document links the door checks against the document repository tree
// names for it.
func WithBriefDocs(ctx context.Context, tree policy.Tree, repository string) (context.Context, error) {
	docs, err := DocsOf(tree, repository)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, briefDocsKey{}, docs), nil
}
