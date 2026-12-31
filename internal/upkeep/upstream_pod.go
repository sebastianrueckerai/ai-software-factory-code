package upkeep

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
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

	"go.temporal.io/sdk/temporal"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const (
	upstreamPodName    = "upstream-copy"
	upstreamSecretName = "upstream-copy-login" // #nosec G101 -- a secret's name
	// UpstreamUser is the Forgejo user the copy writes as: it belongs to a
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

// How long a copy pod, an update pod and an agentdoc pod may run, how long
// its start may take on top of that, and the age past which a namespace or
// token of a run is its leftover: the longest run plus 5 minutes.
// Variables so a test shortens them.
var (
	upstreamDeadline   = 25 * time.Minute
	updateDeadline     = 15 * time.Minute
	agentdocDeadline   = 20 * time.Minute
	upstreamStartGrace = 2 * time.Minute
	upstreamSweepSlack = 5 * time.Minute
)

// How much of an update pod's or an agentdoc pod's log factoryd reads,
// which ends with the result (the map and the card flow are about 1.2 MB).
const resultLogBytes = 16 << 20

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
OPENCODE_BAKE=/opt/opencode-home/.config/opencode exec agentdoc -check -result -out ` + agentdocDocs + `docs/agents -flow ` + agentdocDocs + `docs/card-flow.md -policy ../policy -opencode opencode
`

func upstreamSweepAge() time.Duration {
	return upstreamDeadline + upstreamStartGrace + upstreamSweepSlack
}

// upstreamFQDNs are the hosts the scripts' tools dial: the registries of
// upstream-images.txt as crane names them (docker.io is index.docker.io),
// their token realms and where they redirect an API call or a blob; the
// hosts the https lines of both lists download from and where github.com,
// go.dev and cloud.debian.org redirect a download; and the npm registry,
// which fills the plugin's tarball. The Go modules come from Athens.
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
	map[string]any{"matchName": "dl.k8s.io"},
	map[string]any{"matchName": "nodejs.org"},
	map[string]any{"matchName": "www.postgresql.org"},
	map[string]any{"matchName": "cloud.debian.org"},
	map[string]any{"matchPattern": "*.ftp.acc.umu.se"},
	map[string]any{"matchName": "registry.npmjs.org"},
}

// upstreamHeadFiles are a head's files the copy reads: the two lists and the
// inputs of the Go module and npm tarballs. upstreamScripts copy them, main's
// own: the pod runs no file of the head.
var (
	upstreamHeadFiles = []string{upstreamImagesPath, upstreamFilesPath, "go.mod", "go.sum", "opencode-plugin/package.json", "opencode-plugin/package-lock.json"}
	upstreamScripts   = []string{"scripts/upstream-copy", "scripts/upstream-files"}
)

// upstreamProgram is the pod's program: the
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

// UpstreamPod copies what a pushed head, main included, adds to the factory's
// build inputs into the store, before the head's checks, and the files of a
// project's sandbox image before its build, in a one-shot pod of its own:
// main's scripts/upstream-copy and scripts/upstream-files over the head's
// lists, go.mod, go.sum and plugin lockfile, in the CI runner image, which
// has crane, go and npm. The pod holds a package token of the store, minted
// for the run and revoked when it ends, and egress to the upstreams, Athens
// and the store, so factoryd keeps no egress to the internet and the pod
// never holds the forge's own login; its namespace and the token's Secret
// die with the run.
type UpstreamPod struct {
	Kube kube.Kube
	// Forgejo mints and revokes the run's token; OpenBao holds the site
	// admin's login that does it, which never leaves factoryd.
	Forgejo *forge.Forgejo
	OpenBao forge.SecretReader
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
	// Begin takes the room of a pod on a node, or holds the pod's start back
	// while a part moves (Placer.Begin); nil does neither.
	Begin func(ctx context.Context, pod string, need kube.PodNeed) (node string, release func(), why string, err error)
	// MainPriority is the priority class of the copy of main's inputs, the
	// one of main's CI pods (chain.CIConfig.MainPriority); "" for none.
	MainPriority string
	// Poll is the wait between reads of the pod's phase, zero is 2 s.
	Poll time.Duration

	sweepMu    sync.Mutex
	tokenSwept time.Time
}

// upstreamEnv is the copy pod's env: the store, and the module proxy its
// egress admits for the go-modules tarball, Athens, which serves every
// module from its own cache: proxy.golang.org redirects a download to
// storage.googleapis.com, which no pod but Athens reaches.
func upstreamEnv(storeHost string) []any {
	return append([]any{map[string]any{"name": "UPSTREAM_STORE", "value": storeHost + "/" + upstreamOrg}}, proxyEnv()...)
}

// Copy runs the pod over files, each path of upstreamHeadFiles and
// upstreamScripts with its bytes, and returns the findings: each line a
// script could not copy, as it printed it, and each line whose host the
// pod's egress does not admit. A run that fails returns the pod's exit and
// its last log lines, scrubbed.
func (u *UpstreamPod) Copy(ctx context.Context, files map[string][]byte) ([]string, error) {
	return u.copy(ctx, files, "")
}

// CopyMain is Copy for the inputs that main holds, which every merge waits for.
func (u *UpstreamPod) CopyMain(ctx context.Context, files map[string][]byte) ([]string, error) {
	return u.copy(ctx, files, u.MainPriority)
}

func (u *UpstreamPod) copy(ctx context.Context, files map[string][]byte, priority string) ([]string, error) {
	findings := unadmittedLines(files)
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err == nil {
		err = u.ensureUser(ctx, admin)
	}
	if err != nil {
		return findings, u.scrubbed(err, "")
	}
	var got []string
	job := podRun{pod: upstreamPodName, container: "copy", image: u.RunnerImage, imageEnv: "CI_RUNNER_IMAGE", program: upstreamProgram, files: files, priority: priority,
		login: &podLogin{user: UpstreamUser, prefix: upstreamTokenPrefix, scopes: []string{"write:package"}}, egress: upstreamEgressSpec(u.StoreHost), env: upstreamEnv(u.StoreHost),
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
				strings.Join(factoryd.LastLines(tail, upstreamReasonLines), " | "), u.state(ctx, ns, upstreamPodName))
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

// WholeLog is the ended pod of job's log, at most resultLogBytes of it:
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
func (u *UpstreamPod) Agentdoc(ctx context.Context, code, docs kernel.Repo, urlOf func(kernel.Repo) string, policy map[string][]byte) (agentdoc.Result, error) {
	tree, err := chain.Tarball(policy)
	if err != nil {
		return agentdoc.Result{}, err
	}
	git, err := url.Parse(urlOf(code))
	if err != nil {
		return agentdoc.Result{}, err
	}
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return agentdoc.Result{}, u.scrubbed(err, "")
	}
	var res agentdoc.Result
	refused, missing := false, false
	job := podRun{pod: agentdocPodName, container: "agentdoc", image: u.WorkerImage, imageEnv: "WORKER_IMAGE", program: agentdocProgram, files: map[string][]byte{"policy": []byte(tree)},
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: agentdocTokenPrefix, scopes: []string{"read:repository"}, repos: []kernel.Repo{code, docs}},
		egress: forgeOnlyEgressSpec(agentdocPodName, git.Hostname()),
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
			strings.Join(factoryd.LastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, agentdocPodName))
	})
	err = u.scrubbed(err, token)
	switch {
	case missing:
		return agentdoc.Result{}, activityio.TerminalError("the agentdoc pass runs on the project that holds factoryd's code: %s does not hold commit %s", code, u.Commit)
	case refused:
		// agentdoc refuses the same code on every retry
		return agentdoc.Result{}, activityio.TerminalError("%v", err)
	case err != nil:
		return agentdoc.Result{}, err
	}
	out := agentdoc.Result{Files: map[string]string{}}
	for p, text := range res.Files {
		rel, ok := docsPath(p)
		if !ok {
			return agentdoc.Result{}, activityio.TerminalError("the agentdoc pod handed back %s, which is no file of the map or the card flow", p)
		}
		out.Files[rel] = text
	}
	for _, p := range res.Gone {
		rel, ok := docsPath(p)
		if !ok {
			return agentdoc.Result{}, activityio.TerminalError("the agentdoc pod dropped %s, which is no file of the map", p)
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

func (u *UpstreamPod) scrubbed(err error, secret string) error {
	if err == nil || errors.As(err, new(errPaused)) {
		return err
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
// env and its bound, the token it holds, nil for none, where its home
// directory is mounted, /home/runner when empty, its priority class, "" for
// none, and the node whose room it took, "" for none.
type podRun struct {
	pod, container, image, imageEnv, program, home string
	priority, node                                 string
	files                                          map[string][]byte
	login                                          *podLogin
	egress                                         map[string]any
	env                                            []any
	deadline                                       time.Duration
}

// podLogin is the token a run mints for its pod and revokes at its end:
// its user, the prefix of its name, which the run's suffix completes, its
// scopes and the repositories it is limited to, none for no limit.
type podLogin struct {
	user, prefix string
	scopes       []string
	repos        []kernel.Repo
}

// runLogins are the users and name prefixes of the tokens runs mint: the
// copy's package token and the read tokens of the bot of the agentdoc pod,
// the update pod, the scan pod and the two code-review pods.
func (u *UpstreamPod) runLogins() []podLogin {
	return []podLogin{{user: UpstreamUser, prefix: upstreamTokenPrefix}, {user: u.Forgejo.BotUser, prefix: agentdocTokenPrefix}, {user: u.Forgejo.BotUser, prefix: updateTokenPrefix},
		{user: u.Forgejo.BotUser, prefix: scanTokenPrefix}, {user: UpstreamUser, prefix: databaseTokenPrefix}, {user: u.Forgejo.BotUser, prefix: codeReviewTokenPrefix}, {user: u.Forgejo.BotUser, prefix: findingsTokenPrefix}}
}

// run runs job in a namespace of its own and hands the ended pod to read,
// before the namespace goes. It returns the token it minted, for the
// caller's scrub.
func (u *UpstreamPod) run(ctx context.Context, job podRun, admin forge.AdminAuth, read func(ns, phase string, exit int32) error) (token string, err error) {
	if !strings.Contains(job.image, "@sha256:") {
		return "", fmt.Errorf("the %s pod's image %q carries no digest: pin %s as name@sha256:<digest>, which a roll writes", job.container, job.image, job.imageEnv)
	}
	u.Sweep(ctx, true)
	suffix := runSuffix()
	id, ns := "upstream-"+suffix, factoryd.UpstreamNamespacePrefix+suffix
	var tokenName string
	if job.login != nil {
		tokenName = job.login.prefix + suffix
	}
	if u.Begin != nil {
		node, release, why, err := u.Begin(ctx, ns+"/"+job.pod, factoryd.PodNeedOf(u.podSpec(job)))
		if err != nil {
			return "", fmt.Errorf("the pause of a part's move: %w", err)
		}
		if why != "" {
			return "", errPaused{fmt.Sprintf("the %s pod did not start: it %s", job.container, why)}
		}
		defer release()
		job.node = node
	}
	labels := map[string]string{
		"factory.ai/task":                    id,
		UpstreamLabel:                        "true",
		"pod-security.kubernetes.io/enforce": "restricted",
	}
	// the namespace comes before the token: a token with no live namespace is
	// a run's leftover, which the sweep revokes at once
	if err := chain.CreateFactorydNamespace(ctx, u.Kube, u.Namespace, ns, labels); err != nil {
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
		if err := u.Kube.DeleteNamespace(dctx, ns); err != nil && !errors.Is(err, kernel.ErrNotFound) {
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
	steps := []chain.CISetupStep{
		{Name: "egress policy", Do: func() error {
			return u.Kube.CreateCiliumNetworkPolicy(ctx, ns, "upstream-egress", job.egress)
		}},
		// the token reaches the pod as a file of a Secret that dies with its
		// namespace, as the CI runner's registration token does, never in the
		// stored pod spec or an env value; the files ride beside it, some
		// 80 KB of the 1 MiB a Secret holds
		{Name: "login secret", Do: func() error {
			return u.Kube.CreateSecret(ctx, ns, upstreamSecretName, "", data)
		}},
		{Name: "pull secret", Do: func() error {
			return factoryd.CopyPullSecret(ctx, u.Kube, u.Namespace, u.PullSecret, ns)
		}},
	}
	if err := chain.RunSetupSteps(ctx, steps); err != nil {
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

// errPaused is why a pod did not start: the pause of a part's move holds it back.
// No run waits for the pause, whose end may be days away: the workflow of an
// activity does (taskflow.OverPauses), and the next turn of a pass looks again.
type errPaused struct{ why string }

func (e errPaused) Error() string { return e.why }

// heldByPause is the activity f with an errPaused as the error that its workflow
// waits on.
func heldByPause[In, Out any](f func(context.Context, In) (Out, error)) func(context.Context, In) (Out, error) {
	return func(ctx context.Context, in In) (Out, error) {
		out, err := f(ctx, in)
		if errors.As(err, new(errPaused)) {
			err = temporal.NewNonRetryableApplicationError(err.Error(), activityio.PauseHeldErrType, nil)
		}
		return out, err
	}
}

// AwaitPause waits until no part's move pauses the factory.
func (r *Jobs) AwaitPause(ctx context.Context) error {
	defer beat(ctx)()
	for {
		p, err := r.Parts.Pauses.Pause(ctx)
		if err == nil && p.CardID == "" {
			return nil
		}
		if err != nil {
			log.Printf("the pause of a part's move: %v", err)
		}
		if err := factoryd.Pause(ctx, factoryd.RollPoll); err != nil {
			return err
		}
	}
}

// ensureUser keeps the user the copy runs as and its team of package write
// in the organisation that holds the upstream images, and in no other. A
// token of the site admin would write every owner's packages. A registry
// bearer drawn from a token at /v2/token stays valid up to 24 hours after the
// token's revocation (Forgejo 17.0.1's bearer lifetime), so this user's narrow
// rights are the bound, and the revocation only ends new bearers.
func (u *UpstreamPod) ensureUser(ctx context.Context, admin forge.AdminAuth) error {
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
	if w := factoryd.WaitsOn(d); w != "" {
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
	var admin forge.AdminAuth
	var tokens [][]string
	u.sweepMu.Lock()
	due := (force || time.Since(u.tokenSwept) >= upstreamTokenSweepEvery) && u.Forgejo != nil
	if due {
		u.tokenSwept = time.Now()
	}
	u.sweepMu.Unlock()
	if due {
		var err error
		if admin, err = forge.AdminLogin(ctx, u.OpenBao); err != nil {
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
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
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
		if at, ok := startedAt(info.Name, factoryd.UpstreamNamespacePrefix); ok && time.Since(at) < upstreamSweepAge() {
			live[info.Name] = true
			continue
		}
		if err := u.Kube.DeleteNamespace(ctx, info.Name); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			log.Printf("upstream copy: delete the old namespace %s: %v", info.Name, err)
		}
	}
	if !due {
		return
	}
	for i, l := range u.runLogins() {
		if err := chain.RevokeRunTokens(ctx, u.Forgejo, admin, l.user, l.prefix, tokens[i], func(suffix string) bool {
			return live[factoryd.UpstreamNamespacePrefix+suffix]
		}); err != nil {
			log.Printf("upstream copy: revoke a leftover: %v", err)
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
	pod := map[string]any{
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
					// storage: what its two emptyDirs may fill
					"requests": map[string]any{"cpu": "250m", "memory": "512Mi", "ephemeral-storage": "3Gi"},
					"limits":   map[string]any{"cpu": "2", "memory": "2Gi"},
				},
				"volumeMounts": []any{
					map[string]any{"name": "login", "mountPath": upstreamSecretDir, "readOnly": true},
					map[string]any{"name": "tmp", "mountPath": "/tmp"},
					map[string]any{"name": "home", "mountPath": cmp.Or(job.home, "/home/runner")},
				},
				"securityContext": chain.CISecurityContext(),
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
	}
	spec := pod["spec"].(map[string]any)
	if job.priority != "" {
		spec["priorityClassName"] = job.priority
	}
	if job.node != "" {
		spec["affinity"] = kube.Prefers(job.node)
	}
	return pod
}

// upstreamEgressSpec admits the copy pod to the upstreams by name on 443,
// to Athens's HTTP port, to the store's public host, which in-cluster DNS answers with the edge
// gateway, and DNS for those names. It reaches the store as a build job's
// runner does: the gateway, entity ingress, on 443, and Forgejo's HTTP port,
// the gateway's upstream leg, which the gateway's Envoy holds to this
// policy.
func upstreamEgressSpec(storeHost string) map[string]any {
	dns := slices.Concat(upstreamFQDNs, chain.MatchNames(storeHost), chain.MatchNames(worker.AthensHost))
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": upstreamPodName},
		},
		"egress": []any{factoryd.ForgejoHTTPEgress(), factoryd.AthensEgress(), chain.FQDNEgress(upstreamFQDNs), chain.EdgeGatewayEgress(), chain.DNSEgress(dns)},
	}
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
			out = append(out, fmt.Sprintf("%s: %s names %s, outside the copy's egress: add the host to upstreamFQDNs in internal/upkeep/upstream_pod.go", list, ref, host))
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

// upstreamStatusContext is the commit status that names each line of a
// pull request's head the copy cannot make.
const upstreamStatusContext = "factory/upstream"

// CopyUpstreamHeads copies into the store what the head of each open pull
// request of the factory's own code repository (Jobs.Code) adds to the build
// inputs, before its checks read the store. The copy runs main's scripts with a
// login that writes the store, so no other project's main gets one.
// Each copy posts the status factory/upstream on the
// head: success when it made every line, failure naming the lines it could
// not make. The last copy's status stands, so a copy after a restart clears
// an earlier failure. A head with nothing to copy gets no status, as the
// checks gate reads whatever statuses a head carries and requires none by
// name. A head whose copy errors is tried again at the next pass.
func (r *Jobs) CopyUpstreamHeads(ctx context.Context) error {
	if r.Upstream == nil {
		return nil
	}
	// shortcut: the handled heads live in memory, so a restart looks at
	// every open head again.
	if r.copiedHeads == nil {
		r.copiedHeads = map[string]bool{}
	}
	prs, err := r.Forgejo.OpenPullRequests(ctx, r.Code.Owner, r.Code.Name)
	if err != nil {
		return err
	}
	open := map[string]bool{}
	var errs []error
	for _, pr := range prs {
		open[pr.HeadSHA] = true
		if r.copiedHeads[pr.HeadSHA] {
			continue
		}
		if err := r.copyPullRequestHead(ctx, r.Code, pr); err != nil {
			errs = append(errs, fmt.Errorf("%s#%d: %w", r.Code, pr.Number, err))
			continue
		}
		r.copiedHeads[pr.HeadSHA] = true
	}
	for head := range r.copiedHeads {
		if !open[head] {
			delete(r.copiedHeads, head)
		}
	}
	return errors.Join(errs...)
}

// copyPullRequestHead copies what pr's head adds over its merge base and
// posts the copy's status. A pull request's head is on its base
// repository.
func (r *Jobs) copyPullRequestHead(ctx context.Context, repo kernel.Repo, pr forge.PullRequestRef) error {
	findings, copied, err := r.copyUpstreamHead(ctx, repo, repo, pr.MergeBase, pr.HeadSHA)
	if err != nil || !copied {
		return err
	}
	status := forge.CommitStatus{State: "success", Context: upstreamStatusContext, Description: "the store holds every new line"}
	if len(findings) > 0 {
		status = forge.CommitStatus{State: "failure", Context: upstreamStatusContext, Description: strings.Join(findings, "; ")}
	}
	return r.Forgejo.CreateCommitStatus(ctx, repo.Owner, repo.Name, pr.HeadSHA, status)
}

// mainCopy is the last copy of main's build inputs: files, tried at main's
// commit head, ended at. why is what it could not copy, "" for nothing, since
// when copies have failed one after the other, and red the commit whose status
// the next good copy sets to success.
type mainCopy struct {
	head  string
	files map[string][]byte
	at    time.Time
	why   string
	since time.Time
	red   string
}

// mainCopyRetry is how long a copy of main that failed rests.
const mainCopyRetry = 10 * time.Minute

// CopyMain copies into the store every line of the lists of main of the
// factory's own code repository, once for each state of main's files and at
// factoryd's start: a push to main that no pull request brought, and a store
// that a rebuild left empty. A copy that fails is a failed status
// factory/upstream on main's head and runs again after mainCopyRetry. The next
// good one clears the status, also when another factoryd set it. Copies that keep failing raise an alert
// (RaiseCopy). It is a pass of its own: a copy that hangs holds no pull
// request's.
func (r *Jobs) CopyMain(ctx context.Context) error {
	if r.Upstream == nil {
		return nil
	}
	head, err := r.Forgejo.BranchHeadSHA(ctx, r.Code.Owner, r.Code.Name, kernel.MainBranch)
	if err != nil {
		return err
	}
	clock := r.Clock
	if clock == nil {
		clock = time.Now
	}
	last := r.copiedMain
	retry := last.why != "" && clock().Sub(last.at) >= mainCopyRetry
	if last.head == head && !retry {
		return nil
	}
	files, err := upstreamInputs(ctx, r.Forgejo, r.Code)
	if err != nil {
		return err
	}
	if !retry && maps.EqualFunc(files, last.files, bytes.Equal) {
		r.copiedMain.head = head
		return nil
	}
	findings, copyErr := r.Upstream.CopyMain(ctx, files)
	if errors.As(copyErr, new(errPaused)) {
		return copyErr
	}
	now := mainCopy{head: head, files: files, at: clock(), why: strings.Join(findings, "; "), red: last.red}
	if last.files == nil {
		// the factoryd before this one may have left a failed status here
		now.red = head
	}
	if copyErr != nil {
		now.why = copyErr.Error()
	}
	var statusErr, raiseErr error
	switch {
	case now.why != "":
		now.since = now.at
		if last.why != "" {
			now.since = last.since
		}
		if statusErr = r.mainStatus(ctx, head, "failure", now.why); statusErr == nil {
			now.red = head
		}
		if now.at.Sub(now.since) >= mainCopyRetry {
			raiseErr = r.RaiseCopy(ctx, []chain.RunnerHold{{Key: "main", NoChange: true, At: now.since, Lines: []string{now.why},
				Alert:  "The store lacks a copy of a build input of main",
				Action: "read the lines, fix the entry in the list or wait for its upstream. factoryd copies again every 10 minutes, and the alert clears with the first good copy."}}, true, now.at)
		}
	default:
		if now.red != "" {
			statusErr = r.mainStatus(ctx, now.red, "success", "the store holds every line")
		}
		raiseErr = r.RaiseCopy(ctx, nil, true, now.at)
		if err := errors.Join(statusErr, raiseErr); err != nil {
			return err // the copy stays due, so the next pass clears both
		}
		now.red = ""
	}
	r.copiedMain = now
	return errors.Join(copyErr, statusErr, raiseErr)
}

func (r *Jobs) mainStatus(ctx context.Context, head, state, text string) error {
	return r.Forgejo.CreateCommitStatus(ctx, r.Code.Owner, r.Code.Name, head, forge.CommitStatus{State: state, Context: upstreamStatusContext, Description: text})
}

// upstreamInputs are the files a copy of repo's main reads, upstreamScripts and
// upstreamHeadFiles.
func upstreamInputs(ctx context.Context, f *forge.Forgejo, repo kernel.Repo) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, p := range slices.Concat(upstreamScripts, upstreamHeadFiles) {
		b, err := f.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, p)
		if err != nil {
			return nil, fmt.Errorf("main's %s: %w", p, err)
		}
		files[p] = b
	}
	return files, nil
}

// copyUpstreamHead copies into the store what head, read on holder, adds
// to the factory's build inputs over base on repo (main's head when base
// is ""): every kind of line of both lists and the Go module and npm
// tarballs. The copy pod runs main's two scripts over the head's files;
// its findings are the lines it could not copy. A main that lacks the
// scripts copies nothing (copied false); so does a head without upstream-images.txt, or one whose files
// equal its base's. One that lacks another of the files gets a finding
// naming it.
func (r *Jobs) copyUpstreamHead(ctx context.Context, repo, holder kernel.Repo, base, head string) (findings []string, copied bool, err error) {
	files := map[string][]byte{}
	for _, p := range upstreamScripts {
		files[p], err = r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, p)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("main's %s: %w", p, err)
		}
	}
	if base == "" {
		if base, err = r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch); err != nil {
			return nil, false, err
		}
	}
	var lacks []string
	changed := false
	for _, p := range upstreamHeadFiles {
		now, err := r.Forgejo.FileAt(ctx, holder.Owner, holder.Name, head, p)
		if errors.Is(err, kernel.ErrNotFound) {
			if p == upstreamImagesPath {
				return nil, false, nil
			}
			lacks = append(lacks, p)
			continue
		}
		if err != nil {
			return nil, false, err
		}
		was, err := r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, base, p)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return nil, false, err
		}
		changed = changed || !bytes.Equal(was, now)
		files[p] = now
	}
	if len(lacks) > 0 {
		return []string{"the head holds no " + strings.Join(lacks, ", ") + ", which the copy reads: nothing was copied"}, true, nil
	}
	if !changed {
		return nil, false, nil
	}
	findings, err = r.Upstream.Copy(ctx, files)
	return findings, err == nil, err
}

// upstreamImagesPath and upstreamFilesPath are the lists of the outside
// images and files the factory's store holds copies of.
const (
	upstreamImagesPath = "upstream-images.txt"
	upstreamFilesPath  = "upstream-files.txt"
)
