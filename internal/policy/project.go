package policy

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ProjectDefault is what a project file leaves out takes:
// the in-cluster quota of each of its namespaces and its envelope's
// standing block.
type ProjectDefault struct {
	// Quota is each of the project's namespaces' ResourceQuota.
	Quota Quota `yaml:"quota" json:"quota"`
	// Standing bounds the project's standing resources.
	Standing Standing `yaml:"standing" json:"standing"`
}

// Quota is one namespace's ResourceQuota in Kubernetes quantities: CPU and
// memory bound requests and limits alike, storage the claims' requests.
type Quota struct {
	// CPU bounds CPU requests and limits, such as 2 or 500m.
	CPU string `yaml:"cpu" json:"cpu"`
	// Memory bounds memory requests and limits, such as 4Gi.
	Memory string `yaml:"memory" json:"memory"`
	// Storage bounds the persistent volume claims' requests, such as 10Gi.
	Storage string `yaml:"storage" json:"storage"`
}

// Standing bounds a project's standing resources: no lease, created by
// registration or a human, never by an agent session, a fixed monthly line.
type Standing struct {
	// MonthlyEUR is the fixed monthly line for standing resources.
	MonthlyEUR float64 `yaml:"monthly_eur" json:"monthly_eur"`
	// ServerTypes are the server types a standing resource may have.
	ServerTypes []string `yaml:"server_types" json:"server_types"`
	// MaxCount is how many standing servers may exist at once.
	MaxCount int `yaml:"max_count" json:"max_count"`
}

// Merge rules: auto merges a clean agent pull request without a human,
// human waits for an approver.
const (
	MergeAuto  = "auto"
	MergeHuman = "human"
)

// DefaultProject is what a policy without project_default gives.
var DefaultProject = ProjectDefault{Quota: Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"},
	Standing: Standing{ServerTypes: []string{}}}

// DefaultWorkInProgress is how many of a project's cards hold a work
// slot at once when its file sets no work_in_progress.
const DefaultWorkInProgress = 5

// DefaultCacheGiB is the cap of each of a project's two caches, in GiB,
// when its file sets no cache_gib, and the largest cap a file may set.
const DefaultCacheGiB = 10

// Project is the policy's project_default, else DefaultProject.
func (d Document) Project() ProjectDefault {
	if d.ProjectDefault == nil {
		p := DefaultProject
		p.Standing.ServerTypes = slices.Clone(p.Standing.ServerTypes)
		return p
	}
	return *d.ProjectDefault
}

// DefaultEnvelope is the envelope of a project whose file sets none: the
// task block from envelope_default, the standing block from
// project_default.
func (d Document) DefaultEnvelope() Envelope {
	env := d.EnvelopeDefault
	env.ServerTypes = slices.Clone(env.ServerTypes)
	env.Standing = d.Project().Standing
	return env
}

// EnvelopeOf is p's envelope: its file's task and standing blocks, each
// absent one the default's.
func (d Document) EnvelopeOf(p ProjectConfig) Envelope {
	env := d.DefaultEnvelope()
	if p.Envelope != nil {
		env = *p.Envelope
		env.ServerTypes = slices.Clone(env.ServerTypes)
		env.Standing = d.Project().Standing
	}
	if p.Standing != nil {
		env.Standing = *p.Standing
		env.Standing.ServerTypes = slices.Clone(p.Standing.ServerTypes)
	}
	return env
}

// QuotaOf is p's namespaces' quota: its file's, else project_default's.
func (d Document) QuotaOf(p ProjectConfig) Quota {
	if p.Quota != nil {
		return *p.Quota
	}
	return d.Project().Quota
}

// ProjectOf is the project whose file names repository.
func (t Tree) ProjectOf(repository string) (string, ProjectConfig, bool) {
	for name, p := range t.Projects {
		if p.Repository == repository {
			return name, p, true
		}
	}
	return "", ProjectConfig{}, false
}

// ModelAliases is the aliases map of a key minted for a task of repository:
// every model of models to the project file's model_alias_target. None when
// the file leaves it out or no file names repository.
func (t Tree) ModelAliases(repository string, models []string) map[string]string {
	_, p, _ := t.ProjectOf(repository)
	if p.ModelAliasTarget == "" {
		return nil
	}
	aliases := make(map[string]string, len(models))
	for _, m := range models {
		aliases[m] = p.ModelAliasTarget
	}
	return aliases
}

// StepChangeOf is the change the project file naming repository makes to
// step; none when no file names repository or the file leaves step alone.
func (t Tree) StepChangeOf(repository, step string) StepChange {
	_, p, _ := t.ProjectOf(repository)
	return p.Steps[step]
}

// ProjectCap is the name of repository's project and its month cap, its
// file's budget.month_eur: +Inf when the file sets none or no file names
// repository.
func (t Tree) ProjectCap(repository string) (string, float64) {
	name, p, _ := t.ProjectOf(repository)
	if p.Budget == nil {
		return name, math.Inf(1)
	}
	return name, p.Budget.MonthEUR
}

// WorkInProgressOf is how many of repository's cards hold a work slot at
// once: its project file's work_in_progress, else the default.
func (t Tree) WorkInProgressOf(repository string) int {
	if _, p, ok := t.ProjectOf(repository); ok && p.WorkInProgress > 0 {
		return p.WorkInProgress
	}
	return DefaultWorkInProgress
}

// ApproversOf are the approvers of repository's project: its file's,
// else the policy's.
func (t Tree) ApproversOf(repository string) []string {
	if _, p, _ := t.ProjectOf(repository); len(p.Approvers) > 0 {
		return p.Approvers
	}
	return t.Document.Approvers
}

// ForgejoLogin reports whether u is a Forgejo user name.
func ForgejoLogin(u string) bool { return forgejoLogin.MatchString(u) }

// EnvelopeOf is the envelope of repository's project, the default one for
// a repository no file names.
func (t Tree) EnvelopeOf(repository string) Envelope {
	_, p, _ := t.ProjectOf(repository)
	return t.Document.EnvelopeOf(p)
}

var quantity = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(m|k|M|G|T|Ki|Mi|Gi|Ti)?$`)

// Quantity reports whether q is a plain Kubernetes Quantity (no exponent,
// no sign).
func Quantity(q string) bool { return quantity.MatchString(q) }

// Validate checks a quota; each field must be a quantity.
func (q Quota) Validate() error {
	for _, f := range []struct{ name, v string }{{"cpu", q.CPU}, {"memory", q.Memory}, {"storage", q.Storage}} {
		if !Quantity(f.v) {
			return fmt.Errorf("quota.%s %q is not a Kubernetes quantity such as 2, 500m or 4Gi", f.name, f.v)
		}
	}
	return nil
}

// Validate checks a standing block: zero values close it to new standing
// resources without a human raising it.
func (s Standing) Validate() error {
	if s.MonthlyEUR < 0 {
		return errors.New("standing.monthly_eur must not be negative")
	}
	if s.MaxCount < 0 {
		return errors.New("standing.max_count must not be negative")
	}
	if slices.Contains(s.ServerTypes, "") {
		return errors.New("standing.server_types must not list an empty type")
	}
	return nil
}

func (p ProjectDefault) validate() error {
	if err := p.Quota.Validate(); err != nil {
		return fmt.Errorf("project_default.%w", err)
	}
	if err := p.Standing.Validate(); err != nil {
		return fmt.Errorf("project_default.%w", err)
	}
	return nil
}

// ProjectConfig is projects/<name>.yaml: one project, the file name its
// name.
type ProjectConfig struct {
	// Repository is the project's Forgejo repository, owner/name.
	Repository string `yaml:"repository" json:"repository"`
	// MergeRule: auto merges a clean agent pull request without a human,
	// human waits for an approver.
	MergeRule string `yaml:"merge_rule" json:"merge_rule"`
	// Objects names who creates and reconciles the project's repository
	// objects: factory (registration) or seed (the infra repository and
	// the seed; factoryd only reads).
	Objects string `yaml:"objects" json:"objects"`
	// Agents: coder lets agent tasks run, none sends every issue to the
	// human lane and refuses tasks.
	Agents string `yaml:"agents" json:"agents"`
	// Process names the file processes/<name>.yaml the project's cards
	// pass; required with agents coder, not allowed with agents none.
	Process string `yaml:"process,omitempty" json:"process,omitempty"`
	// Template names the directory templates/<name>/ registration seeds
	// the empty repository's main with; a factory project's only.
	Template string `yaml:"template,omitempty" json:"template,omitempty"`
	// Audit runs the process's audit stage on the project's pull
	// requests; absent: it does not.
	Audit bool `yaml:"audit,omitempty" json:"audit,omitempty"`
	// Messengers forbids delivery on Telegram and Discord (roadmap 145):
	// a notification line leaves the factory for the venue's servers.
	// Absent or true: delivery is on.
	Messengers *bool `yaml:"messengers,omitempty" json:"messengers,omitempty"`
	// The vulnerability scan follows the calls from this project's Go code into its dependencies and says for each finding whether the code reaches the vulnerable function. It needs the factory's Go module proxy.
	ScanCallAnalysis bool `yaml:"scan_call_analysis,omitempty" json:"scan_call_analysis,omitempty"`
	// AcceptedVulnerabilities are the known vulnerabilities a human accepted
	// in this project, each until a date. The vulnerability scan leaves them
	// off its list of open findings and names them apart from it. Absent:
	// none.
	AcceptedVulnerabilities []AcceptedVulnerability `yaml:"accepted_vulnerabilities,omitempty" json:"accepted_vulnerabilities,omitempty"`
	// An architect agent decides each case of a broken structure rule in this project.
	Architect *Architect `yaml:"architect,omitempty" json:"architect,omitempty"`
	// The metrics page's section Code leaves out the numbers this setting names.
	CodePage *CodePage `yaml:"code_page,omitempty" json:"code_page,omitempty"`
	// Notify are the Forgejo users told about the project's cards; empty:
	// the project's approvers.
	Notify []string `yaml:"notify,omitempty" json:"notify"`
	// Approvers are the Forgejo users who may authorize the project's
	// spend in the console (approve its merges and resource requests,
	// accept and start its plans) and invite humans to it; empty: the
	// policy's approvers.
	Approvers []string `yaml:"approvers,omitempty" json:"approvers"`
	// Namespaces are the cluster namespaces the project deploys into.
	Namespaces []string `yaml:"namespaces,omitempty" json:"namespaces"`
	// Environments are the project's deploy directories, one Flux
	// Kustomization each.
	Environments []Environment `yaml:"environments,omitempty" json:"environments"`
	// Quota is each namespace's ResourceQuota; absent: project_default's.
	// Stricter wins: bounded by policy.yaml's project_default.quota, each
	// value at most the policy's; a looser file is rejected.
	Quota *Quota `yaml:"quota,omitempty" json:"quota,omitempty"`
	// Secrets are secret/key entries: each namespace gets the secret with
	// a random value for the key when it is missing.
	Secrets []string `yaml:"secrets,omitempty" json:"secrets"`
	// Envelope bounds what the project's tasks commission in the agent
	// cloud project without a human; absent: envelope_default. Stricter
	// wins: bounded by policy.yaml's envelope_default, each number at most
	// the policy's, each server type one it lists; a looser file is
	// rejected.
	Envelope *Envelope `yaml:"envelope,omitempty" json:"envelope,omitempty"`
	// Standing bounds the project's standing resources; absent:
	// project_default's. Stricter wins: bounded by policy.yaml's
	// project_default.standing, each number at most the policy's, each
	// server type one it lists; a looser file is rejected.
	Standing *Standing `yaml:"standing,omitempty" json:"standing,omitempty"`
	// Egress are the host names outside the cluster the project's
	// namespaces may reach, on 443 only; absent: none. A factory project's
	// only: its network policy is registration's.
	Egress []string `yaml:"egress,omitempty" json:"egress"`
	// Tokens name the seeded secrets factoryd reaches a seed project's
	// repository with; a factory project's are registration's own.
	Tokens *SeedTokens `yaml:"tokens,omitempty" json:"tokens,omitempty"`
	// Time overrides limits.agent_time and limits.check_in (and the
	// class's or process's, if set) for the project's tasks: most
	// specific wins, a project's own file over the process, the process
	// over the class.
	Time *Time `yaml:"time,omitempty" json:"time,omitempty"`
	// Budget caps the spend of the project's tasks together; absent: the
	// project has no cap of its own. Stricter wins: bounded by policy.yaml's
	// budget.month_eur and budget.task_max_eur; a looser file is rejected.
	Budget *ProjectBudget `yaml:"budget,omitempty" json:"budget,omitempty"`
	// Escalation is the project's escalation block, its keys over
	// policy.yaml's. Stricter wins: bounded by policy.yaml's escalation,
	// each part of the pool and the card draw at most the policy's. A
	// looser file is rejected.
	Escalation *Escalation `yaml:"escalation,omitempty" json:"escalation,omitempty"`
	// Waits are the project's wait bounds, each over policy.yaml's. Each
	// lies between 1m and 7 days. Stricter wins: each bound at most the
	// policy's, and a longer one is rejected. Absent or 0: policy.yaml's.
	Waits *Waits `yaml:"waits,omitempty" json:"waits,omitempty"`
	// WorkInProgress is how many of the project's cards hold a work slot
	// at once (running, closing, in review in any gate but the approval's,
	// or queued and admitted); a queued card starts only under it. Absent:
	// the default, 5.
	WorkInProgress int `yaml:"work_in_progress,omitempty" json:"work_in_progress,omitempty"`
	// Model runs a coding card's first session on Models.Stronger instead
	// of the ladder's first rung; the only accepted value is "stronger".
	// Absent: a coding card starts on the first rung. The planner and
	// report sessions keep their own rung.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
	// ModelAliasTarget is the one model that serves every model call the
	// project's tasks make, whatever alias the call asks for: the gateway
	// maps every alias of their keys to it, and the call stays booked under
	// its alias at the alias's price. The only accepted value is "scripted",
	// the load test's provider. Absent: LiteLLM's model map serves each alias.
	ModelAliasTarget string `yaml:"model_alias_target,omitempty" json:"model_alias_target,omitempty"`
	// Chat is the project agent's block for this project; its keys
	// replace the policy's.
	Chat *ChatConfig `yaml:"chat,omitempty" json:"chat,omitempty"`
	// Autonomy is how much the project agent may do without its human's
	// OK: manual confirms everything, assisted starts and files ready
	// work itself, autonomous runs the chat within the always-confirm
	// set. Absent: manual.
	Autonomy string `yaml:"autonomy,omitempty" json:"autonomy,omitempty"`
	// QueueCap bounds how many of the project's cards hold no admission
	// stamp, the queued cards a slot has not taken yet; a filing at the
	// cap refuses. Absent: 8.
	QueueCap int `yaml:"queue_cap,omitempty" json:"queue_cap,omitempty"`
	// CacheGiB caps each of the project's two caches, its CI cache and its
	// agents' cache: every node keeps this much room for each, and infra's
	// prune holds the cache to it. 1 to DefaultCacheGiB; absent:
	// DefaultCacheGiB.
	CacheGiB int `yaml:"cache_gib,omitempty" json:"cache_gib,omitempty"`
	// RefillBelow is the queue depth the project's roadmap pull wakes at:
	// when the waiting cards fall below it, one turn reads the doc
	// repository's roadmap and files its ripe items. Absent or 0: no
	// pull wake.
	RefillBelow int `yaml:"refill_below,omitempty" json:"refill_below,omitempty"`
	// Routines are the project's recurring work, each run filing a card on
	// its schedule.
	Routines []Routine `yaml:"routines,omitempty" json:"routines,omitempty"`
	// Chain is the project's merge chain: its mode, the commit statuses
	// every head must carry and the stall bound; a file without one gets
	// mode run and a 30m stall.
	Chain ChainConfig `yaml:"chain,omitempty" json:"chain,omitempty"`
	// Images pins the project's sandbox images by name: factoryd writes the
	// block through an auto-merged pull request after each build, and cards
	// run on the pinned digests.
	Images map[string]ImagePin `yaml:"images,omitempty" json:"images,omitempty"`
	// Companions are the repositories of this Forgejo the project reads
	// beside its own: a card's plan filing pins each companion's main on
	// the card and its gates hold the merge until the project's own merge
	// chain has reached that pin. Absent: none.
	Companions []Companion `yaml:"companions,omitempty" json:"companions,omitempty"`
	// Commands sorts the commands a session runs into classes the
	// session-time metric sums. Absent: the repository's check script is
	// check, its changed mode check_changed.
	Commands *CommandsConfig `yaml:"commands,omitempty" json:"commands,omitempty"`
	// Parts are the groups of files the update moves, one pull request
	// each, in the order of their moves. Absent: none.
	Parts []Part `yaml:"parts,omitempty" json:"parts,omitempty"`
	// Steps changes, by harness step, the built-in tools and the skills
	// the step's sessions get in this project. Absent: every step as its
	// profile has it.
	Steps map[string]StepChange `yaml:"steps,omitempty" json:"steps,omitempty"`
	// CI sizes the runner pods of the project's CI jobs. Absent: every
	// job requests DefaultCIJob.
	CI *CIConfig `yaml:"ci,omitempty" json:"ci,omitempty"`
}

// AcceptedVulnerability is one known vulnerability a human accepted in a
// project, with why and for how long.
type AcceptedVulnerability struct {
	// ID is the advisory's ID as the scan names it, such as
	// GHSA-fjhj-hvgg-j937. It covers the advisory's other IDs too.
	ID string `yaml:"id" json:"id"`
	// Reason says on one line why the vulnerability cannot harm the project.
	Reason string `yaml:"reason" json:"reason"`
	// Accepted is the day a human accepted it, such as 2026-12-30.
	Accepted string `yaml:"accepted" json:"accepted"`
	// Until is the day the acceptance ends, at most one year after accepted.
	// From the start of that day in UTC the scan lists the vulnerability
	// again.
	Until string `yaml:"until" json:"until"`
}

// AcceptedAt are the accepted vulnerabilities whose acceptance has not ended
// at now.
func (p ProjectConfig) AcceptedAt(now time.Time) []AcceptedVulnerability {
	today := now.UTC().Format(time.DateOnly)
	var out []AcceptedVulnerability
	for _, a := range p.AcceptedVulnerabilities {
		if today < a.Until {
			out = append(out, a)
		}
	}
	return out
}

// validate judges a by its own two dates, never by whether it ended: a stored
// configuration is judged again at each start, and an acceptance that ends
// must not turn a valid one into a refused one.
func (a AcceptedVulnerability) validate(now time.Time) error {
	if !advisoryID.MatchString(a.ID) {
		return fmt.Errorf("id %q: write the advisory's ID as the scan names it, such as GHSA-fjhj-hvgg-j937", a.ID)
	}
	if strings.TrimSpace(a.Reason) == "" || strings.ContainsFunc(a.Reason, unicode.IsControl) {
		return fmt.Errorf("%s: reason %q: say on one line why the vulnerability cannot harm the project", a.ID, a.Reason)
	}
	from, err := time.Parse(time.DateOnly, a.Accepted)
	if err != nil {
		return fmt.Errorf("%s: accepted %q: write the day of the decision as year-month-day, such as 2026-12-30", a.ID, a.Accepted)
	}
	until, err := time.Parse(time.DateOnly, a.Until)
	if err != nil {
		return fmt.Errorf("%s: until %q: write the day the acceptance ends as year-month-day, such as 2027-03-30", a.ID, a.Until)
	}
	switch last := from.AddDate(1, 0, 0); {
	case from.After(now.AddDate(0, 0, 1)): // a day of slack for the zones ahead of UTC
		return fmt.Errorf("%s: accepted %s is in the future: write the day of the decision", a.ID, a.Accepted)
	case !until.After(from):
		return fmt.Errorf("%s: until %s is not after accepted %s: write a later day, or remove the entry", a.ID, a.Until, a.Accepted)
	case until.After(last):
		return fmt.Errorf("%s: until %s is more than one year after accepted %s: write %s or an earlier day", a.ID, a.Until, a.Accepted, last.Format(time.DateOnly))
	}
	return nil
}

// CIConfig is a project's CI: what the runner pod of each job requests
// of a node, by the job's name as Forgejo lists it. A job it does not
// name requests DefaultCIJob.
type CIConfig struct {
	// Jobs are the requests of the jobs the project sizes, by job name.
	Jobs map[string]CIJob `yaml:"jobs" json:"jobs"`
}

// CIJob is what one CI job's runner pod requests: memory and CPU as
// Kubernetes quantities, each at most the pod's limit (CIPodLimit); one
// left out is DefaultCIJob's.
type CIJob struct {
	// Memory is the job's memory request, a quantity such as 4400Mi.
	Memory string `yaml:"memory,omitempty" json:"memory,omitempty"`
	// CPU is the job's CPU request, a quantity such as 2 or 500m.
	CPU string `yaml:"cpu,omitempty" json:"cpu,omitempty"`
}

// DefaultCIJob is the request of a CI job no project file sizes, and
// CIPodLimit the limit of every CI runner pod, the hard stop.
var (
	DefaultCIJob = CIJob{Memory: "1Gi", CPU: "1"}
	CIPodLimit   = CIJob{Memory: "5Gi", CPU: "4"}
)

// Job is the request of the runner pod of CI job name.
func (c *CIConfig) Job(name string) CIJob {
	j := DefaultCIJob
	if c != nil {
		j.Memory = cmp.Or(c.Jobs[name].Memory, j.Memory)
		j.CPU = cmp.Or(c.Jobs[name].CPU, j.CPU)
	}
	return j
}

// StepChange is one harness step's change in a project: built-in tools
// taken away, skills added and taken away. A project never adds a tool.
type StepChange struct {
	// RemoveTools are built-in tools of the step's profile its sessions
	// do not get. Absent: none.
	RemoveTools []string `yaml:"remove_tools,omitempty" json:"remove_tools,omitempty"`
	// AddSkills are skills of the catalog, named class/name, the step's
	// sessions get after the profile's. Absent: none.
	AddSkills []string `yaml:"add_skills,omitempty" json:"add_skills,omitempty"`
	// RemoveSkills are skills of the step's profile its sessions do not
	// get. Absent: none.
	RemoveSkills []string `yaml:"remove_skills,omitempty" json:"remove_skills,omitempty"`
}

// The version steps from which a move of a part is guarded.
const (
	DataPatch = "patch"
	DataMinor = "minor"
	DataMajor = "major"
)

// RestoreProven is the one value of a part's restore.
const RestoreProven = "proven"

// Part is a group of files of the project's repository that moves as one
// pull request.
type Part struct {
	// Name is the part's name, which its card carries.
	Name string `yaml:"name" json:"name"`
	// Paths are files or directories of the repository; every marker under
	// them belongs to the part. A part with by_hand may have none.
	Paths []string `yaml:"paths,omitempty" json:"paths,omitempty"`
	// Notes is the https address of the maker's release notes, which the
	// part's card links.
	Notes string `yaml:"notes,omitempty" json:"notes,omitempty"`
	// Needs names an earlier part of the project that moves first: while it
	// is behind the lists, this part waits.
	Needs string `yaml:"needs,omitempty" json:"needs,omitempty"`
	// Data is the smallest version step that needs the guard's way back,
	// patch, minor or major: it can change the data the part stores, or a
	// broken part cannot apply its own revert. Such a move runs only with
	// restore: proven, while no session runs and after a backup. Absent: a
	// revert undoes every move.
	Data string `yaml:"data,omitempty" json:"data,omitempty"`
	// Restore is proven once a restore of the part's data was proven on a
	// trial cluster. Absent: the factory lists the part's data moves and
	// makes none.
	Restore string `yaml:"restore,omitempty" json:"restore,omitempty"`
	// NodeJob says that the job node-update carries the part's move to the
	// nodes, so its judgment reads the job's state too. The part's name is
	// the job's name of it, talos or kubernetes.
	NodeJob bool `yaml:"node_job,omitempty" json:"node_job,omitempty"`
	// ByHand says that a human moves the part by the runbook: the factory
	// never moves it, and its paths may hold digests without a marker.
	ByHand bool `yaml:"by_hand,omitempty" json:"by_hand,omitempty"`
}

func (p Part) validate() error {
	switch {
	case !projectFileName.MatchString(p.Name):
		return fmt.Errorf("part %q: the name: lowercase letters, digits and dashes, at most 37", p.Name)
	case !p.ByHand && len(p.Paths) == 0:
		return fmt.Errorf("part %s: no paths: only a part with by_hand may have none", p.Name)
	case p.ByHand && (p.Data != "" || p.Restore != "" || p.NodeJob):
		return fmt.Errorf("part %s: by_hand says that a human moves the part, so leave data, restore and node_job out", p.Name)
	case p.Data != "" && p.Data != DataPatch && p.Data != DataMinor && p.Data != DataMajor:
		return fmt.Errorf("part %s: data %q: write %s, %s or %s", p.Name, p.Data, DataPatch, DataMinor, DataMajor)
	case p.Restore != "" && p.Restore != RestoreProven:
		return fmt.Errorf("part %s: restore %q: write %s, or leave it out while no restore was proven", p.Name, p.Restore, RestoreProven)
	case p.Restore != "" && p.Data == "":
		return fmt.Errorf("part %s: restore says that the part's data comes back, and the part names no data: add data, or leave restore out", p.Name)
	case p.NodeJob && p.Name != "talos" && p.Name != "kubernetes":
		return fmt.Errorf("part %s: node_job: the job node-update moves only talos and kubernetes: name the part one of them, or leave node_job out", p.Name)
	case p.NodeJob && p.Data != "":
		return fmt.Errorf("part %s: node_job moves the nodes, which hold no part's data: leave data out", p.Name)
	}
	if p.Notes != "" {
		if u, err := url.Parse(p.Notes); err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("part %s: notes %q: an https address", p.Name, p.Notes)
		}
	}
	return nil
}

// CommandsConfig is a project's command classes in match order: a command
// takes the first class one of whose patterns it matches, else it is other.
type CommandsConfig struct {
	// Classes are the classes in match order.
	Classes []CommandClass `yaml:"classes" json:"classes"`
}

// CommandClass is one class of commands.
type CommandClass struct {
	// Name is the class's name on the metrics page; check and
	// check_changed are what the check share sums, other is the rest.
	Name string `yaml:"name" json:"name"`
	// Match are regular expressions (RE2) over the command's whole text:
	// one that matches makes the command this class's.
	Match []string `yaml:"match" json:"match"`
}

// CheckClasses are the classes the check share sums.
var CheckClasses = []string{"check", "check_changed"}

// The default classes match a command only when the whole command is a run
// of the check script: an optional `cd dir &&` and environment assignments
// before it, its arguments on its own line, and `2>&1` and a tail or head
// after it. Any other command that rides along (`sleep 600; bash check`,
// a second line) is no check.
const (
	checkLead = "^\\s*(cd\\s+[^\\s;&|()`$<>]+\\s*&&\\s*)?([A-Za-z_][A-Za-z0-9_]*=[^\\s;&|()`<>]*\\s+)*(bash\\s+(\\./)?check|\\./check)"
	checkArgs = "([ \\t]+[^;&|()`$<>\\n]*)?"
	checkEnd  = `(\s+2>&1)?(\s*\|\s*(tail|head)(\s+-n?\s*\d+)?)?\s*$`
)

// DefaultCommandClasses are a project's classes without a commands block:
// a run of the repository's check script at its root, the changed mode
// first.
var DefaultCommandClasses = []CommandClass{
	{Name: "check_changed", Match: []string{checkLead + `\s+changed` + checkArgs + checkEnd}},
	{Name: "check", Match: []string{checkLead + checkArgs + checkEnd}},
}

// CommandClassOf is the class a command of the project's sessions falls
// in, "" for other. The patterns passed Validate, so they compile.
func (p ProjectConfig) CommandClassOf() func(command string) string {
	classes := DefaultCommandClasses
	if p.Commands != nil {
		classes = p.Commands.Classes
	}
	type class struct {
		name string
		res  []*regexp.Regexp
	}
	compiled := make([]class, len(classes))
	for i, c := range classes {
		compiled[i].name = c.Name
		for _, m := range c.Match {
			compiled[i].res = append(compiled[i].res, regexp.MustCompile(m))
		}
	}
	return func(command string) string {
		for _, c := range compiled {
			for _, re := range c.res {
				if re.MatchString(command) {
					return c.name
				}
			}
		}
		return ""
	}
}

// Companion is one repository of this Forgejo the project reads beside its
// own.
type Companion struct {
	// Repository is the companion's Forgejo repository, owner/name of this
	// instance.
	Repository string `yaml:"repository" json:"repository"`
	// Sandbox lets a session clone the companion read-only into
	// /workspace/companions/<name>; absent: no clone, the gates still pin.
	Sandbox bool `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
}

// ReadRepositories are the repositories the project reads: its own and
// each companion's, sorted.
func (p ProjectConfig) ReadRepositories() []string {
	repos := []string{p.Repository}
	for _, c := range p.Companions {
		repos = append(repos, c.Repository)
	}
	slices.Sort(repos)
	return repos
}

// CacheCap is the cap of each of the project's caches in GiB: its
// cache_gib, else DefaultCacheGiB.
func (p ProjectConfig) CacheCap() int { return cmp.Or(p.CacheGiB, DefaultCacheGiB) }

// AutonomyState is the project's autonomy as the selector shows it: full
// auto when autonomous runs merge_rule auto, else the level, else
// manual.
func (p ProjectConfig) AutonomyState() string {
	if p.Autonomy == AutonomyAutonomous && p.MergeRule == MergeAuto {
		return AutonomyFullAuto
	}
	return cmp.Or(p.Autonomy, AutonomyManual)
}

// QueueCapOf is how many of repository's cards may wait unstarted: its
// project file's queue_cap, else the default.
func (t Tree) QueueCapOf(repository string) int {
	if _, p, ok := t.ProjectOf(repository); ok && p.QueueCap > 0 {
		return p.QueueCap
	}
	return DefaultQueueCap
}

// RefillBelowOf is the queue depth repository's roadmap pull wakes at:
// its project file's refill_below, 0 — no pull wake — without one.
func (t Tree) RefillBelowOf(repository string) int {
	if _, p, ok := t.ProjectOf(repository); ok {
		return p.RefillBelow
	}
	return 0
}

// ChainConfig is a project file's chain block: how the CI chain of its
// repository's main is watched, so a merged card ends done only when its
// change runs live.
type ChainConfig struct {
	// Mode runs the watch (run) or turns it off (none). Absent: run; a
	// repository whose workflows list comes back empty watches nothing,
	// which the poller holds.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Requires are the commit-status contexts every head must carry green
	// beside its push runs; absent: none.
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty"`
	// TestContext is the status context that proves a main run tested its
	// commit. A finished run older than main's newest whose commit shows it
	// skipped or absent was superseded: its cards take the verdict of the
	// first later run that tested them. Absent: no run is superseded.
	TestContext string `yaml:"test_context,omitempty" json:"test_context,omitempty"`
	// Stall is how long a run or a required context may stay pending
	// before the chain is stalled; absent: 30m, and 60m for a project with a
	// prod environment.
	Stall time.Duration `yaml:"stall,omitempty" json:"stall,omitempty"`
}

// ChainModeRun is the chain mode that watches a project's merges.
const ChainModeRun = "run"

// DefaultChainStall is the stall bound of a chain block without one.
const DefaultChainStall = 30 * time.Minute

// Resolved is the chain with what the file left out filled: mode run,
// the stall 30m; absent requires keep none, a set stall stays.
func (c ChainConfig) Resolved() ChainConfig {
	if c.Mode == "" {
		c.Mode = ChainModeRun
	}
	if c.Stall == 0 {
		c.Stall = DefaultChainStall
	}
	return c
}

// DefaultPromoteStall is the stall bound of a project with a prod environment
// and no bound of its own. Its main run ends with the job promote, which starts
// or ends no other job for up to 45 minutes (timeout-minutes in the template's
// ci.yml), after a wait for its pod.
const DefaultPromoteStall = 60 * time.Minute

// ResolvedChain is p's chain with what the file left out filled.
func (p ProjectConfig) ResolvedChain() ChainConfig {
	c := p.Chain.Resolved()
	if p.Chain.Stall == 0 && slices.ContainsFunc(p.Environments, func(e Environment) bool { return e.Path == "deploy/prod" }) {
		c.Stall = DefaultPromoteStall
	}
	return c
}

// ProjectBudget caps a project's spend in EUR.
type ProjectBudget struct {
	// MonthEUR caps the project's tasks together per UTC calendar month;
	// 0 stops the project's spend.
	MonthEUR float64 `yaml:"month_eur" json:"month_eur"`
	// TaskMaxEUR is the project's own maximum for one card, up to the
	// policy's task_max_eur; absent: a large card's budget.
	TaskMaxEUR float64 `yaml:"task_max_eur,omitempty" json:"task_max_eur,omitempty"`
}

// SeedTokens name, for a seed project, which of factoryd's seeded Forgejo
// secrets does what on its repository. factory-projects' is
// none of them: it holds nothing in sf.
type SeedTokens struct {
	// Read reads the collaborators and assignees (the trust gate) and the
	// webhooks where its user administers the repository.
	Read string `yaml:"read" json:"read"`
	// Actions lists the Actions jobs, runs a red one again and registers
	// the runners of agents coder.
	Actions string `yaml:"actions,omitempty" json:"actions,omitempty"`
	// Merge merges an approved pull request, the factory's own included.
	Merge string `yaml:"merge,omitempty" json:"merge,omitempty"`
	// Gate approves, as the merge gate, a pull request the gate merges on
	// the merge rule auto, the factory's own pull requests and a human's
	// change that the console checked; absent: such a merge is refused.
	Gate string `yaml:"gate,omitempty" json:"gate,omitempty"`
	// Chat is the project agent's own identity factory-chat in every turn
	// no human started; absent: such a turn is refused.
	Chat string `yaml:"chat,omitempty" json:"chat,omitempty"`
}

// The seeded secrets a seed project may name: Kubernetes secret names, no
// credentials.
const (
	SecretCIRegistrar = "forgejo-ci-registrar" // #nosec G101 -- a secret's name
	SecretMerge       = "forgejo-merge"        // #nosec G101 -- a secret's name
	SecretConfig      = "forgejo-config"       // #nosec G101 -- a secret's name
	SecretGate        = "forgejo-gate"         // #nosec G101 -- a secret's name
	SecretChat        = "forgejo-chat"         // #nosec G101 -- a secret's name
)

// SeedSecrets are the values of tokens' read and merge; gate takes
// SecretGate alone, chat SecretChat alone.
var SeedSecrets = []string{SecretCIRegistrar, SecretMerge, SecretConfig}

// ActionsSecrets are the values of tokens' actions. Forgejo re-runs a job
// only for a writer of the repository, which SecretConfig's user is not.
var ActionsSecrets = []string{SecretCIRegistrar, SecretMerge, SecretChat}

// Environment is one Flux Kustomization: path of the repository applied
// into namespace, and the public hostname, if any.
type Environment struct {
	// Namespace is one of the project's namespaces.
	Namespace string `yaml:"namespace" json:"namespace"`
	// Path is the repository directory applied into it, such as
	// deploy/staging.
	Path string `yaml:"path" json:"path"`
	// Hostname is the environment's public host name, if any.
	Hostname string `yaml:"hostname,omitempty" json:"hostname,omitempty"`
}

// Who creates a project's repository objects.
const (
	ObjectsFactory = "factory"
	ObjectsSeed    = "seed"
)

// ObjectOwners are the objects values.
var ObjectOwners = []string{ObjectsFactory, ObjectsSeed}

// Whether agents work on a project.
const (
	AgentsCoder = "coder"
	AgentsNone  = "none"
)

// AgentModes are the agents values.
var AgentModes = []string{AgentsCoder, AgentsNone}

// MergeRules are the merge_rule values.
var MergeRules = []string{MergeAuto, MergeHuman}

// ModelStronger is ProjectConfig.Model's only accepted value.
const ModelStronger = "stronger"

// ModelValues are the model values.
var ModelValues = []string{ModelStronger}

// AliasTargetScripted is ProjectConfig.ModelAliasTarget's only accepted
// value: the load test's scripted provider.
const AliasTargetScripted = "scripted"

// AliasTargets are the model_alias_target values.
var AliasTargets = []string{AliasTargetScripted}

var (
	advisoryID      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	projectFileName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,35}[a-z0-9])?$`)
	repositoryName  = regexp.MustCompile(`^[a-z0-9_.-]+/[a-z0-9_.-]+$`)
	dnsLabel        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	deployPath      = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)
	hostname        = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	forgejoLogin    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]{0,38}[A-Za-z0-9])?$`)
	secretEntry     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?/[A-Za-z0-9_.-]{1,64}$`)
)

// reservedNamespace: namespaces registration never creates, the
// cluster's and the factory's own.
func reservedNamespace(ns string) bool {
	switch ns {
	case "default", "factory", "flux-system", "forgejo", "platform", "cnpg-system", "local-path-storage", "cilium-secrets":
		return true
	}
	return strings.HasPrefix(ns, "kube-") || strings.HasPrefix(ns, "factory-")
}

// ImagePin is one image as built: the digest pushed under the BuildKey of its
// spec, with the tools and egress hosts the spec held then.
type ImagePin struct {
	// Digest is the image's content digest, sha256:<64 hex>.
	Digest string `yaml:"digest" json:"digest"`
	// Key is the build key the image was built under.
	Key string `yaml:"key" json:"key"`
	// Tools are the tools the image carries, at least one.
	Tools []string `yaml:"tools" json:"tools"`
	// Egress are the hostnames a session on the image may reach beyond the
	// defaults.
	Egress []string `yaml:"egress,omitempty" json:"egress,omitempty"`
}

// DefaultArchitectAttempts is how often the working agent may correct a
// refusal when the file names no count.
const DefaultArchitectAttempts = 1

// MaxArchitectAttempts bounds the corrections a file may allow.
const MaxArchitectAttempts = 5

// Architect is a project's setting for the cases of broken structure rules.
type Architect struct {
	// The names of the rules whose refusals open a case, as glob patterns.
	Rules []string `yaml:"rules" json:"rules"`
	// How often the working agent may try to correct a refusal of one rule before the case opens.
	Attempts *int `yaml:"attempts,omitempty" json:"attempts,omitempty"`
	// The rule file below architecture/, whose key off switches structure rules off for a plan.
	File string `yaml:"file,omitempty" json:"file,omitempty"`
}

// ArchitectDir is the folder of a project's rule file and decision log.
const ArchitectDir = "architecture/"

// CodePage is a project's setting for the section Code of its metrics page.
type CodePage struct {
	// The names of the numbers the page does not show: a number the project's check measures, or a row the factory computes. The number is still measured and stored.
	Hide []string `yaml:"hide,omitempty" json:"hide,omitempty"`
}

// AttemptCount is the corrections the working agent gets: the file's, else
// DefaultArchitectAttempts.
func (a Architect) AttemptCount() int {
	if a.Attempts == nil {
		return DefaultArchitectAttempts
	}
	return *a.Attempts
}

// Validate checks the file's shape; name is its file name without .yaml.
// A factory project is its own organisation <name>/<name>
// whose objects registration creates; a seed project's objects are the
// infra repository's and the seed's, so its file names the seeded tokens
// factoryd reads it with and nothing registration would create.
func (p ProjectConfig) Validate(name string) error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("project %s: "+format, append([]any{name}, a...)...))
	}
	if !projectFileName.MatchString(name) {
		bad("the file name: lowercase letters, digits and dashes, at most 37")
	}
	if !repositoryName.MatchString(p.Repository) {
		bad("repository %q: owner/name in lower case", p.Repository)
	}
	for i, part := range p.Parts {
		if err := part.validate(); err != nil {
			bad("%v", err)
		}
		if slices.ContainsFunc(p.Parts[:i], func(o Part) bool { return o.Name == part.Name }) {
			bad("part %s: given twice", part.Name)
		}
		if part.Needs != "" && !slices.ContainsFunc(p.Parts[:i], func(o Part) bool { return o.Name == part.Needs && !o.ByHand }) {
			bad("part %s: needs %q, which is no part above it that the factory moves", part.Name, part.Needs)
		}
	}
	for i, a := range p.AcceptedVulnerabilities {
		if err := a.validate(time.Now()); err != nil {
			bad("accepted_vulnerabilities: %v", err)
		}
		if slices.ContainsFunc(p.AcceptedVulnerabilities[:i], func(o AcceptedVulnerability) bool { return o.ID == a.ID }) {
			bad("accepted_vulnerabilities: %s: given twice: keep one entry", a.ID)
		}
	}
	for i, c := range p.Companions {
		if !repositoryName.MatchString(c.Repository) {
			bad("companion %q: owner/name in lower case", c.Repository)
		}
		if slices.Contains(p.Companions[:i], c) {
			bad("companion %q: given twice", c.Repository)
		}
		if c.Repository == p.Repository {
			bad("companion %q: the project's own repository", c.Repository)
		}
		name := c.Repository[strings.LastIndex(c.Repository, "/")+1:]
		for _, other := range p.Companions[:i] {
			if other.Repository[strings.LastIndex(other.Repository, "/")+1:] == name {
				bad("companion %q: the same repository name as %q, and the sandbox clone goes by the name", c.Repository, other.Repository)
			}
		}
	}
	if p.Commands != nil {
		var names []string
		for _, c := range p.Commands.Classes {
			switch {
			case c.Name == "":
				bad("commands: a class without a name")
				continue
			case c.Name == "other":
				bad(`commands: class other: "other" is the rest of the commands`)
			case slices.Contains(names, c.Name):
				bad("commands: class %s: given twice", c.Name)
			case len(c.Match) == 0:
				bad("commands: class %s: no pattern", c.Name)
			}
			names = append(names, c.Name)
			for _, m := range c.Match {
				if _, err := regexp.Compile(m); err != nil {
					bad("commands: class %s: pattern %q: %v", c.Name, m, err)
				}
			}
		}
	}
	if !slices.Contains(MergeRules, p.MergeRule) {
		bad("merge_rule %q: want one of %v", p.MergeRule, MergeRules)
	}
	if !slices.Contains(ObjectOwners, p.Objects) {
		bad("objects %q: want one of %v", p.Objects, ObjectOwners)
	}
	if !slices.Contains(AgentModes, p.Agents) {
		bad("agents %q: want one of %v", p.Agents, AgentModes)
	}
	if p.WorkInProgress < 0 {
		bad("work_in_progress %d: a count of cards", p.WorkInProgress)
	}
	if p.CacheGiB < 0 || p.CacheGiB > DefaultCacheGiB {
		bad("cache_gib %d: set 1 to %d GiB, or leave it out for %d", p.CacheGiB, DefaultCacheGiB, DefaultCacheGiB)
	}
	if p.CI != nil {
		for _, name := range slices.Sorted(maps.Keys(p.CI.Jobs)) {
			if name == "" {
				bad("ci jobs: a job without a name")
			}
			j := p.CI.Jobs[name]
			for _, q := range []struct{ what, value, limit, def string }{{"memory", j.Memory, CIPodLimit.Memory, DefaultCIJob.Memory}, {"cpu", j.CPU, CIPodLimit.CPU, DefaultCIJob.CPU}} {
				if q.value != "" && (!Quantity(q.value) || quantityValue(q.value) <= 0 || quantityValue(q.value) > quantityValue(q.limit)) {
					bad("ci job %s: %s %q: a Kubernetes quantity above 0 and at most the runner pod's limit %s, or leave it out for %s", name, q.what, q.value, q.limit, q.def)
				}
			}
		}
	}
	for _, u := range p.Notify {
		if !forgejoLogin.MatchString(u) {
			bad("notify %q: not a Forgejo user name", u)
		}
	}
	for i, u := range p.Approvers {
		if !forgejoLogin.MatchString(u) || slices.Contains(p.Approvers[:i], u) {
			bad("approvers %q: distinct Forgejo user names", u)
		}
	}
	for i, ns := range p.Namespaces {
		if !dnsLabel.MatchString(ns) || slices.Contains(p.Namespaces[:i], ns) {
			bad("namespace %q: a distinct DNS label", ns)
		}
	}
	var hosts []string
	for i, e := range p.Environments {
		if !slices.Contains(p.Namespaces, e.Namespace) {
			bad("environment %q: not one of the project's namespaces", e.Namespace)
		}
		if slices.ContainsFunc(p.Environments[:i], func(o Environment) bool { return o.Namespace == e.Namespace }) {
			bad("environment %q: given twice", e.Namespace)
		}
		if !deployPath.MatchString(e.Path) {
			bad("environment %s: path %q: a relative directory such as deploy/staging", e.Namespace, e.Path)
		}
		if e.Hostname != "" {
			if !hostname.MatchString(e.Hostname) || slices.Contains(hosts, e.Hostname) {
				bad("environment %s: hostname %q: a distinct DNS name", e.Namespace, e.Hostname)
			}
			hosts = append(hosts, e.Hostname)
		}
	}
	if p.Quota != nil {
		if err := p.Quota.Validate(); err != nil {
			bad("%v", err)
		}
	}
	for i, s := range p.Secrets {
		if !secretEntry.MatchString(s) || slices.Contains(p.Secrets[:i], s) {
			bad("secret %q: want secret-name/key, each once", s)
		}
	}
	for i, h := range p.Egress {
		if !hostname.MatchString(h) || slices.Contains(p.Egress[:i], h) {
			bad("egress %q: a distinct DNS name", h)
		}
	}
	if p.Envelope != nil {
		if err := p.Envelope.validate("envelope"); err != nil {
			bad("%v", err)
		}
	}
	if p.Standing != nil {
		if err := p.Standing.Validate(); err != nil {
			bad("%v", err)
		}
	}
	if p.Time != nil {
		if err := p.Time.validate(); err != nil {
			bad("%v", err)
		}
	}
	if p.Budget != nil && p.Budget.MonthEUR < 0 {
		bad("budget.month_eur must not be negative (0 stops the project's spend)")
	}
	if p.Escalation != nil {
		if err := p.Escalation.validate(); err != nil {
			bad("%v", err)
		}
	}
	if p.Waits != nil {
		if err := p.Waits.validate(); err != nil {
			bad("%v", err)
		}
	}
	if p.Model != "" && !slices.Contains(ModelValues, p.Model) {
		bad("model %q: want one of %v", p.Model, ModelValues)
	}
	if p.ModelAliasTarget != "" && !slices.Contains(AliasTargets, p.ModelAliasTarget) {
		bad("model_alias_target %q: want one of %v", p.ModelAliasTarget, AliasTargets)
	}
	if p.Autonomy != "" && !slices.Contains(AutonomyValues, p.Autonomy) {
		bad("autonomy %q: want one of %v", p.Autonomy, AutonomyValues)
	}
	if p.MergeRule == MergeAuto && p.Autonomy != AutonomyAutonomous {
		bad("merge_rule auto: only full auto merges without a human, so set autonomy: autonomous for full auto, or merge_rule: human")
	}
	if p.QueueCap < 0 {
		bad("queue_cap %d: a count of cards", p.QueueCap)
	}
	if a := p.Architect; a != nil {
		if len(a.Rules) == 0 {
			bad("architect: rules needs at least one pattern over rule names, for example structure/*")
		}
		for _, r := range a.Rules {
			if _, err := path.Match(r, ""); err != nil || r == "" {
				bad("architect: rules: %q is no pattern over rule names", r)
			}
		}
		if n := a.AttemptCount(); n < 0 || n > MaxArchitectAttempts {
			bad("architect: attempts %d: from 0 to %d", n, MaxArchitectAttempts)
		}
		if a.File == "" {
			bad("architect: file names the rule file, for example %slayers.json", ArchitectDir)
		}
		if f := a.File; f != "" && (path.Clean(f) != f || !strings.HasPrefix(f, ArchitectDir) || f == ArchitectDir) {
			bad("architect: file %q: name the rule file by its path below %s, such as %slayers.json", f, ArchitectDir, ArchitectDir)
		}
	}
	if cp := p.CodePage; cp != nil {
		seen := map[string]bool{}
		for _, n := range cp.Hide {
			switch {
			case n == "":
				bad("code_page: hide has an empty name")
			case seen[n]:
				bad("code_page: hide names %q twice", n)
			}
			seen[n] = true
		}
	}
	if p.RefillBelow < 0 {
		bad("refill_below %d: a count of cards", p.RefillBelow)
	}
	if err := p.Chat.validate(); err != nil {
		bad("%v", err)
	}
	if len(p.Images) > MaxImages {
		bad("images: %d names, at most %d", len(p.Images), MaxImages)
	}
	for _, n := range slices.Sorted(maps.Keys(p.Images)) {
		for _, f := range p.Images[n].validate(n) {
			bad("%s", f)
		}
	}
	for i, r := range p.Routines {
		errs = append(errs, r.Validate("project "+name))
		switch {
		case r.Pass == PassScan:
			bad("routine %q: pass scan is a pass over every project, which policy.yaml holds", r.Name)
		case r.Files == FilesPullRequest && !r.Updates():
			bad("routine %q: pass %s is a pass over every project, which policy.yaml holds: a project's own pull-request routine is pass update", r.Name, r.Pass)
		case r.Files == FilesPullRequest && p.Agents == AgentsNone && len(p.Parts) == 0:
			bad("routine %q: pass update, and the project's agents are none: the update's cards run as agent cards, and this project moves every agent card to a human. Only a project with parts runs it without agents", r.Name)
		case r.Files == FilesAgent && p.Agents == AgentsNone:
			bad("routine %q: files agent, and the project's agents are none, so its card would never start", r.Name)
		}
		if slices.ContainsFunc(p.Routines[:i], func(o Routine) bool { return o.Name == r.Name }) {
			bad("routine %q: given twice", r.Name)
		}
	}
	switch p.Objects {
	case ObjectsFactory:
		if strings.HasPrefix(name, "factory-") || name == "flux-system" || name == "sf" || name == "upstream" {
			bad("objects factory: the name is its Forgejo organisation's, not factory-*, flux-system, sf or upstream (the store of outside images)")
		}
		if p.Repository != name+"/"+name {
			bad("objects factory: repository %q: a project is its own organisation, its repository %s/%s", p.Repository, name, name)
		}
		for _, c := range p.Companions {
			if owner, _, ok := strings.Cut(c.Repository, "/"); ok && owner != name {
				bad("companion %s belongs to another owner: a project reads only repositories of its own owner", c.Repository)
			}
		}
		for _, ns := range p.Namespaces {
			if reservedNamespace(ns) {
				bad("objects factory: namespace %q is the cluster's or the factory's", ns)
			}
		}
		if p.Tokens != nil {
			bad("objects factory: tokens are registration's, the file names none")
		}
	case ObjectsSeed:
		if len(p.Environments) > 0 || p.Quota != nil || len(p.Secrets) > 0 {
			bad("objects seed: environments, quota and secrets are registration's objects, which a seed project's infra repository owns")
		}
		if len(p.Egress) > 0 {
			bad("objects seed: egress is the network policy registration writes, which a seed project's infra repository owns")
		}
		switch {
		case p.Tokens == nil || p.Tokens.Read == "":
			bad("objects seed: tokens.read names the secret factoryd reads the repository with")
		case p.Agents == AgentsCoder && (p.Tokens.Actions == "" || p.Tokens.Merge == ""):
			bad("objects seed with agents coder: tokens.actions and tokens.merge name the secrets its CI and its merges use")
		}
		if p.Tokens != nil {
			for _, t := range []struct {
				key, v string
				want   []string
			}{{"read", p.Tokens.Read, SeedSecrets}, {"actions", p.Tokens.Actions, ActionsSecrets}, {"merge", p.Tokens.Merge, SeedSecrets}} {
				if t.v != "" && !slices.Contains(t.want, t.v) {
					bad("tokens.%s %q: want one of %v", t.key, t.v, t.want)
				}
			}
			if g := p.Tokens.Gate; g != "" && g != SecretGate {
				bad("tokens.gate %q: want %s", g, SecretGate)
			}
			if c := p.Tokens.Chat; c != "" && c != SecretChat {
				bad("tokens.chat %q: want %s", c, SecretChat)
			}
		}
	}
	return errors.Join(errs...)
}

// checkBounds: a project file may only tighten what policy.yaml bounds
// (stricter wins): each quota, envelope, standing, budget, escalation
// and wait value at most the policy's, each server type one the policy
// lists.
func (d Document) checkBounds(name string, p ProjectConfig) error {
	var errs []error
	looser := func(field string, v, bound any, policyField string) {
		errs = append(errs, fmt.Errorf("project %s: %s %v is looser than policy.yaml's %s %v", name, field, v, policyField, bound))
	}
	number := func(field string, v, bound float64, policyField string) {
		if v > bound {
			looser(field, v, bound, policyField)
		}
	}
	types := func(field string, v, bound []string, policyField string) {
		for _, t := range v {
			if !slices.Contains(bound, t) {
				errs = append(errs, fmt.Errorf("project %s: %s lists %s, which policy.yaml's %s does not", name, field, t, policyField))
			}
		}
	}
	if q := p.Quota; q != nil {
		b := d.Project().Quota
		for _, f := range []struct{ key, v, bound string }{{"cpu", q.CPU, b.CPU}, {"memory", q.Memory, b.Memory}, {"storage", q.Storage, b.Storage}} {
			if quantityValue(f.v) > quantityValue(f.bound) {
				looser("quota."+f.key, strconv.Quote(f.v), strconv.Quote(f.bound), "project_default.quota."+f.key)
			}
		}
	}
	if e := p.Envelope; e != nil {
		b := d.EnvelopeDefault
		number("envelope.monthly_eur", e.MonthlyEUR, b.MonthlyEUR, "envelope_default.monthly_eur")
		types("envelope.server_types", e.ServerTypes, b.ServerTypes, "envelope_default.server_types")
		number("envelope.max_count", float64(e.MaxCount), float64(b.MaxCount), "envelope_default.max_count")
		number("envelope.max_lease_hours", float64(e.MaxLeaseHours), float64(b.MaxLeaseHours), "envelope_default.max_lease_hours")
		number("envelope.volume_max_gb", float64(e.VolumeMaxGB), float64(b.VolumeMaxGB), "envelope_default.volume_max_gb")
	}
	if s := p.Standing; s != nil {
		b := d.Project().Standing
		number("standing.monthly_eur", s.MonthlyEUR, b.MonthlyEUR, "project_default.standing.monthly_eur")
		types("standing.server_types", s.ServerTypes, b.ServerTypes, "project_default.standing.server_types")
		number("standing.max_count", float64(s.MaxCount), float64(b.MaxCount), "project_default.standing.max_count")
	}
	if b := p.Budget; b != nil {
		number("budget.month_eur", b.MonthEUR, d.Budget.MonthEUR, "budget.month_eur")
		number("budget.task_max_eur", b.TaskMaxEUR, d.Budget.TaskMaxEUR, "budget.task_max_eur")
	}
	if e := p.Escalation; e != nil {
		bounds := d.escalationOf(ProjectConfig{}).draws()
		for i, draw := range e.draws() {
			b := bounds[i].d.parts()
			for j, part := range draw.d.parts() {
				if part.n > b[j].n {
					field := "escalation." + draw.key + "." + part.key
					looser(field, part.show, b[j].show, field)
				}
			}
		}
		if bound := d.escalationOf(ProjectConfig{}).Rung1Runs; e.Rung1Runs > bound {
			looser("escalation.rung1_runs", e.Rung1Runs, bound, "escalation.rung1_runs")
		}
		if err := d.escalationOf(p).checkDraw(); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", name, err))
		}
	}
	if w := p.Waits; w != nil {
		bound := d.waitsOf(ProjectConfig{})
		bb := bound.bounds()
		for i, b := range w.bounds() {
			if *b.d > *bb[i].d {
				field := "waits." + b.key
				looser(field, *b.d, *bb[i].d, field)
			}
		}
		if w.NoPushSessions > bound.NoPushSessions {
			looser("waits.no_push_sessions", w.NoPushSessions, bound.NoPushSessions, "waits.no_push_sessions")
		}
	}
	if p.Chat != nil {
		number("chat.monthly_eur", p.Chat.MonthlyEUR, d.ChatOf(ProjectConfig{}).MonthlyEUR, "chat.monthly_eur")
		for tool, tc := range p.Chat.Tools {
			bound, ok := d.ChatOf(ProjectConfig{}).Tools[tool]
			if !ok {
				errs = append(errs, fmt.Errorf("project %s: chat.tools lists %s, which policy.yaml's chat.tools does not", name, tool))
				continue
			}
			number("chat.tools."+tool+".max_requests", float64(tc.MaxRequests), float64(bound.MaxRequests), "chat.tools."+tool+".max_requests")
			number("chat.tools."+tool+".max_eur", tc.MaxEUR, bound.MaxEUR, "chat.tools."+tool+".max_eur")
		}
	}
	return errors.Join(errs...)
}

var quantityUnits = map[string]float64{"": 1, "m": 1e-3, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12,
	"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40}

// quantityValue is a Quantity's value in base units; 0 for none.
func quantityValue(q string) float64 {
	m := quantity.FindStringSubmatch(q)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseFloat(strings.TrimSuffix(q, m[2]), 64)
	return n * quantityUnits[m[2]]
}

// canaryProject is the project whose cards test the cluster after a part's
// move (kernel.CanaryProject).
const canaryProject = "canary"

// checkProjects: a repository and a namespace belong to one project each.
// One project at most has parts, since the pause of a part's move and its
// ConfigMap name no project, and it needs the project canary.
func checkProjects(projects map[string]ProjectConfig) error {
	var errs []error
	repos, namespaces := map[string]string{}, map[string]string{}
	parted := ""
	for _, name := range slices.Sorted(maps.Keys(projects)) {
		p := projects[name]
		if other, ok := repos[p.Repository]; ok {
			errs = append(errs, fmt.Errorf("project %s: repository %s is project %s's", name, p.Repository, other))
		}
		repos[p.Repository] = name
		for _, ns := range p.Namespaces {
			if other, ok := namespaces[ns]; ok {
				errs = append(errs, fmt.Errorf("project %s: namespace %s is project %s's", name, ns, other))
			}
			namespaces[ns] = name
		}
		if len(p.Parts) == 0 {
			continue
		}
		if parted != "" {
			errs = append(errs, InFile(ProjectFile(name), fmt.Errorf("parts: project %s has parts already, and the factory moves the parts of one project: leave parts out here", parted)))
		}
		parted = name
		if c, ok := projects[canaryProject]; !ok || c.Repository != canaryProject+"/"+canaryProject || c.Agents == AgentsNone {
			errs = append(errs, InFile(ProjectFile(name), fmt.Errorf("parts: a card of the project %[1]s tests the cluster after each move, and there is no such project: add %[2]s with the repository %[1]s/%[1]s and agents that work", canaryProject, ProjectFile(canaryProject))))
		}
	}
	return errors.Join(errs...)
}

// MessengersOn reports whether the project's notifications may leave on
// the messengers (roadmap 145): the file's switch, true without one.
func (c ProjectConfig) MessengersOn() bool { return c.Messengers == nil || *c.Messengers }
