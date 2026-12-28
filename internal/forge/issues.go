package forge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// WorkflowList names repo's workflow files, of .forgejo/workflows and
// the .gitea one Forgejo also honours, at main's head: an empty list is
// a repository whose pushes run nothing.
func (f *Forgejo) WorkflowList(ctx context.Context, repo kernel.Repo) ([]string, error) {
	var out []string
	for _, dir := range []string{".forgejo/workflows", ".gitea/workflows"} {
		body, err := f.projectsCall(ctx, http.MethodGet,
			fmt.Sprintf("/api/v1/repos/%s/contents/%s?ref=%s", repo, dir, kernel.MainBranch), nil, http.StatusOK)
		if errors.Is(err, kernel.ErrNotFound) {
			continue // a repository without the directory
		}
		if err != nil {
			return nil, err
		}
		var entries []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &entries); err != nil {
			return nil, fmt.Errorf("forgejo workflows %s: %w", repo, err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name, ".yml") || strings.HasSuffix(e.Name, ".yaml") {
				out = append(out, dir+"/"+e.Name)
			}
		}
	}
	return out, nil
}

// RepoVisible reports whether the projects token can see repo at all:
// a contents call answers 404 alike for a missing workflows directory
// and a repository the token has no access to, and the two must not
// read alike on the board.
func (f *Forgejo) RepoVisible(ctx context.Context, repo kernel.Repo) (bool, error) {
	_, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String(), nil, http.StatusOK)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	}
	return false, err
}

// EditIssueComment replaces comment id's body.
func (f *Forgejo) EditIssueComment(ctx context.Context, owner, repo string, id int64, body string) error {
	payload, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		return err
	}
	_, err = f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/issues/comments/%d", owner, repo, id), payload, http.StatusOK)
	return err
}

// IssueDependency is an issue another issue depends on: its repository,
// which Forgejo lets differ from the dependent's, its number and its state,
// open or closed.
type IssueDependency struct {
	Repo   kernel.Repo
	Number int64
	State  string
}

// IssueDependencies are the issues issue number of owner/repo depends on
// (Forgejo's blocking dependencies), all pages. A dependency whose answer
// names no repository is of owner/repo.
func (f *Forgejo) IssueDependencies(ctx context.Context, owner, repo string, number int64) ([]IssueDependency, error) {
	deps, err := GetPages[struct {
		Number     int64  `json:"number"`
		State      string `json:"state"`
		Repository struct {
			Owner string `json:"owner"`
			Name  string `json:"name"`
		} `json:"repository"`
	}](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies?", owner, repo, number))
	if err != nil {
		return nil, err
	}
	out := make([]IssueDependency, 0, len(deps))
	for _, d := range deps {
		dep := IssueDependency{Repo: kernel.Repo{Owner: owner, Name: repo}, Number: d.Number, State: d.State}
		if d.Repository.Owner != "" && d.Repository.Name != "" {
			dep.Repo = kernel.Repo{Owner: d.Repository.Owner, Name: d.Repository.Name}
		}
		out = append(out, dep)
	}
	return out, nil
}

// AddIssueDependency makes issue number of repo depend on issue dependency
// of the same repository (swagger issueCreateIssueDependencies).
func (f *Forgejo) AddIssueDependency(ctx context.Context, repo kernel.Repo, number, dependency int64) error {
	payload, err := json.Marshal(map[string]any{"owner": repo.Owner, "repo": repo.Name, "index": dependency})
	if err != nil {
		return err
	}
	_, err = f.Call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies", repo.Owner, repo.Name, number), payload, http.StatusCreated)
	return err
}

// SetIssueDependency makes issue number of repo depend on issue
// dependency, or with remove no longer, as the bot; an issue already as
// asked is left alone, so a retry or a change made in Forgejo fails
// nothing.
func (f *Forgejo) SetIssueDependency(ctx context.Context, repo kernel.Repo, number, dependency int64, remove bool) error {
	have, err := f.IssueDependencies(ctx, repo.Owner, repo.Name, number)
	if err != nil {
		return err
	}
	has := DependsOnIssue(have, repo, dependency)
	switch {
	case has && !remove, !has && remove:
		return nil
	case !remove:
		return f.AddIssueDependency(ctx, repo, number, dependency)
	}
	return f.RemoveIssueDependency(ctx, repo, number, IssueDependency{Repo: repo, Number: dependency})
}

// RemoveIssueDependency drops issue number of repo's dependency dep, named
// by its own repository (swagger issueRemoveIssueDependencies says 200,
// where the add answers 201, so any 2xx).
func (f *Forgejo) RemoveIssueDependency(ctx context.Context, repo kernel.Repo, number int64, dep IssueDependency) error {
	payload, err := json.Marshal(map[string]any{"owner": dep.Repo.Owner, "repo": dep.Repo.Name, "index": dep.Number})
	if err != nil {
		return err
	}
	_, err = f.Call(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies", repo.Owner, repo.Name, number), payload, anySuccess)
	return err
}

// treeBytes bounds the decompressed tree TreeFiles reads: a quarter of factoryd's limit.
const treeBytes = 128 << 20

// TreeFiles is every file of ref's tree in repo, by path, read from the
// repository's archive.
func (f *Forgejo) TreeFiles(ctx context.Context, repo kernel.Repo, ref string) (map[string][]byte, error) {
	body, err := f.doLimit(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/archive/%s.tar.gz", repo.Owner, repo.Name, ref), nil, http.StatusOK, f.callAuth(), 256<<20, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("the archive of %s at %s: %w", repo, ref, err)
	}
	files := map[string][]byte{}
	// The byte past treeBytes is read by a tree too long and never by one
	// within it: a cut at an entry's header reads as the archive's end.
	lr := &io.LimitedReader{R: zr, N: treeBytes + 1}
	tr := tar.NewReader(lr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if lr.N > 0 {
				return files, nil
			}
			err = ErrAnswerTooLong
		}
		if err != nil {
			return nil, fmt.Errorf("the archive of %s at %s, at most %d MiB: %w", repo, ref, treeBytes>>20, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		_, name, _ := strings.Cut(h.Name, "/")
		if files[name], err = io.ReadAll(tr); err != nil { // #nosec G110 -- the archive is the forge's own, its tree capped at treeBytes (128 MiB) by io.LimitedReader
			return nil, fmt.Errorf("the archive of %s at %s, at most %d MiB: %w", repo, ref, treeBytes>>20, err)
		}
	}
}

// DependsOnIssue tells whether deps hold issue number of repo.
func DependsOnIssue(deps []IssueDependency, repo kernel.Repo, number int64) bool {
	return slices.ContainsFunc(deps, func(d IssueDependency) bool { return d.Repo == repo && d.Number == number })
}

type WebhookUser struct {
	UserName string `json:"login"`
}

type WebhookLabel struct {
	Name string `json:"name"`
}

type WebhookIssue struct {
	Index     int64          `json:"number"`
	Title     string         `json:"title"`
	Body      string         `json:"body"`
	Poster    WebhookUser    `json:"user"`
	Labels    []WebhookLabel `json:"labels"`
	CreatedAt time.Time      `json:"created_at"`
	// UpdatedAt is the last change of the issue or pull request, a comment
	// among them.
	UpdatedAt time.Time `json:"updated_at"`
}
