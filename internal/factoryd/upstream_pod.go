package factoryd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

const (
	upstreamNamespacePrefix = "factory-agents-upstream-"
	upstreamPodName         = "upstream-copy"
	upstreamSecretName      = "upstream-copy-login" // #nosec G101 -- a secret's name
	// UpstreamUser is the Forgejo user the copy writes as: a member of a
	// package-write-only team of org upstream and nothing else.
	UpstreamUser = "factory-upstream-copy"
	upstreamOrg  = "upstream"
	upstreamTeam = "upstream-copy"
	// UpstreamLabel marks a copy pod's namespace.
	UpstreamLabel = "factory.ai/upstream-copy"
	// upstreamSecretDir is where the pod finds the store's login and the
	// files it copies by.
	upstreamSecretDir = "/var/run/secrets/upstream" // #nosec G101 -- a mount path
	// upstreamFinding leads each line the pod prints again at its end for a
	// line a script could not copy.
	upstreamFinding = "finding: "
	// upstreamTailLines is how much of the pod's log factoryd reads: the
	// findings, printed last, and the reason of a failure.
	upstreamTailLines   = 400
	upstreamReasonLines = 5
	// upstreamTokenPrefix leads the name of each run's package token.
	upstreamTokenPrefix     = "upstream-copy-"
	upstreamTokenSweepEvery = 10 * time.Minute
)

// How long a copy pod, a bump pod and an agentdoc pod may run, how long
// its start may take on top of that, and the age past which a namespace or
// token of a run is its leftover: the longest run plus 5 minutes.
// Variables so a test shortens them.
var (
	upstreamDeadline   = 25 * time.Minute
	bumpDeadline       = 15 * time.Minute
	agentdocDeadline   = 20 * time.Minute
	upstreamStartGrace = 2 * time.Minute
	upstreamSweepSlack = 5 * time.Minute
)

// The bump pod's name, the file of its Secret that holds the pins the
// store refused, and how much of the bump pod's or the agentdoc pod's log
// factoryd reads, which ends with the result (the bump's files are about
// 80 KB, the map and the card flow about 1.2 MB).
const (
	bumpPodName    = "upstream-bump"
	bumpRefused    = "refused.json"
	resultLogBytes = 16 << 20
)

// The agentdoc pod: its name, the prefix of its read token's name, and
// where its program clones the document repository, relative to the code,
// which leads each file agentdoc's list names.
const (
	agentdocPodName     = "upstream-agentdoc"
	agentdocTokenPrefix = "upstream-agentdoc-"
	agentdocDocs        = "../design/"
)

// agentdocProgram is the agentdoc pod's program: the code at CODE_COMMIT,
// the map and the card flow of the document repository and nothing else of
// it, the policy tree from the Secret, then agentdoc -check -result at the
// code's root, which ends with what a regeneration writes. The bot's read
// token reaches git alone.
const agentdocProgram = `set -euo pipefail
in=` + upstreamSecretDir + `
cd "$(mktemp -d)"
auth=$(printf 'x-access-token:%s' "$(cat "$in/password")" | base64 -w0)
g() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $auth" git "$@"; }
g init -q code
g -C code fetch -q --depth 1 --no-tags "$CODE_URL" "$CODE_COMMIT"
g -C code checkout -q --detach FETCH_HEAD
g clone -q --depth 1 --filter=blob:none --no-checkout "$DOCS_URL" design
g -C design sparse-checkout set --no-cone /docs/agents/ /docs/card-flow.md
g -C design checkout -q
mkdir policy
base64 -d "$in/policy" | tar -xzmf - -C policy
cd code
exec agentdoc -check -result -out ` + agentdocDocs + `docs/agents -flow ` + agentdocDocs + `docs/card-flow.md -policy ../policy -opencode opencode
`

// agentdocEgressSpec admits the agentdoc pod to the in-cluster forge's
// HTTP port and DNS for gitHost, its name: no store, no internet.
func agentdocEgressSpec(gitHost string) map[string]any {
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": agentdocPodName},
		},
		"egress": []any{forgejoHTTPEgress(), dnsEgress(matchNames(gitHost))},
	}
}

// bumpFQDNs are the hosts the bump pod reaches: the copy's, whose
// registries and release downloads the lookup reads too, and the makers'
// APIs it lists versions from (GitHub's, the PGDG archive's), the Go
// checksum database, which go get asks, and Docker Hub's API as the lookup names it (internal/bump
// registryAPI), where crane names it index.docker.io.
var bumpFQDNs = append(slices.Clone(upstreamFQDNs),
	map[string]any{"matchName": "registry-1.docker.io"},
	map[string]any{"matchName": "api.github.com"},
	map[string]any{"matchName": "apt.postgresql.org"},
	map[string]any{"matchName": "sum.golang.org"},
)

// bumpProgram is the bump pod's program: main's files at their repository
// paths in a directory of its own, then upstream-bump over them and the
// pins the store refused, which prints its result last.
var bumpProgram = func() string {
	var b strings.Builder
	b.WriteString("set -euo pipefail\nin=" + upstreamSecretDir + "\ncd \"$(mktemp -d)\"\nmkdir -p opencode-plugin\n")
	for _, p := range bump.Files {
		fmt.Fprintf(&b, "cp \"$in/%s\" %s\n", path.Base(p), p)
	}
	b.WriteString("exec upstream-bump -result -refused \"$in/" + bumpRefused + "\"\n")
	return b.String()
}()

// bumpEgressSpec admits the bump pod to bumpFQDNs by name on 443, and DNS
// for those names: no store, no cluster.
func bumpEgressSpec() map[string]any {
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": bumpPodName},
		},
		"egress": []any{fqdnEgress(bumpFQDNs), dnsEgress(bumpFQDNs)},
	}
}

func upstreamSweepAge() time.Duration {
	return upstreamDeadline + upstreamStartGrace + upstreamSweepSlack
}

// upstreamFQDNs are the hosts the scripts' tools dial: the registries of
// upstream-images.txt as crane names them (docker.io is index.docker.io),
// their token realms and where they redirect an API call or a blob; the
// hosts the https lines of both lists download from and where github.com
// and go.dev redirect a download; and the Go module proxy and the npm
// registry, which fill the two tarballs.
// TestUpstreamPodEgressAdmitsEveryHostTheScriptsDial holds the list to what
// the scripts dial and the second hops it names.
var upstreamFQDNs = []any{
	map[string]any{"matchName": "index.docker.io"},
	map[string]any{"matchName": "auth.docker.io"},
	map[string]any{"matchName": "production.cloudfront.docker.com"},
	map[string]any{"matchName": "production.cloudflare.docker.com"},
	map[string]any{"matchName": "docker-images-prod.6aa30f8b08e16409b46e0173d6de2f56.r2.cloudflarestorage.com"},
	map[string]any{"matchName": "ghcr.io"},
	map[string]any{"matchName": "pkg-containers.githubusercontent.com"},
	map[string]any{"matchName": "quay.io"},
	map[string]any{"matchName": "registry.k8s.io"},
	map[string]any{"matchName": "cdn.registry.k8s.io"},
	map[string]any{"matchName": "code.forgejo.org"},
	map[string]any{"matchName": "factory.talos.dev"},
	map[string]any{"matchName": "cdn.factory.talos.dev"},
	map[string]any{"matchPattern": "cdn*.quay.io"},
	map[string]any{"matchPattern": "*-docker.pkg.dev"},
	map[string]any{"matchName": "github.com"},
	map[string]any{"matchName": "release-assets.githubusercontent.com"},
	map[string]any{"matchName": "raw.githubusercontent.com"},
	map[string]any{"matchName": "go.dev"},
	map[string]any{"matchName": "dl.google.com"},
	map[string]any{"matchName": "nodejs.org"},
	map[string]any{"matchName": "vuln.go.dev"},
	map[string]any{"matchName": "www.postgresql.org"},
	map[string]any{"matchName": "proxy.golang.org"},
	map[string]any{"matchName": "registry.npmjs.org"},
}

// upstreamHeadFiles are a head's files the copy reads: the two lists and the
// inputs of the Go module and npm tarballs. upstreamScripts copy them, main's
// own: the pod runs no file of the head.
var (
	upstreamHeadFiles = []string{upstreamImagesPath, upstreamFilesPath, "go.mod", "go.sum", "opencode-plugin/package.json", "opencode-plugin/package-lock.json"}
	upstreamScripts   = []string{"scripts/upstream-copy", "scripts/upstream-files"}
)

// upstreamProgram is the pod's program, main CI's upstream job's: the
// files at their repository paths in a directory of its own, crane's login
// to the store, then both scripts. Each line a script could not copy is
// printed again at the end, led by upstreamFinding, where the log's tail
// holds it.
var upstreamProgram = func() string {
	var b strings.Builder
	b.WriteString("set -euo pipefail\nin=" + upstreamSecretDir + "\ncd \"$(mktemp -d)\"\nmkdir -p opencode-plugin scripts\n")
	for _, p := range append(slices.Clone(upstreamHeadFiles), upstreamScripts...) {
		fmt.Fprintf(&b, "cp \"$in/%s\" %s\n", path.Base(p), p)
	}
	b.WriteString(`REGISTRY_USER=$(cat "$in/user")
REGISTRY_PASSWORD=$(cat "$in/password")
export REGISTRY_USER REGISTRY_PASSWORD
printf %s "$REGISTRY_PASSWORD" | crane auth login "${UPSTREAM_STORE%%/*}" -u "$REGISTRY_USER" --password-stdin
status=0
bash scripts/upstream-copy 2>&1 | tee -a copy.log || status=1
bash scripts/upstream-files 2>&1 | tee -a copy.log || status=1
sed -n 's/^upstream-\(copy\|files\): /` + upstreamFinding + `&/p' copy.log
exit "$status"
`)
	return b.String()
}()

// UpstreamPod copies what a pushed head adds to the factory's build inputs
// into the store, before the head's checks, in a one-shot pod of its own:
// main's scripts/upstream-copy and scripts/upstream-files over the head's
// lists, go.mod, go.sum and plugin lockfile, in the CI runner image, which
// has crane, go and npm. The pod holds a package token of the store, minted
// for the run and revoked when it ends, and egress to the upstreams and the
// store, so factoryd keeps no egress to the internet and the pod never holds
// the forge's own login; its namespace and the token's Secret die with the
// run.
type UpstreamPod struct {
	Kube Kube
	// Forgejo mints and revokes the run's token; OpenBao holds the site
	// admin's login that does it, which never leaves factoryd.
	Forgejo *Forgejo
	OpenBao SecretReader
	// Namespace is factoryd's own, whose pull secret the pod's namespace
	// copies.
	Namespace  string
	PullSecret string
	// RunnerImage is the CI runner image at the digest factoryd pins
	// (CI_RUNNER_IMAGE).
	RunnerImage string
	// WorkerImage is the worker image at the digest factoryd pins
	// (WORKER_IMAGE), which carries agentdoc and the pinned opencode.
	WorkerImage string
	// Commit is the code commit factoryd and its images were built from
	// (FACTORY_COMMIT): the sources the worker image's agentdoc reads.
	Commit string
	// StoreHost is the store's public host (REGISTRY_HOST), which in-cluster
	// DNS answers with the edge gateway.
	StoreHost string
	Scrub     *redact.Scrubber
	// Poll is the wait between reads of the pod's phase; zero is 2 s.
	Poll time.Duration

	sweepMu    sync.Mutex
	tokenSwept time.Time
}

// Copy runs the pod over files, each path of upstreamHeadFiles and
// upstreamScripts with its bytes, and returns the findings: each line a
// script could not copy, as it printed it, and each line whose host the
// pod's egress does not admit. A run that fails returns the pod's exit and
// its last log lines, scrubbed.
func (u *UpstreamPod) Copy(ctx context.Context, files map[string][]byte) ([]string, error) {
	findings := unadmittedLines(files)
	admin, err := adminAuth(ctx, u.OpenBao)
	if err == nil {
		err = u.ensureUser(ctx, admin)
	}
	if err != nil {
		return findings, u.scrubbed(err, "")
	}
	var got []string
	job := podRun{pod: upstreamPodName, container: "copy", image: u.RunnerImage, imageEnv: "CI_RUNNER_IMAGE", program: upstreamProgram, files: files,
		login: &podLogin{user: UpstreamUser, prefix: upstreamTokenPrefix, scopes: []string{"write:package"}}, egress: upstreamEgressSpec(u.StoreHost), env: []any{map[string]any{"name": "UPSTREAM_STORE", "value": u.StoreHost + "/" + upstreamOrg}},
		deadline: upstreamDeadline}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		tail, err := u.Kube.PodLogTail(ctx, ns, upstreamPodName, upstreamTailLines)
		if err != nil {
			return fmt.Errorf("read the copy pod's log (phase %s, exit %d): %w", phase, exit, err)
		}
		for _, l := range strings.Split(tail, "\n") {
			if f, ok := strings.CutPrefix(l, upstreamFinding); ok {
				got = append(got, f)
			}
		}
		// a script exits 1 when it could not copy a line, which it then
		// names; a failure that names none is the pod's own
		if phase != "Succeeded" && len(got) == 0 {
			return fmt.Errorf("the upstream copy pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
				strings.Join(lastLines(tail, upstreamReasonLines), " | "), u.state(ctx, ns, upstreamPodName))
		}
		return nil
	})
	if err != nil {
		got = nil
	}
	for _, f := range got {
		findings = append(findings, u.scrub(f, token))
	}
	return findings, u.scrubbed(err, token)
}

// Bump runs the weekly bump's lookup, upstream-bump in the runner image,
// over files, each path of bump.Files with main's bytes, and refused, the
// pins the store did not take with why, and returns what it hands back:
// the files it changed and the pull request's text. The pod holds no
// login, since the lookup writes nothing to the store, and reaches the
// makers' hosts of bumpFQDNs alone.
func (u *UpstreamPod) Bump(ctx context.Context, files map[string][]byte, refused map[string]string) (bump.Result, error) {
	var res bump.Result
	if refused == nil {
		refused = map[string]string{}
	}
	in := maps.Clone(files)
	var err error
	if in[bumpRefused], err = json.Marshal(refused); err != nil {
		return res, err
	}
	job := podRun{pod: bumpPodName, container: "bump", image: u.RunnerImage, imageEnv: "CI_RUNNER_IMAGE", program: bumpProgram, files: in, egress: bumpEgressSpec(),
		env: []any{
			map[string]any{"name": "GOTOOLCHAIN", "value": "local"},
			// the lookup reads the outside world's latest, so its go get
			// overrides the image's Athens proxy and its sumdb
			map[string]any{"name": "GOPROXY", "value": "https://proxy.golang.org"},
			map[string]any{"name": "GOSUMDB", "value": "sum.golang.org"},
		},
		deadline: bumpDeadline}
	_, err = u.run(ctx, job, AdminAuth{}, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase != "Succeeded" {
			return fmt.Errorf("the bump pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
				strings.Join(lastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, bumpPodName))
		}
		res, err = bump.DecodeResult(log)
		return err
	})
	return res, u.scrubbed(err, "")
}

// wholeLog is the ended pod of job's log, at most resultLogBytes of it:
// what its program printed and the result it ends with.
func (u *UpstreamPod) wholeLog(ctx context.Context, ns string, job podRun, phase string, exit int32) (string, error) {
	rc, err := u.Kube.PodLog(ctx, ns, job.pod)
	if err == nil {
		defer rc.Close()
		var b []byte
		if b, err = io.ReadAll(io.LimitReader(rc, resultLogBytes)); err == nil {
			return string(b), nil
		}
	}
	return "", fmt.Errorf("read the %s pod's log (phase %s, exit %d): %w", job.container, phase, exit, err)
}

// Agentdoc runs agentdoc -check -result in the worker image over code
// read at Commit, the map and the card flow of docs, and policy, the policy
// tree's files; urlOf is a repository's clone URL. The pod holds a read
// token of the bot on code and docs alone, minted for the run, and reaches
// the forge alone: it writes nothing. It returns what a regeneration
// writes that differs from docs' files, by their path under docs' root,
// and the map's files it drops, both empty when the map and the card flow
// are current, their pins aside. A run that fails returns the pod's exit
// and its last log lines, scrubbed, for good when agentdoc itself refused
// or handed back a path outside the map and the card flow; code without
// Commit is refused for good.
func (u *UpstreamPod) Agentdoc(ctx context.Context, code, docs Repo, urlOf func(Repo) string, policy map[string][]byte) (agentdoc.Result, error) {
	tree, err := tarball(policy)
	if err != nil {
		return agentdoc.Result{}, err
	}
	git, err := url.Parse(urlOf(code))
	if err != nil {
		return agentdoc.Result{}, err
	}
	admin, err := adminAuth(ctx, u.OpenBao)
	if err != nil {
		return agentdoc.Result{}, u.scrubbed(err, "")
	}
	var res agentdoc.Result
	refused, missing := false, false
	job := podRun{pod: agentdocPodName, container: "agentdoc", image: u.WorkerImage, imageEnv: "WORKER_IMAGE", program: agentdocProgram, files: map[string][]byte{"policy": []byte(tree)},
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: agentdocTokenPrefix, scopes: []string{"read:repository"}, repos: []Repo{code, docs}},
		egress: agentdocEgressSpec(git.Hostname()),
		env: []any{
			map[string]any{"name": "HOME", "value": "/home/runner"},
			map[string]any{"name": "CODE_URL", "value": urlOf(code)},
			map[string]any{"name": "CODE_COMMIT", "value": u.Commit},
			map[string]any{"name": "DOCS_URL", "value": urlOf(docs)},
			map[string]any{"name": "OPENCODE_DISABLE_AUTOUPDATE", "value": "1"},
			map[string]any{"name": "OPENCODE_DISABLE_MODELS_FETCH", "value": "1"},
			map[string]any{"name": "OPENCODE_DISABLE_LSP_DOWNLOAD", "value": "1"},
		},
		deadline: agentdocDeadline}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase == "Succeeded" {
			if res, err = agentdoc.DecodeResult(log); err != nil {
				return fmt.Errorf("the agentdoc pod's log: %w", err)
			}
			return nil
		}
		// agentdoc exits 1 with its reason when it refuses
		lines := strings.Split(log, "\n")
		refused = exit == 1 && slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "agentdoc: ") })
		missing = slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "not our ref") })
		return fmt.Errorf("the agentdoc pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
			strings.Join(lastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, agentdocPodName))
	})
	err = u.scrubbed(err, token)
	switch {
	case missing:
		return agentdoc.Result{}, terminalError("the agentdoc pass runs on the project that holds factoryd's code: %s does not hold commit %s", code, u.Commit)
	case refused:
		// agentdoc refuses the same code on every retry
		return agentdoc.Result{}, terminalError("%v", err)
	case err != nil:
		return agentdoc.Result{}, err
	}
	out := agentdoc.Result{Files: map[string]string{}}
	for p, text := range res.Files {
		rel, ok := docsPath(p)
		if !ok {
			return agentdoc.Result{}, terminalError("the agentdoc pod handed back %s, which is no file of the map or the card flow", p)
		}
		out.Files[rel] = text
	}
	for _, p := range res.Gone {
		rel, ok := docsPath(p)
		if !ok {
			return agentdoc.Result{}, terminalError("the agentdoc pod dropped %s, which is no file of the map", p)
		}
		out.Gone = append(out.Gone, rel)
	}
	return out, nil
}

// docsPath is p, a path agentdoc names in the pod's clone of the document
// repository, under that repository's root; false for a path outside the
// map and the card flow.
func docsPath(p string) (string, bool) {
	rel, ok := strings.CutPrefix(p, agentdocDocs)
	return rel, ok && path.Clean(rel) == rel && (rel == "docs/card-flow.md" || strings.HasPrefix(rel, "docs/agents/"))
}

// tarball is files at their paths in a gzipped tar, base64 for a Secret.
func tarball(files map[string][]byte) (string, error) {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			return "", err
		}
		if _, err := tw.Write(files[name]); err != nil {
			return "", err
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

func (u *UpstreamPod) scrubbed(err error, secret string) error {
	if err == nil {
		return nil
	}
	return errors.New(u.scrub(err.Error(), secret))
}

func (u *UpstreamPod) scrub(s, secret string) string {
	sc := u.Scrub
	if sc == nil {
		sc = redact.New()
	}
	return redact.New(secret).String(sc.String(s))
}

// podRun is one run of a pod: its name, image and the variable that pins
// it, program and the files it reads, the egress its policy admits, its
// env and its bound, and the token it holds, nil for none.
type podRun struct {
	pod, container, image, imageEnv, program string
	files                                    map[string][]byte
	login                                    *podLogin
	egress                                   map[string]any
	env                                      []any
	deadline                                 time.Duration
}

// podLogin is the token a run mints for its pod and revokes at its end:
// its user, the prefix of its name, which the run's suffix completes, its
// scopes and the repositories it is limited to, none for no limit.
type podLogin struct {
	user, prefix string
	scopes       []string
	repos        []Repo
}

// runLogins are the users and name prefixes of the tokens runs mint: the
// copy's package token and the agentdoc pod's read token of the bot.
func (u *UpstreamPod) runLogins() []podLogin {
	return []podLogin{{user: UpstreamUser, prefix: upstreamTokenPrefix}, {user: u.Forgejo.BotUser, prefix: agentdocTokenPrefix}}
}

// run runs job in a namespace of its own and hands the ended pod to read,
// before the namespace goes. It returns the token it minted, for the
// caller's scrub.
func (u *UpstreamPod) run(ctx context.Context, job podRun, admin AdminAuth, read func(ns, phase string, exit int32) error) (token string, err error) {
	if !strings.Contains(job.image, "@sha256:") {
		return "", fmt.Errorf("the %s pod's image %q carries no digest: pin %s as name@sha256:<digest>, which a roll writes", job.container, job.image, job.imageEnv)
	}
	u.Sweep(ctx, true)
	suffix := runSuffix()
	id, ns := "upstream-"+suffix, upstreamNamespacePrefix+suffix
	var tokenName string
	if job.login != nil {
		tokenName = job.login.prefix + suffix
	}
	labels := map[string]string{
		"factory.ai/task":                    id,
		UpstreamLabel:                        "true",
		"pod-security.kubernetes.io/enforce": "restricted",
	}
	// the namespace comes before the token: a token with no live namespace is
	// a run's leftover, which the sweep revokes at once
	if err := createFactorydNamespace(ctx, u.Kube, u.Namespace, ns, labels); err != nil {
		return "", err
	}
	minted := false
	// the run's end, or its context's, takes the token and the namespace,
	// each on a context of its own
	defer func() {
		if minted {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			if _, err := u.Forgejo.AdminDeleteTokens(rctx, admin, job.login.user, tokenName); err != nil {
				log.Printf("upstream copy: revoke token %s: %v", tokenName, err)
			}
			cancel()
		}
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := u.Kube.DeleteNamespace(dctx, ns); err != nil && !errors.Is(err, ErrNotFound) {
			log.Printf("upstream copy: delete namespace %s: %v", ns, err)
		}
	}()
	data := map[string]string{}
	for p, b := range job.files {
		data[path.Base(p)] = string(b)
	}
	if l := job.login; l != nil {
		token, err = u.Forgejo.AdminMintToken(ctx, admin, l.user, tokenName, l.scopes, l.repos)
		if err != nil {
			return "", fmt.Errorf("mint the %s pod's token: %w", job.container, err)
		}
		minted = true
		data["user"], data["password"] = l.user, token
	}
	steps := []ciSetupStep{
		{"egress policy", func() error {
			return u.Kube.CreateCiliumNetworkPolicy(ctx, ns, "upstream-egress", job.egress)
		}},
		// the token reaches the pod as a file of a Secret that dies with its
		// namespace, as the CI runner's registration token does, never in the
		// stored pod spec or an env value; the files ride beside it, some
		// 80 KB of the 1 MiB a Secret holds
		{"login secret", func() error {
			return u.Kube.CreateSecret(ctx, ns, upstreamSecretName, "", data)
		}},
		{"pull secret", func() error {
			return copyPullSecret(ctx, u.Kube, u.Namespace, u.PullSecret, ns)
		}},
	}
	if err := runSetupSteps(ctx, steps); err != nil {
		return token, err
	}
	if err := u.Kube.CreatePod(ctx, ns, job.pod, u.podSpec(job)); err != nil {
		return token, fmt.Errorf("create the %s pod: %w", job.container, err)
	}
	phase, exit, err := u.wait(ctx, ns, job)
	if err != nil {
		return token, err
	}
	return token, read(ns, phase, exit)
}

// ensureUser keeps the user the copy runs as and its team of package write
// in the organisation that holds the upstream images, and in no other. A
// token of the site admin would write every owner's packages. A registry
// bearer drawn from a token at /v2/token stays valid up to 24 hours after the
// token's revocation (Forgejo 17.0.1's bearer lifetime), so this user's narrow
// rights are the bound, and the revocation only ends new bearers.
func (u *UpstreamPod) ensureUser(ctx context.Context, admin AdminAuth) error {
	if _, err := u.Forgejo.AdminEnsureUser(ctx, admin, UpstreamUser); err != nil {
		return fmt.Errorf("the copy's user %s: %w", UpstreamUser, err)
	}
	if _, err := u.Forgejo.AdminEnsurePackageTeam(ctx, admin, upstreamOrg, upstreamTeam, UpstreamUser); err != nil {
		return fmt.Errorf("the copy's package team %s of %s: %w", upstreamTeam, upstreamOrg, err)
	}
	return nil
}

// runSuffix names a run: its start time leads, so a later sweep can tell a
// run left behind.
func runSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%d-%s", time.Now().Unix(), hex.EncodeToString(b))
}

// state is what the pod's diagnosis says of it, led by " (": its phase, its
// reason and message, and what it waits on; "" when nothing can be read.
func (u *UpstreamPod) state(ctx context.Context, ns, pod string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	d, err := u.Kube.PodDiagnosis(ctx, ns, pod)
	if err != nil {
		return ""
	}
	parts := []string{"phase " + d.Phase}
	if d.Reason != "" {
		parts = append(parts, strings.TrimSpace(d.Reason+" "+d.Message))
	}
	if w := waitsOn(d); w != "" {
		parts = append(parts, w)
	}
	if e, err := u.Kube.NewestPodEvent(ctx, ns, pod); err == nil && e != "" {
		parts = append(parts, "newest event "+e)
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// startedAt is when the run named by name began, read from its suffix.
func startedAt(name, prefix string) (time.Time, bool) {
	started, _, _ := strings.Cut(strings.TrimPrefix(name, prefix), "-")
	at, err := strconv.ParseInt(started, 10, 64)
	return time.Unix(at, 0), err == nil && strings.HasPrefix(name, prefix)
}

// Sweep deletes the namespaces an earlier run left behind (a failed delete):
// those begun more than the longest run plus 5 minutes ago, another run's
// live one being younger. It revokes each token a run minted (runLogins)
// whose run has no live namespace, at once: a restart or a failed revoke
// leaves one.
// The CI spawner's reconcile pass calls it every tick for the namespaces; the
// tokens are listed at most every 10 minutes, or when force is set (a run's
// start, factoryd's boot). A run's namespace exists before its token does, so
// the tokens are listed before the namespaces.
func (u *UpstreamPod) Sweep(ctx context.Context, force bool) {
	var admin AdminAuth
	var tokens [][]string
	u.sweepMu.Lock()
	due := (force || time.Since(u.tokenSwept) >= upstreamTokenSweepEvery) && u.Forgejo != nil
	if due {
		u.tokenSwept = time.Now()
	}
	u.sweepMu.Unlock()
	if due {
		var err error
		if admin, err = adminAuth(ctx, u.OpenBao); err != nil {
			log.Printf("upstream copy: list the runs' tokens: %v", err)
			due = false
		}
	}
	if due {
		var errs []error
		for _, l := range u.runLogins() {
			names, err := u.Forgejo.AdminTokenNames(ctx, admin, l.user)
			if err != nil {
				names = nil
			}
			// no copy user yet, before the first run: nothing to revoke
			if err != nil && !errors.Is(err, ErrNotFound) {
				errs = append(errs, fmt.Errorf("%s: %w", l.user, err))
			}
			tokens = append(tokens, names)
		}
		if err := errors.Join(errs...); err != nil {
			log.Printf("upstream copy: list the runs' tokens: %v", err)
		}
	}
	infos, err := u.Kube.ListNamespacesByLabel(ctx, UpstreamLabel, "true")
	if err != nil {
		log.Printf("upstream copy: list namespaces: %v", err)
		return
	}
	live := map[string]bool{}
	for _, info := range infos {
		if info.Terminating {
			continue
		}
		if at, ok := startedAt(info.Name, upstreamNamespacePrefix); ok && time.Since(at) < upstreamSweepAge() {
			live[info.Name] = true
			continue
		}
		if err := u.Kube.DeleteNamespace(ctx, info.Name); err != nil && !errors.Is(err, ErrNotFound) {
			log.Printf("upstream copy: delete the old namespace %s: %v", info.Name, err)
		}
	}
	if !due {
		return
	}
	for i, l := range u.runLogins() {
		for _, name := range tokens[i] {
			suffix, ok := strings.CutPrefix(name, l.prefix)
			if !ok || live[upstreamNamespacePrefix+suffix] {
				continue
			}
			if _, err := u.Forgejo.AdminDeleteTokens(ctx, admin, l.user, name); err != nil {
				log.Printf("upstream copy: revoke the leftover token %s of %s: %v", name, l.user, err)
			}
		}
	}
}

// wait returns the pod's final phase and its exit code. It ends at the
// job's bound with the pod's state: a pod that never starts says why.
func (u *UpstreamPod) wait(ctx context.Context, ns string, job podRun) (string, int32, error) {
	poll := u.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	bound := job.deadline + upstreamStartGrace
	runCtx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	for {
		phase, exit, _, err := u.Kube.PodStatus(runCtx, ns, job.pod)
		if err != nil && ctx.Err() == nil && runCtx.Err() == nil {
			return "", -1, fmt.Errorf("read the %s pod: %w", job.container, err)
		}
		if err == nil && (phase == "Succeeded" || phase == "Failed") {
			return phase, exit, nil
		}
		select {
		case <-ctx.Done():
			return "", -1, fmt.Errorf("waiting for the %s pod: %w%s", job.container, ctx.Err(), u.state(ctx, ns, job.pod))
		case <-runCtx.Done():
			// the run's own end shows as the bound's too: it is told as itself
			if err := ctx.Err(); err != nil {
				return "", -1, fmt.Errorf("waiting for the %s pod: %w%s", job.container, err, u.state(ctx, ns, job.pod))
			}
			return "", -1, fmt.Errorf("the %s pod did not end within %s%s", job.container, bound, u.state(ctx, ns, job.pod))
		case <-time.After(poll):
		}
	}
}

func (u *UpstreamPod) podSpec(job podRun) map[string]any {
	pullSecrets := []any{}
	if u.PullSecret != "" {
		pullSecrets = append(pullSecrets, map[string]any{"name": u.PullSecret})
	}
	return requestEmptyDirs(map[string]any{
		"metadata": map[string]any{"labels": map[string]string{"app.kubernetes.io/name": job.pod}},
		"spec": map[string]any{
			"restartPolicy":                "Never",
			"activeDeadlineSeconds":        int64(job.deadline / time.Second),
			"runtimeClassName":             "gvisor",
			"automountServiceAccountToken": false,
			"securityContext": map[string]any{
				"seccompProfile": map[string]any{"type": "RuntimeDefault"},
			},
			"imagePullSecrets":              pullSecrets,
			"terminationGracePeriodSeconds": 30,
			"dnsConfig":                     map[string]any{"options": []any{map[string]any{"name": "ndots", "value": "1"}}},
			"containers": []any{map[string]any{
				"name":    job.container,
				"image":   job.image,
				"command": []any{"bash", "-c", job.program},
				"env":     job.env,
				"resources": map[string]any{
					"requests": map[string]any{"cpu": "250m", "memory": "512Mi"},
					"limits":   map[string]any{"cpu": "2", "memory": "2Gi"},
				},
				"volumeMounts": []any{
					map[string]any{"name": "login", "mountPath": upstreamSecretDir, "readOnly": true},
					map[string]any{"name": "tmp", "mountPath": "/tmp"},
					map[string]any{"name": "home", "mountPath": "/home/runner"},
				},
				"securityContext": ciSecurityContext(),
			}},
			"volumes": []any{
				map[string]any{"name": "login", "secret": map[string]any{"secretName": upstreamSecretName}},
				// the work directory: the files a run downloads stay until it
				// ends, beside the two tarballs
				map[string]any{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "2Gi"}},
				// HOME: crane's login, npm's logs and go's module cache, which
				// starts empty (275 MB for the go.sum of 2026-11-24)
				map[string]any{"name": "home", "emptyDir": map[string]any{"sizeLimit": "1Gi"}},
			},
		},
	})
}

// upstreamEgressSpec admits the copy pod to the upstreams by name on 443, to
// the store's public host, which in-cluster DNS answers with the edge
// gateway, and DNS for those names. It reaches the store as a build job's
// runner does: the gateway, entity ingress, on 443, and Forgejo's HTTP port,
// the gateway's upstream leg, which the gateway's Envoy holds to this
// policy.
func upstreamEgressSpec(storeHost string) map[string]any {
	dns := append(append([]any{}, upstreamFQDNs...), matchNames(storeHost)...)
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": upstreamPodName},
		},
		"egress": []any{forgejoHTTPEgress(), fqdnEgress(upstreamFQDNs), edgeGatewayEgress(), dnsEgress(dns)},
	}
}

// uncopiedPin is the pin that copy finding f names, and why. Each script's
// fail prints <script>: <pin>: <why>, the pin an image line's reference or
// a file's store path, <package>/<version>/<file>.
func uncopiedPin(f string) (pin, why string, ok bool) {
	for _, script := range []string{"upstream-copy: ", "upstream-files: "} {
		if rest, found := strings.CutPrefix(f, script); found {
			return strings.Cut(rest, ": ")
		}
	}
	return "", "", false
}

// unadmittedLines are the findings for the lines of the lists whose host the
// pod's egress does not admit: an image line's registry, docker.io's being
// index.docker.io as crane names it, and an https line's URL host. A line of neither
// list's shape is the copy scripts' to refuse.
func unadmittedLines(files map[string][]byte) []string {
	var out []string
	check := func(list, ref string) {
		var host string
		if u, err := url.Parse(ref); err == nil && u.Scheme == "https" {
			host = u.Hostname()
		} else if host, _, _ = strings.Cut(ref, "/"); host == "docker.io" {
			host = "index.docker.io"
		}
		if !admits(upstreamFQDNs, host) {
			out = append(out, fmt.Sprintf("%s: %s names %s, outside the copy's egress: a commit adds the host to upstreamFQDNs in internal/factoryd/upstream_pod.go", list, ref, host))
		}
	}
	images, _ := pins.ParseImages(string(files[upstreamImagesPath]))
	for _, l := range images {
		check(upstreamImagesPath, l.Ref)
	}
	downloads, _ := pins.ParseFiles(string(files[upstreamFilesPath]))
	for _, l := range downloads {
		check(upstreamFilesPath, l.URL)
	}
	return out
}

// admits says whether an entry of fqdns admits host: a matchPattern's `*`
// stands inside one DNS label, as Cilium's does.
func admits(fqdns []any, host string) bool {
	for _, e := range fqdns {
		m := e.(map[string]any)
		if m["matchName"] == host {
			return true
		}
		if p, ok := m["matchPattern"].(string); ok && strings.Count(p, ".") == strings.Count(host, ".") {
			if ok, _ := path.Match(p, host); ok {
				return true
			}
		}
	}
	return false
}
