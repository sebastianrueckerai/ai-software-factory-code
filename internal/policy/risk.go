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
// paths, or class large over LargeLines. Classes are listed most severe
// first. Only auto, on class normal, and class high on a passed security
// audit merge without a human, and only where the project's merge rule is
// auto and the reproduction and the model review say so.
type Risk struct {
	// Classes are the risk classes, most severe first.
	Classes []RiskClass `yaml:"classes" json:"classes"`
	// Rules map path globs to a class; a path takes the first match.
	Rules []RiskRule `yaml:"rules,omitempty" json:"rules"`
	// Default is the class of a path no rule matches.
	Default string `yaml:"default" json:"default"`
	// LargeLines: a pull request changing more lines than this, added and
	// deleted, lock files left out (LockFile), is class large (requires_approval: a person approves or
	// denies it) unless a more severe class applies; 0 is off. Class
	// large needs no entry in classes, where it ranks just above class
	// normal; listed, it ranks where it is listed.
	LargeLines int `yaml:"large_lines,omitempty" json:"large_lines"`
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
	// Migration marks paths whose change needs the human's schema review.
	Migration bool `yaml:"migration,omitempty" json:"migration"`
	// Human keeps a human on the merge of this class whatever the
	// autonomy: no rung of the ladder approves it.
	Human bool `yaml:"human,omitempty" json:"human"`
	// Approvers, when set, are the only approvers of a project who may
	// approve a merge of this class. It needs human: true.
	Approvers []string `yaml:"approvers,omitempty" json:"approvers"`
}

// RiskRule: Paths are globs anchored at the repository root, "/"
// separated; "**" matches any number of whole segments, other segments
// match as path.Match.
type RiskRule struct {
	// Paths are the rule's globs.
	Paths []string `yaml:"paths" json:"paths"`
	// Class is the risk class of a matching path.
	Class string `yaml:"class" json:"class"`
}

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

// ClassRunner is the class of the paths the factory's own runner reads.
const ClassRunner = "runner"

// HumanClasses are the classes whose merge keeps a human whatever the
// autonomy: the runner's, those the policy marks migration or human, and
// those whose outcome is forbidden, which only a pull request factoryd
// opened carries to an approval.
func (r Risk) HumanClasses() []string {
	out := []string{ClassRunner}
	for _, c := range r.Classes {
		if (c.Migration || c.Human || c.Outcome == OutcomeForbidden) && c.Name != ClassRunner {
			out = append(out, c.Name)
		}
	}
	return out
}

// HumanPaths are the changed paths whose class is one HumanClasses
// names: the paths a change may touch only for a human.
func (r Risk) HumanPaths(changed []string) []string {
	human := r.HumanClasses()
	return slices.DeleteFunc(slices.Clone(changed), func(p string) bool { return !slices.Contains(human, r.classOf(p)) })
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

// ClassLarge is the built-in class of a pull request over LargeLines.
const ClassLarge = "large"

// classes are Classes with class large, unless listed, just above class
// normal, else last.
func (r Risk) classes() []RiskClass {
	if slices.ContainsFunc(r.Classes, func(c RiskClass) bool { return c.Name == ClassLarge }) {
		return r.Classes
	}
	i := slices.IndexFunc(r.Classes, func(c RiskClass) bool { return c.Name == ClassNormal })
	if i < 0 {
		i = len(r.Classes)
	}
	return slices.Insert(slices.Clone(r.Classes), i, RiskClass{Name: ClassLarge, Outcome: OutcomeRequiresApproval})
}

func (r Risk) validate() error {
	if len(r.Classes) == 0 {
		return errors.New("policy: risk.classes is empty")
	}
	var names []string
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
		names = append(names, c.Name)
	}
	if r.LargeLines < 0 {
		return fmt.Errorf("policy: risk.large_lines %d: want 0 (off) or more", r.LargeLines)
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
	return nil
}

// Classification is a pull request's risk: its class, the paths that put
// it there, and the changed paths of a migration class.
type Classification struct {
	Class      RiskClass `json:"class"`
	Paths      []string  `json:"paths"`
	Migrations []string  `json:"migrations"`
}

// Classify classifies the changed paths (a rename lists both names) and
// lines, added and deleted; class large takes every path.
func (r Risk) Classify(changed []string, lines int) Classification {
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
	if large := rank(ClassLarge); r.LargeLines > 0 && lines > r.LargeLines && large < best {
		best, byClass[large] = large, slices.Clone(changed)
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
