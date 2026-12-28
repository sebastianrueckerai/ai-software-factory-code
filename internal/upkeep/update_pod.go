package upkeep

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The update pod: its name, the prefix of its read token's name, the
// markers around its result, the home directory of a sandbox image, and
// the bounds of the result.
const (
	updatePodName     = "upstream-update"
	updateTokenPrefix = "upstream-update-"
	updateResult      = "update: result"
	updateEnd         = "update: end"
	updateHome        = "/home/worker"
	updateResultBytes = 64 << 20
	maxUnits          = 500
	maxUnitText       = 200
	maxUnitWhy        = 1000
)

// updateProgram is the update pod's program: the project's main at
// REPO_COMMIT, the list command, a reset, then the apply command over the
// names of the Secret's file names, none for every unit. Each command's
// stdout is its answer, and its stderr the log. The result is a gzipped tar
// in base64 between two marker lines: the list's lines (units), the
// apply's text (text), the paths it changed and deleted (changed, gone,
// NUL-separated) and the changed files under files/. The bot's read token
// reaches git alone.
const updateProgram = `set -euo pipefail
in=` + upstreamSecretDir + `
cd "$(mktemp -d)"
auth=$(printf 'x-access-token:%s' "$(cat "$in/password")" | base64 -w0)
g() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $auth" git "$@"; }
git init -q repo
g -C repo fetch -q --depth 1 --no-tags "$REPO_URL" "$REPO_COMMIT"
git -C repo checkout -q --detach FETCH_HEAD
unset auth
mapfile -t list < "$in/list"
mapfile -t apply < "$in/apply"
mapfile -t names < "$in/names"
mkdir -p out/files
cd repo
"${list[@]}" > ../out/units
git reset -q --hard
git clean -qfdx
"${apply[@]}" "${names[@]}" > ../out/text
git add -A
git -c core.quotePath=off diff --cached --name-only --no-renames -z --diff-filter=d > ../out/changed
git -c core.quotePath=off diff --cached --name-only --no-renames -z --diff-filter=D > ../out/gone
xargs -0 -r cp -P --parents -t ../out/files < ../out/changed
cd ..
echo "` + updateResult + `"
tar -czf - -C out . | base64 -w 76
echo "` + updateEnd + `"
`

// UpdateRun is one run of a project's update commands: the repository, its
// clone URL, main's commit, the image the commands run in, the project's
// factory/update.yaml, the units apply moves (none for every unit) and the
// pins the store lacks after the copy, each with why, which both commands
// read from the file UPDATE_REFUSED names. Seen are the versions of each unit
// that the finder saw, the newest first (UPDATE_SEEN), and Pins the units that
// move to one of them and not to the newest (UPDATE_PINS). A File with no Apply,
// and no Names, runs the list alone.
type UpdateRun struct {
	Repo    kernel.Repo
	URL     string
	Commit  string
	Image   string
	File    policy.UpdateFile
	Names   []string
	Refused map[string]string
	Seen    map[string][]SeenVersion
	Pins    map[string]string
}

// UpdateResult is what an update pod hands back: the units the list
// command printed, the held lines it printed, each behind its newest
// version, the units it printed with failed, each with why it stays, the
// packages each unit names, by its name, the pins of main's own version of a
// unit and the newest version of it that the update may move to by its age, by
// its name too, the apply command's text, and
// the files it changed, by their paths, and deleted.
type UpdateResult struct {
	Units    []Move
	Held     []Move
	Kept     []Move
	Packages map[string][]ScanPackage
	Main     map[string]string
	Aged     map[string]Move
	Text     string
	Files    map[string][]byte
	Gone     []string
}

// ScanPackage is a package as OSV names it: its ecosystem, such as Go or
// npm, and its name there, such as stdlib or lodash.
type ScanPackage struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
}

// Update runs run's list and apply commands in run's image over a clone of
// the project's main, with no model. The pod holds a read token of the bot
// on the repository alone, minted for the run, and reaches the forge, the
// module proxy, which its Go uses (proxyEnv), and the hosts of the update
// file's egress on 443. A run that
// fails returns the pod's exit and its last log lines, scrubbed. A result
// that breaks its shape is refused for good, with what to change.
func (u *UpstreamPod) Update(ctx context.Context, run UpdateRun) (UpdateResult, error) {
	git, err := url.Parse(run.URL)
	if err != nil {
		return UpdateResult{}, err
	}
	if run.Refused == nil {
		run.Refused = map[string]string{}
	}
	if run.Seen == nil {
		run.Seen = map[string][]SeenVersion{}
	}
	if run.Pins == nil {
		run.Pins = map[string]string{}
	}
	files := map[string][]byte{}
	for name, v := range map[string]any{"refused": run.Refused, "seen": run.Seen, "pins": run.Pins} {
		if files[name], err = json.Marshal(v); err != nil {
			return UpdateResult{}, err
		}
	}
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return UpdateResult{}, u.scrubbed(err, "")
	}
	lines := func(words []string) []byte {
		if len(words) == 0 {
			return nil
		}
		return []byte(strings.Join(words, "\n") + "\n")
	}
	files["list"], files["apply"], files["names"] = lines(run.File.List), lines(run.File.Apply), lines(run.Names)
	var raw []byte
	job := podRun{pod: updatePodName, container: "update", image: run.Image, imageEnv: "the project's default image", program: updateProgram, home: updateHome,
		files:  files,
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: updateTokenPrefix, scopes: []string{"read:repository"}, repos: []kernel.Repo{run.Repo}},
		egress: updateEgressSpec(git.Hostname(), run.File.Egress),
		env: slices.Concat([]any{map[string]any{"name": "HOME", "value": updateHome}}, proxyEnv(),
			[]any{
				map[string]any{"name": "REPO_URL", "value": run.URL},
				map[string]any{"name": "REPO_COMMIT", "value": run.Commit},
				map[string]any{"name": "UPDATE_REFUSED", "value": upstreamSecretDir + "/refused"},
				map[string]any{"name": "UPDATE_SEEN", "value": upstreamSecretDir + "/seen"},
				map[string]any{"name": "UPDATE_PINS", "value": upstreamSecretDir + "/pins"},
			}),
		deadline: updateDeadline}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase != "Succeeded" {
			return fmt.Errorf("the update pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
				strings.Join(factoryd.LastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, updatePodName))
		}
		_, rest, ok := strings.Cut(log, updateResult+"\n")
		body, _, done := strings.Cut(rest, updateEnd+"\n")
		if !ok || !done {
			return errors.New("the update pod's log holds no result between its marker lines")
		}
		raw, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
		return err
	})
	if err = u.scrubbed(err, token); err != nil {
		return UpdateResult{}, err
	}
	res, err := decodeUpdate(raw)
	if err != nil {
		return UpdateResult{}, activityio.TerminalError("%v", err)
	}
	return res, nil
}

// decodeUpdate reads the update pod's result, a gzipped tar.
func decodeUpdate(raw []byte) (UpdateResult, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return UpdateResult{}, fmt.Errorf("the update pod's result: %w", err)
	}
	entries := map[string][]byte{}
	// The byte past updateResultBytes is read by a result too long and never
	// by one within it: a cut at an entry's header reads as the archive's end.
	lr := &io.LimitedReader{R: z, N: updateResultBytes + 1}
	tr := tar.NewReader(lr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if lr.N > 0 {
				break
			}
			err = forge.ErrAnswerTooLong
		}
		if err != nil {
			return UpdateResult{}, fmt.Errorf("the update pod's result, at most %d MiB: %w", updateResultBytes>>20, err)
		}
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return UpdateResult{}, fmt.Errorf("the update changed %s, which is no regular file: an update writes files alone", strings.TrimPrefix(name, "files/"))
		}
		if entries[name], err = io.ReadAll(tr); err != nil { // #nosec G110 -- the stream is capped at updateResultBytes (64 MiB) by io.LimitedReader
			return UpdateResult{}, fmt.Errorf("the update pod's result, at most %d MiB: %w", updateResultBytes>>20, err)
		}
	}
	res := UpdateResult{Text: string(entries["text"]), Files: map[string][]byte{}}
	if err := parseUnits(string(entries["units"]), &res); err != nil {
		return UpdateResult{}, err
	}
	for _, p := range nulList(entries["changed"]) {
		if err := updatePath(p); err != nil {
			return UpdateResult{}, err
		}
		b, ok := entries[path.Join("files", p)]
		if !ok {
			return UpdateResult{}, fmt.Errorf("the update pod's result names %s and holds no copy of it", p)
		}
		res.Files[p] = b
	}
	for _, p := range nulList(entries["gone"]) {
		if err := updatePath(p); err != nil {
			return UpdateResult{}, err
		}
		res.Gone = append(res.Gone, p)
	}
	return res, nil
}

func nulList(b []byte) []string {
	return slices.DeleteFunc(strings.Split(string(b), "\x00"), func(s string) bool { return s == "" })
}

// updatePath refuses a path an update may not change: one outside the
// repository, and one under a workflow directory, which no agent and no
// update changes.
func updatePath(p string) error {
	if !insideRepo(p) {
		return fmt.Errorf("the update changed %q, which is no path inside the repository", p)
	}
	if dir, ok := kernel.WorkflowPath(p); ok {
		return fmt.Errorf("the update changed %s under %s/, which no update changes: the apply command leaves %s/ as it is", p, dir, dir)
	}
	return nil
}

func insideRepo(p string) bool {
	return p != "" && path.Clean(p) == p && !path.IsAbs(p) && p != ".." && !strings.HasPrefix(p, "../") && p != ".git" && !strings.HasPrefix(p, ".git/")
}

// parseUnits reads the list command's output: one JSON object per line
// with name, from and to, and at will packages, the packages the unit
// moves, held true, a line the update never moves whose newest version
// is to, failed, why the unit stays at from, on one line, or pins, main and
// aged (UpdateRun.Seen), and no other key. It writes them to res.
func parseUnits(out string, res *UpdateResult) error {
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var u struct {
			Name     string        `json:"name"`
			From     string        `json:"from"`
			To       string        `json:"to"`
			Packages []ScanPackage `json:"packages"`
			Held     bool          `json:"held"`
			Failed   string        `json:"failed"`
			Pins     string        `json:"pins"`
			Main     string        `json:"main"`
			Aged     *struct {
				To   string `json:"to"`
				Pins string `json:"pins"`
			} `json:"aged"`
		}
		d := json.NewDecoder(strings.NewReader(line))
		d.DisallowUnknownFields()
		bad := func(why string) error {
			return fmt.Errorf("the list command printed %q, which is no unit: %s. It prints one JSON object per line with the keys name, from and to, and at will packages, held, failed, pins, main or aged. A line with failed may leave out from and to", textutil.Truncate(line, maxUnitText), why)
		}
		if err := d.Decode(&u); err != nil {
			return bad(err.Error())
		}
		for _, f := range []struct{ key, v string }{{"name", u.Name}, {"from", u.From}, {"to", u.To}} {
			if f.v == "" && f.key != "name" && u.Failed != "" {
				continue
			}
			if !unitText(f.v) {
				return bad(fmt.Sprintf("its %s is 1 to %d characters with no control character", f.key, maxUnitText))
			}
		}
		for i, p := range u.Packages {
			if !unitText(p.Ecosystem) || !unitText(p.Name) {
				return bad(fmt.Sprintf("its package %d is an object with the strings ecosystem and name, each 1 to %d characters with no control character", i+1, maxUnitText))
			}
		}
		if u.Aged != nil && (!unitText(u.Aged.To) || u.Aged.Pins == "") {
			return bad(fmt.Sprintf("its aged is an object with pins and to, 1 to %d characters with no control character", maxUnitText))
		}
		m := Move{Group: u.Name, From: u.From, To: u.To, Pins: u.Pins}
		if u.Held {
			if res.Held = append(res.Held, m); len(res.Held) > maxUnits {
				return fmt.Errorf("the list command printed more than %d held lines", maxUnits)
			}
			continue
		}
		if slices.ContainsFunc(slices.Concat(res.Units, res.Kept), func(m Move) bool { return m.Group == u.Name }) {
			return bad("its name is given twice")
		}
		if m.Why = textutil.Truncate(textutil.OneLine(u.Failed), maxUnitWhy); m.Why != "" {
			res.Kept = append(res.Kept, m)
		} else {
			res.Units = append(res.Units, m)
		}
		if len(res.Units)+len(res.Kept) > maxUnits {
			return fmt.Errorf("the list command printed more than %d units", maxUnits)
		}
		if len(u.Packages) > 0 {
			if res.Packages == nil {
				res.Packages = map[string][]ScanPackage{}
			}
			res.Packages[u.Name] = u.Packages
		}
		if u.Main != "" {
			if res.Main == nil {
				res.Main, res.Aged = map[string]string{}, map[string]Move{}
			}
			res.Main[u.Name] = u.Main
		}
		if u.Main != "" && u.Aged != nil {
			res.Aged[u.Name] = Move{Group: u.Name, From: u.From, To: u.Aged.To, Pins: u.Aged.Pins}
		}
	}
	return nil
}

func unitText(v string) bool {
	return v != "" && len(v) <= maxUnitText && !strings.ContainsFunc(v, unicode.IsControl)
}

// updateEgressSpec admits the update pod to the in-cluster forge's HTTP
// port, the module proxy, the update file's hosts on 443, and DNS for
// those names and gitHost, the forge's.
func updateEgressSpec(gitHost string, hosts []string) map[string]any {
	var names []any
	for _, h := range hosts {
		key := "matchName"
		if strings.Contains(h, "*") {
			key = "matchPattern"
		}
		names = append(names, map[string]any{key: h})
	}
	egress := []any{factoryd.ForgejoHTTPEgress(), factoryd.AthensEgress()}
	// an empty toFQDNs would admit 443 to every destination
	if len(names) > 0 {
		egress = append(egress, chain.FQDNEgress(names))
	}
	dns := slices.Concat(names, chain.MatchNames(gitHost), chain.MatchNames(worker.AthensHost))
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": updatePodName},
		},
		"egress": append(egress, chain.DNSEgress(dns)),
	}
}
