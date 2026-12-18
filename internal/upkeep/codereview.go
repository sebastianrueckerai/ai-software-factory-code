package upkeep

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// The code-review pod: its name, the prefix of its read token's name, and
// the markers around its result.
const (
	codeReviewPodName     = "code-review"
	codeReviewTokenPrefix = "code-review-"
	codeReviewResult      = "code-review: result"
	codeReviewEnd         = "code-review: end"
)

var codeReviewDeadline = 20 * time.Minute

// codeReviewProgram is the code-review pod's program: main with its whole
// history, then the numstat of its first-parent commits, those after
// SINCE_COMMIT when the clone holds it. The result is a gzipped tar in
// base64 between two marker lines: the numstat's raw output (changes).
// The bot's read token reaches git alone.
const codeReviewProgram = `set -euo pipefail
in=` + upstreamSecretDir + `
cd "$(mktemp -d)"
auth=$(printf 'x-access-token:%s' "$(cat "$in/password")" | base64 -w0)
g() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $auth" git "$@"; }
git init -q repo
g -C repo fetch -q --no-tags "$REPO_URL" ` + kernel.MainBranch + `
unset auth
range=FETCH_HEAD
if [ -n "${SINCE_COMMIT:-}" ] && git -C repo cat-file -e "$SINCE_COMMIT^{commit}" 2> /dev/null; then
  range="$SINCE_COMMIT..FETCH_HEAD"
fi
mkdir out
git -C repo log --first-parent -m -M -z --numstat --format='format:%x00commit %H %cI' "$range" > out/changes
echo "` + codeReviewResult + `"
tar -czf - -C out . | base64 -w 76
echo "` + codeReviewEnd + `"
`

// CodeReviewRun is one read of a project's main history: the repository,
// its clone URL, the image the pod runs in and the commit after which the
// history is new, "" for all of it.
type CodeReviewRun struct {
	Repo  kernel.Repo
	URL   string
	Image string
	Since string
}

// CodeReview reads the git history of run's main in a pod with no model and
// returns the raw numstat of the commits after run.Since (see
// codehealth.ParseNumstat). The pod holds a read token of the bot on the
// repository alone, minted for the run, and reaches the in-cluster forge
// alone. A run that fails returns the pod's exit and its last log lines,
// scrubbed.
func (u *UpstreamPod) CodeReview(ctx context.Context, run CodeReviewRun) ([]byte, error) {
	git, err := url.Parse(run.URL)
	if err != nil {
		return nil, err
	}
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return nil, u.scrubbed(err, "")
	}
	var raw []byte
	job := podRun{pod: codeReviewPodName, container: "code-review", image: run.Image, imageEnv: "the project's default image", program: codeReviewProgram, home: updateHome,
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: codeReviewTokenPrefix, scopes: []string{"read:repository"}, repos: []kernel.Repo{run.Repo}},
		egress: forgeOnlyEgressSpec(codeReviewPodName, git.Hostname()),
		env: []any{
			map[string]any{"name": "HOME", "value": updateHome},
			map[string]any{"name": "REPO_URL", "value": run.URL},
			map[string]any{"name": "SINCE_COMMIT", "value": run.Since},
		},
		deadline: codeReviewDeadline}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase != "Succeeded" {
			return fmt.Errorf("the code-review pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
				strings.Join(factoryd.LastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, codeReviewPodName))
		}
		_, rest, ok := strings.Cut(log, codeReviewResult+"\n")
		body, _, done := strings.Cut(rest, codeReviewEnd+"\n")
		if !ok || !done {
			return errors.New("the code-review pod's log holds no result between its marker lines")
		}
		raw, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
		return err
	})
	if err = u.scrubbed(err, token); err != nil {
		return nil, err
	}
	changes, err := tarFile(raw, "changes")
	if err != nil {
		return nil, activityio.TerminalError("the code-review pod's result: %v", err)
	}
	return changes, nil
}

// tarFile is the regular file name of the gzipped tar raw.
func tarFile(raw []byte, name string) ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(io.LimitReader(z, updateResultBytes))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("no file %s", name)
		}
		if err != nil {
			return nil, fmt.Errorf("at most %d MiB: %w", updateResultBytes>>20, err)
		}
		if h.Typeflag == tar.TypeReg && strings.TrimPrefix(h.Name, "./") == name {
			return io.ReadAll(tr)
		}
	}
}

func (r *Jobs) codeReviewRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	var lines []string
	stored := false
	for _, stage := range rr.rt.ReviewStages() {
		if stage != policy.StageNumbers {
			continue
		}
		line, n, err := r.reviewNumbers(ctx, rr.p)
		if err != nil {
			return RoutineRunResult{}, err
		}
		lines, stored = append(lines, line), n > 0
	}
	if rest := slices.DeleteFunc(slices.Clone(rr.rt.ReviewStages()), func(s string) bool { return s == policy.StageNumbers }); len(rest) > 0 {
		lines = append(lines, strings.Join(rest, ", ")+": not built yet")
	}
	note := strings.Join(lines, "; ")
	if !stored {
		return rr.end("no change", note, "")
	}
	return rr.end("reported", note, rr.told(rr.rt.Title+"\n\n"+strings.Join(lines, "\n")))
}

// reviewNumbers is the numbers stage on p: the file changes of main's
// history that the store lacks, read in a pod and stored in one
// transaction. It returns the report's line and how many changes it stored.
func (r *Jobs) reviewNumbers(ctx context.Context, p kernel.Project) (string, int, error) {
	if r.Upstream == nil || r.Health == nil {
		return "", 0, activityio.TerminalError("project %s: the code-review pass runs in the upstream pod over the code-health store, and this factoryd has no such pod or store", p.Name)
	}
	since, err := r.Health.LastCommit(ctx, p.Repository)
	if err != nil {
		return "", 0, err
	}
	image, _, err := r.TaskImage(ctx, kernel.Task{Repository: p.Repository})
	if err != nil {
		return "", 0, err
	}
	repo := p.Repo()
	raw, err := r.Upstream.CodeReview(ctx, CodeReviewRun{Repo: repo, URL: r.repoURL(repo), Image: image, Since: since})
	if err != nil {
		if activityio.IsTerminal(err) {
			return "", 0, activityio.TerminalError("project %s: %v", p.Name, err)
		}
		return "", 0, fmt.Errorf("project %s: %w", p.Name, err)
	}
	changes, err := codehealth.ParseNumstat(bytes.NewReader(raw))
	if err != nil {
		return "", 0, activityio.TerminalError("project %s: the code-review pod's changes: %v", p.Name, err)
	}
	n, err := r.Health.AddChanges(ctx, p.Repository, changes)
	if err != nil {
		return "", 0, err
	}
	if n == 0 {
		return "numbers: no change", 0, nil
	}
	commits := map[string]bool{}
	for _, c := range changes {
		commits[c.Commit] = true
	}
	return fmt.Sprintf("numbers: %s of %s stored", textutil.Plural(n, "file change", "file changes"), textutil.Plural(len(commits), "commit", "commits")), n, nil
}
