package factoryd

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// ReleaseAnswer is what GET /projects/{name}/release tells a promote job.
type ReleaseAnswer struct {
	Held   bool   `json:"held"`
	Reason string `json:"reason,omitempty"`
}

// ReleaseReader is the store ProjectReleaseHandler reads and records on.
type ReleaseReader interface {
	OpenGroups(ctx context.Context) (map[string][]gateresults.Group, error)
	Release(ctx context.Context, repository string) (Release, error)
	RecordReleaseAsk(ctx context.Context, repository, commit string, held bool, at time.Time) error
}

var releaseCommitRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// ProjectReader finds a project row.
type ProjectReader interface {
	Project(ctx context.Context, name string) (kernel.Project, bool, error)
}

// ProjectReleaseHandler serves GET /projects/{name}/release?commit=: the
// bearer is the token of a live run of the project's main (401 otherwise, an
// unknown project too). The answer is AskRelease's.
func ProjectReleaseHandler(projects ProjectReader, logins SecretData, store ReleaseReader, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, commit := r.PathValue("name"), r.URL.Query().Get("commit")
		p, ok, err := projects.Project(r.Context(), name)
		status := http.StatusInternalServerError
		if err == nil && ok {
			_, ok, err = ReadRunLogin(r.Context(), logins, name, BearerOf(r))
			status = http.StatusBadGateway
		}
		if err != nil {
			log.Printf("project %q release: %v", name, err) // #nosec G706 -- %q escapes every control character
			http.Error(w, "cannot read the project", status)
			return
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !releaseCommitRe.MatchString(commit) {
			http.Error(w, "commit must be the run's commit sha", http.StatusBadRequest)
			return
		}
		answer, err := AskRelease(r.Context(), store, p.Repository, commit, now())
		if err != nil {
			log.Printf("project %q release: %v", name, err) // #nosec G706 -- %q escapes every control character
			http.Error(w, "cannot read the hold", http.StatusInternalServerError)
			return
		}
		body, _ := json.Marshal(answer)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(body) // #nosec G104 -- best-effort response write
	})
}

// AskRelease says whether production of repository is held for commit: while a
// plan's group is open on it, unless an approver released this commit with
// Deploy now. The ask is recorded; a failed record never fails the answer.
func AskRelease(ctx context.Context, store ReleaseReader, repository, commit string, now time.Time) (ReleaseAnswer, error) {
	all, err := store.OpenGroups(ctx)
	if err != nil {
		return ReleaseAnswer{}, err
	}
	var answer ReleaseAnswer
	if groups := all[repository]; len(groups) > 0 {
		rel, err := store.Release(ctx, repository)
		if err != nil {
			return ReleaseAnswer{}, err
		}
		if commit != rel.DeployNow {
			answer = ReleaseAnswer{Held: true, Reason: HoldReason(groups)}
		}
	}
	if err := store.RecordReleaseAsk(context.WithoutCancel(ctx), repository, commit, answer.Held, now); err != nil {
		log.Printf("%s: record the release ask: %v", repository, err)
	}
	return answer, nil
}
