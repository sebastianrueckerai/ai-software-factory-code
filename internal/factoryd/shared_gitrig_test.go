package factoryd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// gitRig is a Forgejo and a GitHub of bare repositories under root,
// demo-app/demo-app with the bot's fork factory-agent/demo-app and
// acme/app, all with main at base, and a work tree that commits.
type gitRig struct {
	t                                 *testing.T
	root, work, forgejo, fork, github string
	base                              string
}

func newGitRig(t *testing.T) *gitRig {
	g := &gitRig{t: t, root: t.TempDir()}
	g.work, g.forgejo, g.fork, g.github = g.root+"/work", g.root+"/forgejo/demo-app/demo-app.git",
		g.root+"/forgejo/factory-agent/demo-app.git", g.root+"/github/acme/app.git"
	for _, dir := range []string{g.forgejo, g.fork, g.github} {
		g.git(g.root, "init", "-q", "--bare", "-b", "main", dir)
	}
	g.git(g.root, "init", "-q", "-b", "main", g.work)
	g.base = g.commit("base", "README", "hello")
	for _, dir := range []string{g.forgejo, g.fork, g.github} {
		g.git(g.work, "push", "-q", dir, "main")
	}
	return g
}

func (g *gitRig) git(dir string, args ...string) string {
	g.t.Helper()
	out, err := git(context.Background(), dir, "", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

// commit commits file with text in the work tree and answers its SHA.
func (g *gitRig) commit(msg, file, text string) string {
	g.t.Helper()
	path := filepath.Join(g.work, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		g.t.Fatal(err)
	}
	g.git(g.work, "add", file)
	g.git(g.work, "commit", "-q", "-m", msg)
	return g.git(g.work, "rev-parse", "HEAD")
}
