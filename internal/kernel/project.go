package kernel

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Project is a repository the factory works on, the namespaces it deploys
// into and its settings: its file projects/<name>.yaml in the
// configuration joined with its row, which keeps what
// registration minted. objects factory makes the project its own Forgejo
// organisation <name>/<name> whose Forgejo and cluster
// objects factoryd keeps; objects seed leaves them to the
// infra repository and the seed, and factoryd only reads.
type Project struct {
	Name         string
	Repository   string // owner/name
	MergeRule    string // auto | human
	Objects      string // factory | seed
	Agents       string // coder | none
	Notify       []string
	Namespaces   []string
	Environments []Environment
	Quota        policy.Quota
	// Secrets are "secret/key" entries: each namespace gets the secret with
	// a random value for the key when it is missing.
	Secrets []string
	// Egress are the host names outside the cluster its namespaces reach
	// on 443.
	Egress []string
	// Envelope is the file's envelope and standing block, else the policy's.
	Envelope policy.Envelope
	// Budget is the file's budget block; nil without one.
	Budget *policy.ProjectBudget
	// CacheGiB is the cap of each of its two caches.
	CacheGiB int
	// CI sizes the runner pods of its CI jobs; nil for the default size.
	CI *policy.CIConfig
	// Tokens name a seed project's seeded secrets.
	Tokens policy.SeedTokens
	// Process names the process the project's cards follow and Tracks are
	// its tracks, both in the version in force; "" and none on agents none.
	Process string
	Tracks  policy.Tracks
	// Template names the template registration seeds an empty repository
	// with; TemplateFiles are its files in the same configuration version.
	Template      string
	TemplateFiles map[string]string
	// Images are the file's image pins by name.
	Images map[string]policy.ImagePin
	// Companions are the repositories the project reads beside its own, as
	// its file declares them.
	Companions []policy.Companion
	// File is whether the configuration holds projects/<name>.yaml: a row
	// without one is kept for its tokens and nothing acts on it.
	File      bool
	CreatedAt time.Time
	UpdatedAt time.Time
	// ReadyAt is when a reconcile first found every object in place; zero:
	// not yet.
	ReadyAt time.Time

	// ReadTokenHash and HookSecretHash are sha256 hex of FACTORY_READ_TOKEN
	// and of the webhook secret last set. The tokens registration
	// mints, never shown: ci-<name>'s read:package (PullToken, the image
	// pull secret), factory-projects' read:repository limited to the
	// repository (GitToken, Flux's source), factory-merge's
	// write:repository limited to it (MergeToken, the merge),
	// factory-gate's (GateToken, the merge gate's approval) and
	// factory-chat's write:repository and write:issue limited to it
	// (ChatToken, the project agent's turns no human started).
	ReadTokenHash  string
	HookSecretHash string
	// HostKeyHash is sha256 hex of the FACTORY_SSH_HOST_KEY secret set;
	// StagingHash of STAGING_URL and STAGING_SECRETS.
	HostKeyHash string
	StagingHash string
	PullToken   string
	GitToken    string
	MergeToken  string
	GateToken   string
	ChatToken   string
}

// Minted reports whether registration has run: the organisation, the
// repository and the tokens exist.
func (p Project) Minted() bool { return p.GitToken != "" }

// Active reports whether factoryd works on the project's repository: it
// has a file, and a factory project's registration has run.
func (p Project) Active() bool {
	return p.File && (p.Objects == policy.ObjectsSeed || p.Minted())
}

// Coder reports whether agent tasks run on the project.
func (p Project) Coder() bool { return p.Active() && p.Agents == policy.AgentsCoder }

// CIUser is the project's own CI user: it belongs to its organisation
// only, with package write.
func (p Project) CIUser() string { return "ci-" + p.Name }

// Environment is one Flux Kustomization of a project.
type Environment = policy.Environment

// StagingPath is the environment a template's main CI rolls and
// smoke-tests (templates/ts-go/.forgejo/workflows/ci.yml).
const StagingPath = "deploy/staging"

// Staging is the project's environment at StagingPath.
func (p Project) Staging() (Environment, bool) {
	i := slices.IndexFunc(p.Environments, func(e Environment) bool { return e.Path == StagingPath })
	if i < 0 {
		return Environment{}, false
	}
	return p.Environments[i], true
}

// Repo is the project's repository.
func (p Project) Repo() Repo {
	owner, name, _ := strings.Cut(p.Repository, "/")
	return Repo{Owner: owner, Name: name}
}

// ReadRepositories are the repositories the project reads: its own and
// each companion's, sorted.
func (p Project) ReadRepositories() []string {
	return policy.ProjectConfig{Repository: p.Repository, Companions: p.Companions}.ReadRepositories()
}

// NotifyOrApprovers is who the project's pings go to: its notify list,
// else its approvers.
func (p Project) NotifyOrApprovers(approvers []string) []string {
	if len(p.Notify) > 0 {
		return p.Notify
	}
	return approvers
}

// HashToken is the stored form of a bearer token.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ReadTokenMatches compares a presented bearer against the stored hash in
// constant time; an empty stored hash matches nothing.
func (p Project) ReadTokenMatches(token string) bool {
	if p.ReadTokenHash == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(HashToken(token)), []byte(p.ReadTokenHash)) == 1
}
