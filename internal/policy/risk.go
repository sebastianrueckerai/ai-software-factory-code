package policy

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Risk classifies a pull request by the paths it changes (architecture 7):
// each changed path takes the class of the first rule with a matching glob,
// else Default, and the pull request takes the most severe class among its
// paths. Classes are listed most severe first, but for a migration class
// (classes). Only auto, on class normal, a migration class, and class high on a
// passed security audit merge without a human, and only where the project's
// merge rule is auto and the reproduction and the model review say so.
type Risk struct {
	// Classes are the risk classes, most severe first.
	Classes []RiskClass `yaml:"classes" json:"classes"`
	// Rules map path globs to a class; a path takes the first match.
	Rules []RiskRule `yaml:"rules,omitempty" json:"rules"`
	// Default is the class of a path no rule matches.
	Default string `yaml:"default" json:"default"`
	// Objects are the lists by which code sorts a change of the repository
	// that describes the cluster, on the objects that its files build.
	// Absent: only the paths decide.
	Objects *RiskObjects `yaml:"objects,omitempty" json:"objects"`
}

// RiskClass is a named class and what it means for the pull request.
type RiskClass struct {
	// Name is the class's name; auto is allowed on class normal only.
	Name string `yaml:"name" json:"name"`
	// Outcome: forbidden fails an agent's task (a pull request factoryd
	// opened waits for a human instead), requires_approval waits for a
	// human, auto merges without one where the merge rule allows it,
	// architect lets only the factory's switch of structure rules and the
	// architect's cards change its paths (ArchitectPaths) and leaves them
	// out of the pull request's class.
	Outcome string `yaml:"outcome" json:"outcome"`
	// Migration marks the paths of a database migration: the merge rule auto
	// merges one without a human, and any other asks for a schema review.
	Migration bool `yaml:"migration,omitempty" json:"migration"`
	// Human keeps a human on the merge of this class whatever the
	// autonomy: no rung of the ladder approves it.
	Human bool `yaml:"human,omitempty" json:"human"`
	// Approvers, when set, are the only approvers of a project who may
	// approve a merge of this class. It needs human: true.
	Approvers []string `yaml:"approvers,omitempty" json:"approvers"`
	// SecondAudit marks the class of a change whose built objects hold a
	// fact that no entry of objects.harmless covers. One class at most has it.
	SecondAudit bool `yaml:"second_audit,omitempty" json:"second_audit"`
}

// RiskRule: Paths are globs anchored at the repository root, "/"
// separated; "**" matches any number of whole segments, other segments
// match as path.Match.
type RiskRule struct {
	// Paths are the rule's globs.
	Paths []string `yaml:"paths" json:"paths"`
	// Class is the risk class of a matching path.
	Class string `yaml:"class" json:"class"`
	// Repository, owner/name, limits the rule to that repository. Absent:
	// the rule holds in every repository.
	Repository string `yaml:"repository,omitempty" json:"repository"`
}

// RiskObjects sorts a change of Repository by the objects of the cluster
// before and after it. An object is named <namespace>/<kind>/<name>, with an
// empty namespace for an object of the whole cluster. Each list takes globs of
// that form, whose "*" matches within one part of the name.
type RiskObjects struct {
	// Repository is the repository, owner/name, that describes the cluster.
	Repository string `yaml:"repository" json:"repository"`
	// Root is the directory that Flux applies first. Its Flux parts name the
	// other directories.
	Root string `yaml:"root" json:"root"`
	// Store is the host of every chart. A chart from another host is refused.
	Store string `yaml:"store" json:"store"`
	// Human are the objects whose change a human approves.
	Human []string `yaml:"human" json:"human"`
	// Base are the objects of the base layer. None of their changes is
	// harmless. An entry for a Helm release covers all that its chart builds.
	Base []string `yaml:"base" json:"base"`
	// Alerts are the ConfigMaps whose keys each hold one alert rule or one
	// dashboard.
	Alerts []string `yaml:"alerts" json:"alerts"`
	// Programs are the only Deployments, StatefulSets and DaemonSets that a
	// namespace may hold, by namespace.
	Programs map[string][]string `yaml:"programs,omitempty" json:"programs"`
	// Harmless are the changes that need no second audit. Every change that
	// no entry covers gets one.
	Harmless []HarmlessChange `yaml:"harmless" json:"harmless"`
}

// HarmlessChange: a changed field of Fields in an object of Objects is
// harmless when its two values pass When.
type HarmlessChange struct {
	// Objects are globs <namespace>/<kind>/<name>.
	Objects []string `yaml:"objects" json:"objects"`
	// Fields are globs of a field's path, "/" separated. "**" matches any
	// number of parts. An entry of a list that has a name stands under it.
	Fields []string `yaml:"fields" json:"fields"`
	// When: amount is a quantity above 0 before and after, number a whole
	// number from 0 up or none, which is Kubernetes' default, duration a time span above 0, copies a number from 1
	// up of a program without a disk, weekly a schedule that runs at least
	// once in every 7 days, new a field that was not there before.
	When string `yaml:"when" json:"when"`
}

// The conditions of a harmless change.
const (
	WhenAmount   = "amount"
	WhenNumber   = "number"
	WhenDuration = "duration"
	WhenCopies   = "copies"
	WhenWeekly   = "weekly"
	WhenNew      = "new"
)

var whens = []string{WhenAmount, WhenNumber, WhenDuration, WhenCopies, WhenWeekly, WhenNew}

// Risk outcomes.
const (
	OutcomeForbidden        = "forbidden"
	OutcomeRequiresApproval = "requires_approval"
	OutcomeAuto             = "auto"
	OutcomeArchitect        = "architect"
)

// ClassNormal is the one class outcome auto is allowed on.
const ClassNormal = "normal"

// ClassHigh is the class the policy names for protected files; at full auto it merges when the audit passes.
const ClassHigh = "high"

// ClassPolicy is the class of what steers the AIs, whose merge a human approves.
const ClassPolicy = "policy"

// ClassRunner is the class of the paths the factory's own runner reads.
const ClassRunner = "runner"

// HumanClasses are the classes whose merge keeps a human whatever the
// autonomy: the runner's, those the policy marks human, and
// those whose outcome is forbidden, which only a pull request factoryd
// opened carries to an approval.
func (r Risk) HumanClasses() []string {
	out := []string{ClassRunner}
	for _, c := range r.Classes {
		if (c.Human || c.Outcome == OutcomeForbidden) && c.Name != ClassRunner {
			out = append(out, c.Name)
		}
	}
	return out
}

// For is the risk of a change of repository: the rules that hold there, in
// their order. Without it a rule that names a repository matches nothing.
func (r Risk) For(repository string) Risk {
	rules := make([]RiskRule, 0, len(r.Rules))
	for _, rule := range r.Rules {
		if rule.Repository == repository {
			rule.Repository = ""
		}
		if rule.Repository == "" {
			rules = append(rules, rule)
		}
	}
	r.Rules = rules
	if r.Objects != nil && r.Objects.Repository != repository {
		r.Objects = nil
	}
	return r
}

// SecondAuditClass is the name of the class with second_audit, "" for none.
func (r Risk) SecondAuditClass() string {
	for _, c := range r.Classes {
		if c.SecondAudit {
			return c.Name
		}
	}
	return ""
}

// Raise is c with class when that one is more severe. No path put it there.
func (r Risk) Raise(c Classification, class string) Classification {
	classes := r.classes()
	rank := func(name string) int {
		return slices.IndexFunc(classes, func(k RiskClass) bool { return k.Name == name })
	}
	if i := rank(class); i >= 0 && i < rank(c.Class.Name) {
		c.Class, c.Paths = classes[i], nil
	}
	return c
}

// HumanPaths are the changed paths whose class is one HumanClasses
// names: the paths a change may touch only for a human.
func (r Risk) HumanPaths(changed []string) []string {
	human := r.HumanClasses()
	return slices.DeleteFunc(slices.Clone(changed), func(p string) bool { return !slices.Contains(human, r.classOf(p)) })
}

// Holds tells whether one of the changed paths is of class.
func (r Risk) Holds(class string, changed []string) bool {
	return slices.ContainsFunc(changed, func(p string) bool { return r.classOf(p) == class })
}

// ApproversOf are the approvers class names, nil for a class that names
// none.
func (r Risk) ApproversOf(class string) []string {
	for _, c := range r.Classes {
		if c.Name == class {
			return c.Approvers
		}
	}
	return nil
}

// classes are Classes by severity, the most severe first: as they are listed,
// with each migration class that keeps no human just above class normal, else
// last. Such a migration merges without a human under the merge rule auto, so it
// must not hide a class of the same change that keeps one.
func (r Risk) classes() []RiskClass {
	var out, migrations []RiskClass
	for _, c := range r.Classes {
		if c.Migration && !c.Human && c.Outcome == OutcomeRequiresApproval {
			migrations = append(migrations, c)
		} else {
			out = append(out, c)
		}
	}
	i := slices.IndexFunc(out, func(c RiskClass) bool { return c.Name == ClassNormal })
	if i < 0 {
		i = len(out)
	}
	return slices.Insert(out, i, migrations...)
}

func (r Risk) validate() error {
	if len(r.Classes) == 0 {
		return errors.New("policy: risk.classes is empty")
	}
	var names, second []string
	for _, c := range r.Classes {
		if c.Name == "" {
			return errors.New("policy: a risk class has an empty name")
		}
		if slices.Contains(names, c.Name) {
			return fmt.Errorf("policy: risk class %s is listed twice", c.Name)
		}
		if !slices.Contains([]string{OutcomeForbidden, OutcomeRequiresApproval, OutcomeAuto, OutcomeArchitect}, c.Outcome) {
			return fmt.Errorf("policy: risk class %s has outcome %q, want %s, %s, %s or %s", c.Name, c.Outcome, OutcomeForbidden, OutcomeRequiresApproval, OutcomeAuto, OutcomeArchitect)
		}
		if c.Human && c.Outcome != OutcomeRequiresApproval {
			return fmt.Errorf("policy: risk class %s has human: true with outcome %s: a human merge needs outcome %s, so set that, or drop human", c.Name, c.Outcome, OutcomeRequiresApproval)
		}
		if len(c.Approvers) > 0 && !c.Human {
			return fmt.Errorf("policy: risk class %s has approvers with human: false: approvers keep a human on the merge, so set human: true, or drop approvers", c.Name)
		}
		for i, u := range c.Approvers {
			if !forgejoLogin.MatchString(u) || slices.Contains(c.Approvers[:i], u) {
				return fmt.Errorf("policy: risk class %s approvers %q: distinct Forgejo user names", c.Name, u)
			}
		}
		if c.Outcome == OutcomeAuto && (c.Name != ClassNormal || c.Migration) {
			return fmt.Errorf("policy: risk class %s: outcome auto is allowed on class %s only", c.Name, ClassNormal)
		}
		if c.SecondAudit {
			second = append(second, c.Name)
			if c.Outcome != OutcomeRequiresApproval || len(second) > 1 {
				return fmt.Errorf("policy: risk class %s: second_audit is for one class, with outcome %s", strings.Join(second, " and "), OutcomeRequiresApproval)
			}
		}
		names = append(names, c.Name)
	}
	if !slices.Contains(names, r.Default) {
		return fmt.Errorf("policy: risk.default %q is not a risk class", r.Default)
	}
	if r.isArchitect(r.Default) {
		return fmt.Errorf("policy: risk.default %q has outcome %s: a default class must take every other path", r.Default, OutcomeArchitect)
	}
	for i, rule := range r.Rules {
		if !slices.Contains(names, rule.Class) {
			return fmt.Errorf("policy: risk rule %d names unknown class %q", i+1, rule.Class)
		}
		if rule.Repository != "" && !repositoryName.MatchString(rule.Repository) {
			return fmt.Errorf("policy: risk rule %d repository %q: want owner/name", i+1, rule.Repository)
		}
		if len(rule.Paths) == 0 {
			return fmt.Errorf("policy: risk rule %d has no paths", i+1)
		}
		for _, p := range rule.Paths {
			if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
				return fmt.Errorf("policy: risk rule %d path %q: want a relative glob like dir/**", i+1, p)
			}
			for _, seg := range strings.Split(p, "/") {
				if _, err := path.Match(seg, ""); err != nil || seg == "" {
					return fmt.Errorf("policy: risk rule %d path %q is not a valid glob", i+1, p)
				}
			}
		}
	}
	return r.validateObjects()
}

func (r Risk) validateObjects() error {
	o := r.Objects
	if o == nil {
		return nil
	}
	if !repositoryName.MatchString(o.Repository) || o.Root == "" || path.Clean(o.Root) != o.Root || path.IsAbs(o.Root) || o.Store == "" || strings.Contains(o.Store, "/") {
		return fmt.Errorf("policy: risk.objects: want repository as owner/name, root as a relative directory and store as a host, got %q, %q and %q", o.Repository, o.Root, o.Store)
	}
	if r.SecondAuditClass() == "" {
		return errors.New("policy: risk.objects needs a class with second_audit: true")
	}
	if !slices.ContainsFunc(r.Classes, func(c RiskClass) bool { return c.Name == ClassPolicy && c.Human }) {
		return fmt.Errorf("policy: risk.objects needs the class %s with human: true, the class of objects.human", ClassPolicy)
	}
	globs := func(key string, list []string, parts int) error {
		if len(list) == 0 {
			return fmt.Errorf("policy: risk.objects.%s is empty", key)
		}
		for _, g := range list {
			segs := strings.Split(g, "/")
			if parts > 0 && len(segs) != parts {
				return fmt.Errorf("policy: risk.objects.%s %q: want <namespace>/<kind>/<name>", key, g)
			}
			for _, seg := range segs {
				if _, err := path.Match(seg, ""); err != nil {
					return fmt.Errorf("policy: risk.objects.%s %q is not a valid glob", key, g)
				}
			}
		}
		return nil
	}
	for key, list := range map[string][]string{"human": o.Human, "base": o.Base, "alerts": o.Alerts} {
		if err := globs(key, list, 3); err != nil {
			return err
		}
	}
	for i, h := range o.Harmless {
		key := fmt.Sprintf("harmless entry %d", i+1)
		if err := errors.Join(globs(key+" objects", h.Objects, 3), globs(key+" fields", h.Fields, 0)); err != nil {
			return err
		}
		if !slices.Contains(whens, h.When) {
			return fmt.Errorf("policy: risk.objects.%s when %q: want one of %s", key, h.When, strings.Join(whens, ", "))
		}
	}
	return nil
}

// Classification is a pull request's risk: its class, the paths that put
// it there, and the changed paths of a migration class.
type Classification struct {
	Class      RiskClass `json:"class"`
	Paths      []string  `json:"paths"`
	Migrations []string  `json:"migrations"`
}

// Classify classifies the changed paths (a rename lists both names).
func (r Risk) Classify(changed []string) Classification {
	classes := r.classes()
	rank := func(name string) int {
		return slices.IndexFunc(classes, func(c RiskClass) bool { return c.Name == name })
	}
	best := rank(r.Default)
	byClass := map[int][]string{}
	var migrations []string
	for _, p := range changed {
		if r.isArchitect(r.classOf(p)) {
			continue
		}
		i := rank(r.classOf(p))
		byClass[i] = append(byClass[i], p)
		best = min(best, i)
		if classes[i].Migration {
			migrations = append(migrations, p)
		}
	}
	slices.Sort(migrations)
	paths := byClass[best]
	slices.Sort(paths)
	return Classification{Class: classes[best], Paths: slices.Compact(paths), Migrations: slices.Compact(migrations)}
}

// ArchitectPaths are the changed paths of a class with outcome architect.
// Classify leaves them out: a pull request of only such paths has the
// default class.
func (r Risk) ArchitectPaths(changed []string) []string {
	return slices.DeleteFunc(slices.Clone(changed), func(p string) bool { return !r.isArchitect(r.classOf(p)) })
}

func (r Risk) isArchitect(class string) bool {
	return slices.ContainsFunc(r.Classes, func(c RiskClass) bool { return c.Name == class && c.Outcome == OutcomeArchitect })
}

func (r Risk) classOf(p string) string {
	name := strings.Split(p, "/")
	for _, rule := range r.Rules {
		if rule.Repository != "" {
			continue
		}
		for _, g := range rule.Paths {
			if globMatch(strings.Split(g, "/"), name) {
				return rule.Class
			}
		}
	}
	return r.Default
}

// MigrationGlobs are the globs of the rules whose class is a migration
// class, sorted and compacted: what factoryd hands the worker, whose push
// guard refuses a migration file added under them with a name off the
// timestamped pattern (roadmap 186).
func (r Risk) MigrationGlobs() []string {
	isMigration := func(name string) bool {
		return slices.ContainsFunc(r.Classes, func(c RiskClass) bool { return c.Name == name && c.Migration })
	}
	var globs []string
	for _, rule := range r.Rules {
		if isMigration(rule.Class) {
			globs = append(globs, rule.Paths...)
		}
	}
	slices.Sort(globs)
	return slices.Compact(globs)
}

// GlobMatch tells whether glob g matches path p as the risk rules do:
// anchored at the repository's root, "/" separated, "**" matching any
// number of whole segments.
func GlobMatch(g, p string) bool {
	return globMatch(strings.Split(g, "/"), strings.Split(p, "/"))
}

// MatchParts is GlobMatch on a path in parts, each of which may hold "/".
// Such a part matches "**" alone.
func MatchParts(glob string, parts []string) bool {
	return globMatch(strings.Split(glob, "/"), parts)
}

func globMatch(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if globMatch(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], name[0]); !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}
