package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// ConfigSource reads the configuration tree: the head commit
// of its branch, and the tree's files at a commit keyed by their path
// relative to the tree's directory, schema/ left out.
type ConfigSource interface {
	// Head is the head commit of the tree's branch.
	Head(ctx context.Context) (string, error)
	// Files is the tree's files at commit, keyed by their path relative
	// to the tree's directory, schema/ left out.
	Files(ctx context.Context, commit string) (map[string][]byte, error)
}

// ConfigTree is the configuration tree in Forgejo: directory Dir of
// Repo's Branch, read with Token, a read-only token that reaches Repo only.
type ConfigTree struct {
	// Forgejo is the Forgejo the tree's repository lives on.
	Forgejo *Forgejo
	// Token reads the tree's repository: a read-only token that reaches
	// Repo only.
	Token string
	// Repo holds the configuration tree in directory Dir.
	Repo kernel.Repo
	// Branch is the branch the loader watches, whose head it loads.
	Branch string
	// Dir is the tree's directory in Repo, the paths Files answers
	// relative to.
	Dir string
}

// call is one GET of Repo's API under path with Token, the read-only
// token that reaches Repo only.
func (c *ConfigTree) call(ctx context.Context, path string) ([]byte, error) {
	return c.Forgejo.TokenCall(c.Token)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/%s", c.Repo.Owner, c.Repo.Name, path), nil, http.StatusOK)
}

// PullRequest reads Repo's pull request number: open, closed or merged.
func (c *ConfigTree) PullRequest(ctx context.Context, number int64) (PullRequestRef, error) {
	return c.Forgejo.As("", c.Token).PullRequestState(ctx, c.Repo.Owner, c.Repo.Name, number)
}

// Holds reports whether Branch's head holds file path of Dir.
func (c *ConfigTree) Holds(ctx context.Context, path string) (bool, error) {
	_, err := c.call(ctx, "contents/"+c.Dir+"/"+path+"?ref="+url.QueryEscape(c.Branch))
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Head is ConfigSource.Head: Branch's head commit.
func (c *ConfigTree) Head(ctx context.Context) (string, error) {
	body, err := c.call(ctx, "branches/"+url.PathEscape(c.Branch))
	if err != nil {
		return "", err
	}
	var res struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Commit.ID == "" {
		return "", fmt.Errorf("forgejo branch %s of %s: no head commit (%v)", c.Branch, c.Repo, err)
	}
	return res.Commit.ID, nil
}

// ErrNoDirectory is a commit without the tree's directory.
var ErrNoDirectory = errors.New("no directory")

// ErrIrregularFile is a symlink or a submodule in the tree's directory.
var ErrIrregularFile = errors.New("the tree holds regular files only")

// Files lists Dir's tree at commit and reads each file below it, schema/
// left out.
func (c *ConfigTree) Files(ctx context.Context, commit string) (map[string][]byte, error) {
	dir, err := c.tree(ctx, commit, false)
	if err != nil {
		return nil, err
	}
	sha := ""
	for _, e := range dir {
		if e.Path == c.Dir && e.Type == "tree" {
			sha = e.SHA
		}
	}
	if sha == "" {
		return nil, fmt.Errorf("commit %s of %s: %w %s/", commit, c.Repo, ErrNoDirectory, c.Dir)
	}
	entries, err := c.tree(ctx, sha, true)
	if err != nil {
		return nil, err
	}
	var blobs []treeEntry
	for _, e := range entries {
		switch {
		case e.Type == "tree" || strings.HasPrefix(e.Path, policy.DirSchema+"/"):
		case e.Type != "blob" || e.Mode != "100644" && e.Mode != "100755":
			return nil, fmt.Errorf("%s: %w", e.Path, ErrIrregularFile)
		default:
			blobs = append(blobs, e)
		}
	}
	files := map[string][]byte{}
	for _, e := range blobs {
		b, err := c.File(ctx, commit, e.Path)
		if err != nil {
			return nil, err
		}
		files[e.Path] = b
	}
	return files, nil
}

// File reads name, relative to Dir, at commit.
func (c *ConfigTree) File(ctx context.Context, commit, name string) ([]byte, error) {
	return c.RepoFile(ctx, commit, c.Dir+"/"+name)
}

// RepoFile reads path of Repo, from its root, at commit.
func (c *ConfigTree) RepoFile(ctx context.Context, commit, path string) ([]byte, error) {
	var segs []string
	for _, seg := range strings.Split(path, "/") {
		segs = append(segs, url.PathEscape(seg))
	}
	return c.call(ctx, "raw/"+strings.Join(segs, "/")+"?ref="+url.QueryEscape(commit))
}

// treeEntry is one entry of a Forgejo git tree answer: its path, its
// type (blob or tree), its mode and its sha.
type treeEntry struct {
	// Path is the entry's path in the tree.
	Path string `json:"path"`
	// Type is blob or tree.
	Type string `json:"type"`
	// Mode is the entry's git mode, 100644 or 100755 of a regular file.
	Mode string `json:"mode"`
	// SHA is the entry's object id, a subtree's or a blob's.
	SHA string `json:"sha"`
}

// tree is one page of up to 1000 entries of tree sha; a bigger tree is an
// error, the configuration is a handful of files.
func (c *ConfigTree) tree(ctx context.Context, sha string, recursive bool) ([]treeEntry, error) {
	q := url.Values{"per_page": {"1000"}, "recursive": {fmt.Sprint(recursive)}}
	body, err := c.call(ctx, "git/trees/"+url.PathEscape(sha)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var res struct {
		TotalCount int         `json:"total_count"`
		Truncated  bool        `json:"truncated"`
		Tree       []treeEntry `json:"tree"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo tree %s of %s: %w", sha, c.Repo, err)
	}
	if res.Truncated || res.TotalCount > len(res.Tree) {
		return nil, fmt.Errorf("forgejo tree %s of %s: %d entries, more than one page", sha, c.Repo, res.TotalCount)
	}
	return res.Tree, nil
}
