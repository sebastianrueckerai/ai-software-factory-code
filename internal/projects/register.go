// Package projects runs a project's life in the factory on top of the run
// engine: its registration and removal, its GitHub mirror and sync, the
// policy loader with its alarm, the schema copies and the template updates.
package projects

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// ProjectKube is the slice of the Kubernetes API registration uses.
type ProjectKube interface {
	Apply(ctx context.Context, path string, obj map[string]any) (kube.Change, error)
	// Delete removes the object at path and reports whether it was there.
	Delete(ctx context.Context, path string) (bool, error)
	GetSecretData(ctx context.Context, namespace, name string) (map[string]string, error)
	NamespacesByLabel(ctx context.Context, key, value string) ([]string, error)
	Deployments(ctx context.Context, namespace string) ([]kube.DeploymentState, error)
	NamespaceLabel(ctx context.Context, name, key string) (string, error)
	// SecretsByLabels lists namespace's Secrets that carry every label of
	// labels.
	SecretsByLabels(ctx context.Context, namespace string, labels map[string]string) ([]kube.KubeSecret, error)
	CanI(ctx context.Context, user, verb, resource, namespace string) (bool, error)
	// PodEnvLiterals names the env vars of namespace's pods that carry a
	// literal value.
	PodEnvLiterals(ctx context.Context, namespace string) ([]kube.EnvLiteral, error)
}

// Registrar keeps every project's objects. A
// seed project's are the infra repository's and the seed's: the Registrar
// keeps only its labels and the bot's fork, as the bot, and reports its
// webhook and its namespaces' factory/project label. A factory project is
// its own Forgejo organisation <name>, owned by
// factory-projects, with the repository <name>/<name>, the team ci holding
// the user ci-<name> with package write, and nothing else. What only the
// Forgejo site admin can do (the organisation, the repository, the CI
// user, every token) happens in the reconcile of a project whose row has
// no tokens yet, with the admin's login read from OpenBao for that run
// only; Reconcile keeps the rest with factory-projects' token (write:repository, unlimited: a
// repository-limited token never passes Forgejo's admin checks, and this
// user owns project organisations and nothing in sf). In the cluster: each
// namespace with its label, quota, limit range, default-deny network
// policy and the Flux account, the Flux source and one Kustomization per
// environment. Every run logs one line per object: created,
// updated, no change, or what it waits for.
type Registrar struct {
	versionFailed atomic.Bool
	Forgejo       *forge.Forgejo
	Kube          ProjectKube
	Store         ProjectStore
	Policy        func() policy.Tree
	// WebhookURL is factoryd's intake as Forgejo reaches it;
	// WebhookSecret signs the deliveries.
	WebhookURL, WebhookSecret string
	// FactoryNamespace is factoryd's own; PullSecret the name of the image
	// pull secret in a project's namespaces.
	FactoryNamespace, PullSecret string
	// GitURL is the Forgejo base Flux clones from; RegistryHost the image
	// registry's host.
	GitURL, RegistryHost string
	// ProjectsUser is factory-projects.
	ProjectsUser string
	// HostKey scans Forgejo's SSH host key from inside the cluster;
	// nil: no FACTORY_SSH_HOST_KEY.
	HostKey func(ctx context.Context) (string, error)
	// GateImage is the image of a customer project's gate (GATE_IMAGE);
	// ForgejoSSH is the address, host:port, the gate's fetches reach
	// Forgejo's SSH at, the one HostKey scans.
	GateImage, ForgejoSSH string
	// OpenBao holds the Forgejo site admin's login at forge.AdminSecret.
	OpenBao forge.SecretReader
	// Mirrors are the projects' GitHub mirror rows, whose state each poll
	// reads from Forgejo; nil reads none.
	Mirrors MirrorStore
	// Infra is the configuration's repository, where the console files a
	// project: each poll reads there the pull request a waiting import row
	// records; nil reads none.
	Infra *forge.ConfigTree
	// Tasks files a card for a pull request factoryd opened outside any
	// card's workflow (roadmap 187): a Sync from GitHub gets one through
	// FileFactoryPRTask; nil files none. Workflows starts its workflow
	// (nil: Temporal's) and Timeline records its events.
	Tasks interface {
		CreateTask(ctx context.Context, t kernel.Task) error
		TaskByPR(ctx context.Context, repository string, pr int64) (kernel.Task, bool, error)
		CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
		TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	}
	// Cards is the store's task side, which the template pass files its
	// cards through (roadmap 187) and the gate's check its card; nil files
	// none.
	Cards FactoryPRCardStore
	// Workflows starts the cards the template pass files (roadmap 187);
	// Timeline records their events. Like the Roller's, they are set once
	// factoryd's runner exists.
	Workflows factoryd.Workflows
	Timeline  *factoryd.Timeline
	// GitHub is GitHub's API and git: registration asks its API whether an
	// import's source is empty, and githubPass takes the cards of the
	// exports of mode pull_requests there; nil takes none.
	GitHub *forge.GitHub
	// FluxAlerts raises and resolves the alerts of a ready factory
	// project's environments every poll (AlertIntake.FluxPass, roadmap
	// 259); nil raises none.
	FluxAlerts func(ctx context.Context, p kernel.Project, now time.Time)
	// PushRoutines starts a project's push-main routines at each push to
	// its main (Routines.MainPushed), nil starts none.
	PushRoutines func(ctx context.Context, project string) error
	// ReadyRoutines starts a ready project's first update
	// (Routines.ProjectReady) after each clean reconcile; nil starts none.
	ReadyRoutines func(ctx context.Context, p kernel.Project) error
	// githubAt is githubPass's last read of the GitHub pull requests'
	// states.
	githubAt time.Time
	// templateMu runs one template pass at a time, and templateCards
	// counts the cards the running one filed.
	templateMu    sync.Mutex
	templateCards int
	// Releases answer whether a project's production is held.
	Releases factoryd.ReleaseReader
	// deployMu runs one Deploy at a time.
	deployMu sync.Mutex
	// gitMu runs one git operation for GitHub at a time.
	gitMu sync.Mutex

	mu sync.Mutex
	// reconcileErrs is each factory project's last failed reconcile, by
	// name; a clean one deletes it.
	reconcileErrs sync.Map
	// copying holds, under mu, the name of each project whose copy from
	// GitHub runs: ensureRepo starts one at most; copies are their
	// goroutines, which Register waits for.
	copying sync.Map
	copies  sync.WaitGroup
}

// Project objects' fixed names.
const (
	// ObjectsLabel=seed marks a seed project's namespace: the infra
	// repository's, never factoryd's to act in (k8s/factoryd.yaml).
	ObjectsLabel      = "factory/objects"
	FluxAccount       = "flux"
	DeployerRole      = "factory-project-deployer"
	ProjectReaderRole = "factoryd-project"
	projectObject     = "project"
	ciTeam            = "ci"
	deployKeyTitle    = "factory-roll"
	registryToken     = "registry"
	// Flux's kustomize-controller labels every object it applies with its
	// Kustomization's name and namespace.
	fluxNameLabel      = "kustomize.toolkit.fluxcd.io/name"
	fluxNamespaceLabel = "kustomize.toolkit.fluxcd.io/namespace"
)

// ProjectHookEvents are every issue and pull request event, and pushes
// (main's first push makes DeployBranch).
var ProjectHookEvents = []string{"push", "issues", "issue_assign", "issue_label", "issue_milestone", "issue_comment",
	"pull_request", "pull_request_assign", "pull_request_label", "pull_request_milestone", "pull_request_comment",
	"pull_request_review_approved", "pull_request_review_rejected", "pull_request_review_comment", "pull_request_sync",
	"pull_request_review_request"}

// RunHookEvents are the workflow-run events of Forgejo 17: a concluded
// run nudges the chain poller. A running, waiting or blocked run changes
// nothing the poller records as concluded, and the stall clock runs on
// the poll, so they would only add deliveries and ticks.
var RunHookEvents = []string{"workflow_run_success", "workflow_run_failure", "workflow_run_cancelled", "workflow_run_skipped"}

// A project's Actions secrets: the registry login of its CI user, the
// factory read token, the deploy key its main workflow pushes its roll
// commits with (the job token pushes nothing to a whitelisted main), and
// what its smoke test needs: staging's address and the KEY=value lines of
// staging's generated secrets.
const (
	SecretRegistryUser     = "REGISTRY_USER"
	SecretRegistryPassword = "REGISTRY_PASSWORD"
	SecretFactoryRead      = "FACTORY_READ_TOKEN"
	SecretDeployKey        = "DEPLOY_KEY"
	// SecretSSHHostKey is Forgejo's SSH host key as a scan finds it, type
	// and key, so no workflow pins a key a rebuild changes;
	// Forgejo refuses secret names starting FORGEJO_, GITEA_ or GITHUB_
	SecretSSHHostKey     = "FACTORY_SSH_HOST_KEY" // #nosec G101 -- an Actions secret name, not a credential value
	SecretStagingURL     = "STAGING_URL"
	SecretStagingSecrets = "STAGING_SECRETS" // #nosec G101 -- an Actions secret name, not a credential value
)

// Waiting is an Object that needs the project's registration first.
const Waiting kube.Change = "waiting: registration makes it with the Forgejo admin's login from OpenBao"

// staticLogins are the Actions secrets that main's workflow read before its
// jobs got the logins of one run (chain's projectLogins).
var staticLogins = []string{SecretRegistryUser, SecretRegistryPassword, SecretFactoryRead, SecretDeployKey, SecretSSHHostKey, SecretStagingURL, SecretStagingSecrets}

var staticLoginRe = regexp.MustCompile(`(?i)\bsecrets\s*(\.|\[\s*['"])\s*(` + strings.Join(staticLogins, "|") + `)\b`)

type reconcileRun struct {
	r    *Registrar
	p    kernel.Project
	errs []error
	// unclean: a line waited, failed or reported anything but in place
	unclean bool
	// copying: registration waits for the project's copy from GitHub
	copying bool
	// static: a workflow on main reads the Actions secrets of staticLogins
	static bool
}

func (run *reconcileRun) line(object string, c kube.Change) {
	run.unclean = run.unclean || !cleanLine(c)
	log.Printf("project %s: %s: %s", run.p.Name, object, c)
}

// cleanLine reports whether c leaves its object in place: created,
// updated, no change, ensured or ready (stage11-design.md section 5,
// "Board ready").
func cleanLine(c kube.Change) bool {
	verb, _, _ := strings.Cut(string(c), " ")
	return c == kube.Unchanged || slices.Contains([]string{string(kube.Created), string(kube.Updated), "ensured", "ready"}, verb)
}

// fail records err for object and reports whether there was one.
func (run *reconcileRun) fail(object string, err error) bool {
	if err == nil {
		return false
	}
	log.Printf("project %s: %s: %v", run.p.Name, object, err)
	run.errs = append(run.errs, fmt.Errorf("%s: %w", object, err))
	run.unclean = true
	return true
}

// ReconcileAll gives every project file its row, then reconciles every
// project: at boot, and at every new configuration version.
func (r *Registrar) ReconcileAll(ctx context.Context) error {
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		log.Printf("projects: %v", err)
		return err
	}
	var names []string
	for _, p := range ps {
		if p.File {
			names = append(names, p.Name)
		}
	}
	created, err := r.Store.EnsureProjectRows(ctx, names)
	if err != nil {
		log.Printf("projects: rows: %v", err)
		return err
	}
	for _, name := range created {
		log.Printf("project %s: row: created from projects/%s.yaml", name, name)
	}
	var errs []error
	for _, p := range ps {
		errs = append(errs, r.Reconcile(ctx, p))
	}
	return errors.Join(errs...)
}

// ReconcileLoop reconciles every project at its start, at each new policy
// version and every interval besides, so a hand edit in
// Forgejo or the cluster is set back within that interval. It polls the
// version, and reads the GitHub mirrors' states, every poll until ctx
// ends.
func (r *Registrar) ReconcileLoop(ctx context.Context, version func() int64, poll, every time.Duration) {
	seen, last := int64(0), time.Time{}
	for {
		if v := version(); v != seen || time.Since(last) >= every {
			seen, last = v, time.Now()
			r.ReconcileAll(ctx) // #nosec G104 -- each object's failure is logged by the pass
		}
		r.mirrorStates(ctx)
		r.githubPass(ctx)
		r.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

// poll keeps, between the reconciles, what must not wait for the next:
// each ready factory project's staging secrets, so a Secret Flux applies
// reaches CI within the poll, its environments' Flux alerts, and the
// import rows of projects no file names: a row whose filing is gone
// (filingGone) is deleted with its token, any other kept for
// registration. A row that records no pull request, or whose filing
// cannot be read, stays and is reported.
func (r *Registrar) poll(ctx context.Context) {
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		log.Printf("projects: %v", err)
		return
	}
	files := []string{}
	for _, p := range ps {
		if p.File {
			files = append(files, p.Name)
		}
		if _, ok := p.Staging(); ok && p.File && p.Objects == policy.ObjectsFactory && !p.ReadyAt.IsZero() {
			r.refreshStaging(ctx, p)
		}
		if r.FluxAlerts != nil && p.File && p.Objects == policy.ObjectsFactory && !p.ReadyAt.IsZero() {
			r.FluxAlerts(ctx, p, time.Now())
		}
	}
	if r.Mirrors == nil || r.Infra == nil {
		return
	}
	waiting, err := r.Mirrors.WaitingImports(ctx, files)
	if err != nil {
		log.Printf("projects: import rows: %v", err)
	}
	for _, m := range waiting {
		if m.PR == 0 {
			log.Printf("project %s: import row of github.com/%s kept: it records no pull request on %s, so none tells its filing merged or closed",
				m.Project, m.Remote, r.Infra.Repo)
			continue
		}
		switch gone, err := r.filingGone(ctx, m); {
		case err != nil:
			log.Printf("project %s: import row of github.com/%s kept: %v", m.Project, m.Remote, err)
		case gone != "":
			if err := r.Mirrors.DeleteImport(ctx, m.Project, m.PR); err != nil {
				log.Printf("project %s: import row of github.com/%s: %v", m.Project, m.Remote, err)
			} else {
				log.Printf("project %s: import row of github.com/%s deleted: %s", m.Project, m.Remote, gone)
			}
		}
	}
}

// filingGone is why m's filing is gone, "" while its project may still
// load: its pull request closed unmerged, or merged and undone since, the
// infra repository's main no longer holding the project's file. A merged
// one whose file main holds waits for the load.
func (r *Registrar) filingGone(ctx context.Context, m factoryd.Mirror) (string, error) {
	pr, err := r.Infra.PullRequest(ctx, m.PR)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s#%d unread: %w", r.Infra.Repo, m.PR, err)
	case pr.State != "closed":
		return "", nil
	case !pr.Merged:
		return fmt.Sprintf("%s#%d closed unmerged", r.Infra.Repo, m.PR), nil
	}
	file := policy.ProjectFile(m.Project)
	held, err := r.Infra.Holds(ctx, file)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s main's %s unread: %w", r.Infra.Repo, file, err)
	case held:
		return "", nil
	}
	return fmt.Sprintf("%s#%d merged, and main no longer holds %s", r.Infra.Repo, m.PR, file), nil
}

// refreshStaging writes p's staging secrets when their lines changed. A
// ready project has both; the reconcile restores one deleted by hand.
func (r *Registrar) refreshStaging(ctx context.Context, p kernel.Project) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := &reconcileRun{r: r, p: p}
	object := "actions secrets " + SecretStagingURL + ", " + SecretStagingSecrets
	names, err := r.Forgejo.ActionSecretNames(ctx, p.Repo())
	if err == nil && !slices.Contains(names, SecretStagingSecrets) {
		return // the project's smoke test reads them from its run's logins
	}
	c := kube.Unchanged
	if err == nil {
		c, err = run.staging(ctx, names)
	}
	switch {
	case err != nil:
		log.Printf("project %s: %s: %v", p.Name, object, err)
	case c != kube.Unchanged:
		run.line(object, c)
	}
}

// MainPushed starts the push-main routines of the project whose
// repository this is, and reconciles a factory project when DeployBranch
// does not exist yet: a new project's first push. A
// repository of no project is nothing to do.
func (r *Registrar) MainPushed(ctx context.Context, repository string) error {
	repo, err := kernel.SplitRepo(strings.ToLower(repository))
	if err != nil {
		return err
	}
	p, ok, err := factoryd.FindProject(ctx, r.Store, func(p kernel.Project) bool { return p.File && p.Repository == repo.String() })
	if err != nil || !ok {
		return err
	}
	var routines error
	if r.PushRoutines != nil {
		routines = r.PushRoutines(ctx, p.Name)
	}
	if p.Objects != policy.ObjectsFactory {
		return routines
	}
	exists, err := r.Forgejo.ProjectBranchExists(ctx, repo, DeployBranch)
	if err != nil || exists {
		return errors.Join(routines, err)
	}
	log.Printf("project %s: main pushed, no %s branch yet: reconcile", p.Name, DeployBranch)
	return errors.Join(routines, r.Reconcile(ctx, p))
}

// Reconcile brings p's objects to its file. A row without a file is left
// alone. A seed project's objects are read and reported (seed); a factory
// project's are kept, registered first while its row lacks a token: a
// failed Forgejo step skips the Forgejo steps after it, the cluster steps
// run regardless.
func (r *Registrar) Reconcile(ctx context.Context, p kernel.Project) error {
	return r.reconcile(ctx, p, false)
}

func (r *Registrar) reconcile(ctx context.Context, p kernel.Project, rotate bool) error {
	if !p.File {
		log.Printf("project %s: no file projects/%s.yaml in the configuration: nothing reconciled, its row keeps its tokens", p.Name, p.Name)
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	run := &reconcileRun{r: r, p: p}
	if p.Objects == policy.ObjectsSeed {
		run.seed(ctx)
		return errors.Join(run.errs...)
	}
	// the caller's copy may predate a registration queued ahead on the lock
	if row, ok, err := r.Store.Project(ctx, p.Name); !run.fail("row", err) && ok {
		run.p.PullToken, run.p.GitToken, run.p.MergeToken, run.p.GateToken, run.p.ChatToken = row.PullToken, row.GitToken, row.MergeToken, row.GateToken, row.ChatToken
	}
	if rotate || run.p.PullToken == "" || run.p.GitToken == "" || run.p.MergeToken == "" || run.p.GateToken == "" || run.p.ChatToken == "" {
		run.register(ctx, rotate)
	}
	secrets, ok := run.forgejo(ctx)
	run.cluster(ctx)
	if _, staging := run.p.Staging(); ok && staging && run.static {
		object := "actions secrets " + SecretStagingURL + ", " + SecretStagingSecrets
		if c, err := run.staging(ctx, secrets); !run.fail(object, err) {
			run.line(object, c)
		}
	}
	if !run.unclean && !run.fail("ready_at", r.Store.SetProjectReady(ctx, p.Name)) && r.ReadyRoutines != nil {
		row, _, err := r.Store.Project(ctx, p.Name)
		if !run.fail("row", err) {
			run.fail("first update", r.ReadyRoutines(ctx, row))
		}
	}
	if err := errors.Join(run.errs...); err != nil {
		r.reconcileErrs.Store(p.Name, err.Error())
	} else {
		r.reconcileErrs.Delete(p.Name)
	}
	return errors.Join(run.errs...)
}

// seed keeps what factoryd keeps on a seed project with its own tokens,
// the labels and (agents coder) the bot's fork, and reports what the seed
// owns: the webhook to factoryd, read with the project's read token, and
// each namespace's factory/project label. It creates nothing that needs
// factory-projects and nothing in the cluster.
func (run *reconcileRun) seed(ctx context.Context) {
	f, repo := run.r.Forgejo, run.p.Repo()
	if c, err := f.EnsureLabels(ctx, repo.Owner, repo.Name, factoryd.ProjectIssueLabels(run.p.Tracks)); !run.fail("labels", err) {
		run.line("labels", c)
	}
	fork := "fork " + f.Fork(repo).String()
	if run.p.Agents != policy.AgentsCoder {
		run.line(fork, "none: agents none")
	} else if !run.fail(fork, f.EnsureFork(ctx, repo)) {
		run.line(fork, "ready")
	}
	if c, err := run.seedWebhook(ctx); !run.fail("webhook", err) {
		run.line("webhook", c)
	}
	for _, ns := range run.p.Namespaces {
		object := "namespace " + ns + " labels " + kube.ProjectLabel + ", " + ObjectsLabel
		label, err := run.r.Kube.NamespaceLabel(ctx, ns, kube.ProjectLabel)
		var objects string
		if err == nil {
			objects, err = run.r.Kube.NamespaceLabel(ctx, ns, ObjectsLabel)
		}
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			run.line(object, kube.Change("missing: no namespace "+ns+"; the infra repository makes it"))
		case run.fail(object, err):
		case label == run.p.Name && objects == policy.ObjectsSeed:
			run.line(object, "present")
		case label == "" && objects == "":
			run.line(object, "missing: the infra repository sets them")
		default:
			run.line(object, kube.Change(fmt.Sprintf("wrong: %q, %q, want %q, %q; the infra repository sets them", label, objects, run.p.Name, policy.ObjectsSeed)))
		}
	}
	run.checkGate(ctx, run.p)
}

// seedWebhook reports whether the repository's webhook reaches factoryd,
// never making one: the seed does. A read token whose user does not
// administer the repository is refused the hooks (403): not checkable. A
// token that no longer works (401) is an error.
func (run *reconcileRun) seedWebhook(ctx context.Context) (kube.Change, error) {
	token := run.r.Forgejo.Access(run.p).Read
	if token == "" {
		return "", fmt.Errorf("the file's tokens.read %q is no secret factoryd holds", run.p.Tokens.Read)
	}
	hooks, err := run.r.Forgejo.Hooks(ctx, run.p.Repo(), token)
	if errors.Is(err, kube.ErrForgejoForbidden) {
		return kube.Change("not checkable, no admin credential on " + run.p.Repository), nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read the hooks with %s: %w", run.p.Tokens.Read, err)
	}
	if slices.ContainsFunc(hooks, func(h forge.Hook) bool { return h.Active && h.Config.URL == run.r.WebhookURL }) {
		return "present", nil
	}
	return "missing: the seed makes it, factoryd never does", nil
}

func (run *reconcileRun) approvers() []string { return run.r.Policy().ApproversOf(run.p.Repository) }

// forgejo keeps the repository's objects, none while its copy from GitHub
// runs, and reports its Actions secrets' names; false: it stopped before
// reading them.
func (run *reconcileRun) forgejo(ctx context.Context) ([]string, bool) {
	if run.copying {
		return nil, false
	}
	f, repo := run.r.Forgejo, run.p.Repo()
	object := "repository " + repo.String()
	exists, admin, err := f.ProjectRepoAccess(ctx, repo)
	if run.fail(object, err) {
		return nil, false
	}
	if !exists || !admin {
		run.line(object, Waiting)
		return nil, false
	}
	run.line(object, kube.Unchanged)
	steps := []struct {
		object string
		do     func() (kube.Change, error)
	}{
		{"webhook", func() (kube.Change, error) { return run.webhook(ctx) }},
		{"collaborator " + f.BotUser, func() (kube.Change, error) { return run.collaborator(ctx, f.BotUser) }},
		{"collaborator " + gateresults.MergeUser, func() (kube.Change, error) { return run.collaborator(ctx, gateresults.MergeUser) }},
		{"collaborator " + factoryd.GateUser, func() (kube.Change, error) { return run.collaborator(ctx, factoryd.GateUser) }},
		{"collaborator " + kernel.ChatUser, func() (kube.Change, error) { return run.collaborator(ctx, kernel.ChatUser) }},
	}
	for _, a := range run.approvers() {
		steps = append(steps, struct {
			object string
			do     func() (kube.Change, error)
		}{"collaborator " + a, func() (kube.Change, error) { return run.collaborator(ctx, a) }})
	}
	steps = append(steps, []struct {
		object string
		do     func() (kube.Change, error)
	}{
		{"collaborators", func() (kube.Change, error) { return run.pruneCollaborators(ctx) }},
		{"seed", func() (kube.Change, error) { return run.seedFromTemplate(ctx) }},
		{"protection main", func() (kube.Change, error) {
			return run.protection(ctx, "main", Protection(run.p.MergeRule, run.approvers()))
		}},
		{"branch " + DeployBranch, func() (kube.Change, error) { return run.r.ensureDeployBranch(ctx, run.p) }},
		{"fork " + f.Fork(repo).String(), func() (kube.Change, error) { return "ready", f.EnsureFork(ctx, repo) }},
		{"labels", func() (kube.Change, error) {
			return f.EnsureLabels(ctx, repo.Owner, repo.Name, factoryd.ProjectIssueLabels(run.p.Tracks))
		}},
	}...)
	for _, step := range steps {
		c, err := step.do()
		if run.fail(step.object, err) {
			return nil, false
		}
		run.line(step.object, c)
	}
	names, err := f.ActionSecretNames(ctx, repo)
	if run.fail("actions secrets", err) {
		return nil, false
	}
	if own := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(staticLogins, n) }); len(own) > 0 {
		run.line("actions secrets "+strings.Join(own, ", ")+", which the factory does not set and a workflow on any branch can read", kube.Unchanged)
	}
	main, err := f.ProjectBranchExists(ctx, repo, "main")
	if err == nil && main {
		run.static, err = run.namesStaticLogins(ctx)
	}
	if run.fail("the workflows on main", err) {
		return nil, false
	}
	// a repository without main may still get a workflow that reads them
	run.static = run.static || !main
	if !run.static {
		if c, err := run.retireStaticLogins(ctx); !run.fail("static logins", err) {
			run.line("static logins", c)
		}
		return names, true
	}
	if behind, err := run.r.leftBehind(run.p); err != nil || main && behind {
		run.fail("static logins", cmp.Or(err, errors.New("a workflow on main reads Actions secrets that the template no longer names: merge the card "+TemplateUpdateTitle)))
	}
	if c, err := run.deployKey(ctx, names); !run.fail("deploy key", err) {
		run.line("deploy key", c)
	}
	if c, err := run.readToken(ctx, names); !run.fail("actions secret "+SecretFactoryRead, err) {
		run.line("actions secret "+SecretFactoryRead, c)
	}
	if run.r.HostKey != nil {
		if c, err := run.hostKey(ctx, names); !run.fail("actions secret "+SecretSSHHostKey, err) {
			run.line("actions secret "+SecretSSHHostKey, c)
		}
	}
	c := kube.Unchanged
	switch missing := !slices.Contains(names, SecretRegistryUser) || !slices.Contains(names, SecretRegistryPassword); {
	case missing && !run.p.Minted(): // registration may have refused the CI user
		c = Waiting
	case missing:
		a, err := forge.AdminLogin(ctx, run.r.OpenBao)
		if err == nil {
			err = run.r.registryLogin(ctx, a, run.p)
		}
		c = kube.Created
		if run.fail("actions secrets "+SecretRegistryUser+", "+SecretRegistryPassword, err) {
			return names, true
		}
	}
	run.line("actions secrets "+SecretRegistryUser+", "+SecretRegistryPassword, c)
	return names, true
}

// seedFromTemplate commits the project's template, rendered, as main's
// first commit by factory-projects (stage11-design.md section 6). It runs
// before main's protection exists; a repository with main is never seeded,
// so no project is seeded twice. An imported repository waits for the
// copy, gets main from its default branch, then only the template's
// .forgejo/ files and AGENTS.md it lacks, the factory's CI, and, when it
// has no deploy/, the template's deploy/ files, in one commit.
func (run *reconcileRun) seedFromTemplate(ctx context.Context) (kube.Change, error) {
	f, p := run.r.Forgejo, run.p
	has, err := f.ProjectBranchExists(ctx, p.Repo(), "main")
	m, imported := factoryd.Mirror{}, false
	if err == nil && run.r.Mirrors != nil {
		m, imported, err = run.r.Mirrors.MirrorToken(ctx, p.Name, factoryd.MirrorImport)
	}
	if err == nil && imported && !strings.HasPrefix(m.State, "imported") {
		return "", fmt.Errorf("waiting for the copy of github.com/%s", m.Remote)
	}
	if err == nil && imported && !has {
		has, err = f.MainAsDefault(ctx, p.Repo())
	}
	switch {
	case err != nil:
		return "", err
	case has && (!imported || p.Template == ""):
		return kube.Unchanged, nil
	case p.Template == "":
		return "waiting: no template; main's first push starts the project", nil
	case p.TemplateFiles == nil:
		return "", fmt.Errorf("template %q is not in the configuration version in force", p.Template)
	}
	if _, protected, err := f.ProjectBranchProtection(ctx, p.Repo(), "main"); err != nil || protected {
		if has {
			return kube.Unchanged, err
		}
		return "waiting: main's protection exists, which refuses the seed; push main's first commit", err
	}
	files, err := run.r.renderTemplate(p)
	if err != nil {
		return "", err
	}
	if !has {
		sha, err := f.CreateFiles(ctx, f.ProjectsToken, p.Repo(), "main", forge.Attribution{Role: "registration"}, "Seed from template "+p.Template+" (registration)", files)
		if err != nil {
			return "", err
		}
		return kube.Change(fmt.Sprintf("created %s from template %s", sha, p.Template)), nil
	}
	deployed, err := f.ProjectFileExists(ctx, p.Repo(), "main", "deploy")
	if err != nil {
		return "", err
	}
	message := "Factory workflows"
	for path := range files {
		if !deployed && strings.HasPrefix(path, "deploy/") {
			message = "Factory workflows and manifests"
			continue
		}
		keep := strings.HasPrefix(path, ".forgejo/") || path == "AGENTS.md"
		if keep {
			exists, err := f.ProjectFileExists(ctx, p.Repo(), "main", path)
			if err != nil {
				return "", err
			}
			keep = !exists
		}
		if !keep {
			delete(files, path)
		}
	}
	if len(files) == 0 {
		return kube.Unchanged, nil
	}
	sha, err := f.CreateFiles(ctx, f.ProjectsToken, p.Repo(), "main", forge.Attribution{Role: "registration"}, message, files)
	if err != nil {
		return "", err
	}
	return kube.Change(fmt.Sprintf("created %s: %s from template %s", sha, strings.Join(slices.Sorted(maps.Keys(files)), ", "), p.Template)), nil
}

// renderTemplate renders p's template with p's values. deploy/ is what
// staging runs: a project whose file registers no staging gets none of it.
func (r *Registrar) renderTemplate(p kernel.Project) (map[string][]byte, error) {
	data := policy.TemplateData{Name: p.Name, Repository: p.Repository, Image: r.RegistryHost + "/" + p.Repository, Namespaces: map[string]string{}}
	for _, e := range p.Environments {
		data.Namespaces[e.Path] = e.Namespace
	}
	files, err := policy.RenderTemplate(p.TemplateFiles, data)
	if _, staging := p.Staging(); !staging {
		maps.DeleteFunc(files, func(path string, _ []byte) bool { return strings.HasPrefix(path, "deploy/") })
	}
	return files, err
}

// webhook keeps the hook to factoryd; the row keeps the sha256 of the
// secret last set, so a re-seeded intake secret reaches the hook.
func (run *reconcileRun) webhook(ctx context.Context) (kube.Change, error) {
	repo := run.p.Repo()
	hooks, err := run.r.Forgejo.ProjectHooks(ctx, repo)
	if err != nil {
		return "", err
	}
	secretHash := kernel.HashToken(run.r.WebhookSecret)
	i := slices.IndexFunc(hooks, func(h forge.Hook) bool { return h.Config.URL == run.r.WebhookURL })
	events := run.r.hookEvents(ctx, hooks, i)
	c, id := kube.Created, int64(0)
	if i >= 0 {
		h := hooks[i]
		if h.Active && h.Config.ContentType == "json" && run.p.HookSecretHash == secretHash &&
			slices.Equal(slices.Sorted(slices.Values(h.Events)), slices.Sorted(slices.Values(events))) {
			return kube.Unchanged, nil
		}
		c, id = kube.Updated, h.ID
	}
	if err := run.r.Forgejo.SaveProjectHook(ctx, repo, id, run.r.WebhookURL, run.r.WebhookSecret, events); err != nil {
		return "", err
	}
	return c, run.r.Store.SetProjectTokens(ctx, run.p.Name, factoryd.ProjectTokens{HookSecretHash: secretHash})
}

// collaborator keeps user a collaborator with write or more, ChatUser
// with write exactly: the project agent's user never administers.
// Membership is read first: the permission a site admin reads as is admin
// whether or not it is a collaborator, and Forgejo drops a
// non-collaborator from the whitelists.
func (run *reconcileRun) collaborator(ctx context.Context, user string) (kube.Change, error) {
	f, repo := run.r.Forgejo, run.p.Repo()
	is, err := f.IsCollaborator(ctx, repo, user)
	if err != nil {
		return "", err
	}
	if !is {
		return kube.Created, f.AddProjectCollaborator(ctx, repo, user, "write")
	}
	perm, err := f.CollaboratorPermission(ctx, repo, user)
	switch {
	case err != nil:
		return "", err
	case perm == "write" || (perm == "admin" || perm == "owner") && user != kernel.ChatUser:
		return kube.Unchanged, nil
	}
	return kube.Updated, f.AddProjectCollaborator(ctx, repo, user, "write")
}

// pruneCollaborators removes every direct collaborator who administers
// the repository (permission admin or owner) but the bot, the merge user,
// the gate user, the chat user and the approvers: factoryd owns who
// administers a factory project's repository, and a human, a
// collaborator with write, stays.
func (run *reconcileRun) pruneCollaborators(ctx context.Context) (kube.Change, error) {
	f, repo := run.r.Forgejo, run.p.Repo()
	keep := append([]string{f.BotUser, gateresults.MergeUser, factoryd.GateUser, kernel.ChatUser}, run.approvers()...)
	users, err := f.ProjectCollaborators(ctx, repo)
	if err != nil {
		return "", err
	}
	var gone []string
	for _, u := range users {
		if slices.ContainsFunc(keep, func(k string) bool { return strings.EqualFold(k, u) }) {
			continue
		}
		perm, err := f.CollaboratorPermission(ctx, repo, u)
		if err != nil {
			return "", err
		}
		if perm != "admin" && perm != "owner" {
			continue
		}
		if err := f.RemoveProjectCollaborator(ctx, repo, u); err != nil {
			return "", err
		}
		gone = append(gone, u)
	}
	if len(gone) == 0 {
		return kube.Unchanged, nil
	}
	return kube.Change("removed " + strings.Join(gone, ", ")), nil
}

// Protection is main's protection for a project: the code repository's
// (infra README, "The merge bot"). factory-merge and the approvers may push;
// the deploy key may not, since the rolled state lives on DeployBranch.
// A project on auto needs no approval, so factory-merge can
// merge a clean pull request; the merge gate's factory-gate
// approves beside the approvers and neither pushes nor merges. Forgejo keeps only users with write in a whitelist, so the
// approvers and factory-gate are write collaborators.
func Protection(mergeRule string, approvers []string) forge.BranchProtection {
	required := 1
	if mergeRule == policy.MergeAuto {
		required = 0
	}
	return forge.BranchProtection{
		EnablePush: true, EnablePushWhitelist: true, PushWhitelistUsernames: append(slices.Clone(approvers), gateresults.MergeUser),
		EnableMergeWhitelist: true, MergeWhitelistUsernames: append(slices.Clone(approvers), gateresults.MergeUser),
		EnableApprovalsWhitelist: true, ApprovalsWhitelistUsernames: append(slices.Clone(approvers), factoryd.GateUser),
		RequiredApprovals: required, ApplyToAdmins: true, BlockOnRejectedReviews: true, DismissStaleApprovals: true,
	}
}

// DeployBranch holds a project's rolled state, which Deploy commits at the ask
// of the project's main run. Flux reads it.
const DeployBranch = "deploy"

// DeployProtection lets projectsUser, as which Deploy commits, and the deploy
// key of a project with static logins push to DeployBranch, and no push there
// may touch ProtectedWorkflows.
func DeployProtection(projectsUser string) forge.BranchProtection {
	return forge.BranchProtection{
		EnablePush: true, EnablePushWhitelist: true, PushWhitelistUsernames: []string{projectsUser}, PushWhitelistDeployKeys: true,
		EnableMergeWhitelist: true, ApplyToAdmins: true, ProtectedFilePatterns: ProtectedWorkflows,
	}
}

// ProtectedWorkflows are the paths no push to DeployBranch may touch, so
// its workflows are the ones it was created with from main.
const ProtectedWorkflows = ".forgejo/**;.gitea/**;.github/**"

func (run *reconcileRun) protection(ctx context.Context, branch string, want forge.BranchProtection) (kube.Change, error) {
	have, exists, err := run.r.Forgejo.ProjectBranchProtection(ctx, run.p.Repo(), branch)
	switch {
	case err != nil:
		return "", err
	case !exists:
		return kube.Created, run.r.Forgejo.SaveProjectBranchProtection(ctx, run.p.Repo(), branch, want, false)
	case have.Equal(want):
		return kube.Unchanged, nil
	}
	return kube.Updated, run.r.Forgejo.SaveProjectBranchProtection(ctx, run.p.Repo(), branch, want, true)
}

// deployKey keeps one write deploy key, its private half only in the
// Actions secret DEPLOY_KEY; a key or secret missing makes both anew.
func (run *reconcileRun) deployKey(ctx context.Context, secrets []string) (kube.Change, error) {
	f, repo := run.r.Forgejo, run.p.Repo()
	keys, err := f.DeployKeys(ctx, repo)
	if err != nil {
		return "", err
	}
	var ours []forge.DeployKey
	for _, k := range keys {
		if k.Title == deployKeyTitle {
			ours = append(ours, k)
		}
	}
	if len(ours) == 1 && !ours[0].ReadOnly && slices.Contains(secrets, SecretDeployKey) {
		return kube.Unchanged, nil
	}
	for _, k := range ours {
		if err := f.DeleteDeployKey(ctx, repo, k.ID); err != nil {
			return "", err
		}
	}
	public, private, err := NewDeployKey(run.p.Name + " roll")
	if err != nil {
		return "", err
	}
	if err := f.PutActionSecret(ctx, repo, SecretDeployKey, private); err != nil {
		return "", err
	}
	if _, err := f.AddDeployKey(ctx, repo, deployKeyTitle, public, false); err != nil {
		return "", err
	}
	if len(ours) > 0 || slices.Contains(secrets, SecretDeployKey) {
		return kube.Updated, nil
	}
	return kube.Created, nil
}

// namesStaticLogins reports whether a workflow on main names one of
// staticLogins.
func (run *reconcileRun) namesStaticLogins(ctx context.Context) (bool, error) {
	f, repo := run.r.Forgejo.As(run.r.ProjectsUser, run.r.Forgejo.ProjectsToken), run.p.Repo()
	for _, dir := range []string{".forgejo/workflows", ".gitea/workflows", ".github/workflows"} {
		entries, err := f.DirEntries(ctx, repo.Owner, repo.Name, "main", dir)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return false, err
		}
		for _, e := range entries {
			if e.Dir {
				continue
			}
			b, _, err := f.FileContent(ctx, repo.Owner, repo.Name, "main", dir+"/"+e.Name)
			if err != nil {
				return false, err
			}
			if staticLoginRe.Match(b) {
				return true, nil
			}
		}
	}
	return false, nil
}

// leftBehind reports whether p's template no longer names one of
// staticLogins: main's workflow then waits for the card Template update.
func (r *Registrar) leftBehind(p kernel.Project) (bool, error) {
	files, err := r.renderTemplate(p)
	if err != nil || len(files) == 0 {
		return false, err
	}
	for path, b := range files {
		if strings.HasPrefix(path, ".forgejo/workflows/") && staticLoginRe.Match(b) {
			return false, nil
		}
	}
	return true, nil
}

// heldLogins are the static logins that Forgejo holds for the project: the
// Actions secrets, the roll's deploy keys and whether the CI user has the token
// registry.
func (run *reconcileRun) heldLogins(ctx context.Context, a forge.AdminAuth) (secrets []string, keys []forge.DeployKey, token bool, err error) {
	f, repo := run.r.Forgejo, run.p.Repo()
	if secrets, err = f.ActionSecretNames(ctx, repo); err != nil {
		return nil, nil, false, err
	}
	secrets = slices.DeleteFunc(secrets, func(n string) bool { return !slices.Contains(staticLogins, n) })
	if keys, err = f.DeployKeys(ctx, repo); err != nil {
		return nil, nil, false, err
	}
	keys = slices.DeleteFunc(keys, func(k forge.DeployKey) bool { return k.Title != deployKeyTitle })
	names, err := f.AdminTokenNames(ctx, a, run.p.CIUser())
	if errors.Is(err, kernel.ErrNotFound) {
		err = nil
	}
	return secrets, keys, slices.Contains(names, registryToken), err
}

func loginWords(secrets []string, keys []forge.DeployKey, token bool) string {
	words := slices.Clone(secrets)
	if len(keys) > 0 {
		words = append(words, "the deploy key "+deployKeyTitle)
	}
	if token {
		words = append(words, "the token "+registryToken)
	}
	return strings.Join(words, ", ")
}

// retireStaticLogins ends the logins that no workflow on main reads and reads
// back that none is left. A run of an earlier commit that is not over may still
// read them.
func (run *reconcileRun) retireStaticLogins(ctx context.Context) (kube.Change, error) {
	f, repo := run.r.Forgejo, run.p.Repo()
	a, err := forge.AdminLogin(ctx, run.r.OpenBao)
	if err != nil {
		return "", err
	}
	secrets, keys, token, err := run.heldLogins(ctx, a)
	if err != nil {
		return "", err
	}
	held := loginWords(secrets, keys, token)
	if held == "" && run.p.ReadTokenHash == "" {
		return kube.Unchanged, nil
	}
	if n, err := run.earlierRun(ctx); err != nil {
		return "", err
	} else if n != 0 {
		return kube.Change(fmt.Sprintf("waiting: run %d of an earlier commit is not over and may read them", n)), nil
	}
	if _, err := f.AdminDeleteTokens(ctx, a, run.p.CIUser(), registryToken); err != nil {
		return "", fmt.Errorf("token %s of %s: %w", registryToken, run.p.CIUser(), err)
	}
	for _, k := range keys {
		if err := f.DeleteDeployKey(ctx, repo, k.ID); err != nil {
			return "", err
		}
	}
	if err := run.r.Store.ForgetReadToken(ctx, run.p.Name, run.p.ReadTokenHash); err != nil {
		return "", err
	}
	run.p.ReadTokenHash = ""
	for _, name := range secrets {
		if err := f.DeleteActionSecret(ctx, repo, name); err != nil {
			return "", err
		}
	}
	if secrets, keys, token, err = run.heldLogins(ctx, a); err != nil {
		return "", err
	}
	if left := loginWords(secrets, keys, token); left != "" {
		return "", errors.New("still there after their delete: " + left)
	}
	return kube.Updated + kube.Change(" (removed "+held+")"), nil
}

// earlierRun is the number of a run on main that is not over and is not of
// main's head, 0 when there is none.
func (run *reconcileRun) earlierRun(ctx context.Context) (int64, error) {
	f, repo := run.r.Forgejo, run.p.Repo()
	head, err := f.As(run.r.ProjectsUser, f.ProjectsToken).BranchHeadSHA(ctx, repo.Owner, repo.Name, "main")
	if err != nil {
		return 0, err
	}
	for page := 1; ; page++ {
		runs, err := f.ActionRuns(ctx, f.Access(run.p).Actions, repo.Owner, repo.Name, url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(forge.RunsPage)}})
		if err != nil {
			return 0, err
		}
		for _, r := range runs {
			if !r.Finished() && r.PushedRef() == "refs/heads/main" && r.CommitSHA != head {
				return r.Index, nil
			}
		}
		if len(runs) < forge.RunsPage {
			return 0, nil
		}
	}
}

// StaticLogins are, one line each, what is left of the static logins of every
// registered project, and how many projects it read: the release that knows
// none of them lands only when nothing is left.
func (r *Registrar) StaticLogins(ctx context.Context) (left []string, read int, err error) {
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		return nil, 0, err
	}
	a, err := forge.AdminLogin(ctx, r.OpenBao)
	if err != nil {
		return nil, 0, err
	}
	for _, p := range ps {
		if !p.Minted() {
			continue
		}
		read++
		p.Repository = p.Name + "/" + p.Name // a row without a file names none
		run := &reconcileRun{r: r, p: p}
		names, err := run.namesStaticLogins(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("project %s: the workflows on main: %w", p.Name, err)
		}
		if names {
			left = append(left, "project "+p.Name+": a workflow on main reads them: merge its card Template update, or correct the workflow")
		}
		secrets, keys, token, err := run.heldLogins(ctx, a)
		if err != nil {
			return nil, 0, fmt.Errorf("project %s: %w", p.Name, err)
		}
		if held := loginWords(secrets, keys, token); held != "" {
			left = append(left, "project "+p.Name+": Forgejo holds "+held)
		}
	}
	return left, read, nil
}

// registryLogin mints the CI user's write:package token into p's Actions
// secrets REGISTRY_USER and REGISTRY_PASSWORD.
func (r *Registrar) registryLogin(ctx context.Context, a forge.AdminAuth, p kernel.Project) error {
	f, ci := r.Forgejo, p.CIUser()
	tok, err := f.AdminMintToken(ctx, a, ci, registryToken, []string{"write:package"}, nil)
	if err != nil {
		return fmt.Errorf("token %s of %s: %w", registryToken, ci, err)
	}
	if err := errors.Join(f.PutActionSecret(ctx, p.Repo(), SecretRegistryUser, ci),
		f.PutActionSecret(ctx, p.Repo(), SecretRegistryPassword, tok)); err != nil {
		return fmt.Errorf("registry secrets: %w", err)
	}
	log.Printf("project %s: token %s of %s: minted ([write:package]) into %s and %s", p.Name, registryToken, ci, SecretRegistryUser, SecretRegistryPassword)
	return nil
}

// NewDeployKey is an ed25519 key pair: the authorized_keys line and the
// OpenSSH private key.
func NewDeployKey(comment string) (public, private string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))), string(pem.EncodeToMemory(block)), nil
}

// hostKey keeps FACTORY_SSH_HOST_KEY at the key a scan finds now; the row
// keeps its hash, since a secret cannot be read back.
func (run *reconcileRun) hostKey(ctx context.Context, secrets []string) (kube.Change, error) {
	key, err := run.r.HostKey(ctx)
	if err != nil {
		return "", err
	}
	hash := kernel.HashToken(key)
	has := slices.Contains(secrets, SecretSSHHostKey)
	if has && run.p.HostKeyHash == hash {
		return kube.Unchanged, nil
	}
	if err := run.r.Forgejo.PutActionSecret(ctx, run.p.Repo(), SecretSSHHostKey, key); err != nil {
		return "", err
	}
	if err := run.r.Store.SetProjectTokens(ctx, run.p.Name, factoryd.ProjectTokens{HostKeyHash: hash}); err != nil {
		return "", err
	}
	if has {
		return kube.Updated, nil
	}
	return kube.Created, nil
}

// staging keeps STAGING_URL, the staging Service's address (the
// template's Service is named after the project), and STAGING_SECRETS, the
// text of stagingLines; the row keeps their hash.
func (run *reconcileRun) staging(ctx context.Context, secrets []string) (kube.Change, error) {
	p := run.p
	lines, missing, _, err := run.r.stagingLines(ctx, p)
	if err != nil {
		return "", err
	}
	if missing != "" {
		return kube.Change("waiting: " + missing), nil
	}
	e, _ := p.Staging()
	address := "http://" + p.Name + "." + e.Namespace + ".svc.cluster.local:8080"
	hash := kernel.HashToken(address + "\n" + lines)
	has := slices.Contains(secrets, SecretStagingURL) && slices.Contains(secrets, SecretStagingSecrets)
	if has && p.StagingHash == hash {
		return kube.Unchanged, nil
	}
	f := run.r.Forgejo
	if err := errors.Join(f.PutActionSecret(ctx, p.Repo(), SecretStagingURL, address),
		f.PutActionSecret(ctx, p.Repo(), SecretStagingSecrets, lines)); err != nil {
		return "", err
	}
	if err := run.r.Store.SetProjectTokens(ctx, p.Name, factoryd.ProjectTokens{StagingHash: hash}); err != nil {
		return "", err
	}
	if has {
		return kube.Updated, nil
	}
	return kube.Created, nil
}

// StagingSecrets are the lines of stagingLines for the smoke test of one run
// of project name, and the runner's commands that mask their values in its log.
func (r *Registrar) StagingSecrets(ctx context.Context, name string) (lines, masks string, err error) {
	p, err := r.stored(ctx, name)
	if err != nil {
		return "", "", err
	}
	lines, missing, values, err := r.stagingLines(ctx, p)
	if err == nil && missing != "" {
		err = errors.New(missing)
	}
	var b strings.Builder
	for _, v := range values {
		b.WriteString(maskCommands(v))
	}
	return lines, b.String(), err
}

// maskCommands are the runner's commands that mask v in a job's log. The runner
// masks the text of a command as it stands and decodes no escape in it. The log
// is masked line by line, so a value of several lines is several masks; its
// lines of up to three characters, such as a brace, would mask half the log.
func maskCommands(v string) string {
	var b strings.Builder
	lines := strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' })
	for _, l := range lines {
		if len(lines) == 1 || len(l) > 3 {
			b.WriteString("::add-mask::" + l + "\n")
		}
	}
	return b.String()
}

// stagingLines are p's staging secrets as shell: one KEY='value' line per
// secrets entry with staging's value, then one per key of each Opaque Secret
// the project's staging Kustomization applied, by Secret name and key, a key
// already there left out (the file's entry wins). A key that is no shell name
// gets a comment line instead. With no secret at all it is a comment line,
// since Forgejo refuses an empty secret. missing names an entry whose Secret
// staging does not hold yet, and values are the values of the lines.
func (r *Registrar) stagingLines(ctx context.Context, p kernel.Project) (text, missing string, values []string, err error) {
	e, _ := p.Staging()
	var lines strings.Builder
	seen := map[string]bool{}
	add := func(entry, key, v string) {
		seen[key] = true
		if !shellName.MatchString(key) {
			lines.WriteString("# " + entry + ": " + key + " is not a shell variable name\n")
			return
		}
		values = append(values, v)
		lines.WriteString(key + "='" + strings.ReplaceAll(v, "'", `'\''`) + "'\n")
	}
	for _, entry := range p.Secrets {
		name, key, _ := strings.Cut(entry, "/")
		var v string
		if shellName.MatchString(key) {
			data, err := r.Kube.GetSecretData(ctx, e.Namespace, name)
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return "", "", nil, err
			}
			var ok bool
			if v, ok = data[key]; !ok {
				return "", e.Namespace + " has no secret " + entry + " yet", nil, nil
			}
		}
		add(entry, key, v)
	}
	flux, err := r.Kube.SecretsByLabels(ctx, e.Namespace, map[string]string{fluxNameLabel: p.Name, fluxNamespaceLabel: e.Namespace})
	if err != nil {
		return "", "", nil, err
	}
	slices.SortFunc(flux, func(a, b kube.KubeSecret) int { return strings.Compare(a.Name, b.Name) })
	for _, s := range flux {
		for _, key := range slices.Sorted(maps.Keys(s.Data)) {
			if s.Type == "Opaque" && !seen[key] {
				add(s.Name+"/"+key, key, s.Data[key])
			}
		}
	}
	if lines.Len() == 0 {
		lines.WriteString("# projects/" + p.Name + ".yaml names no secrets\n")
	}
	return lines.String(), "", values, nil
}

// readToken keeps FACTORY_READ_TOKEN and its hash on the row. A secret or
// hash missing makes a new token; only the reconcile that stores its hash
// sets the secret, so two racing never leave them apart.
func (run *reconcileRun) readToken(ctx context.Context, secrets []string) (kube.Change, error) {
	has := slices.Contains(secrets, SecretFactoryRead)
	if has && run.p.ReadTokenHash != "" {
		return kube.Unchanged, nil
	}
	store := run.r.Store
	if run.p.ReadTokenHash != "" {
		if err := store.ForgetReadToken(ctx, run.p.Name, run.p.ReadTokenHash); err != nil {
			return "", err
		}
	}
	plain, hash := factoryd.NewReadToken()
	claimed, err := store.ClaimReadToken(ctx, run.p.Name, hash)
	if err != nil {
		return "", err
	}
	if !claimed {
		return "set by another reconcile", nil
	}
	f := run.r.Forgejo
	if err := f.PutActionSecret(ctx, run.p.Repo(), SecretFactoryRead, plain); err != nil {
		return "", errors.Join(err, store.ForgetReadToken(ctx, run.p.Name, hash))
	}
	run.p.ReadTokenHash = hash
	if has {
		return kube.Updated, nil
	}
	return kube.Created, nil
}

func (run *reconcileRun) apply(ctx context.Context, object, path string, obj map[string]any) bool {
	c, err := run.r.Kube.Apply(ctx, path, obj)
	if run.fail(object, err) {
		return false
	}
	run.line(object, c)
	return true
}

func (run *reconcileRun) cluster(ctx context.Context) {
	p := run.p
	labels := map[string]string{kube.ProjectLabel: p.Name}
	for _, ns := range p.Namespaces {
		core := "/api/v1/namespaces/" + ns
		rbac := "/apis/rbac.authorization.k8s.io/v1/namespaces/" + ns + "/rolebindings/"
		if !run.apply(ctx, "namespace "+ns, core, map[string]any{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": ns, "labels": map[string]string{
				kube.ProjectLabel: p.Name, "pod-security.kubernetes.io/enforce": "restricted"}},
		}) {
			continue
		}
		// factoryd's own rights in the namespace come first: the rest uses them
		if !run.apply(ctx, ns+" rolebinding factoryd", rbac+"factoryd", roleBinding(ns, "factoryd", ProjectReaderRole, labels,
			map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": run.r.FactoryNamespace})) {
			continue
		}
		run.apply(ctx, ns+" networkpolicy", "/apis/cilium.io/v2/namespaces/"+ns+"/ciliumnetworkpolicies/"+projectObject, map[string]any{
			"apiVersion": "cilium.io/v2", "kind": "CiliumNetworkPolicy",
			"metadata": map[string]any{"name": projectObject, "namespace": ns, "labels": labels},
			"spec":     ProjectNetworkPolicy(p, ns),
		})
		run.apply(ctx, ns+" resourcequota", core+"/resourcequotas/"+projectObject, map[string]any{
			"apiVersion": "v1", "kind": "ResourceQuota",
			"metadata": map[string]any{"name": projectObject, "namespace": ns, "labels": labels},
			"spec":     map[string]any{"hard": ResourceQuotaHard(p.Quota)},
		})
		run.apply(ctx, ns+" limitrange", core+"/limitranges/"+projectObject, map[string]any{
			"apiVersion": "v1", "kind": "LimitRange",
			"metadata": map[string]any{"name": projectObject, "namespace": ns, "labels": labels},
			"spec": map[string]any{"limits": []any{map[string]any{"type": "Container",
				"default": projectLimits, "defaultRequest": projectRequests}}},
		})
		run.apply(ctx, ns+" serviceaccount "+FluxAccount, core+"/serviceaccounts/"+FluxAccount, map[string]any{
			"apiVersion": "v1", "kind": "ServiceAccount",
			"metadata": map[string]any{"name": FluxAccount, "namespace": ns, "labels": labels},
		})
		run.apply(ctx, ns+" rolebinding "+FluxAccount, rbac+FluxAccount, roleBinding(ns, FluxAccount, DeployerRole, labels,
			map[string]any{"kind": "ServiceAccount", "name": FluxAccount, "namespace": ns}))
		if p.PullToken == "" {
			run.line(ns+" secret "+run.r.PullSecret, Waiting)
		} else {
			run.apply(ctx, ns+" secret "+run.r.PullSecret, core+"/secrets/"+run.r.PullSecret, map[string]any{
				"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/dockerconfigjson",
				"metadata": map[string]any{"name": run.r.PullSecret, "namespace": ns, "labels": labels},
				"data":     map[string]string{".dockerconfigjson": base64.StdEncoding.EncodeToString(run.pullConfig())},
			})
		}
		for _, entry := range p.Secrets {
			run.generatedSecret(ctx, ns, entry, labels)
		}
	}
	// the gate reads the namespaces through the bindings above, and its
	// check proves that it reads nothing else
	run.gate(ctx, p)
	run.checkGate(ctx, p)
	if len(p.Environments) == 0 {
		return
	}
	if p.GitToken == "" {
		run.line("flux source", Waiting)
		return
	}
	gitSecret := p.Name + "-git"
	if !run.apply(ctx, "flux secret "+gitSecret, "/api/v1/namespaces/flux-system/secrets/"+gitSecret, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": gitSecret, "namespace": "flux-system", "labels": labels},
		"data": map[string]string{"username": base64.StdEncoding.EncodeToString([]byte(run.r.ProjectsUser)),
			"password": base64.StdEncoding.EncodeToString([]byte(p.GitToken))},
	}) {
		return
	}
	if !run.apply(ctx, "flux gitrepository", "/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/"+p.Name, map[string]any{
		"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "GitRepository",
		"metadata": map[string]any{"name": p.Name, "namespace": "flux-system", "labels": labels},
		"spec": map[string]any{"interval": "1m", "url": strings.TrimSuffix(run.r.GitURL, "/") + "/" + p.Repository,
			"ref": map[string]any{"branch": DeployBranch}, "secretRef": map[string]any{"name": gitSecret}},
	}) {
		return
	}
	for _, e := range p.Environments {
		run.apply(ctx, e.Namespace+" flux kustomization", "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"+e.Namespace+"/kustomizations/"+p.Name,
			Kustomization(p.Name, e, labels))
	}
}

// ProjectNetworkPolicy is a project namespace's default deny (the deployer
// role writes no network policy, so the project cannot widen it): in, from
// its own namespace, the edge gateway's Envoy, the CNPG operator and, in
// staging, the project's smoke runners on 8080 (the smoke test); out, to its
// own namespace, DNS, the API server (CNPG's instance manager), the SigNoz
// collector and the project file's egress hosts on 443.
func ProjectNetworkPolicy(p kernel.Project, ns string) map[string]any {
	egress := p.Egress
	own := []any{map[string]any{"matchLabels": map[string]string{"k8s:io.kubernetes.pod.namespace": ns}}}
	ports := func(proto string, ps ...string) []any {
		var out []any
		for _, port := range ps {
			out = append(out, map[string]any{"port": port, "protocol": proto})
		}
		return []any{map[string]any{"ports": out}}
	}
	dns := ports("ANY", "53")
	out := []any{
		map[string]any{"toEndpoints": own},
		map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
			"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}}},
			"toPorts": dns},
		map[string]any{"toEntities": []any{"kube-apiserver"}},
		map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
			"k8s:io.kubernetes.pod.namespace": "platform", "app.kubernetes.io/component": "otel-collector"}}},
			"toPorts": ports("TCP", "4318")},
	}
	if len(egress) > 0 {
		// Cilium learns a name's addresses from the DNS answers its proxy sees
		dns[0].(map[string]any)["rules"] = map[string]any{"dns": []any{map[string]any{"matchPattern": "*"}}}
		names := make([]any, len(egress))
		for i, h := range egress {
			names[i] = map[string]any{"matchName": h}
		}
		out = append(out, map[string]any{"toFQDNs": names, "toPorts": ports("TCP", "443")})
	}
	in := []any{
		map[string]any{"fromEndpoints": own},
		map[string]any{"fromEntities": []any{"ingress"}},
		map[string]any{"fromEndpoints": []any{map[string]any{"matchLabels": map[string]string{"k8s:io.kubernetes.pod.namespace": "cnpg-system"}}},
			"toPorts": ports("TCP", "8000", "5432")},
	}
	if e, ok := p.Staging(); ok && e.Namespace == ns {
		in = append(in, map[string]any{"fromEndpoints": []any{map[string]any{"matchLabels": map[string]string{
			"app.kubernetes.io/name": "ci-runner", chain.CIRoleLabel: chain.CIRoleSmoke, "k8s:io.cilium.k8s.namespace.labels." + chain.CIProjectLabel: p.Name}}},
			"toPorts": ports("TCP", "8080")})
	}
	return map[string]any{"endpointSelector": map[string]any{}, "ingress": in, "egress": out}
}

// Kustomization applies e's path into its namespace as the namespace's
// flux account. It lives in that namespace because Flux takes
// the account from the Kustomization's own namespace; the deployer role
// covers no Flux kind, so the project cannot change it.
func Kustomization(project string, e kernel.Environment, labels map[string]string) map[string]any {
	return map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"name": project, "namespace": e.Namespace, "labels": labels},
		"spec": map[string]any{"interval": "1m", "path": "./" + e.Path, "prune": true,
			"sourceRef":          map[string]any{"kind": "GitRepository", "name": project, "namespace": "flux-system"},
			"serviceAccountName": FluxAccount, "targetNamespace": e.Namespace},
	}
}

func roleBinding(ns, name, clusterRole string, labels map[string]string, subject map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": labels},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": clusterRole},
		"subjects": []any{subject},
	}
}

// A project container's defaults when it sets none; the quota bounds the
// sum.
var (
	projectRequests = map[string]any{"cpu": "50m", "memory": "64Mi"}
	projectLimits   = map[string]any{"cpu": "500m", "memory": "512Mi"}
	shellName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func (run *reconcileRun) pullConfig() []byte {
	user := run.p.CIUser()
	auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + run.p.PullToken))
	return forge.MustJSON(map[string]any{"auths": map[string]any{run.r.RegistryHost: map[string]string{
		"username": user, "password": run.p.PullToken, "auth": auth}}})
}

// generatedSecret gives ns the secret/key of entry with a random value
// when it lacks it; an existing value is never replaced.
func (run *reconcileRun) generatedSecret(ctx context.Context, ns, entry string, labels map[string]string) {
	name, key, _ := strings.Cut(entry, "/")
	object := ns + " secret " + entry
	data, err := run.r.Kube.GetSecretData(ctx, ns, name)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		run.fail(object, err)
		return
	}
	if _, ok := data[key]; ok {
		run.line(object, kube.Unchanged)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on Linux
	}
	run.apply(ctx, object, "/api/v1/namespaces/"+ns+"/secrets/"+name, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": labels},
		"data":     map[string]string{key: base64.StdEncoding.EncodeToString([]byte(hex.EncodeToString(b)))},
	})
}

// ReconcileError is why factory project name's last reconcile failed; ""
// when it was clean or none ran since factoryd started.
func (r *Registrar) ReconcileError(name string) string {
	msg, _ := r.reconcileErrs.Load(name)
	s, _ := msg.(string)
	return s
}

// register makes what only the site admin can; a copy from
// GitHub still running is a wait, no failure.
func (run *reconcileRun) register(ctx context.Context, rotate bool) {
	err := run.r.admin(ctx, &run.p, rotate)
	run.copying = errors.Is(err, errCopying)
	if run.copying {
		run.line("registration", kube.Change(err.Error()))
		return
	}
	run.fail("registration", err)
}

// Register is factoryd register-project: the factory project name, whose
// file the configuration holds, gets its row and its reconcile, which
// registers it when its row lacks a token or rotate is set (every token
// minted again), and waits for a copy from GitHub the reconcile started,
// whose end reconciles again: a failure is the last reconcile's, and a
// copy still running elsewhere is one too, its tokens not minted yet. A
// second run changes nothing.
func (r *Registrar) Register(ctx context.Context, name string, rotate bool) (kernel.Project, error) {
	p, err := r.stored(ctx, name)
	if err != nil {
		return p, err
	}
	if !p.File || p.Objects != policy.ObjectsFactory {
		return p, fmt.Errorf("project %s: registration makes a factory project's objects; the configuration's projects/%s.yaml says objects %q", name, name, p.Objects)
	}
	created, err := r.Store.EnsureProjectRows(ctx, []string{name})
	if err != nil {
		return p, err
	}
	log.Printf("project %s: row: %s", name, map[bool]string{true: "created", false: "no change"}[len(created) == 1])
	if p, err = r.stored(ctx, name); err != nil {
		return p, err
	}
	err = r.reconcile(ctx, p, rotate)
	r.copies.Wait()
	if last := r.ReconcileError(name); err == nil && last != "" {
		err = errors.New(last)
	}
	if r.Mirrors != nil && err == nil {
		m, _, merr := r.Mirrors.MirrorToken(ctx, name, factoryd.MirrorImport)
		if err = merr; err == nil && strings.HasPrefix(m.State, "copying") {
			err = fmt.Errorf("registration: repository %s: %w", p.Repo(), copyingSince(m))
		}
	}
	if stored, serr := r.stored(ctx, name); serr == nil {
		p = stored
	}
	return p, err
}

// admin makes, with the site admin's login, the organisation owned by
// factory-projects, the repository, the CI user in the organisation's ci
// team (package write), and the tokens: ci-<name>'s read:package for the pull secret
// and, on a rotate, its write:package of the static logins (registryLogin),
// factory-projects' read:repository, factory-merge's and factory-gate's
// write:repository and factory-chat's write:repository and write:issue,
// each limited to the repository. A token p already has is kept unless
// rotate.
func (r *Registrar) admin(ctx context.Context, p *kernel.Project, rotate bool) error {
	a, err := forge.AdminLogin(ctx, r.OpenBao)
	if err != nil {
		return err
	}
	f, repo, org, ci := r.Forgejo, p.Repo(), p.Name, p.CIUser()
	logged := func(object string, c kube.Change, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", object, err)
		}
		log.Printf("project %s: %s: %s", p.Name, object, c)
		return nil
	}
	c, err := f.AdminEnsureOrg(ctx, a, org, r.ProjectsUser)
	if err := logged("organisation "+org, c, err); err != nil {
		return err
	}
	c, err = r.ensureRepo(ctx, a, p.Name, repo)
	if err := logged("repository "+repo.String(), c, err); err != nil {
		return err
	}
	c, err = f.AdminEnsureUser(ctx, a, ci)
	if err := logged("user "+ci, c, err); err != nil {
		return err
	}
	c, err = f.AdminEnsurePackageTeam(ctx, a, org, ciTeam, ci)
	if err := logged("team "+ciTeam, c, err); err != nil {
		return err
	}
	// a repository-limited token needs its user to see the repository
	for _, u := range []struct{ name, token string }{{gateresults.MergeUser, p.MergeToken}, {factoryd.GateUser, p.GateToken}, {kernel.ChatUser, p.ChatToken}} {
		if u.token != "" && !rotate {
			continue
		}
		if err := f.AdminAddCollaborator(ctx, a, repo, u.name, "write"); err != nil {
			return fmt.Errorf("collaborator %s: %w", u.name, err)
		}
	}
	var t factoryd.ProjectTokens
	mint := func(have *string, into *string, user, name string, scopes []string, repos []kernel.Repo) error {
		if *have != "" && !rotate {
			return nil
		}
		tok, err := f.AdminMintToken(ctx, a, user, name, scopes, repos)
		if err != nil {
			return fmt.Errorf("token %s of %s: %w", name, user, err)
		}
		*into = tok
		log.Printf("project %s: token %s of %s: minted (%v%s)", p.Name, name, user, scopes, map[bool]string{true: " on " + repo.String()}[len(repos) > 0])
		return nil
	}
	if err := errors.Join(
		mint(&p.PullToken, &t.PullToken, ci, "pull", []string{"read:package"}, nil),
		mint(&p.GitToken, &t.GitToken, r.ProjectsUser, "git-"+p.Name, []string{"read:repository"}, []kernel.Repo{repo}),
		mint(&p.MergeToken, &t.MergeToken, gateresults.MergeUser, "project-"+p.Name, []string{"write:repository"}, []kernel.Repo{repo}),
		mint(&p.GateToken, &t.GateToken, factoryd.GateUser, "project-"+p.Name, []string{"write:repository"}, []kernel.Repo{repo}),
		mint(&p.ChatToken, &t.ChatToken, kernel.ChatUser, "project-"+p.Name, []string{"write:repository", "write:issue"}, []kernel.Repo{repo}),
	); err != nil {
		return err
	}
	if names, err := f.ActionSecretNames(ctx, repo); err != nil {
		return fmt.Errorf("actions secrets: %w", err)
	} else if rotate && slices.Contains(names, SecretRegistryPassword) {
		if err := r.registryLogin(ctx, a, *p); err != nil {
			return err
		}
	}
	if t == (factoryd.ProjectTokens{}) {
		log.Printf("project %s: tokens: no change", p.Name)
		return nil
	}
	if err := r.Store.SetProjectTokens(ctx, p.Name, t); err != nil {
		return err
	}
	for have, minted := range map[*string]string{&p.PullToken: t.PullToken, &p.GitToken: t.GitToken, &p.MergeToken: t.MergeToken, &p.GateToken: t.GateToken, &p.ChatToken: t.ChatToken} {
		if minted != "" {
			*have = minted
		}
	}
	return nil
}

// ensureRepo makes repo: Forgejo's migrate of the GitHub repository that
// name's import row names while the row waits for it, else empty. The
// migrate is a copy beside the reconciles (copy), which registration waits
// for without failing. A row not imported over a repository with no copy
// running here is one a restart cut, a refused migrate's (Forgejo 15 keeps
// the repository, empty) or an earlier migrate's, which Forgejo finishes
// when its caller leaves: a non-empty repository is the copy's, imported.
// An empty one made under twice the migrate's timeout ago may still be
// filling (Forgejo syncs branches and tags after the clone while the
// repository reads empty): a copying row waits, any other fails. An older
// empty one under a failed row is the refused migrate's, which Forgejo
// keeps marked being migrated for good; under a pending or
// copying row GitHub is asked: an empty source is imported, which the seed
// fills whole; one with a commit was cut. A refused or cut copy's
// repository is deleted by the admin, if a second read still finds it as
// the first did, and the copy starts again.
func (r *Registrar) ensureRepo(ctx context.Context, a forge.AdminAuth, name string, repo kernel.Repo) (kube.Change, error) {
	m, ok, err := factoryd.Mirror{}, false, error(nil)
	if r.Mirrors != nil {
		m, ok, err = r.Mirrors.MirrorToken(ctx, name, factoryd.MirrorImport)
	}
	if err != nil {
		return "", err
	}
	if !ok || strings.HasPrefix(m.State, "imported") {
		return r.Forgejo.AdminEnsureRepo(ctx, a, repo)
	}
	if _, running := r.copying.Load(name); running {
		return "", copyingSince(m)
	}
	call := r.Forgejo.AdminCall(a)
	res, exists, err := readRepo(ctx, call, repo)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", r.copy(ctx, a, name, repo, m)
	}
	young := time.Since(res.Created) <= 2*forge.MigrateTimeout
	switch {
	case !res.Empty:
		return r.imported(ctx, name, m)
	case young && strings.HasPrefix(m.State, "copying"):
		return "", copyingSince(m)
	case young:
		return "", fmt.Errorf("the repository exists, empty: a migrate of github.com/%s may still be copying; the next reconcile looks again", m.Remote)
	case !strings.HasPrefix(m.State, "failed"):
		empty, err := r.sourceEmpty(ctx, m)
		if err != nil {
			return "", err
		}
		if empty {
			return r.imported(ctx, name, m)
		}
	}
	if again, exists, err := readRepo(ctx, call, repo); err != nil || !exists || !again.Empty || !again.Created.Equal(res.Created) {
		return "", errors.Join(errors.New("the repository changed while registration read it; the next reconcile looks again"), err)
	}
	if _, err := call(ctx, http.MethodDelete, "/api/v1/repos/"+repo.String(), nil, http.StatusNoContent); err != nil {
		return "", fmt.Errorf("delete the empty repository a cut or refused copy of github.com/%s left: %w", m.Remote, err)
	}
	log.Printf("project %s: repository %s: deleted, empty since %s: the copy of github.com/%s was cut or refused, it copies again", name, repo, kernel.Moment{At: res.Created, Layout: kernel.LayoutStamp}.Words(), m.Remote)
	return "", r.copy(ctx, a, name, repo, m)
}

// repoRead is a repository as the admin reads it: empty, and when Forgejo
// made it, which for a migrate is the migrate's start.
type repoRead struct {
	Empty   bool      `json:"empty"`
	Created time.Time `json:"created_at"`
}

func readRepo(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), repo kernel.Repo) (repoRead, bool, error) {
	var res repoRead
	exists, body, err := forge.AdminExists(ctx, call, "/api/v1/repos/"+repo.String())
	if err == nil && exists {
		err = json.Unmarshal(body, &res)
	}
	return res, exists, err
}

// sourceEmpty asks GitHub whether m's repository has a commit, with m's
// token when it holds one: 409 is GitHub's "Git Repository is empty".
func (r *Registrar) sourceEmpty(ctx context.Context, m factoryd.Mirror) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.GitHub.API+"/repos/"+m.Remote+"/commits?per_page=1", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if m.Token != "" {
		req.Header.Set("Authorization", "Bearer "+m.Token)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	var commits []json.RawMessage
	switch {
	case resp.StatusCode == http.StatusConflict:
		return true, nil
	case resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&commits) == nil && len(commits) > 0:
		return false, nil
	}
	return false, fmt.Errorf("GitHub answers %s to the commits of %s: an empty source or a cut copy, the next reconcile asks again", resp.Status, m.Remote)
}

// errCopying is registration's wait for a project's copy from GitHub.
var errCopying = errors.New("copying")

func copyingSince(m factoryd.Mirror) error {
	return fmt.Errorf("%w github.com/%s since %s", errCopying, m.Remote, kernel.Moment{At: m.LastUpdate, Layout: kernel.LayoutStamp}.Words())
}

// copy writes name's import row m copying since now and starts its
// migrate into repo in a goroutine of its own, under ctx: the reconcile
// loop's, which ends with factoryd's stop and leaves the row copying for
// the next start to read against Forgejo. The copy's end, under mu, so
// after the reconcile that started it, writes imported and reconciles the
// project again, or failed with the error, which is the project's
// reconcile error until a reconcile, at least hourly, finds Forgejo's
// leftover over 20 minutes old and copies again.
func (r *Registrar) copy(ctx context.Context, a forge.AdminAuth, name string, repo kernel.Repo, m factoryd.Mirror) error {
	m.LastUpdate = time.Now()
	m.State = "copying since " + kernel.Moment{At: m.LastUpdate, Layout: kernel.LayoutStamp}.Words()
	if err := r.Mirrors.SetMirrorState(ctx, name, factoryd.MirrorImport, m.State, "", m.LastUpdate); err != nil {
		return err
	}
	r.copying.Store(name, struct{}{})
	r.copies.Add(1)
	go func() {
		defer r.copies.Done()
		err := r.Forgejo.AdminMigrateRepo(ctx, a, repo, factoryd.GitHubAddress(m.Remote), m.Token)
		r.mu.Lock()
		c, err := r.copied(ctx, name, m, err)
		r.copying.Delete(name)
		switch {
		case ctx.Err() != nil:
			log.Printf("project %s: repository %s: the copy of github.com/%s stopped with factoryd; its row stays copying", name, repo, m.Remote)
		case err != nil:
			log.Printf("project %s: repository %s: %v", name, repo, err)
			r.reconcileErrs.Store(name, fmt.Sprintf("registration: repository %s: %v", repo, err))
		default:
			log.Printf("project %s: repository %s: %s", name, repo, c)
		}
		r.mu.Unlock()
		if err != nil || ctx.Err() != nil {
			return
		}
		if p, err := r.stored(ctx, name); err != nil {
			log.Printf("project %s: %v", name, err)
		} else {
			r.Reconcile(ctx, p) // #nosec G104 -- each object's failure is logged by the run
		}
	}()
	return copyingSince(m)
}

// copied records the end of m's copy, err its migrate's: the row forgets
// the token and says imported. A refused migrate leaves the row its token
// and its start and says failed, the token taken out; one cut by ctx
// writes nothing.
func (r *Registrar) copied(ctx context.Context, name string, m factoryd.Mirror, err error) (kube.Change, error) {
	if err == nil {
		return r.imported(ctx, name, m)
	}
	msg := err.Error()
	if m.Token != "" {
		msg = strings.ReplaceAll(msg, m.Token, "[token]")
	}
	if ctx.Err() != nil {
		return "", errors.New(msg)
	}
	first, _, _ := strings.Cut(msg, "\n")
	return "", errors.Join(errors.New(msg), r.Mirrors.SetMirrorState(ctx, name, factoryd.MirrorImport, "failed: "+textutil.Truncate(first, 120), msg, m.LastUpdate))
}

func (r *Registrar) imported(ctx context.Context, name string, m factoryd.Mirror) (kube.Change, error) {
	now := time.Now()
	return kube.Change("imported from " + m.Remote), errors.Join(r.Mirrors.SetMirrorToken(ctx, name, factoryd.MirrorImport, ""),
		r.Mirrors.SetMirrorState(ctx, name, factoryd.MirrorImport, "imported "+kernel.Moment{At: now, Layout: kernel.LayoutStamp}.Words(), "", now))
}

func (r *Registrar) stored(ctx context.Context, name string) (kernel.Project, error) {
	p, ok, err := r.Store.Project(ctx, name)
	if err == nil && !ok {
		err = fmt.Errorf("project %s: %w", name, kernel.ErrNotFound)
	}
	return p, err
}

// hookEvents are the events a project hook subscribes to: today's list,
// and the workflow-run events once the server is Forgejo 17 or later. A
// server whose version cannot be read leaves the subscription as it is:
// the hook at hooks[i] keeps its events, a new hook gets today's list.
func (r *Registrar) hookEvents(ctx context.Context, hooks []forge.Hook, i int) []string {
	major, err := r.Forgejo.MajorVersion(ctx)
	switch {
	case err != nil:
		if !r.versionFailed.Swap(true) {
			log.Printf("forgejo version: %v: hook events stay as they are", err)
		}
		if i >= 0 {
			return hooks[i].Events
		}
		return ProjectHookEvents
	case major >= 17:
		r.versionFailed.Store(false)
		return slices.Concat(ProjectHookEvents, RunHookEvents)
	}
	r.versionFailed.Store(false)
	return ProjectHookEvents
}
