package factoryd

import (
	"context"
	"net/http"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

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
