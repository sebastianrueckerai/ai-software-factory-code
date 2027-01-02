package forgetest

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/cgi" // #nosec G504 -- a test fake serving git http-backend; the httpoxy fault was fixed in Go 1.6.3
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// store holds the bare git repositories of a fake, one per "owner/name".
type store struct {
	date string // GIT_COMMITTER_DATE of the next commits, when set
	root string
	env  []string
}

func newStore(t testing.TB) *store {
	root := t.TempDir()
	return &store{root: root, env: append(os.Environ(), "HOME="+root, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=forgetest", "GIT_AUTHOR_EMAIL=forgetest@example.com",
		"GIT_COMMITTER_NAME=forgetest", "GIT_COMMITTER_EMAIL=forgetest@example.com")}
}

func (s *store) dir(full string) string {
	return filepath.Join(s.root, filepath.FromSlash(full)+".git")
}

// run runs git in dir with the extra environment, and answers its
// trimmed output.
func (s *store) run(dir string, env []string, stdin []byte, args ...string) (string, error) {
	cmd := exec.Command("git", args...) // #nosec G204 G702 -- a test fake; the arguments are refs and paths of its own repositories
	cmd.Dir, cmd.Env = dir, append(slices.Clone(s.env), env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return strings.TrimSpace(out.String()), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, errb.String())
	}
	return strings.TrimSpace(out.String()), nil
}

// git runs git in the repository full.
func (s *store) git(full string, args ...string) (string, error) {
	return s.run(s.dir(full), nil, nil, args...)
}

func (s *store) init(full, branch string) error {
	if err := os.MkdirAll(s.dir(full), 0o750); err != nil {
		return err
	}
	if _, err := s.git(full, "init", "-q", "--bare", "--initial-branch="+branch); err != nil {
		return err
	}
	_, err := s.git(full, "config", "http.receivepack", "true")
	return err
}

// copy makes to a copy of from's branches.
func (s *store) copy(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(s.dir(to)), 0o750); err != nil {
		return err
	}
	if _, err := s.run(s.root, nil, nil, "clone", "-q", "--bare", s.dir(from), s.dir(to)); err != nil {
		return err
	}
	_, err := s.git(to, "config", "http.receivepack", "true")
	return err
}

// rev is the commit ref names, "" when there is none.
func (s *store) rev(full, ref string) string {
	if ref == "" {
		return ""
	}
	out, err := s.git(full, "rev-parse", "-q", "--verify", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// treeRev is the tree ref names, a commit's or a tree's own sha, "" when
// there is none.
func (s *store) treeRev(full, ref string) string {
	if ref == "" {
		return ""
	}
	out, err := s.git(full, "rev-parse", "-q", "--verify", ref+"^{tree}")
	if err != nil {
		return ""
	}
	return out
}

// branch is the head of the branch, "" when there is none.
func (s *store) branch(full, name string) string { return s.rev(full, "refs/heads/"+name) }

func (s *store) branches(full string) []string {
	out, _ := s.git(full, "for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads/")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func (s *store) setRef(full, ref, sha string) error {
	_, err := s.git(full, "update-ref", ref, sha)
	return err
}

func (s *store) deleteRef(full, ref string) error {
	_, err := s.git(full, "update-ref", "-d", ref)
	return err
}

// fetch copies the commit sha of src into dst under ref.
func (s *store) fetch(dst, src, sha, ref string) error {
	if s.rev(dst, sha) == "" {
		if _, err := s.git(dst, "fetch", "-q", s.dir(src), sha); err != nil {
			return err
		}
	}
	return s.setRef(dst, ref, sha)
}

// list is rev-list's answer of args.
func (s *store) list(full string, args ...string) []string {
	out, err := s.git(full, append([]string{"rev-list"}, args...)...)
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// commit is one commit as the API reads it.
type commit struct {
	SHA, Tree                             string
	Parents                               []string
	Author, AuthorEmail, AuthorDate       string
	Committer, CommitterEmail, CommitDate string
	Message                               string
}

func (s *store) commit(full, sha string) (commit, error) {
	out, err := s.git(full, "show", "-s", "--format=%H%x00%T%x00%P%x00%an%x00%ae%x00%aI%x00%cn%x00%ce%x00%cI%x00%B", sha)
	if err != nil {
		return commit{}, err
	}
	p := strings.SplitN(out, "\x00", 10)
	return commit{SHA: p[0], Tree: p[1], Parents: strings.Fields(p[2]), Author: p[3], AuthorEmail: p[4], AuthorDate: p[5],
		Committer: p[6], CommitterEmail: p[7], CommitDate: p[8], Message: p[9] + "\n"}, nil
}

// changed are the paths sha changes against its first parent.
func (s *store) changed(full, sha string) []string {
	out, _ := s.git(full, "diff-tree", "-r", "--root", "--no-commit-id", "--name-only", "--diff-merges=first-parent", sha)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func (s *store) read(full, ref, path string) ([]byte, string, bool) {
	sha, err := s.git(full, "rev-parse", "-q", "--verify", ref+":"+path)
	if err != nil {
		return nil, "", false
	}
	if t, _ := s.git(full, "cat-file", "-t", sha); t != "blob" {
		return nil, sha, false
	}
	cmd := exec.Command("git", "cat-file", "blob", sha) // #nosec G204 G702 -- a test fake reading its own object
	cmd.Dir, cmd.Env = s.dir(full), s.env
	b, err := cmd.Output()
	return b, sha, err == nil
}

// archive is the gzipped tar of the tree at ref, every path under the
// repository's name as Forgejo's archive has it.
func (s *store) archive(full, ref string) ([]byte, bool) {
	sha := s.rev(full, ref)
	if sha == "" {
		return nil, false
	}
	cmd := exec.Command("git", "archive", "--format=tar.gz", "--prefix="+filepath.Base(full)+"/", sha) // #nosec G204 G702 -- a test fake reading its own repository
	cmd.Dir, cmd.Env = s.dir(full), s.env
	b, err := cmd.Output()
	return b, err == nil
}

// entry is one entry of a git tree.
type entry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

func (s *store) tree(full, ref, dir string, recursive bool) ([]entry, bool) {
	args := []string{"ls-tree", "-z"}
	if recursive {
		args = append(args, "-r", "-t")
	}
	spec := ref
	if dir != "" {
		spec = ref + ":" + dir
	}
	out, err := s.git(full, append(args, spec)...)
	if err != nil {
		return nil, false
	}
	var es []entry
	for _, line := range strings.Split(out, "\x00") {
		meta, path, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		es = append(es, entry{Path: path, Mode: f[0], Type: f[1], SHA: f[2]})
	}
	return es, true
}

// change is one file a commit writes; a nil Content deletes the file. Mode
// is the git mode, 100644 when empty.
type change struct {
	Path    string
	Content []byte
	Mode    string
}

// write commits changes on top of parent ("" for a first commit) and
// answers the new commit; it moves no ref.
func (s *store) write(full, parent string, changes []change, message, author, email string) (string, error) {
	index := filepath.Join(s.root, fmt.Sprintf("index-%d", os.Getpid()))
	env := []string{"GIT_INDEX_FILE=" + index}
	if author != "" {
		env = append(env, "GIT_AUTHOR_NAME="+author, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+author, "GIT_COMMITTER_EMAIL="+email)
	}
	if s.date != "" {
		env = append(env, "GIT_COMMITTER_DATE="+s.date, "GIT_AUTHOR_DATE="+s.date)
	}
	defer os.Remove(index)
	dir := s.dir(full)
	readTree := []string{"read-tree", "--empty"}
	if parent != "" {
		readTree = []string{"read-tree", parent}
	}
	if _, err := s.run(dir, env, nil, readTree...); err != nil {
		return "", err
	}
	for _, c := range changes {
		if c.Content == nil {
			if _, err := s.run(dir, env, []byte("0 "+strings.Repeat("0", 40)+"\t"+c.Path+"\n"), "update-index", "--index-info"); err != nil {
				return "", err
			}
			continue
		}
		blob, err := s.run(dir, env, c.Content, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		mode := cmpOr(c.Mode, "100644")
		if _, err := s.run(dir, env, nil, "update-index", "--add", "--cacheinfo", mode+","+blob+","+c.Path); err != nil {
			return "", err
		}
	}
	tree, err := s.run(dir, env, nil, "write-tree")
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree, "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return s.run(dir, env, nil, args...)
}

// merge merges head into base in full and answers the merge commit, or
// conflict true when the two do not merge.
func (s *store) merge(full, base, head, message string) (sha string, conflict bool, err error) {
	work, err := os.MkdirTemp(s.root, "merge-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(work)
	if _, err := s.run(s.root, nil, nil, "clone", "-q", "--shared", "--no-checkout", s.dir(full), work); err != nil {
		return "", false, err
	}
	if _, err := s.run(work, nil, nil, "checkout", "-q", "--detach", base); err != nil {
		return "", false, err
	}
	if _, err := s.run(work, nil, nil, "merge", "-q", "--no-ff", "-m", message, head); err != nil {
		return "", true, nil
	}
	sha, err = s.run(work, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", false, err
	}
	if _, err := s.run(work, nil, nil, "push", "-q", s.dir(full), sha+":refs/forgetest/merged"); err != nil {
		return "", false, err
	}
	return sha, false, s.deleteRef(full, "refs/forgetest/merged")
}

// diff is git's patch from base to head.
func (s *store) diff(full, base, head string) string {
	out, _ := s.git(full, "diff", "--find-renames", base, head)
	if out == "" {
		return ""
	}
	return out + "\n"
}

// serve answers git's smart HTTP protocol for the repositories of root.
func (s *store) serve(w http.ResponseWriter, r *http.Request) {
	git, err := exec.LookPath("git")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Dir: s.root,
		Env: append(slices.Clone(s.env), "GIT_PROJECT_ROOT="+s.root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=forgetest")}
	h.ServeHTTP(w, r)
}

// file is one file a pull request changes.
type file struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	Changes          int    `json:"changes"`
}

// files are the files head changes against base, renames found.
func (s *store) files(full, base, head string) []file {
	out, _ := s.git(full, "diff", "-z", "--numstat", "-M", base, head)
	status, _ := s.git(full, "diff", "-z", "--name-status", "-M", base, head)
	kinds := map[string]string{}
	st := strings.Split(status, "\x00")
	for i := 0; i+1 < len(st); i++ {
		code := st[i]
		if strings.HasPrefix(code, "R") || strings.HasPrefix(code, "C") {
			kinds[st[i+2]] = "renamed"
			i += 2
			continue
		}
		kinds[st[i+1]] = map[string]string{"A": "added", "D": "deleted", "M": "modified"}[code]
		i++
	}
	var fs []file
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		f := strings.SplitN(parts[i], "\t", 3)
		if len(f) < 3 {
			continue
		}
		add, _ := strconv.Atoi(f[0])
		del, _ := strconv.Atoi(f[1])
		x := file{Additions: add, Deletions: del, Changes: add + del}
		if f[2] != "" {
			x.Filename = f[2]
		} else {
			x.PreviousFilename, x.Filename = parts[i+1], parts[i+2]
			i += 2
		}
		x.Status = kinds[x.Filename]
		fs = append(fs, x)
	}
	return fs
}
