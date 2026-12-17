package factoryd

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/doclinks"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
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

type briefDocsKey struct{}

// botRefs resolves a brief's references in repo as the bot: #N is
// issue or pull request N of repo, and a document link a file of docs,
// the project's document repository, with the heading the renderer gives
// that id. A project with no document repository holds no documents, so
// its links pass. err keeps the first read that failed.
type botRefs struct {
	ctx        context.Context
	f          *forge.Forgejo
	repo, docs kernel.Repo
	err        error
	tree       []string
	facts      brief.TextFacts
	task       string
}

// SeveralAsks asks the label step; a brief with no facts asks none.
func (r *botRefs) SeveralAsks(text string) bool {
	if r.facts == nil {
		return false
	}
	several, err := r.facts.TextFact(r.ctx, r.task, policy.PurposeSeveralAsks, text)
	r.fail(err)
	return several
}

func (r *botRefs) Issue(n int) (string, string, bool) {
	title, state, ok, err := r.f.Issue(r.ctx, r.repo.Owner, r.repo.Name, int64(n))
	r.fail(err)
	return title, state, ok
}

func (r *botRefs) Files(path string) []string {
	if r.docs == (kernel.Repo{}) {
		return []string{path}
	}
	if r.tree == nil {
		entries, err := r.f.TreeEntries(r.ctx, r.docs.Owner, r.docs.Name, "HEAD")
		if err != nil {
			r.fail(fmt.Errorf("the documents of %s: %w", r.docs, err))
			return []string{path}
		}
		r.tree = make([]string, 0, len(entries))
		for _, e := range entries {
			r.tree = append(r.tree, e.Path)
		}
	}
	return doclinks.Resolve(path, r.tree)
}

func (r *botRefs) Heading(file, id string) bool {
	if r.docs == (kernel.Repo{}) {
		return true
	}
	content, _, err := r.f.FileContent(r.ctx, r.docs.Owner, r.docs.Name, "", file)
	if err != nil {
		r.fail(fmt.Errorf("the document %s of %s: %w", file, r.docs, err))
		return true
	}
	return slices.Contains(doclinks.HeadingIDs(string(content)), id)
}

func (r *botRefs) Err() error { return r.err }

func (r *botRefs) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}
