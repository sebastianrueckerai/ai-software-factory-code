package forge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/procgroup"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// GitHub is GitHub as the exports reach it: API its REST API, Git the base
// of its repositories' git URLs, Forgejo the base of the projects' git URLs
// inside the cluster. Each call takes its token; none is kept.
type GitHub struct {
	API, Git, Forgejo string
	HTTP              *http.Client
}

// GitHubError is GitHub's refusal of an API call.
type GitHubError struct {
	Status  int
	Message string
}

func (e *GitHubError) Error() string {
	return fmt.Sprintf("GitHub answered %d %s", e.Status, e.Message)
}

func (g *GitHub) call(ctx context.Context, token, method, path string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(MustJSON(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, g.API+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	client := cmp.Or(g.HTTP, &http.Client{Timeout: 30 * time.Second})
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		e := &GitHubError{Status: res.StatusCode}
		json.Unmarshal(b, e) // #nosec G104 -- an answer without a message keeps its status
		return e
	}
	return json.Unmarshal(b, out)
}

// githubRepo is a GitHub repository as the exports read it: its default
// branch and its size in KiB.
type githubRepo struct {
	DefaultBranch string `json:"default_branch"`
	KiB           int64  `json:"size"`
}

// repo reads remote with token.
func (g *GitHub) Repo(ctx context.Context, token, remote string) (githubRepo, error) {
	var repo githubRepo
	err := g.call(ctx, token, http.MethodGet, "/repos/"+remote, nil, &repo)
	return repo, err
}

// OpenPull opens a pull request of branch head into base of remote.
func (g *GitHub) OpenPull(ctx context.Context, token, remote, head, base, title, body string) (int64, string, error) {
	var pr struct {
		Number int64  `json:"number"`
		URL    string `json:"html_url"`
	}
	err := g.call(ctx, token, http.MethodPost, "/repos/"+remote+"/pulls",
		map[string]string{"title": title, "head": head, "base": base, "body": body}, &pr)
	return pr.Number, pr.URL, err
}

// PullState is remote's pull request n as a card shows it: open, merged
// or closed.
func (g *GitHub) PullState(ctx context.Context, token, remote string, n int64) (string, error) {
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if err := g.call(ctx, token, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", remote, n), nil, &pr); err != nil {
		return "", err
	}
	if pr.Merged {
		return "merged", nil
	}
	return pr.State, nil
}

// gitConfig bounds every git call: a transfer under 1000 bytes a second
// for a minute fails, and packing keeps to one thread and small windows,
// as factoryd's memory limit holds git too.
var gitConfig = []string{"http.lowSpeedLimit=1000", "http.lowSpeedTime=60", "pack.threads=1", "pack.windowMemory=32m",
	"core.packedGitLimit=64m", "core.packedGitWindowSize=32m", "grep.threads=1", "core.deltaBaseCacheLimit=32m"}

// git runs git in dir with gitConfig and login, the basic login of the
// call's one remote, as an http.extraHeader, all from the environment, so
// no argument or error holds the token, and with none of factoryd's own
// environment. At its deadline, at most 2 minutes, its whole process group
// is killed: git's remote helper holds the output pipe.
func Git(ctx context.Context, dir, login string, args ...string) (string, error) {
	return gitEnv(ctx, dir, login, nil, args...)
}

// gitEnv is git under extra environment entries — the push rules' index
// file, a commit identity — which reach the process as its environment,
// never an argument or an error.
func gitEnv(ctx context.Context, dir, login string, env []string, args ...string) (string, error) {
	return GitRun(ctx, dir, login, env, GitLimits{}, args...)
}

// GitLimits bounds a git call that reads bytes the sandbox shipped: stdin
// is what the command reads, MaxOut the output factoryd accepts (a call
// that prints more fails, so no caller reads a cut-off listing), and
// AddressSpace the bytes of address space git may map, enforced by prlimit,
// so an object that inflates past it dies in git, not in factoryd's
// container.
type GitLimits struct {
	Stdin        io.Reader
	MaxOut       int
	AddressSpace int64
}

// cappedGit is the process's one slot for a git call under an
// address-space cap: two such children would pass the memory the caps
// assume (wipGitMemory).
var cappedGit = make(chan struct{}, 1)

// ErrGitOutput marks a call whose output passed its cap.
var ErrGitOutput = errors.New("git output over its cap")

// outCap collects output up to max (all of it when max is 0); past it,
// the output is dropped and stop is called.
type outCap struct {
	buf  bytes.Buffer
	max  int
	over bool
	stop func()
}

func (w *outCap) Write(p []byte) (int, error) {
	if w.max > 0 && w.buf.Len()+len(p) > w.max {
		if !w.over {
			w.over = true
			w.stop()
		}
		return len(p), nil
	}
	return w.buf.Write(p)
}

func (w *outCap) String() string { return w.buf.String() }

// gitTimeout is the longest one git call runs: at its end its whole process
// group is killed. A var, so a test shortens it.
var gitTimeout = 2 * time.Minute

// GitRun is gitEnv under limits, for the commands that read the sandbox's bytes.
func GitRun(ctx context.Context, dir, login string, env []string, lim GitLimits, args ...string) (string, error) {
	// the wait for the slot is bounded by the caller's context; the call's own
	// timeout starts once the slot is taken
	if lim.AddressSpace > 0 {
		select {
		case cappedGit <- struct{}{}:
			defer func() { <-cappedGit }()
		case <-ctx.Done():
			return "", fmt.Errorf("git %s: waiting for a capped git slot: %w", args[0], ctx.Err())
		}
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	argv := append([]string{"git"}, args...)
	if lim.AddressSpace > 0 {
		argv = append([]string{"prlimit", "--as=" + strconv.FormatInt(lim.AddressSpace, 10), "--"}, argv...)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- no shell; the arguments are refs, SHAs and URLs factoryd builds from checked names
	cmd.Dir = dir
	cmd.Stdin = lim.Stdin
	config := gitConfig
	if login != "" {
		config = append(slices.Clip(config), "http.extraHeader=Authorization: Basic "+login)
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(config))}
	for i, c := range config {
		key, value, _ := strings.Cut(c, "=")
		cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, value))
	}
	cmd.Env = append(cmd.Env, env...)
	procgroup.Own(cmd)
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 5 * time.Second
	out := &outCap{max: lim.MaxOut, stop: cancel}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	if out.over {
		return "", fmt.Errorf("git %s: %w (%d bytes)", args[0], ErrGitOutput, lim.MaxOut)
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, textutil.Truncate(strings.ReplaceAll(strings.TrimSpace(out.String()), "\n", "; "), 400))
	}
	return strings.TrimSpace(out.String()), nil
}

func BasicLogin(user, token string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
}

// BareRepo is an empty bare repository in a new temporary directory, which
// the caller removes.
func BareRepo(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "github-")
	if err != nil {
		return "", err
	}
	_, err = Git(ctx, dir, "", "init", "-q", "--bare")
	return dir, err
}
