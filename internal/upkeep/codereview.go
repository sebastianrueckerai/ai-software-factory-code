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
	findingsPodName       = "code-findings"
	findingsTokenPrefix   = "code-findings-"
	findingsResult        = "code-findings: result"
	findingsEnd           = "code-findings: end"
)

var codeReviewDeadline = 20 * time.Minute

// codeReviewProgram is the code-review pod's program: main with its whole
// history, then the numstat of its first-parent commits, those after
// SINCE_COMMIT when the clone holds it, and the check script's measure mode
// when the checked-out head is not the commit MEASURED_COMMIT already
// measured. The script runs with its own environment alone: no variable of
// the pod reaches it, but the file of the bot's read token stays readable,
// and that token reads this one repository. The result is a gzipped tar in
// base64 between two marker lines: the numstat's raw output (changes), the
// head's commit (head) and, when the script ran, its standard output
// (numbers), the last 4 KiB of its standard error (measure.err) and its
// exit (measure.exit).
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
  (cd repo && timeout 600 env -i PATH="$PATH" HOME="$HOME" GOPROXY="${GOPROXY:-}" GOSUMDB="${GOSUMDB:-}" GOFLAGS="${GOFLAGS:-}" bash check measure > ../out/numbers 2> ../measure.err) || status=$?
  tail -c 4096 measure.err > out/measure.err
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

// proxyEgressSpec admits the pod to the in-cluster forge's HTTP port, the
// module proxy and DNS for those two names: no store host, no internet.
func proxyEgressSpec(pod, gitHost string) map[string]any {
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": pod},
		},
		"egress": []any{factoryd.ForgejoHTTPEgress(), factoryd.AthensEgress(), chain.DNSEgress(chain.MatchNames(gitHost, worker.AthensHost))},
	}
}

// proxyEnv is the module proxy's variables for a pod.
func proxyEnv() []any {
	proxy := worker.FactoryStack().Env
	return []any{
		map[string]any{"name": "GOPROXY", "value": proxy["GOPROXY"]},
		map[string]any{"name": "GOSUMDB", "value": proxy["GOSUMDB"]},
	}
}

// reviewPod runs one pod of the code-review pass over repo in image: a pod
// of its own name, with a read token of the bot on the repository alone,
// minted for the run, the forge and the module proxy as its only egress, 2
// CPU, 2 GiB and the pass's deadline. env follows HOME, the proxy's
// variables and REPO_URL. Its result is the files of the tar between the
// pod's marker lines. A run that fails returns the pod's exit and its last
// log lines, scrubbed. It returns the token it minted, for the caller's scrub.
func (u *UpstreamPod) reviewPod(ctx context.Context, pod, tokenPrefix, program string, repo kernel.Repo, cloneURL, image string, env ...any) (map[string][]byte, string, error) {
	git, err := url.Parse(cloneURL)
	if err != nil {
		return nil, "", err
	}
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return nil, "", u.scrubbed(err, "")
	}
	var raw []byte
	job := podRun{pod: pod, container: pod, image: image, imageEnv: "the project's default image", program: program, home: updateHome,
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: tokenPrefix, scopes: []string{"read:repository"}, repos: []kernel.Repo{repo}},
		egress: proxyEgressSpec(pod, git.Hostname()),
		env: slices.Concat([]any{map[string]any{"name": "HOME", "value": updateHome}}, proxyEnv(),
			[]any{map[string]any{"name": "REPO_URL", "value": cloneURL}}, env),
		deadline: codeReviewDeadline}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase != "Succeeded" {
			return fmt.Errorf("the %s pod %s with exit %d: %s%s", pod, strings.ToLower(phase), exit,
				strings.Join(factoryd.LastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, pod))
		}
		_, rest, ok := strings.Cut(log, pod+": result\n")
		body, _, done := strings.Cut(rest, pod+": end\n")
		if !ok || !done {
			return fmt.Errorf("the %s pod's log holds no result between its marker lines", pod)
		}
		raw, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
		return err
	})
	if err = u.scrubbed(err, token); err != nil {
		return nil, "", err
	}
	files, err := tarFiles(raw)
	if err != nil {
		return nil, "", activityio.TerminalError("the %s pod's result: %v", pod, err)
	}
	return files, token, nil
}

// CodeReview reads the git history of run's main in a pod with no model and
// returns the raw numstat of the commits after run.Since (see
// codehealth.ParseNumstat) and the check script's numbers. The pod holds a
// read token of the bot on the repository alone, minted for the run, and
// reaches the in-cluster forge and the module proxy alone. A run that fails
// returns the pod's exit and its last log lines, scrubbed.
func (u *UpstreamPod) CodeReview(ctx context.Context, run CodeReviewRun) (CodeReviewResult, error) {
	files, token, err := u.reviewPod(ctx, codeReviewPodName, codeReviewTokenPrefix, codeReviewProgram, run.Repo, run.URL, run.Image,
		map[string]any{"name": "SINCE_COMMIT", "value": run.Since},
		map[string]any{"name": "MEASURED_COMMIT", "value": run.Measured})
	if err != nil {
		return CodeReviewResult{}, err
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

// codeFindingsProgram is the findings pod's program: the head of main, one
// commit deep, and the check script's deep mode when its first lines name
// it, run with its own environment alone, as the measure mode is. The
// result is a gzipped tar in base64 between two marker lines: the script's
// standard output (findings.sarif), the last 4 KiB of its standard error
// (deep.err) and its exit (deep.exit), none of them when the script has no
// mode deep.
const codeFindingsProgram = `set -euo pipefail
in=` + upstreamSecretDir + `
cd "$(mktemp -d)"
auth=$(printf 'x-access-token:%s' "$(cat "$in/password")" | base64 -w0)
g() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $auth" git "$@"; }
git init -q repo
g -C repo fetch -q --no-tags --depth 1 "$REPO_URL" ` + kernel.MainBranch + `
unset auth
git -C repo checkout -q --detach FETCH_HEAD
mkdir out
if [ -f repo/check ] && [ -n "$(head -n 5 repo/check | grep -E '^# modes:.*[[:space:]]deep([[:space:]]|$)')" ]; then
  status=0
  (cd repo && timeout 900 env -i PATH="$PATH" HOME="$HOME" GOPROXY="${GOPROXY:-}" GOSUMDB="${GOSUMDB:-}" GOFLAGS="${GOFLAGS:-}" bash check deep > ../out/findings.sarif 2> ../deep.err) || status=$?
  tail -c 4096 deep.err > out/deep.err
  echo "$status" > out/deep.exit
fi
echo "` + findingsResult + `"
tar -czf - -C out . | base64 -w 76
echo "` + findingsEnd + `"
`

// CodeFindingsResult is what the findings pod found: whether the check
// script has a mode deep, and when it ran, its document, its exit and the
// last lines of its standard error, scrubbed.
type CodeFindingsResult struct {
	Ran      bool
	Sarif    []byte
	Exit     int
	ErrLines string
}

// CodeFindings runs the check script's deep mode on the head of run's main
// in a pod of its own, with the code-review pod's image, egress and limits.
func (u *UpstreamPod) CodeFindings(ctx context.Context, run CodeReviewRun) (CodeFindingsResult, error) {
	files, token, err := u.reviewPod(ctx, findingsPodName, findingsTokenPrefix, codeFindingsProgram, run.Repo, run.URL, run.Image)
	if err != nil {
		return CodeFindingsResult{}, err
	}
	code, ran := files["deep.exit"]
	if !ran {
		return CodeFindingsResult{}, nil
	}
	res := CodeFindingsResult{Ran: true, Sarif: files["findings.sarif"]}
	if res.Exit, err = strconv.Atoi(strings.TrimSpace(string(code))); err != nil {
		return CodeFindingsResult{}, activityio.TerminalError("the code-findings pod's result: deep.exit holds %q", code)
	}
	res.ErrLines = u.scrub(strings.Join(factoryd.LastLines(string(files["deep.err"]), measureErrLines), "\n"), token)
	return res, nil
}

// tarFiles are the regular files of the gzipped tar raw by name.
func tarFiles(raw []byte) (map[string][]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	// The byte past updateResultBytes is read by a result too long and never
	// by one within it: a cut at an entry's header reads as the archive's end.
	lr := &io.LimitedReader{R: z, N: updateResultBytes + 1}
	tr := tar.NewReader(lr)
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if lr.N > 0 {
				return files, nil
			}
			err = forge.ErrAnswerTooLong
		}
		if err != nil {
			return nil, fmt.Errorf("at most %d MiB: %w", updateResultBytes>>20, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if files[strings.TrimPrefix(h.Name, "./")], err = io.ReadAll(tr); err != nil { // #nosec G110 -- the stream is capped at updateResultBytes (64 MiB) by io.LimitedReader
			return nil, fmt.Errorf("at most %d MiB: %w", updateResultBytes>>20, err)
		}
	}
}

// codeReviewRoutine runs the routine's stages. The run ends other than no
// change only when a stage filed a card, and the stages' lines are its note.
func (r *Jobs) codeReviewRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	var lines []string
	var card *reviewCard
	findings := false
	for _, stage := range rr.rt.ReviewStages() {
		switch stage {
		case policy.StageNumbers:
			line, err := r.reviewNumbers(ctx, rr.p, rr.in.Due)
			if err != nil {
				return RoutineRunResult{}, err
			}
			lines = append(lines, line)
		case policy.StageFindings:
			line, filed, err := r.reviewFindings(ctx, rr)
			if err != nil {
				return RoutineRunResult{}, err
			}
			lines, findings = append(lines, line), findings || filed
		case policy.StageComparison:
			got, filed, err := r.reviewComparison(ctx, rr)
			if err != nil {
				return RoutineRunResult{}, err
			}
			lines, card = append(lines, got...), filed
		}
	}
	note := strings.Join(lines, "; ")
	switch {
	case card != nil:
		return rr.filed(card.id, card.issue, note, card.poke)
	case findings:
		return rr.end("reported", note, rr.told(rr.rt.Title+"\n\n"+strings.Join(lines, "\n")))
	}
	return rr.end("no change", note, "")
}

// reviewNumbers is the numbers stage on p: the file changes of main's
// history that the store lacks and the numbers of the check script's
// measure mode, read in a pod and stored. A script that fails, runs past its
// time or prints what the parser refuses fails the stage for good after the
// changes are stored. It returns the report's line.
func (r *Jobs) reviewNumbers(ctx context.Context, p kernel.Project, at time.Time) (string, error) {
	if r.Upstream == nil || r.Health == nil {
		return "", activityio.TerminalError("project %s: the code-review pass runs in the upstream pod over the code-health store, and this factoryd has no such pod or store", p.Name)
	}
	since, err := r.Health.LastCommit(ctx, p.Repository)
	if err != nil {
		return "", err
	}
	measured, err := r.Health.LastMeasured(ctx, p.Repository)
	if err != nil {
		return "", err
	}
	image, _, err := r.TaskImage(ctx, kernel.Task{Repository: p.Repository})
	if err != nil {
		return "", err
	}
	repo := p.Repo()
	res, err := r.Upstream.CodeReview(ctx, CodeReviewRun{Repo: repo, URL: r.repoURL(repo), Image: image, Since: since, Measured: measured})
	if err != nil {
		if activityio.IsTerminal(err) {
			return "", activityio.TerminalError("project %s: %v", p.Name, err)
		}
		return "", fmt.Errorf("project %s: %w", p.Name, err)
	}
	changes, err := codehealth.ParseNumstat(bytes.NewReader(res.Changes))
	if err != nil {
		return "", activityio.TerminalError("project %s: the code-review pod's changes: %v", p.Name, err)
	}
	n, err := r.Health.AddChanges(ctx, p.Repository, changes)
	if err != nil {
		return "", err
	}
	var numbers []codehealth.Number
	if res.Ran {
		if res.Exit != 0 {
			cause := fmt.Sprintf("bash check measure exited with %d", res.Exit)
			if res.Exit == 124 {
				cause = "bash check measure ran past its 600 seconds"
			}
			return "", activityio.TerminalError("project %s: %s: %s", p.Name, cause, res.ErrLines)
		}
		if numbers, err = codehealth.ParseNumbers(bytes.NewReader(res.Numbers)); err != nil {
			return "", activityio.TerminalError("project %s: the output of bash check measure: %v: %s", p.Name, err, res.ErrLines)
		}
		if err = r.Health.AddNumbers(ctx, p.Repository, res.Head, at, numbers); err != nil {
			return "", err
		}
	}
	if n == 0 && !res.Ran {
		return "numbers: no change", nil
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
	return line, nil
}

// findingsPerRun is how many new findings one run files as cards.
const findingsPerRun = 5

// reviewFindings is the findings stage of run rr: the check script's deep
// mode on the head of main, read in a pod of its own as a SARIF document.
// A finding the project's findings do not know yet gets one agent card,
// the first findingsPerRun of the document in its order and the rest in a
// later run, and the cards' identities are stored so that none files a
// second card. A finding that a complete document of a script that exited
// with 0 no longer holds is corrected: its row goes, so that it is new when
// it comes back. A script that fails, runs past its time or prints what the
// parser refuses fails the stage for good. It returns the report's line and
// whether it filed a card.
func (r *Jobs) reviewFindings(ctx context.Context, rr *routineRun) (string, bool, error) {
	p := rr.p
	if r.Upstream == nil || r.Health == nil {
		return "", false, activityio.TerminalError("project %s: the code-review pass runs in the upstream pod over the code-health store, and this factoryd has no such pod or store", p.Name)
	}
	image, _, err := r.TaskImage(ctx, kernel.Task{Repository: p.Repository})
	if err != nil {
		return "", false, err
	}
	repo := p.Repo()
	res, err := r.Upstream.CodeFindings(ctx, CodeReviewRun{Repo: repo, URL: r.repoURL(repo), Image: image})
	if err != nil {
		if activityio.IsTerminal(err) {
			return "", false, activityio.TerminalError("project %s: %v", p.Name, err)
		}
		return "", false, fmt.Errorf("project %s: %w", p.Name, err)
	}
	if !res.Ran {
		return "findings: the check script has no mode deep", false, nil
	}
	switch {
	case res.Exit == 124:
		return "", false, activityio.TerminalError("project %s: bash check deep ran past its 900 seconds: %s", p.Name, res.ErrLines)
	case res.Exit != 0 && len(bytes.TrimSpace(res.Sarif)) == 0:
		return "", false, activityio.TerminalError("project %s: bash check deep exited with %d: %s", p.Name, res.Exit, res.ErrLines)
	}
	found, err := codehealth.ParseSARIF(bytes.NewReader(res.Sarif))
	if err != nil {
		return "", false, activityio.TerminalError("project %s: the output of bash check deep: %v: %s", p.Name, err, res.ErrLines)
	}
	var fresh, filed, known int
	day := rr.in.Due.UTC().Format(time.DateOnly)
	for _, f := range found {
		seen, err := r.Health.SeeFinding(ctx, p.Repository, f.Identity, rr.in.Due)
		if err != nil {
			return "", false, err
		}
		if seen {
			known++
			continue
		}
		fresh++
		if filed == findingsPerRun {
			continue
		}
		body := f.Message
		if f.File != "" {
			body += fmt.Sprintf("\n\nLocation: %s:%d", f.File, f.Line)
		}
		b := RoutineCard(rr.rt, body+"\n\nFound by the code review of "+day+".")
		b.Title = f.Title()
		t, _, err := r.agentCard(ctx, rr, b)
		if err != nil {
			return "", false, err
		}
		if err := r.Health.AddFinding(ctx, p.Repository, f, rr.in.Due, t.ID); err != nil {
			return "", false, err
		}
		filed++
	}
	line := fmt.Sprintf("findings: %d new, %s filed, %d known", fresh, textutil.Plural(filed, "card", "cards"), known)
	if len(found) == 0 {
		line = "findings: none"
	}
	if res.Exit != 0 {
		return fmt.Sprintf("%s, bash check deep exited with %d", line, res.Exit), filed > 0, nil
	}
	corrected, err := r.Health.CorrectFindings(ctx, p.Repository, found)
	if err != nil {
		return "", false, err
	}
	if corrected > 0 {
		line += fmt.Sprintf(", %d corrected", corrected)
	}
	return line, filed > 0, nil
}
