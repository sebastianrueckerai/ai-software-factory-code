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
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The code-review pod: its name, the prefix of its read token's name, and
// the markers around its result.
const (
	codeReviewPodName     = "code-review"
	codeReviewTokenPrefix = "code-review-"
	codeReviewResult      = "code-review: result"
	codeReviewEnd         = "code-review: end"
	measureErrLines       = 5
)

var codeReviewDeadline = 20 * time.Minute

// codeReviewProgram is the code-review pod's program: main with its whole
// history, then the numstat of its first-parent commits, those after
// SINCE_COMMIT when the clone holds it, and the check script's measure mode
// when the checked-out head is not the commit MEASURED_COMMIT already
// measured. The script runs with its own environment alone: no variable of
// the pod reaches it. The result is a gzipped tar in base64 between two
// marker lines: the numstat's raw output (changes), the head's commit
// (head) and, when the script ran, its standard output (numbers), its
// standard error (measure.err) and its exit (measure.exit).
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
git -C repo checkout -q --detach FETCH_HEAD
git -C repo rev-parse FETCH_HEAD > out/head
if [ "$(cat out/head)" != "${MEASURED_COMMIT:-}" ] && [ -f repo/check ] && [ -n "$(head -n 5 repo/check | grep -E '^# modes:.*[[:space:]]measure([[:space:]]|$)')" ]; then
  status=0
  (cd repo && timeout 600 env -i PATH="$PATH" HOME="$HOME" GOPROXY="${GOPROXY:-}" GOSUMDB="${GOSUMDB:-}" GOFLAGS="${GOFLAGS:-}" bash check measure > ../out/numbers 2> ../out/measure.err) || status=$?
  echo "$status" > out/measure.exit
fi
echo "` + codeReviewResult + `"
tar -czf - -C out . | base64 -w 76
echo "` + codeReviewEnd + `"
`

// CodeReviewRun is one read of a project's main history: the repository,
// its clone URL, the image the pod runs in, the commit after which the
// history is new, "" for all of it, and the commit whose numbers are
// stored, "" for none.
type CodeReviewRun struct {
	Repo     kernel.Repo
	URL      string
	Image    string
	Since    string
	Measured string
}

// CodeReviewResult is what the pod found: the raw numstat, the commit of
// main's head and, when the check script's measure mode ran, its output,
// its exit and the last lines of its standard error, scrubbed.
type CodeReviewResult struct {
	Changes  []byte
	Head     string
	Ran      bool
	Numbers  []byte
	Exit     int
	ErrLines string
}

// codeReviewEgressSpec admits the pod to the in-cluster forge's HTTP port,
// the module proxy and DNS for those two names: no store host, no internet.
func codeReviewEgressSpec(gitHost string) map[string]any {
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": codeReviewPodName},
		},
		"egress": []any{factoryd.ForgejoHTTPEgress(), factoryd.AthensEgress(), chain.DNSEgress(chain.MatchNames(gitHost, worker.AthensHost))},
	}
}

// CodeReview reads the git history of run's main in a pod with no model and
// returns the raw numstat of the commits after run.Since (see
// codehealth.ParseNumstat) and the check script's numbers. The pod holds a
// read token of the bot on the repository alone, minted for the run, and
// reaches the in-cluster forge and the module proxy alone. A run that fails
// returns the pod's exit and its last log lines, scrubbed.
func (u *UpstreamPod) CodeReview(ctx context.Context, run CodeReviewRun) (CodeReviewResult, error) {
	git, err := url.Parse(run.URL)
	if err != nil {
		return CodeReviewResult{}, err
	}
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return CodeReviewResult{}, u.scrubbed(err, "")
	}
	proxy := worker.FactoryStack().Env
	var raw []byte
	job := podRun{pod: codeReviewPodName, container: "code-review", image: run.Image, imageEnv: "the project's default image", program: codeReviewProgram, home: updateHome,
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: codeReviewTokenPrefix, scopes: []string{"read:repository"}, repos: []kernel.Repo{run.Repo}},
		egress: codeReviewEgressSpec(git.Hostname()),
		env: []any{
			map[string]any{"name": "HOME", "value": updateHome},
			map[string]any{"name": "GOPROXY", "value": proxy["GOPROXY"]},
			map[string]any{"name": "GOSUMDB", "value": proxy["GOSUMDB"]},
			map[string]any{"name": "REPO_URL", "value": run.URL},
			map[string]any{"name": "SINCE_COMMIT", "value": run.Since},
			map[string]any{"name": "MEASURED_COMMIT", "value": run.Measured},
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
		return CodeReviewResult{}, err
	}
	files, err := tarFiles(raw)
	if err != nil {
		return CodeReviewResult{}, activityio.TerminalError("the code-review pod's result: %v", err)
	}
	res := CodeReviewResult{Changes: files["changes"], Head: strings.TrimSpace(string(files["head"])), Numbers: files["numbers"]}
	if code, ran := files["measure.exit"]; ran {
		res.Ran = true
		if res.Exit, err = strconv.Atoi(strings.TrimSpace(string(code))); err != nil {
			return CodeReviewResult{}, activityio.TerminalError("the code-review pod's result: measure.exit holds %q", code)
		}
		res.ErrLines = u.scrub(strings.Join(factoryd.LastLines(string(files["measure.err"]), measureErrLines), "\n"), token)
	}
	if _, ok := files["changes"]; !ok || res.Head == "" {
		return CodeReviewResult{}, activityio.TerminalError("the code-review pod's result: no file changes or head")
	}
	return res, nil
}

// tarFiles are the regular files of the gzipped tar raw by name.
func tarFiles(raw []byte) (map[string][]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(io.LimitReader(z, updateResultBytes))
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, fmt.Errorf("at most %d MiB: %w", updateResultBytes>>20, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if files[strings.TrimPrefix(h.Name, "./")], err = io.ReadAll(tr); err != nil {
			return nil, fmt.Errorf("at most %d MiB: %w", updateResultBytes>>20, err)
		}
	}
}

func (r *Jobs) codeReviewRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	var lines, unbuilt []string
	var card *reviewCard
	stored := false
	for _, stage := range rr.rt.ReviewStages() {
		switch stage {
		case policy.StageNumbers:
			line, reported, err := r.reviewNumbers(ctx, rr.p, rr.in.Due)
			if err != nil {
				return RoutineRunResult{}, err
			}
			lines, stored = append(lines, line), reported
		case policy.StageComparison:
			got, filed, err := r.reviewComparison(ctx, rr)
			if err != nil {
				return RoutineRunResult{}, err
			}
			lines, card = append(lines, got...), filed
		default:
			unbuilt = append(unbuilt, stage)
		}
	}
	if len(unbuilt) > 0 {
		lines = append(lines, strings.Join(unbuilt, ", ")+": not built yet")
	}
	note := strings.Join(lines, "; ")
	switch {
	case card != nil:
		return rr.filed(card.id, card.issue, note, card.poke)
	case !stored:
		return rr.end("no change", note, "")
	}
	return rr.end("reported", note, rr.told(rr.rt.Title+"\n\n"+strings.Join(lines, "\n")))
}

// reviewNumbers is the numbers stage on p: the file changes of main's
// history that the store lacks and the numbers of the check script's
// measure mode, read in a pod and stored. A script that fails or prints what
// the parser refuses fails the stage after the changes are stored. It
// returns the report's line and whether it stored anything.
func (r *Jobs) reviewNumbers(ctx context.Context, p kernel.Project, at time.Time) (string, bool, error) {
	if r.Upstream == nil || r.Health == nil {
		return "", false, activityio.TerminalError("project %s: the code-review pass runs in the upstream pod over the code-health store, and this factoryd has no such pod or store", p.Name)
	}
	since, err := r.Health.LastCommit(ctx, p.Repository)
	if err != nil {
		return "", false, err
	}
	measured, err := r.Health.LastMeasured(ctx, p.Repository)
	if err != nil {
		return "", false, err
	}
	image, _, err := r.TaskImage(ctx, kernel.Task{Repository: p.Repository})
	if err != nil {
		return "", false, err
	}
	repo := p.Repo()
	res, err := r.Upstream.CodeReview(ctx, CodeReviewRun{Repo: repo, URL: r.repoURL(repo), Image: image, Since: since, Measured: measured})
	if err != nil {
		if activityio.IsTerminal(err) {
			return "", false, activityio.TerminalError("project %s: %v", p.Name, err)
		}
		return "", false, fmt.Errorf("project %s: %w", p.Name, err)
	}
	changes, err := codehealth.ParseNumstat(bytes.NewReader(res.Changes))
	if err != nil {
		return "", false, activityio.TerminalError("project %s: the code-review pod's changes: %v", p.Name, err)
	}
	n, err := r.Health.AddChanges(ctx, p.Repository, changes)
	if err != nil {
		return "", false, err
	}
	var numbers []codehealth.Number
	if res.Ran {
		if res.Exit != 0 {
			cause := fmt.Sprintf("bash check measure exited with %d", res.Exit)
			if res.Exit == 124 {
				cause = "bash check measure ran past its 600 seconds"
			}
			return "", false, fmt.Errorf("project %s: %s: %s", p.Name, cause, res.ErrLines)
		}
		if numbers, err = codehealth.ParseNumbers(bytes.NewReader(res.Numbers)); err != nil {
			return "", false, activityio.TerminalError("project %s: the output of bash check measure: %v: %s", p.Name, err, res.ErrLines)
		}
		if err = r.Health.AddNumbers(ctx, p.Repository, res.Head, at, numbers); err != nil {
			return "", false, err
		}
	}
	if n == 0 && !res.Ran {
		return "numbers: no change", false, nil
	}
	commits := map[string]bool{}
	for _, c := range changes {
		commits[c.Commit] = true
	}
	line := fmt.Sprintf("numbers: %s of %s stored", textutil.Plural(n, "file change", "file changes"), textutil.Plural(len(commits), "commit", "commits"))
	switch {
	case res.Ran:
		line += ", " + textutil.Plural(len(numbers), "number", "numbers") + " measured"
	case res.Head != measured:
		line += ", no numbers measured: the check script has no mode measure"
	}
	return line, true, nil
}
