// Package policy is the factory's capability policy and cost ledger: the
// policy document (authored in Git, loaded by factoryd into immutable
// policy_versions rows, enforced by the gateway from Postgres) and the
// ledger both binaries book costs into.
package policy

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Document is policy.yaml, schema version 1: budgets, limits, capability
// classes, prices, risk rules, the default envelope, approvers, activity
// bounds and the supervisor's detectors.
type Document struct {
	// Version is the file's schema version.
	Version int `yaml:"version" json:"version"`
	// Budget caps spend in EUR per task and per UTC day.
	Budget Budget `yaml:"budget" json:"budget"`
	// Limits bound every task's work: sessions, agent time, supervisor
	// calls.
	Limits Limits `yaml:"limits" json:"limits"`
	// Escalation bounds what a card's escalation may extend and grant: a
	// pool per project and UTC month, the most one card may draw from it,
	// and when the check-in judges a case. Absent keys take their defaults
	// one by one.
	Escalation Escalation `yaml:"escalation,omitempty" json:"escalation"`
	// Waits bound the waits the AI owns, one bound per wait kind: a wait
	// past its bound opens a case. Each bound lies between 1m and 7 days.
	// Absent or 0: the default.
	Waits Waits `yaml:"waits,omitempty" json:"waits"`
	// Classes are the capability classes a task can hold, by name.
	Classes map[string]Class `yaml:"classes" json:"classes"`
	// Prices are the tool prices no provider API reports.
	Prices ToolPrices `yaml:"prices,omitempty" json:"prices"`
	// Risk classifies a pull request by the paths it changes.
	Risk Risk `yaml:"risk" json:"risk"`
	// EnvelopeDefault is the resource envelope of a project whose file
	// sets none, and the most any project file's envelope may set.
	EnvelopeDefault Envelope `yaml:"envelope_default" json:"envelope_default"`
	// Approvers are the Forgejo users who may authorize spend in the
	// console: approve a resource request or a merge, promote
	// a resource; a project file's approvers replace them for its project.
	// Empty: nobody.
	Approvers []string `yaml:"approvers,omitempty" json:"approvers"`
	// AIMembers are the console logins an AI works through (the
	// controller sessions): their acts read as an AI's on the metrics
	// page, beside the project agent's own.
	AIMembers []string `yaml:"ai_members,omitempty" json:"ai_members"`
	// Bounds are how many seconds one run of an activity may take before
	// it raises a gate_bound alert, per activity name and a default for the
	// rest; absent keys take DefaultBounds.
	Bounds map[string]int `yaml:"bounds,omitempty" json:"bounds"`
	// Supervisor holds the session supervisor's progress detectors: how
	// many seconds without the progress each names before it trips;
	// absent keys take DefaultDetectors (no_write only).
	Supervisor map[string]int `yaml:"supervisor,omitempty" json:"supervisor"`
	// ProjectDefault is what a project file leaves out takes, and the most
	// its quota and standing may set; absent: DefaultProject.
	ProjectDefault *ProjectDefault `yaml:"project_default,omitempty" json:"project_default,omitempty"`
	// LinkHosts are the hosts, their subdomains with them, that links in
	// agent-written text factoryd posts on Forgejo may point at; the
	// Forgejo host and the project's environment hosts always may. Any
	// other link is defanged (hxxps://evil[.]example).
	LinkHosts []string `yaml:"link_hosts,omitempty" json:"link_hosts"`
	// Chat is the project agent's block: its model, its monthly budget and
	// the tools that need the human's OK. Absent: DefaultChat.
	Chat *ChatConfig `yaml:"chat,omitempty" json:"chat,omitempty"`
	// TimeZone is the IANA zone of every routine's cron schedule, such as
	// Europe/Berlin. Absent: UTC.
	TimeZone string `yaml:"time_zone,omitempty" json:"time_zone,omitempty"`
	// ProviderLimits are the providers' limit readings, one entry per
	// provider: the zone its naive stamps live in and an optional pattern
	// set that replaces the gateway's default set for that provider.
	ProviderLimits map[string]ProviderLimit `yaml:"provider_limits,omitempty" json:"provider_limits,omitempty"`
	// Routines are the factory's routines, each a pass that runs for every
	// project it applies to: the template pass for every project with a
	// template.
	Routines []Routine `yaml:"routines,omitempty" json:"routines,omitempty"`
	// Labels name the label model (Label) for the label steps, by their
	// purpose (LabelPurposes), with their bounds. A step it leaves out asks
	// the class's chat model alone.
	Labels map[string]LabelStep `yaml:"labels,omitempty" json:"labels,omitempty"`
	// Tracks are the values a card's track gives it beside its budget: the
	// direct line bound and the planner session time.
	Tracks TrackValues `yaml:"tracks" json:"tracks"`
}

// ProviderLimit is one provider's limit reading: how its words become a
// moment.
type ProviderLimit struct {
	// TZ is the IANA zone the provider's naive stamps live in, such as
	// Asia/Singapore. Absent: UTC.
	TZ string `yaml:"tz,omitempty" json:"tz,omitempty"`
	// Patterns are Go regular expressions that REPLACE the gateway's
	// default pattern set for this provider. Each names the datetime in
	// its first capture group.
	Patterns []string `yaml:"patterns,omitempty" json:"patterns,omitempty"`
}

// ProviderLimitOf is the class a task of classes is held under when its
// provider names a reset, and that provider's entry: the first of classes
// that names a provider listed in provider_limits. "" and nil when none
// does.
func (d *Document) ProviderLimitOf(classes []string) (class string, entry *ProviderLimit) {
	for _, name := range classes {
		c, ok := d.Classes[name]
		if !ok || c.Provider == "" {
			continue
		}
		if e, ok := d.ProviderLimits[c.Provider]; ok {
			return name, &e
		}
	}
	return "", nil
}

// Location is the zone the provider's naive stamps read in, UTC when the
// entry leaves tz out.
func (p ProviderLimit) Location() *time.Location {
	if p.TZ == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(p.TZ)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Location is the zone of time_zone, UTC when the file leaves it out.
func (d Document) Location() (*time.Location, error) {
	switch d.TimeZone {
	case "":
		return time.UTC, nil
	case "Local":
		//lint:ignore ST1005 Local is the zone's own name, as the policy spells it
		return nil, errors.New("Local is the host's zone, which moves with the host")
	}
	return time.LoadLocation(d.TimeZone)
}

// ChatConfig is the project agent's block of policy.yaml and of a project
// file, whose keys replace the policy's: a preference, not a cap, but for
// monthly_eur, which may not exceed the policy's.
type ChatConfig struct {
	// Model is the class the project agent calls (purpose operator) in a
	// human's own turn, the one a human typed in the console or answered
	// a card into; the compaction of its threads calls Small.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
	// MCPModel is the class of a turn an MCP client asks for on a chat
	// token. Absent: Model.
	MCPModel string `yaml:"mcp_model,omitempty" json:"mcp_model,omitempty"`
	// WakeModel is the class of a turn the chat starts itself, a wake's
	// or a fund's resume. Absent: Model.
	WakeModel string `yaml:"wake_model,omitempty" json:"wake_model,omitempty"`
	// VisionModel is the alias a chat turn's image look runs on (purpose
	// vision); the human who pasted the image approved its spend.
	VisionModel string `yaml:"vision_model,omitempty" json:"vision_model,omitempty"`
	// MonthlyEUR is the budget of the project's chat task each UTC month,
	// the judgment budget that pays the chat, rung 1, the check-in's
	// judgment and the card editor; absent or 0: the policy's, in code 10.
	MonthlyEUR float64 `yaml:"monthly_eur,omitempty" json:"monthly_eur,omitempty"`
	// Confirm are the tools a human must OK: a call proposes, and the
	// human's Do it runs it. The always-confirm set is confirmed at every
	// autonomy level, so an empty list confirms that set only.
	Confirm []string `yaml:"confirm,omitempty" json:"confirm"`
	// DocRepo is the owner/name of the repository write_doc commits
	// documents to (the project's document repository, the factory's own
	// first); empty: the project's chat writes no documents.
	DocRepo string `yaml:"doc_repo,omitempty" json:"doc_repo,omitempty"`
	// ParallelTurns bounds the project's chat turns that call the model at
	// once, across its threads and humans, which guards the chat task's
	// month budget (roadmap 239). Absent: DefaultParallelTurns.
	ParallelTurns int `yaml:"parallel_turns,omitempty" json:"parallel_turns,omitempty"`
	// CompactAt is the context in tokens past which a thread compacts
	// before its turn. Absent: 80 percent of the window the gateway serves
	// for the alias the project agent calls. The provider's own refusal of
	// a prompt past its window is the bound that always holds.
	CompactAt int `yaml:"compact_at,omitempty" json:"compact_at,omitempty"`
	// Tools are the paid gateway tools the chat may call, with the chat
	// task's per-tool caps: the web door's two, a policy that lists one
	// carrying its Firecrawl prices. Absent: the chat reaches no web.
	Tools map[string]ToolCap `yaml:"tools,omitempty" json:"tools"`
}

// DefaultParallelTurns is the bound of a chat block without one.
const DefaultParallelTurns = 3

// ChatTools are the project agent's tools, one per console action and
// the reads, in the order of its tool list: manual first, then the tools
// whose first call hands out their instructions.
var ChatTools = []string{ToolManual, "new_card", "edit", "escalate", "ask", "board", "find_cards", "card", "history", "card_step", "board_digest", "costs", "diff",
	"plan", "pr", "file", "tree", "grep", "outline", "uses", "web_search", "web_scrape", "research", "session", "session_steps", "session_step", "session_search", "ci",
	"alerts", "deployment_health", ToolInspect, "cluster_facts", "code_stats", "resources", "settings", "policy", "project_images",
	"promote_resource", "release_resource",
	"request_image", "answer", "comment", "tell_card", "retry",
	"request_changes", "approve_merge", "deny_merge", "rerun_checks", "answer_criteria", "set_accent", "invite", "github_export",
	"github_sync", "close", "give_room", "set_dependency", "hold_card", "release_hold", "replan", "set_pool",
	"read_doc", "write_doc", "show_doc", "set_autonomy", "routines", "routine_write", "routine_delete", "routine_run", "routine_skip",
	"notes_read", "notes_write", "attach_analysis", "hand_up", "active_threads", "chat_search", "inbox", "board_view", "board_view_reset",
	"watch_card", "unwatch_card", "set_timer", "analyze_image", "read_attachment", "summarize_attachment"}

// ChatModels are the aliases a chat block may name.
var ChatModels = []string{Big, Small, Premium}

// VisionModels are the vision aliases a chat block or a class may name.
var VisionModels = []string{"vision"}

// DefaultChat is the chat block of a policy without one.
var DefaultChat = ChatConfig{Model: Big, VisionModel: "vision", MonthlyEUR: 10,
	Confirm: []string{"new_card", "request_image", "answer", "tell_card", "retry", "request_changes",
		"approve_merge", "deny_merge", "invite", "github_export", "github_sync", "close", "edit", "give_room", "set_dependency", "replan",
		"promote_resource", "release_resource", "write_doc", "set_autonomy", "routine_write", "routine_delete", "routine_run", "routine_skip", "set_pool"}}

// The autonomy levels of a project (roadmap 239): how much the project
// agent may do without its human's OK. Full auto is no level of its
// own: it is autonomous with merge_rule auto, shown as one state.
const (
	AutonomyManual     = "manual"
	AutonomyAssisted   = "assisted"
	AutonomyAutonomous = "autonomous"
	// AutonomyFullAuto is the display state of autonomous at merge_rule
	// auto; no file names it.
	AutonomyFullAuto = "full auto"
)

// AutonomyMeaning is each autonomy state's meaning in one line, as the
// level control and the inbox's poke on a change show it (C14).
var AutonomyMeaning = map[string]string{
	AutonomyManual:     "every action of the agent confirms, as today",
	AutonomyAssisted:   "the agent starts and files ready work by itself; direction, money beyond a card's budget and merges still ask",
	AutonomyAutonomous: "the chat's remaining confirms go off; merges follow the merge rule; direction and money beyond the pool still ask",
	AutonomyFullAuto:   "autonomous with the merge rule on auto: nothing waits for a person but direction and money beyond the pool",
}

// AutonomyStates are the four states the level control offers (C14):
// the three levels and full auto.
var AutonomyStates = []string{AutonomyManual, AutonomyAssisted, AutonomyAutonomous, AutonomyFullAuto}

// AutonomyValues are the autonomy values a project file may name.
var AutonomyValues = []string{AutonomyManual, AutonomyAssisted, AutonomyAutonomous}

// DefaultQueueCap bounds a project's unstarted filings when its file
// sets no queue_cap.
const DefaultQueueCap = 8

// assistedOff are the tools that come off the confirm list at assisted:
// the agent starts and files ready work itself, and every start and
// filing still passes the ready check. routine_run files a routine's
// card, as new_card files one, and request_image a tool card.
var assistedOff = []string{"new_card", "request_image", "retry", "routine_run"}

// fullAutoOff are the always-confirm tools that come off at full auto:
// merges follow the rule, and the agent writes documents.
var fullAutoOff = []string{"approve_merge", "deny_merge", "write_doc"}

// AlwaysConfirm are the tools confirmed at every level: merges while the
// rule is human, invites, the actions outside the project, and the
// changes of the project's file: the level, the cap, the pool and the
// routines.
var AlwaysConfirm = []string{"approve_merge", "deny_merge", "invite",
	"promote_resource", "release_resource", "github_export", "github_sync", "write_doc", "set_autonomy", "routine_write", "routine_delete", "set_pool"}

// ConfirmFor resolves the confirm list of autonomy level at merge rule
// over base, the list the policy and the project file set: manual is
// base as its files set it with the always-confirm set and give_room,
// whose money goes past a card's budget, assisted takes the starts and
// filings off and keeps the always-confirm set and give_room, autonomous
// keeps the always-confirm set only, with merges following the rule.
func ConfirmFor(level, mergeRule string, base []string) []string {
	ensure := func(list []string) []string {
		for _, t := range append(slices.Clone(AlwaysConfirm), "give_room") {
			if !slices.Contains(list, t) {
				list = append(list, t)
			}
		}
		return list
	}
	switch level {
	case AutonomyAssisted:
		return ensure(slices.DeleteFunc(slices.Clone(base), func(t string) bool { return slices.Contains(assistedOff, t) }))
	case AutonomyAutonomous:
		if mergeRule == MergeAuto {
			return slices.DeleteFunc(slices.Clone(AlwaysConfirm), func(t string) bool { return slices.Contains(fullAutoOff, t) })
		}
		return slices.Clone(AlwaysConfirm)
	default:
		return ensure(slices.Clone(base))
	}
}

// ChatOf is project p's chat block: DefaultChat, the policy's keys over
// it, then the project file's, with p's autonomy level resolved into the
// confirm list.
func (d Document) ChatOf(p ProjectConfig) ChatConfig {
	c := DefaultChat
	for _, b := range []*ChatConfig{d.Chat, p.Chat} {
		if b == nil {
			continue
		}
		c.Model = cmp.Or(b.Model, c.Model)
		c.MCPModel = cmp.Or(b.MCPModel, c.MCPModel)
		c.WakeModel = cmp.Or(b.WakeModel, c.WakeModel)
		c.VisionModel = cmp.Or(b.VisionModel, c.VisionModel)
		c.MonthlyEUR = cmp.Or(b.MonthlyEUR, c.MonthlyEUR)
		c.DocRepo = cmp.Or(b.DocRepo, c.DocRepo)
		c.ParallelTurns = cmp.Or(b.ParallelTurns, c.ParallelTurns)
		c.CompactAt = cmp.Or(b.CompactAt, c.CompactAt)
		if b.Confirm != nil {
			c.Confirm = b.Confirm
		}
		if b.Tools != nil {
			merged := make(map[string]ToolCap, len(c.Tools)+len(b.Tools))
			maps.Copy(merged, c.Tools)
			maps.Copy(merged, b.Tools)
			c.Tools = merged
		}
	}
	c.MCPModel, c.WakeModel = cmp.Or(c.MCPModel, c.Model), cmp.Or(c.WakeModel, c.Model)
	c.Confirm = ConfirmFor(p.Autonomy, p.MergeRule, c.Confirm)
	return c
}

// Models are the classes the chat's turns call, Model first, once each.
func (c ChatConfig) Models() []string {
	var out []string
	for _, m := range []string{c.Model, c.MCPModel, c.WakeModel} {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// validate is the chat block's own judgement, run from
// Document.Validate: model, mcp_model, wake_model and vision_model among
// the known aliases,
// monthly_eur and parallel_turns not negative, confirm tools among
// ChatTools, a window of at least 1000 tokens and doc_repo an
// owner/name.
func (c *ChatConfig) validate() error {
	if c == nil {
		return nil
	}
	for key, m := range map[string]string{"model": c.Model, "mcp_model": c.MCPModel, "wake_model": c.WakeModel} {
		if m != "" && !slices.Contains(ChatModels, m) {
			return fmt.Errorf("chat.%s %q: want one of %v", key, m, ChatModels)
		}
	}
	if c.VisionModel != "" && !slices.Contains(VisionModels, c.VisionModel) {
		return fmt.Errorf("chat.vision_model %q: want one of %v", c.VisionModel, VisionModels)
	}
	if c.MonthlyEUR < 0 {
		return errors.New("chat.monthly_eur must not be negative")
	}
	for _, t := range c.Confirm {
		if !slices.Contains(ChatTools, t) {
			return fmt.Errorf("chat.confirm: unknown tool %q (known: %v)", t, ChatTools)
		}
	}
	if c.ParallelTurns < 0 {
		return errors.New("chat.parallel_turns must not be negative")
	}
	if c.CompactAt != 0 && c.CompactAt < 1000 {
		return errors.New("chat.compact_at must be at least 1000 tokens")
	}
	if c.DocRepo != "" && !repositoryName.MatchString(c.DocRepo) {
		return fmt.Errorf("chat.doc_repo %q: owner/name in lower case", c.DocRepo)
	}
	for tool, tc := range c.Tools {
		if !slices.Contains(ChatPaidTools, tool) {
			return fmt.Errorf("chat.tools: unknown tool %q (known: %v)", tool, ChatPaidTools)
		}
		if tc.MaxRequests <= 0 || tc.MaxEUR <= 0 {
			return fmt.Errorf("chat.tools %q needs a positive max_requests and max_eur", tool)
		}
	}
	return nil
}

// Limits bound a task's work; a task keeps the limits of the version it
// started under.
type Limits struct {
	// Sessions is how many agent sessions a task gets before it goes to a
	// human with every finding so far (the round cap); a human may grant
	// more.
	Sessions int `yaml:"sessions" json:"sessions"`
	// AgentTime is the agent's working time across all sessions of a task,
	// such as 20m; waiting on checks or on a reviewer does not count. A
	// class, process or project may set its own (Time), the most specific
	// wins.
	AgentTime time.Duration `yaml:"agent_time" json:"agent_time"`
	// CheckIn is how long a session runs before it must check in with the
	// supervisor, at least 10m, or 0 for no check-in. Absent: 0. A class,
	// process or project may set its own (Time), the most specific wins.
	CheckIn time.Duration `yaml:"check_in,omitempty" json:"check_in,omitempty"`
	// SupervisorTimeout bounds one supervisor or review model call, such as
	// 6m.
	SupervisorTimeout time.Duration `yaml:"supervisor_timeout" json:"supervisor_timeout"`
	// StrongerAfter is how many returns from the same stage a task takes
	// on its model; the next return takes the stronger rung.
	StrongerAfter int `yaml:"stronger_after" json:"stronger_after"`
	// Steps caps one agent session's model turns (opencode's agent steps),
	// at least 1: at the cap the harness asks the model to summarise and
	// stop. Absent: DefaultSteps.
	Steps int `yaml:"steps,omitempty" json:"steps"`
	// NudgeAfter is how many identical tool calls in a row (same tool,
	// same input) earn the running session a message to change approach,
	// at least 2. Absent: DefaultNudgeAfter.
	NudgeAfter int `yaml:"nudge_after,omitempty" json:"nudge_after"`
	// Nudges is how many such messages one repetition gets; the next run
	// of the same call trips the supervisor, at least 1. Absent:
	// DefaultNudges.
	Nudges int `yaml:"nudges,omitempty" json:"nudges"`
	// SameCall is how many identical tool calls in one session, in a row
	// or not, trip the same_call detector, at least 2 and above
	// NudgeAfter: a repetition gets its nudges first. Absent:
	// DefaultSameCall.
	SameCall int `yaml:"same_call,omitempty" json:"same_call"`
	// ReviewDiffKiB is the most diff, in KiB, one model review call reads,
	// and the size of a part when a bigger diff reads in parts, as many
	// as it needs. Size it to the review model's context window: about 257
	// tokens a KiB. Absent: DefaultReviewDiffKiB.
	ReviewDiffKiB int `yaml:"review_diff_kib,omitempty" json:"review_diff_kib"`
	// CheckinCalls is how many model calls one check-in conversation gets;
	// its last call carries the same tools and forces the answer tool.
	// Absent: DefaultCheckinCalls.
	CheckinCalls int `yaml:"checkin_calls,omitempty" json:"checkin_calls,omitempty"`
	// CheckinTime is how long one check-in conversation may run before
	// it fails; 0 means CheckinCallTime for each of its calls
	// (CheckinTimeCap).
	CheckinTime time.Duration `yaml:"checkin_time,omitempty" json:"checkin_time,omitempty"`
	// CheckinTailKiB is the parent session record's tail cut into the
	// check-in's statement. Absent: DefaultCheckinTailKiB.
	CheckinTailKiB int `yaml:"checkin_tail_kib,omitempty" json:"checkin_tail_kib,omitempty"`
	// CheckinHandoverChars is the cap of a note that starts a session, a rung's or a human's, matching
	// the session's last-message cut. Absent: DefaultCheckinHandoverChars.
	CheckinHandoverChars int `yaml:"checkin_handover_chars,omitempty" json:"checkin_handover_chars,omitempty"`
	// CaseTurnTime is how long the project agent's turn on a case at rung
	// 2 runs before its last call, which may only end the case. Absent:
	// DefaultCaseTurnTime.
	CaseTurnTime time.Duration `yaml:"case_turn_time,omitempty" json:"case_turn_time,omitempty"`
	// WarnAt is the percent of a card's budget, or of a session's agent
	// time, spent when factoryd tells the running agent to wrap up and
	// push, 1 to 99. Absent: DefaultWarnAt.
	WarnAt int `yaml:"warn_at,omitempty" json:"warn_at"`
	// PlanWarnAt is WarnAt for a planner session. Absent: DefaultPlanWarnAt.
	PlanWarnAt int `yaml:"plan_warn_at,omitempty" json:"plan_warn_at"`
	// NoPushSpend is the percent of what a card had left at a session's start
	// that the session spends with nothing pushed, at which the supervisor
	// is called, 1 to 99. Absent: DefaultNoPushSpend.
	NoPushSpend int `yaml:"no_push_spend,omitempty" json:"no_push_spend"`
	// GateReserveEUR is the EUR held out of a card's budget for its
	// gates: the whole of a model review and of an audit at the models
	// the gates use, which a card whose sessions spend to the session
	// ceiling still runs without a fund. A session's calls fit
	// the task headroom less this reserve; factoryd's own calls (the
	// review, the audit) keep the full headroom.
	// Absent: DefaultGateReserveEUR.
	GateReserveEUR float64 `yaml:"gate_reserve_eur,omitempty" json:"gate_reserve_eur,omitempty"`
}

// DefaultSameCall is the same_call detector's threshold of a policy
// without limits.same_call.
const DefaultSameCall = 4

// SameCallAfter is SameCall, or DefaultSameCall when unset.
func (l Limits) SameCallAfter() int { return cmp.Or(l.SameCall, DefaultSameCall) }

// The review diff limit of a policy without limits.review_diff_kib, and of
// a version pinned before the key existed, and the most a policy may set
// (Forgejo's diff answer is cut at 1 MiB).
const (
	DefaultReviewDiffKiB = 48
	MaxReviewDiffKiB     = 1024
)

// ReviewDiffBytes is ReviewDiffKiB in bytes, DefaultReviewDiffKiB where unset.
func (l Limits) ReviewDiffBytes() int { return cmp.Or(l.ReviewDiffKiB, DefaultReviewDiffKiB) << 10 }

// The wrap-up warning, the spend-without-push line and the compaction
// threshold of a policy without the keys, and of a version pinned before
// they existed. ModelContext is the context window the factory declares
// for its models in opencode's config.
const (
	DefaultWarnAt      = 80
	DefaultPlanWarnAt  = 67
	DefaultNoPushSpend = 60
	ModelContext       = 200000
)

// WarnShare, PlanWarnShare and NoPushShare are the percents as shares of 1.
func (l Limits) WarnShare() float64 { return float64(cmp.Or(l.WarnAt, DefaultWarnAt)) / 100 }

// PlanWarnShare is PlanWarnAt as a share of 1, DefaultPlanWarnAt where
// unset.
func (l Limits) PlanWarnShare() float64 {
	return float64(cmp.Or(l.PlanWarnAt, DefaultPlanWarnAt)) / 100
}

// NoPushShare is NoPushSpend as a share of 1, DefaultNoPushSpend where
// unset.
func (l Limits) NoPushShare() float64 {
	return float64(cmp.Or(l.NoPushSpend, DefaultNoPushSpend)) / 100
}

// The check-in agent's limits of a policy without the keys, and of a
// version pinned before they existed (the escalation ladder's plan D).
const (
	DefaultCheckinCalls         = 20
	CheckinCallTime             = 90 * time.Second
	MaxCheckinTime              = 30 * time.Minute
	DefaultCheckinTailKiB       = 24
	DefaultCheckinHandoverChars = 2000
)

// CheckinCallCap, CheckinTailBytes and CheckinHandoverCap are the keys,
// their defaults where unset.
func (l Limits) CheckinCallCap() int { return cmp.Or(l.CheckinCalls, DefaultCheckinCalls) }

// CheckinTimeCap is how long one check-in conversation may run,
// limits.checkin_time or CheckinCallTime for each call of its call cap,
// at most MaxCheckinTime.
func (l Limits) CheckinTimeCap() time.Duration {
	return min(cmp.Or(l.CheckinTime, time.Duration(l.CheckinCallCap())*CheckinCallTime), MaxCheckinTime)
}

// CheckinTailBytes is CheckinTailKiB in bytes, DefaultCheckinTailKiB
// where unset.
func (l Limits) CheckinTailBytes() int { return cmp.Or(l.CheckinTailKiB, DefaultCheckinTailKiB) << 10 }

// CheckinHandoverCap is CheckinHandoverChars, DefaultCheckinHandoverChars
// where unset.
func (l Limits) CheckinHandoverCap() int {
	return cmp.Or(l.CheckinHandoverChars, DefaultCheckinHandoverChars)
}

// The case turn's time of a policy without limits.case_turn_time, and the
// most a policy may set: below the rung's own wait, waits.rung_answer.
const (
	DefaultCaseTurnTime = 10 * time.Minute
	MaxCaseTurnTime     = 30 * time.Minute
)

// CaseTurnTimeCap is CaseTurnTime, DefaultCaseTurnTime where unset.
func (l Limits) CaseTurnTimeCap() time.Duration { return cmp.Or(l.CaseTurnTime, DefaultCaseTurnTime) }

// The loop nudge of a policy without the keys, and of a version pinned
// before they existed (queue item C).
const (
	DefaultNudgeAfter = 3
	DefaultNudges     = 1
)

// Nudge is NudgeAfter and Nudges, their defaults where unset.
func (l Limits) Nudge() (after, nudges int) {
	return cmp.Or(l.NudgeAfter, DefaultNudgeAfter), cmp.Or(l.Nudges, DefaultNudges)
}

// DefaultSteps is the step cap of a policy without limits.steps, and of a
// version pinned before the key existed: a turn takes 5 to 15 s, so 200
// steps outlast the 20m agent time at the slow end and cut only a fast
// loop that turns without end (opencode #45442: 364 calls in 50 minutes).
const DefaultSteps = 200

// StepCap is Steps, or DefaultSteps when the policy sets none.
func (l Limits) StepCap() int {
	if l.Steps == 0 {
		return DefaultSteps
	}
	return l.Steps
}

// limitsJSON is Limits with its durations as strings, as in the YAML.
type limitsJSON struct {
	// Sessions is limits.sessions.
	Sessions int `json:"sessions"`
	// AgentTime is limits.agent_time, a duration string such as 20m.
	AgentTime string `json:"agent_time"`
	// CheckIn is limits.check_in, a duration string, "" when unset.
	CheckIn string `json:"check_in"`
	// SupervisorTimeout is limits.supervisor_timeout, a duration string
	// such as 6m.
	SupervisorTimeout string `json:"supervisor_timeout"`
	// StrongerAfter is limits.stronger_after.
	StrongerAfter int `json:"stronger_after"`
	// Steps is limits.steps, 0 when unset.
	Steps int `json:"steps"`
	// NudgeAfter is limits.nudge_after, 0 when unset.
	NudgeAfter int `json:"nudge_after"`
	// Nudges is limits.nudges, 0 when unset.
	Nudges int `json:"nudges"`
	// SameCall is limits.same_call, 0 when unset.
	SameCall int `json:"same_call"`
	// ReviewDiffKiB is limits.review_diff_kib, left out when 0.
	ReviewDiffKiB int `json:"review_diff_kib,omitempty"`
	// CheckinCalls is limits.checkin_calls, left out when 0.
	CheckinCalls int `json:"checkin_calls,omitempty"`
	// CheckinTailKiB is limits.checkin_tail_kib, left out when 0.
	CheckinTailKiB int `json:"checkin_tail_kib,omitempty"`
	// CheckinHandoverChars is limits.checkin_handover_chars, left out
	// when 0.
	CheckinHandoverChars int `json:"checkin_handover_chars,omitempty"`
	// WarnAt is limits.warn_at, left out when 0.
	WarnAt int `json:"warn_at,omitempty"`
	// PlanWarnAt is limits.plan_warn_at, left out when 0.
	PlanWarnAt int `json:"plan_warn_at,omitempty"`
	// NoPushSpend is limits.no_push_spend, left out when 0.
	NoPushSpend    int     `json:"no_push_spend,omitempty"`
	GateReserveEUR float64 `json:"gate_reserve_eur,omitempty"`
	CheckinTime    string  `json:"checkin_time,omitempty"`
	// CaseTurnTime is limits.case_turn_time, left out when 0.
	CaseTurnTime string `json:"case_turn_time,omitempty"`
}

// MarshalJSON is Limits as limitsJSON, its durations as strings, as in
// the YAML.
func (l Limits) MarshalJSON() ([]byte, error) {
	checkinTime, caseTurnTime := "", ""
	if l.CheckinTime != 0 {
		checkinTime = l.CheckinTime.String()
	}
	if l.CaseTurnTime != 0 {
		caseTurnTime = l.CaseTurnTime.String()
	}
	return json.Marshal(limitsJSON{l.Sessions, l.AgentTime.String(), l.CheckIn.String(), l.SupervisorTimeout.String(), l.StrongerAfter, l.Steps, l.NudgeAfter, l.Nudges, l.SameCall, l.ReviewDiffKiB,
		l.CheckinCalls, l.CheckinTailKiB, l.CheckinHandoverChars, l.WarnAt, l.PlanWarnAt, l.NoPushSpend, l.GateReserveEUR, checkinTime, caseTurnTime})
}

// UnmarshalJSON reads limitsJSON back into Limits, its duration strings
// parsed; a bad one fails the whole read.
func (l *Limits) UnmarshalJSON(b []byte) error {
	var j limitsJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	out := Limits{Sessions: j.Sessions, StrongerAfter: j.StrongerAfter, Steps: j.Steps,
		NudgeAfter: j.NudgeAfter, Nudges: j.Nudges, SameCall: j.SameCall, ReviewDiffKiB: j.ReviewDiffKiB,
		CheckinCalls: j.CheckinCalls, CheckinTailKiB: j.CheckinTailKiB, CheckinHandoverChars: j.CheckinHandoverChars,
		WarnAt: j.WarnAt, PlanWarnAt: j.PlanWarnAt, NoPushSpend: j.NoPushSpend, GateReserveEUR: j.GateReserveEUR}
	for _, d := range []struct {
		s  string
		to *time.Duration
	}{{j.AgentTime, &out.AgentTime}, {j.CheckIn, &out.CheckIn}, {j.SupervisorTimeout, &out.SupervisorTimeout}, {j.CheckinTime, &out.CheckinTime}, {j.CaseTurnTime, &out.CaseTurnTime}} {
		if d.s == "" {
			continue
		}
		v, err := time.ParseDuration(d.s)
		if err != nil {
			return fmt.Errorf("limits: %w", err)
		}
		*d.to = v
	}
	*l = out
	return nil
}

// MaxSupervisorTimeout is the longest supervisor_timeout a policy may set.
const MaxSupervisorTimeout = 15 * time.Minute

// ReviewParts is the parts a model review or audit is bound for before it
// has read its diff; once it has, the bound follows the diff's waves.
const ReviewParts = 3

// MaxAgentTime is the longest agent_time a policy, class, process or
// project may set, and the longest tracks.plan.session_time.
const MaxAgentTime = 72 * time.Hour

// MinCheckIn is the shortest check_in a policy, class, process or project
// may set, besides 0 for no check-in.
const MinCheckIn = 10 * time.Minute

// validate is the limits' own judgement, run from Document.Validate:
// every key policy.yaml may set holds, and nudge_after stays below
// same_call, so a repetition gets its nudge before the trip.
func (l Limits) validate() error {
	switch {
	case l.Sessions <= 0:
		return fmt.Errorf("policy: limits.sessions must be positive, is %d", l.Sessions)
	case l.AgentTime < time.Minute || l.AgentTime > MaxAgentTime:
		return fmt.Errorf("policy: limits.agent_time must lie between 1m and %s, is %s", MaxAgentTime, l.AgentTime)
	case l.CheckIn != 0 && (l.CheckIn < MinCheckIn || l.CheckIn > l.AgentTime):
		return fmt.Errorf("policy: limits.check_in must be 0 or lie between %s and agent_time (%s), is %s", MinCheckIn, l.AgentTime, l.CheckIn)
	case l.SupervisorTimeout < 30*time.Second || l.SupervisorTimeout > MaxSupervisorTimeout:
		return fmt.Errorf("policy: limits.supervisor_timeout must lie between 30s and %s, is %s", MaxSupervisorTimeout, l.SupervisorTimeout)
	case l.StrongerAfter < 0:
		return fmt.Errorf("policy: limits.stronger_after must not be negative, is %d", l.StrongerAfter)
	case l.Steps < 0:
		return fmt.Errorf("policy: limits.steps must not be negative, is %d", l.Steps)
	case l.NudgeAfter < 0:
		return fmt.Errorf("policy: limits.nudge_after must not be negative, is %d", l.NudgeAfter)
	case l.Nudges < 0:
		return fmt.Errorf("policy: limits.nudges must not be negative, is %d", l.Nudges)
	case l.SameCall < 0:
		return fmt.Errorf("policy: limits.same_call must not be negative, is %d", l.SameCall)
	case l.WarnAt < 0 || l.WarnAt > 99:
		return fmt.Errorf("policy: limits.warn_at must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is %d", l.WarnAt)
	case l.PlanWarnAt < 0 || l.PlanWarnAt > 99:
		return fmt.Errorf("policy: limits.plan_warn_at must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is %d", l.PlanWarnAt)
	case l.NoPushSpend < 0 || l.NoPushSpend > 99:
		return fmt.Errorf("policy: limits.no_push_spend must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is %d", l.NoPushSpend)
	case l.ReviewDiffKiB != 0 && (l.ReviewDiffKiB < DefaultReviewDiffKiB || l.ReviewDiffKiB > MaxReviewDiffKiB):
		return fmt.Errorf("policy: limits.review_diff_kib must be 0 or lie between %d and %d, is %d", DefaultReviewDiffKiB, MaxReviewDiffKiB, l.ReviewDiffKiB)
	case l.CheckinCalls != 0 && (l.CheckinCalls < 1 || l.CheckinCalls > 48):
		return fmt.Errorf("policy: limits.checkin_calls must be 0 or lie between 1 and 48, is %d", l.CheckinCalls)
	case l.CheckinTime != 0 && (l.CheckinTime < time.Minute || l.CheckinTime > MaxCheckinTime):
		return fmt.Errorf("policy: limits.checkin_time must be 0 or lie between 1m and %.0fm, is %s", MaxCheckinTime.Minutes(), l.CheckinTime)
	case l.CaseTurnTime != 0 && (l.CaseTurnTime < time.Minute || l.CaseTurnTime > MaxCaseTurnTime):
		return fmt.Errorf("policy: limits.case_turn_time must be 0 or lie between 1m and %.0fm, is %s", MaxCaseTurnTime.Minutes(), l.CaseTurnTime)
	case l.CheckinTailKiB != 0 && (l.CheckinTailKiB < 4 || l.CheckinTailKiB > 64):
		return fmt.Errorf("policy: limits.checkin_tail_kib must be 0 or lie between 4 and 64, is %d", l.CheckinTailKiB)
	case l.CheckinHandoverChars != 0 && (l.CheckinHandoverChars < 200 || l.CheckinHandoverChars > 8000):
		return fmt.Errorf("policy: limits.checkin_handover_chars must be 0 or lie between 200 and 8000, is %d", l.CheckinHandoverChars)
	case l.GateReserveEUR < 0:
		return fmt.Errorf("policy: limits.gate_reserve_eur must not be negative (0 means absent, as in a version pinned before the key), is %g", l.GateReserveEUR)
	}
	if after, _ := l.Nudge(); after >= l.SameCallAfter() {
		return fmt.Errorf("policy: limits.nudge_after (%d) must be below limits.same_call (%d): a repetition gets its nudge before the trip", after, l.SameCallAfter())
	}
	return nil
}

// Time overrides limits.agent_time and limits.check_in for one class
// (policy.yaml), process (processes/<name>.yaml, key time) or project
// (projects/<name>.yaml, key time). Either field may be left unset to
// defer to the next less specific level.
type Time struct {
	// AgentTime overrides limits.agent_time when set (non-zero).
	AgentTime time.Duration `yaml:"agent_time,omitempty" json:"agent_time,omitempty"`
	// CheckIn overrides limits.check_in when set; a set 0 means no
	// check-in, distinct from leaving it unset.
	CheckIn *time.Duration `yaml:"check_in,omitempty" json:"check_in,omitempty"`
}

// validate is a time block's own judgement, run from Document.Validate
// for a class and from the process and project files' judgement:
// agent_time within 1m and MaxAgentTime, check_in 0 or at least
// MinCheckIn and never above this block's agent_time.
func (t Time) validate() error {
	if t.AgentTime != 0 && (t.AgentTime < time.Minute || t.AgentTime > MaxAgentTime) {
		return fmt.Errorf("time: agent_time must lie between 1m and %s, is %s", MaxAgentTime, t.AgentTime)
	}
	if t.CheckIn != nil {
		c := *t.CheckIn
		switch {
		case c == 0:
		case c < MinCheckIn:
			return fmt.Errorf("time: check_in must be 0 or at least %s, is %s", MinCheckIn, c)
		case t.AgentTime != 0 && c > t.AgentTime:
			return fmt.Errorf("time: check_in %s exceeds agent_time %s", c, t.AgentTime)
		}
	}
	return nil
}

// timeJSON is Time with its durations as strings, as in the YAML.
type timeJSON struct {
	// AgentTime is time.agent_time, a duration string, left out when
	// unset.
	AgentTime string `json:"agent_time,omitempty"`
	// CheckIn is time.check_in, a duration string, left out when unset;
	// "0s" is a set no-check-in, distinct from leaving it unset.
	CheckIn *string `json:"check_in,omitempty"`
}

// MarshalJSON is Time as timeJSON, its durations as strings, unset
// fields left out.
func (t Time) MarshalJSON() ([]byte, error) {
	j := timeJSON{}
	if t.AgentTime != 0 {
		j.AgentTime = t.AgentTime.String()
	}
	if t.CheckIn != nil {
		s := t.CheckIn.String()
		j.CheckIn = &s
	}
	return json.Marshal(j)
}

// UnmarshalJSON reads timeJSON back into Time, its duration strings
// parsed; a bad one fails the whole read.
func (t *Time) UnmarshalJSON(b []byte) error {
	var j timeJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	var out Time
	if j.AgentTime != "" {
		v, err := time.ParseDuration(j.AgentTime)
		if err != nil {
			return fmt.Errorf("time: %w", err)
		}
		out.AgentTime = v
	}
	if j.CheckIn != nil {
		v, err := time.ParseDuration(*j.CheckIn)
		if err != nil {
			return fmt.Errorf("time: %w", err)
		}
		out.CheckIn = &v
	}
	*t = out
	return nil
}

// TimeOf resolves agent_time and check_in for a task of the given class,
// process and project: limits, then the class, then the process, then the
// project, most specific wins, each field on its own. A resolved check_in
// at or past the resolved agent_time (each field can come from a
// different level) is not a check-in at all, so it clamps to 0.
func (d Document) TimeOf(class string, proc Process, p ProjectConfig) (agentTime, checkIn time.Duration) {
	agentTime, checkIn = d.Limits.AgentTime, d.Limits.CheckIn
	for _, t := range []*Time{d.Classes[class].Time, proc.Time, p.Time} {
		if t == nil {
			continue
		}
		if t.AgentTime != 0 {
			agentTime = t.AgentTime
		}
		if t.CheckIn != nil {
			checkIn = *t.CheckIn
		}
	}
	if checkIn >= agentTime {
		checkIn = 0
	}
	return agentTime, checkIn
}

// DetectorNoWrite is the progress detector: agent
// events keep coming but no file write or edit tool call.
const DetectorNoWrite = "no_write"

// DetectorNoProgress is the stall detector: no harness event at all for
// this long. DetectorOpenCall bounds an open tool call: a call the harness
// reported running holds the stall until it is this old, since a test run
// is silent while it works and a hung tool is not. A model step in flight
// holds it by its own bound, its output limit's time (factoryd).
const (
	DetectorNoProgress = "no_progress"
	DetectorOpenCall   = "open_call"
)

// DefaultDetectors are the seconds a policy without them gets. open_call
// sits past opencode's 600-second bash cap, whose kill was seen to take
// minutes more.
var DefaultDetectors = map[string]int{DetectorNoWrite: 300, DetectorNoProgress: 300, DetectorOpenCall: 900}

// Detector is how long the named progress detector waits before it trips.
func (d Document) Detector(name string) time.Duration {
	s, ok := d.Supervisor[name]
	if !ok {
		s = DefaultDetectors[name]
	}
	return time.Duration(s) * time.Second
}

// BoundDefault is the bounds key for every activity without its own.
const BoundDefault = "default"

// DefaultBounds are the bounds a policy without them gets: a merge attempt is one API call under a 2-minute timeout, its
// retries on workflow timers. RevertRoll, WatchRoll, RoutineRun, BumpMove
// and the steps of a part's move, PartOpen to PartEnd and PartIdle,
// are bound a minute under the timeouts factoryd's workflows give them, so
// the watcher fires before the deadline ends the run.
// RunSession, RunReport, Screen, SuperviseGate, ModelReview and GateAudit
// follow the limits (Bound). WaitChecks follows the waits row
// (waits.checks), not a bounds default.
var DefaultBounds = map[string]int{
	"GateReproduction": 900, "GateCriteria": 900, "ProofsAtMain": 900, "RunFiledProofs": 900, "Merge": 90,
	"RevertRoll": 1450, "WatchRoll": 840, "RoutineRun": 5520, "BumpMove": 7140,
	"PartOpen": 840, "PartPause": 29340, "PartBackup": 5040, "PartLand": 1450, "PartNodes": 22140, "PartJudge": 7980, "PartReturn": 10750, "PartEnd": 2940, "PartIdle": 22140,
	BoundDefault: 120,
}

// BoundActivities are factoryd's activity names, the keys bounds takes
// besides default.
var BoundActivities = []string{
	"EnsureIssue", "SetState", "RunSession", "OpenPullRequest", "WaitChecks", "PullRequestMerged", "RecordStep",
	"Finish", "Reconcile", "RecordUsage", "GatePolicy", "GateMigration", "GateReproduction", "GateCriteria",
	"ModelReview", "RequestApproval", "Merge", "ReportMergeFailure", "ReportMergeRetriesExhausted", "SuperviseGate",
	"AutoMergeNote", "RequestInfo", "CloseNotReproduced", "Screen", "JudgeScreening", "RunReport", "RollCommit", "RerunChecks", "GateAudit", "GateCompanion", "TaskConfig",
	"ProofsAtMain", "RunFiledProofs",
}

// Bound is how long one run of activity may take before it alerts: the
// policy's bound for it; else for a session the agent time plus a minute
// (a session at the cap is stopped by the cap already), for a planning run
// PlanRunSessions planner sessions, each with its start, plus a minute,
// for a screening
// the agent time plus two (its pod start), for the gate supervisor and
// the track step their call's timeout plus two and for the model review and the
// audit their ReviewParts calls' timeouts plus two (PartsBound); for the
// checks wait the waits row waits.checks, its default DefaultWaits.Checks;
// else DefaultBounds' for it, else the policy's default, else DefaultBounds'
// default.
func (d Document) Bound(activity string) time.Duration { return d.PartsBound(activity, ReviewParts) }

// PartsBound is Bound for a model review or an audit whose diff reads in
// parts calls, one part's timeout each: a one-part review is bound at one
// call's timeout plus two minutes. Any other activity's is Bound's. The
// checks wait reads its bound from the waits row (an explicit
// bounds: WaitChecks overrides it).
func (d Document) PartsBound(activity string, parts int) time.Duration {
	s, ok := d.Bounds[activity]
	switch {
	case ok:
	case activity == "WaitChecks":
		return cmp.Or(d.Waits.Checks, DefaultWaits.Checks)
	case activity == "RunSession" || activity == "RunReport":
		return d.Limits.AgentTime + time.Minute
	case activity == "RunPlan":
		return PlanRunSessions*(d.Tracks.Plan.SessionTime+PlanSessionStart) + time.Minute
	case activity == "Screen":
		// a screening's report session, and its pod start
		return d.Limits.AgentTime + 2*time.Minute
	case activity == "SuperviseGate" || activity == "SizeCard" || activity == "DecideTrack" || activity == "ThinIssue":
		return d.Limits.SupervisorTimeout + 2*time.Minute
	case activity == "ModelReview" || activity == "GateAudit":
		return time.Duration(parts)*d.Limits.SupervisorTimeout + 2*time.Minute
	}
	if !ok {
		s, ok = DefaultBounds[activity]
	}
	if !ok {
		s, ok = d.Bounds[BoundDefault]
	}
	if !ok {
		s = DefaultBounds[BoundDefault]
	}
	return time.Duration(s) * time.Second
}

// Envelope bounds what a project's tasks may commission in the agent
// cloud project without a human: EUR per calendar month (reservations and
// accrued cost together), the server types, how many servers at once, the
// longest lease and the largest volume.
type Envelope struct {
	// MonthlyEUR caps a calendar month (UTC), reservations and accrued
	// cost together, in net EUR.
	MonthlyEUR float64 `yaml:"monthly_eur" json:"monthly_eur"`
	// ServerTypes are the Hetzner server types a task may commission.
	ServerTypes []string `yaml:"server_types" json:"server_types"`
	// MaxCount is how many servers may run at once.
	MaxCount int `yaml:"max_count" json:"max_count"`
	// MaxLeaseHours is the longest lease.
	MaxLeaseHours int `yaml:"max_lease_hours" json:"max_lease_hours"`
	// VolumeMaxGB is the largest volume per server: 0 for none, else at
	// least 10.
	VolumeMaxGB int `yaml:"volume_max_gb" json:"volume_max_gb"`
	// Standing is the second block, for standing resources; the policy
	// sets its default in project_default, not in envelope_default.
	Standing Standing `yaml:"-" json:"-"`
}

// MinVolumeGB is the smallest volume Hetzner creates.
const MinVolumeGB = 10

// validate is an envelope's own judgement, run from Document.Validate
// under key (envelope_default or a project file's envelope):
// server_types named and none empty, monthly_eur positive, count and
// lease at least one, a volume 0 or at least MinVolumeGB.
func (e Envelope) validate(key string) error {
	if len(e.ServerTypes) == 0 || slices.Contains(e.ServerTypes, "") {
		return fmt.Errorf("%s.server_types must list at least one server type, none empty", key)
	}
	if e.MonthlyEUR <= 0 {
		return fmt.Errorf("%s.monthly_eur must be positive", key)
	}
	if e.MaxCount < 1 {
		return fmt.Errorf("%s.max_count must be at least 1", key)
	}
	if e.MaxLeaseHours < 1 {
		return fmt.Errorf("%s.max_lease_hours must be at least 1", key)
	}
	if e.VolumeMaxGB != 0 && e.VolumeMaxGB < MinVolumeGB {
		return fmt.Errorf("%s.volume_max_gb must be 0 (no volumes) or at least %d", key, MinVolumeGB)
	}
	return nil
}

// Budget caps spend in EUR: per task (default and maximum at intake), per
// UTC day and per UTC calendar month over all tasks together; a day or
// month cap of 0 stops all spend.
type Budget struct {
	// TaskDefaultEUR is a direct card's budget when its filer asks for
	// none, and every card's the code files.
	TaskDefaultEUR float64 `yaml:"task_default_eur" json:"task_default_eur"`
	// PlanEUR is a plan card's budget when its filer asks for none, and
	// what a direct card turned plan-track is topped up to.
	PlanEUR float64 `yaml:"plan_eur" json:"plan_eur"`
	// TaskMaxEUR is the most a task may be given.
	TaskMaxEUR float64 `yaml:"task_max_eur" json:"task_max_eur"`
	// DayEUR caps all tasks together per UTC day; 0 stops all spend.
	DayEUR float64 `yaml:"day_eur" json:"day_eur"`
	// MonthEUR caps all tasks together per UTC calendar month; 0 stops all
	// spend.
	MonthEUR float64 `yaml:"month_eur" json:"month_eur"`
	// SessionFloorCheapEUR is the least free budget a session on the cheap
	// rung needs to start; a card that cannot fund it asks a human to fund
	// it. Absent: 0, no floor beyond the session's opening calls.
	SessionFloorCheapEUR float64 `yaml:"session_floor_cheap_eur,omitempty" json:"session_floor_cheap_eur,omitempty"`
	// SessionFloorFrontierEUR is SessionFloorCheapEUR for a session on the
	// frontier rung.
	SessionFloorFrontierEUR float64 `yaml:"session_floor_frontier_eur,omitempty" json:"session_floor_frontier_eur,omitempty"`
	// PremiumMonthEUR caps the calls on Premium together per UTC calendar
	// month, inside the caps above; the gateway serves a call it cannot fit
	// on Big. Absent or 0: Premium has no cap of its own.
	PremiumMonthEUR float64 `yaml:"premium_month_eur,omitempty" json:"premium_month_eur,omitempty"`
}

// SessionFloor is the least free budget a session starts on, by its rung.
func (b Budget) SessionFloor(frontier bool) float64 {
	if frontier {
		return b.SessionFloorFrontierEUR
	}
	return b.SessionFloorCheapEUR
}

// Class is a capability class a task can hold: the model aliases it may
// call through the gateway and its tools with per-task caps, and the
// aliases factoryd calls on the task's account, which the agent may not.
type Class struct {
	// Session is the program a task of the class runs: code the coding
	// lifecycle, plan the plan loop, report a write-up. The tree's check
	// requires it; Document.Validate does not, so a gateway reading a
	// version written before it stays valid.
	Session string `yaml:"session" json:"session,omitempty"`
	// Models are the aliases the agent may call through the gateway.
	Models []string `yaml:"models" json:"models"`
	// SessionModel is the alias a session of a plan or report class runs
	// on, one of Models; absent: factoryd's stronger rung.
	SessionModel string `yaml:"session_model,omitempty" json:"session_model,omitempty"`
	// Tools are the gateway tools the class may call: a paid tool with its
	// per-task caps, a free tool as {}.
	Tools map[string]ToolCap `yaml:"tools,omitempty" json:"tools"`
	// ReviewModel is the alias factoryd's model review calls on the task's
	// account.
	ReviewModel string `yaml:"review_model,omitempty" json:"review_model,omitempty"`
	// SupervisorModel is the alias the session and gate supervisors call
	// on the task's account.
	SupervisorModel string `yaml:"supervisor_model,omitempty" json:"supervisor_model,omitempty"`
	// AuditModel is the alias factoryd's security audit calls on the
	// task's account.
	AuditModel string `yaml:"audit_model,omitempty" json:"audit_model,omitempty"`
	// CheckinModel is the alias the check-in agent calls on the task's
	// account; absent reads ReviewModel (the escalation ladder's plan D).
	CheckinModel string `yaml:"checkin_model,omitempty" json:"checkin_model,omitempty"`
	// VisionModel is the alias an analyze_image look calls on the task's
	// account (purpose vision); a class that lists analyze_image names one.
	VisionModel string `yaml:"vision_model,omitempty" json:"vision_model,omitempty"`
	// Time overrides limits.agent_time and limits.check_in for tasks of
	// this class; a process or project's Time wins over it.
	Time *Time `yaml:"time,omitempty" json:"time,omitempty"`
	// Provider is the provider at provider_limits whose limit words the
	// class's calls carry: the gateway reads a dated refusal of the class
	// in the entry's zone and patterns. Absent: the gateway reads
	// nothing for the class.
	Provider string `yaml:"provider,omitempty" json:"provider,omitempty"`
}

// The purposes factoryd calls a model for on a task's account.
const (
	PurposeReview         = "review"
	PurposeSupervisor     = "supervisor"
	PurposeGateSupervisor = "gate-supervisor"
	PurposeAudit          = "audit"
	PurposeOperator       = "operator"
	// PurposeCompact is a chat thread's compaction (roadmap 239): one
	// cheap call that summarises the thread before its kept tail.
	PurposeCompact = "compact"
	// PurposeDigest is one summary of one big read or page (roadmap 300):
	// the cheap alias answers the ask over the content, its answer the
	// only thing that enters the thread.
	PurposeDigest = "digest"
	// PurposeCheckin is the check-in agent's conversation at a gate
	// return (the escalation ladder's plan D).
	PurposeCheckin = "checkin"
	// PurposeVision is a look at one image: a chat turn's at an image the
	// human pasted, a session's analyze_image at a card's image or a
	// workspace file. The only purpose an image part may ride.
	PurposeVision = "vision"
	// PurposeTitle is a naming call: a chat thread's (roadmap 304), one
	// cheap call that writes the thread's title from its first message,
	// and a plan's, which names the plan from its first revision.
	PurposeTitle = "title"
	// PurposeResearch is the chat's research loop: the bounded loop
	// behind the research tool, on the class below premium, hard-coded.
	PurposeResearch = "research"
	// PurposeBrief is the card editor's text of a card that needs a
	// human, on the class's supervisor model: the one call a card that
	// waits on a human may make.
	PurposeBrief = "brief"
	// PurposeTrack is the track step of a card filed with no track,
	// before its first session,
	// PurposeAnswerScreener the screening of a later answer of an
	// outsider's issue, and PurposeThinIssue the check before a card's
	// first session that its issue gives something to reproduce: label
	// steps (LabelPurposes) on the label model, below their bound on the
	// class's review model. PurposeAskedQuestion is the fact whether a
	// human's message asks a question, and PurposeSeveralAsks whether the
	// text of an ask names more than one thing: label steps the code asks
	// the label model alone, with no model below it.
	PurposeTrack          = "track"
	PurposeAnswerScreener = "answer-screener"
	PurposeThinIssue      = "thin-issue"
	PurposeAskedQuestion  = "asked-question"
	PurposeSeveralAsks    = "several-asks"
	// PurposeIntentCheck is the comparison of a plan revision that changes
	// the spec with the human's words of the plan (its intent): a label
	// step on the label model, below its bound on the class's review model.
	PurposeIntentCheck = "intent-check"
	// PurposeArchitect is the architect's conversation on a case of a
	// broken structure rule, on Premium, paid by the card.
	PurposeArchitect = "architect"
	// PurposeFieldRepair is the rewrite of one text of a typed answer that
	// broke a rule of form, on Small, paid by the task the answer's call
	// was.
	PurposeFieldRepair = "field-repair"
)

// LookTypes are the image types a look takes, sniffed from its bytes.
var LookTypes = []string{"image/png", "image/jpeg", "image/webp", "image/gif"}

// MaxLookBytes is the largest image a look takes.
const MaxLookBytes = 8 << 20

// MaxCardAcceptance is the most acceptance items a card carries.
const MaxCardAcceptance = 10

// MaxProofCode is the most bytes a prover's test file holds: the
// sandbox reads one byte past it, so the filing still sees a file too
// big.
const MaxProofCode = 16 << 10

// ToolCallLimit is how long the harness waits for one tool call's answer:
// opencode's runtime ends a request that reads no byte for 5 minutes, at
// a check that runs once a minute, so a call may end from 300 s on (one
// measured at 339 s). Every tool's wait ends before it.
const ToolCallLimit = 300 * time.Second

// HeaderWaited is how long the sandbox's identity proxy waited for the
// gateway before it sent the request, a Go duration. The gateway's own
// waits count from there, so all waits on one path stay under the caller's
// limit.
const HeaderWaited = "X-Factory-Waited"

// DigestBudget is the time one digest call has for all its parts, inside
// ToolCallLimit with the file's read and the hand-over (the gateway's
// digestTimeout), and DigestPartTime the time one part is planned at: no
// more parts than fit the budget.
const (
	DigestBudget   = ToolCallLimit - 40*time.Second
	DigestPartTime = 30 * time.Second
)

// LookTypeRefusal is analyze_image's refusal of the file or image name
// that is of type ct.
func LookTypeRefusal(name, ct string) string {
	return fmt.Sprintf("analyze_image: %s is %s, not PNG, JPEG, WebP or GIF: name an image file of one of those types", name, ct)
}

// LookSizeRefusal is analyze_image's refusal of an image over MaxLookBytes.
func LookSizeRefusal(name string) string {
	return fmt.Sprintf("analyze_image: %s is larger than %d MiB: look at a smaller image", name, MaxLookBytes>>20)
}

// Purposes are the factoryd purposes the gateway admits.
var Purposes = []string{PurposeReview, PurposeSupervisor, PurposeGateSupervisor, PurposeAudit, PurposeOperator, PurposeCompact, PurposeDigest, PurposeCheckin, PurposeVision, PurposeTitle, PurposeResearch, PurposeBrief, PurposeTrack, PurposeAnswerScreener, PurposeThinIssue, PurposeAskedQuestion, PurposeSeveralAsks, PurposeIntentCheck, PurposeArchitect, PurposeFieldRepair}

// JudgmentPurposes are the factoryd purposes whose calls the factory books
// on a project's chat task beside the chat's own turns: the check-ins,
// rung 1's and a session's, the card editor's briefs, and the field
// repair of their answers.
var JudgmentPurposes = []string{PurposeCheckin, PurposeBrief, PurposeFieldRepair}

// JudgmentRef says ledger ref is a model call of a JudgmentPurposes
// purpose, purpose/alias.
func JudgmentRef(ref string) bool {
	purpose, _, ok := strings.Cut(ref, "/")
	return ok && slices.Contains(JudgmentPurposes, purpose)
}

// JudgmentRefSQL is JudgmentRef on the SQL column ref.
func JudgmentRefSQL(ref string) string {
	return "strpos(" + ref + ", '/') > 0 AND split_part(" + ref + ", '/', 1) IN ('" + strings.Join(JudgmentPurposes, "', '") + "')"
}

// The model classes every text call names (Sebastian, 2026-10-20). Big
// and Small are LiteLLM aliases routed to their z.ai model. Premium is a pay-per-token
// model with its own month cap (Budget.PremiumMonthEUR) that falls back to
// Big. A call's purpose sits on its audit row and in its
// ledger ref, not in its alias.
const (
	Big     = "big"
	Small   = "small"
	Premium = "premium"
)

// TextClasses are the model classes, as the metrics page sorts spend.
var TextClasses = []string{Big, Small, Premium}

// AnswerLadder are the aliases of a typed answer's rungs 1 to 3 on alias
// under purpose: alias again, the class's bigger alias (Big above Small,
// Premium above any other), then Premium; under a purpose not of
// AnswerPurposes alias alone, so every rung stays on it. A rung on the
// alias of the rung before it is skipped.
func AnswerLadder(purpose, alias string) []string {
	if !slices.Contains(AnswerPurposes, purpose) {
		return []string{alias}
	}
	bigger := Premium
	if alias == Small {
		bigger = Big
	}
	return []string{alias, bigger, Premium}
}

// AnswerPurposes are the purposes whose typed answers climb, each of whose
// aliases the gateway admits with its AnswerLadder.
var AnswerPurposes = []string{PurposeReview, PurposeAudit, PurposeGateSupervisor, PurposeBrief, PurposeTitle, PurposeTrack, PurposeAnswerScreener, PurposeThinIssue, PurposeAskedQuestion, PurposeSeveralAsks, PurposeIntentCheck, PurposeArchitect}

// Label is the label model's alias: Jev, TypeSafe AI's model, which
// answers a yes or no or a choice with its probability and writes no text.
// It is no chat model: the gateway calls it itself, the one model outside
// LiteLLM's map.
const Label = "label"

// LabelPurposes are the purposes whose answer is a label alone, with no
// text field anyone reads: the only ones the policy may name the label
// model for (Document.Labels).
var LabelPurposes = []string{PurposeTrack, PurposeAnswerScreener, PurposeThinIssue, PurposeAskedQuestion, PurposeSeveralAsks, PurposeIntentCheck}

// LabelChoices are the labels each label step answers, the keys its
// label_bounds may name: the tracks, the screener's yes (true, a
// genuine and safe answer) or no, and the thin-issue check's yes (true,
// nothing to reproduce) or no, the yes or no of each text fact, and the
// intent check's IntentLabels.
var LabelChoices = map[string][]string{PurposeTrack: TrackNames, PurposeAnswerScreener: {"true", "false"}, PurposeThinIssue: {"true", "false"},
	PurposeAskedQuestion: {"true", "false"}, PurposeSeveralAsks: {"true", "false"}, PurposeIntentCheck: IntentLabels}

// The intent check's labels: a changed spec stays inside what the human
// asked, or it narrows, widens or contradicts it.
const (
	IntentInside      = "inside"
	IntentNarrows     = "narrows"
	IntentWidens      = "widens"
	IntentContradicts = "contradicts"
)

// IntentLabels are the intent check's labels, in the order it asks them.
var IntentLabels = []string{IntentInside, IntentNarrows, IntentWidens, IntentContradicts}

// DefaultLabelBound is the least probability a label stands at when its
// step names no bound.
const DefaultLabelBound = 0.7

// LabelStep is one label step's use of the label model: a label stands at
// its bound or above, else the step asks the class's chat model the same
// question.
type LabelStep struct {
	// Bound is the step's bound, above 0 and at most 1. Absent:
	// DefaultLabelBound.
	Bound *float64 `yaml:"bound,omitempty" json:"bound,omitempty"`
	// LabelBounds are the bounds of single labels of the step
	// (LabelChoices), each above 0 and at most 1, over Bound: the direct
	// track, which skips the planner, or the screener's yes, which skips
	// the safeguard, stands only higher.
	LabelBounds map[string]float64 `yaml:"label_bounds,omitempty" json:"label_bounds,omitempty"`
}

// LabelBound is the least probability label stands at for purpose's
// step; false when the policy names no label model for purpose.
func (d Document) LabelBound(purpose, label string) (float64, bool) {
	s, ok := d.Labels[purpose]
	if !ok {
		return 0, false
	}
	if b, ok := s.LabelBounds[label]; ok {
		return b, true
	}
	if s.Bound != nil {
		return *s.Bound, true
	}
	return DefaultLabelBound, true
}

// validateLabels refuses a label step outside LabelPurposes, a label
// bound of a label the step does not answer, a bound not above 0 and at
// most 1, and labels without the label model's price.
func (d Document) validateLabels() error {
	if len(d.Labels) > 0 && d.Prices.Label.EURPerMillionInputTokens <= 0 {
		return errors.New("policy: labels name the label model, which prices.label.eur_per_million_input_tokens prices: give it a positive price")
	}
	outside := func(b float64) bool { return b <= 0 || b > 1 }
	for _, purpose := range slices.Sorted(maps.Keys(d.Labels)) {
		if !slices.Contains(LabelPurposes, purpose) {
			return fmt.Errorf("policy: labels.%s: %s answers with a text field someone reads, which the label model cannot write: name it for %s alone",
				purpose, purpose, textutil.AndList(LabelPurposes))
		}
		s := d.Labels[purpose]
		if s.Bound != nil && outside(*s.Bound) {
			return fmt.Errorf("policy: labels.%s: bound %g is not above 0 and at most 1: give such a probability, or leave bound out for %g",
				purpose, *s.Bound, DefaultLabelBound)
		}
		for _, label := range slices.Sorted(maps.Keys(s.LabelBounds)) {
			if !slices.Contains(LabelChoices[purpose], label) {
				return fmt.Errorf("policy: labels.%s: label_bounds.%s names no label of %s: name one of %s",
					purpose, label, purpose, strings.Join(LabelChoices[purpose], ", "))
			}
			if b := s.LabelBounds[label]; outside(b) {
				return fmt.Errorf("policy: labels.%s: label_bounds.%s %g is not above 0 and at most 1: give such a probability", purpose, label, b)
			}
		}
	}
	return nil
}

// withFallback is aliases with Big beside Premium: the alias the gateway
// serves a premium call on at the premium cap, and LiteLLM's on a provider
// failure.
func withFallback(aliases []string) []string {
	if slices.Contains(aliases, Premium) {
		aliases = append(aliases, Big)
	}
	slices.Sort(aliases)
	return slices.Compact(aliases)
}

// ToolCap caps a paid tool per task; a free tool carries none.
type ToolCap struct {
	// MaxRequests is how many calls of the tool a task may make.
	MaxRequests int `yaml:"max_requests,omitempty" json:"max_requests"`
	// MaxEUR is how much a task may spend on the tool.
	MaxEUR float64 `yaml:"max_eur,omitempty" json:"max_eur"`
}

// ClassCoder is the class intake gives agent tasks.
const ClassCoder = "coder"

// ClassAnalyzer is the class of a report session: it reads
// and writes a comment, it changes no code and commissions nothing.
const ClassAnalyzer = "analyzer"

// ClassProver is the class of a plan's prover: a report session that
// writes one test per kept extra promise and per judgement or human
// criterion on main and files them with file_proofs.
const ClassProver = "prover"

// The gateway's paid tools: a class allows one by listing it in
// classes.<c>.tools with its caps.
const (
	ToolWebScrape = "web_scrape"
	ToolWebSearch = "web_search"
	ToolReplicate = "replicate_predict"
	ToolFal       = "fal_run"
)

// PaidTools are the tools a class lists with caps.
var PaidTools = []string{ToolWebScrape, ToolWebSearch, ToolReplicate, ToolFal}

// ChatPaidTools are the paid tools a chat block lists in tools: the web
// door's two, booked per credit on the chat task's account.
var ChatPaidTools = []string{ToolWebSearch, ToolWebScrape}

// tools is a nil-safe read of the chat block's tools.
func (c *ChatConfig) tools() map[string]ToolCap {
	if c == nil {
		return nil
	}
	return c.Tools
}

// The gateway's free tools: a class allows one by listing it in
// classes.<c>.tools without caps ({}). The commissioning tools spend
// through their own reservation and envelope, not a per-task tool cap.
const (
	ToolEscalate       = "escalate"
	ToolCloudPrices    = "cloud_prices"
	ToolCommission     = "commission_server"
	ToolListResources  = "list_resources"
	ToolRelease        = "release_resource"
	ToolSSHCertificate = "ssh_certificate"
	ToolRequestStatus  = "resource_request_status"
	ToolRequestInfo    = "request_info"
	ToolManual         = "manual"
	// ToolDeploymentHealth reads a Deployment of the task's project as
	// factoryd sees it: its pods, restarts, last terminations and the last
	// hour's events, never a log or a Secret.
	ToolDeploymentHealth = "deployment_health"
	// ToolDelegate files a small follow-up card on the cheap rung that
	// starts when the caller's card has landed (roadmap 222, item 6).
	ToolDelegate = "delegate"
	// ToolRequestTool asks for a tool the sandbox lacks: a card adds it to
	// one of the project's images, and the caller's card restarts on it.
	ToolRequestTool = "request_tool"
	// ToolRequestCut asks to cut the caller's card when its work is bigger
	// than one card should be; the check-in judges the ask.
	ToolRequestCut = "request_cut"
	// ToolRequestClose asks to close the caller's card when it needs no
	// change; the check-in judges the ask.
	ToolRequestClose = "request_close"
	// ToolRevertCard takes the work of one merged card off main: the repair
	// card of a red main calls it, and the factory makes the revert.
	ToolRevertCard = "revert_card"
	// ToolAnalyzeImage has the class's vision model look at an image of
	// the card's issue or a file in the workspace; the look spends on the
	// card's account as a model call.
	ToolAnalyzeImage = "analyze_image"
	// ToolDigest has the Small model answer an ask over one text file of
	// the workspace: the answer enters the session, the file's bytes never
	// do.
	ToolDigest = "digest"
	// ToolFileProofs is the prover's filing of its tests.
	ToolFileProofs = "file_proofs"
	// ToolFileScreening is the screening's filing of its verdict.
	ToolFileScreening = "file_screening"
	// ToolFileRepro is a coding session's filing of its reproduction: a
	// command, or the fault it fixed without one. The session goes on.
	ToolFileRepro = "file_repro"
	// ToolAnswerFinding is a coding session's answer to one review finding
	// of its card: fixed, or refuted with evidence code reads. The next
	// review judges it. The session goes on.
	ToolAnswerFinding = "answer_finding"
	// The planner's filings, one tool for each of its steps.
	ToolFileSpec     = "file_spec"
	ToolFileCriteria = "file_criteria"
	ToolFileCards    = "file_cards"
	ToolFileReplan   = "file_replan"
	ToolFileRevert   = "file_revert"
	// The planner's draft tools: the spec's fields, one stage, one
	// criterion or one card's row stored, one card's brief written whole or
	// one passage of it replaced, the draft's rows and what its hand-in
	// would refuse, one item read and one dropped.
	ToolPutSpec      = "put_spec"
	ToolPutStage     = "put_stage"
	ToolPutCriterion = "put_criterion"
	ToolPutCard      = "put_card"
	ToolWriteBrief   = "write_brief"
	ToolEditBrief    = "edit_brief"
	ToolPlanList     = "plan_list"
	ToolPlanRead     = "plan_read"
	ToolPlanDrop     = "plan_drop"
	// ArgStopsRunning is the argument of plan_drop that stops a card in work.
	ArgStopsRunning = "stops_running"
	// ToolTaskCosts answers the task's cost figures: its budget, spent
	// and remaining EUR, the count of its model calls and their prompt,
	// cached and output tokens. Without task_id they are the caller's
	// own; with it the named task's, a read of the classes that
	// supervise.
	ToolTaskCosts = "task_costs"
	// ToolCodeStats answers the statistics of one file or directory of
	// the task's repository: how often it changes, what its cards cost,
	// which alerts it caused and which files change with it.
	ToolCodeStats = "code_stats"
	// ToolCILog reads the log of one CI job of the task's own repository,
	// in parts.
	ToolCILog = "ci_log"
	// ToolInspect runs one read-only shell command in a pod beside the
	// project's gate (factoryd.Inspect): the project agent's tool and the
	// architect's.
	ToolInspect = "inspect"
	// ToolStoreImages answers the lines of the factory's image store's list
	// that match a name, and how the task's project's template writes one.
	ToolStoreImages = "store_images"
)

// SourceToolRequest is the source of a tool card, which adds a tool an
// agent asked for to one of its project's images: its own session never
// gets request_tool, as its sandbox never gets the tools it declares.
const SourceToolRequest = "tool_request"

// SourceMainFix is the source of the repair card of a red main
// (kernel.SourceMainFix): the tool card it would wait for merges only on a
// green main.
const SourceMainFix = "mainfix"

// CardToolRefusal is why a session of a card of source carrying tool image image
// may not call tool, though its class lists it, and what it does instead, ""
// when it may. Only the repair card of a red main takes a card's work off main,
// and it asks for no tool, nor does a tool card: one filed to add a tool, or one
// that continues it (a retry, a successor, a hand-over), which carries its image.
func CardToolRefusal(source, image, tool string) string {
	switch {
	case tool == ToolRevertCard && source != SourceMainFix:
		return "only the repair card of a red main takes a card's work off main. " +
			"Do what your card asks for. If main needs the revert, ask a human with `escalate`"
	case tool != ToolRequestTool:
	case source == SourceToolRequest || image != "":
		return "this card is a tool card. Its own sandbox never gets the tools it declares in `factory/images.yaml`. " +
			"Declare the tool there and finish. The factory's build and the check of `factory/images.yaml` on this pull request test the file"
	case source == SourceMainFix:
		return "this card repairs a red main, and the card that adds a tool merges only once main is green. " +
			"Go on without the tool, or take the work that broke main off it with `revert_card`. If neither works, ask a human with `escalate`"
	}
	return ""
}

// RevertAskRefusal is the refusal of a revert_card whose card or reason breaks
// the bounds, the gateway's and factoryd's one check; "" when they hold.
func RevertAskRefusal(card int64, reason string) string {
	if card <= 0 || reason == "" || len(reason) > maxCloseText {
		return fmt.Sprintf("card (the number of the merged card) and reason (1 to %d bytes) are required", maxCloseText)
	}
	return ""
}

// OffersTool reports whether a project that deploys into namespaces is
// offered tool: a tool that reads where a project runs needs the project
// to declare it, and deployment_health reads the cluster, so a project that
// lists no namespaces never sees it. Every other tool is not about where a
// project runs.
func OffersTool(tool string, namespaces []string) bool {
	return tool != ToolDeploymentHealth || len(namespaces) > 0
}

// The bounds of a cut's ask: its reason's bytes, how many parts, and the
// bytes of one part.
const (
	maxCutReason = 4000
	maxCutParts  = 5
	maxCutPart   = 400
)

// maxCloseText bounds a request_close's reason and its evidence, in bytes.
const maxCloseText = 4000

// CloseAskRefusal is the refusal of a request_close whose reason or
// evidence break the bounds, the gateway's and factoryd's one check; ""
// when they hold.
func CloseAskRefusal(reason, evidence string) string {
	if reason == "" || evidence == "" || len(reason) > maxCloseText || len(evidence) > maxCloseText {
		return fmt.Sprintf("reason and evidence (each 1 to %d bytes) are required", maxCloseText)
	}
	return ""
}

// CutAskRefusal is the refusal of a request_cut whose reason or parts
// break the bounds, the gateway's and factoryd's one check; "" when they
// hold.
func CutAskRefusal(reason string, parts []string) string {
	bad := func(p string) bool {
		return p == "" || len(p) > maxCutPart || strings.ContainsFunc(p, unicode.IsControl)
	}
	if reason == "" || len(reason) > maxCutReason || len(parts) < 2 || len(parts) > maxCutParts || slices.ContainsFunc(parts, bad) {
		return fmt.Sprintf("reason (at most %d bytes) and 2 to %d parts (each one line of at most %d bytes without control characters) are required", maxCutReason, maxCutParts, maxCutPart)
	}
	return ""
}

// EscalateChoiceMissing refuses an escalate call, the agent's or the
// project agent's, whose choices name no recommended one.
const EscalateChoiceMissing = "escalate: choice is missing: name the one of your choices you recommend, by label or number"

// FreeTools are the tools a class lists without caps.
var FreeTools = []string{ToolEscalate, ToolRequestInfo, ToolRequestTool, ToolRequestCut, ToolRequestClose, ToolRevertCard, ToolFileSpec, ToolFileCriteria, ToolFileCards, ToolFileReplan, ToolFileRevert, ToolPutSpec, ToolPutStage, ToolPutCriterion, ToolPutCard, ToolWriteBrief, ToolEditBrief, ToolPlanList, ToolPlanRead, ToolPlanDrop, ToolFileProofs, ToolFileScreening, ToolFileRepro, ToolAnswerFinding, ToolDelegate, ToolCloudPrices, ToolCommission, ToolListResources, ToolRelease, ToolSSHCertificate, ToolRequestStatus, ToolManual, ToolDeploymentHealth, ToolAnalyzeImage, ToolDigest, ToolTaskCosts, ToolCodeStats, ToolCILog, ToolStoreImages}

// ToolPrices are the tool prices no provider API reports.
type ToolPrices struct {
	// Firecrawl prices web_scrape and web_search.
	Firecrawl FirecrawlPrices `yaml:"firecrawl,omitempty" json:"firecrawl"`
	// Replicate prices replicate_predict.
	Replicate ReplicatePrices `yaml:"replicate,omitempty" json:"replicate"`
	// Fal bounds fal_run.
	Fal FalPrices `yaml:"fal,omitempty" json:"fal"`
	// Label prices the label model (Label), which labels requires.
	Label LabelPrices `yaml:"label,omitempty" json:"label"`
	// MaxOutputTokens is each model alias's output limit, the most output
	// tokens a call asks for and is held at (Document.Limited). The tree's
	// check requires one for every alias a class or the chat calls.
	MaxOutputTokens map[string]int `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
}

// Limited is alias's price p with its output limit:
// prices.max_output_tokens, lowered to the largest its deployments
// publish when that is less. An alias without one is refused like an
// unpriced one: no hold may take all the free headroom.
func (d Document) Limited(alias string, p Price) (Price, error) {
	limit, ok := d.Prices.MaxOutputTokens[alias]
	if !ok {
		return Price{}, fmt.Errorf("%s has no output limit: prices.max_output_tokens in policy.yaml names none", alias)
	}
	if p.MaxOutput > 0 {
		limit = min(limit, p.MaxOutput)
	}
	p.MaxOutput = limit
	return p, nil
}

// FirecrawlPrices: a call costs its creditsUsed at EURPerCredit; the
// credit figures are the worst case a call is held at.
type FirecrawlPrices struct {
	// EURPerCredit is what one Firecrawl credit costs.
	EURPerCredit float64 `yaml:"eur_per_credit" json:"eur_per_credit"`
	// ScrapeCredits is the most credits one scrape is held at.
	ScrapeCredits int `yaml:"scrape_credits" json:"scrape_credits"`
	// SearchCredits is the most credits one search is held at.
	SearchCredits int `yaml:"search_credits" json:"search_credits"`
}

// ReplicatePrices: a prediction costs its predict_time at its hardware's
// rate. Replicate's API names no model's hardware, so Models maps each
// usable model (owner/name) to its hardware SKU; any other model is
// refused. A prediction is held at MaxSeconds of its hardware, and
// Replicate cancels it ReplicateCancelMargin seconds before that
// (Cancel-After), so it can never bill more than its hold.
type ReplicatePrices struct {
	// EURPerSecond is the price of a second of predict_time by hardware
	// SKU.
	EURPerSecond map[string]float64 `yaml:"eur_per_second" json:"eur_per_second"`
	// Models maps each usable model (owner/name) to its hardware SKU.
	Models map[string]string `yaml:"models" json:"models"`
	// MaxSeconds is how many seconds of its hardware a prediction is held
	// at, whole seconds, at least 10.
	MaxSeconds float64 `yaml:"max_seconds" json:"max_seconds"`
}

// ReplicateCancelMargin (seconds) covers a cancelled prediction's wind-down;
// ReplicateMinSeconds leaves Replicate's Cancel-After minimum of 5 s.
const (
	ReplicateCancelMargin = 5
	ReplicateMinSeconds   = 10
)

// FalPrices: fal's pricing API prices each endpoint per unit; a call
// priced per megapixel is held at MaxMegapixels.
type FalPrices struct {
	// MaxMegapixels is how many megapixels a call priced per megapixel is
	// held at.
	MaxMegapixels float64 `yaml:"max_megapixels" json:"max_megapixels"`
}

// LabelPrices: a label call costs the input tokens the label model
// billed; its output is free. A call is held at a token a byte of its
// body.
type LabelPrices struct {
	// EURPerMillionInputTokens is what a million input tokens cost.
	EURPerMillionInputTokens float64 `yaml:"eur_per_million_input_tokens" json:"eur_per_million_input_tokens"`
}

// Validate judges d as a whole: schema version 1, a sane budget, and
// every block's own judgement (limits, escalation, waits, chat, risk,
// envelope default and project_default), plus the cross-block rules:
// approvers distinct, hosts well formed, bounds and supervisor detectors
// known, the time zone an IANA zone, the routines policy.yaml's, the
// capability classes named and their tools capped. ParseTree runs it on a tree read from
// the configuration repository, and factoryd's Boot and the gateway
// re-run it on a stored version: one written under an older schema is
// not a valid version for this binary.
func (d Document) Validate() error {
	if d.Version != 1 {
		return fmt.Errorf("policy: version %d, want 1", d.Version)
	}
	b := d.Budget
	if b.TaskDefaultEUR <= 0 || b.TaskMaxEUR <= 0 {
		return errors.New("policy: budget.task_default_eur and task_max_eur must be positive")
	}
	if b.DayEUR < 0 {
		return errors.New("policy: budget.day_eur must not be negative (0 stops all spend)")
	}
	if b.MonthEUR < 0 {
		return errors.New("policy: budget.month_eur must not be negative (0 stops all spend)")
	}
	if b.TaskDefaultEUR > b.TaskMaxEUR {
		return fmt.Errorf("policy: budget.task_default_eur %g exceeds task_max_eur %g", b.TaskDefaultEUR, b.TaskMaxEUR)
	}
	if b.PlanEUR <= 0 || b.PlanEUR > b.TaskMaxEUR {
		return fmt.Errorf("policy: budget.plan_eur %g: want above 0 up to task_max_eur %g", b.PlanEUR, b.TaskMaxEUR)
	}
	if err := d.Tracks.validate(); err != nil {
		return err
	}
	if b.SessionFloorCheapEUR < 0 || b.SessionFloorFrontierEUR < 0 {
		return errors.New("policy: budget.session_floor_cheap_eur and session_floor_frontier_eur must not be negative")
	}
	if floor := max(b.SessionFloorCheapEUR, b.SessionFloorFrontierEUR); floor > b.TaskMaxEUR {
		return fmt.Errorf("policy: a session floor of %g exceeds budget.task_max_eur %g, which no card could fund", floor, b.TaskMaxEUR)
	}
	if b.PremiumMonthEUR < 0 {
		return errors.New("policy: budget.premium_month_eur must not be negative (0: premium has no cap of its own)")
	}
	for alias, n := range d.Prices.MaxOutputTokens {
		if n <= 0 {
			return fmt.Errorf("policy: prices.max_output_tokens of %s must be positive", alias)
		}
	}
	if err := d.Limits.validate(); err != nil {
		return err
	}
	if err := d.Escalation.validate(); err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	if err := d.escalationOf(ProjectConfig{}).checkDraw(); err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	if err := d.Waits.validate(); err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	for name, p := range d.ProviderLimits {
		if p.TZ != "" {
			if _, err := time.LoadLocation(p.TZ); err != nil {
				return fmt.Errorf("policy: provider_limits.%s: tz %q: %v, want an IANA zone such as Asia/Singapore", name, p.TZ, err)
			}
		}
		for i, pat := range p.Patterns {
			if _, err := regexp.Compile(pat); err != nil {
				return fmt.Errorf("policy: provider_limits.%s: patterns[%d]: %v", name, i, err)
			}
		}
	}
	for name, c := range d.Classes {
		if c.Provider != "" {
			if _, ok := d.ProviderLimits[c.Provider]; !ok {
				return fmt.Errorf("policy: classes.%s: provider %q names no provider_limits entry", name, c.Provider)
			}
		}
	}
	if len(d.Classes) == 0 {
		return errors.New("policy: no capability classes")
	}
	if err := d.Chat.validate(); err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	for tool := range d.Chat.tools() {
		if err := d.Prices.validate(tool); err != nil {
			return fmt.Errorf("policy: chat lists %s: %w", tool, err)
		}
	}
	if err := d.Risk.validate(); err != nil {
		return err
	}
	if err := d.EnvelopeDefault.validate("envelope_default"); err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	if d.ProjectDefault != nil {
		if err := d.ProjectDefault.validate(); err != nil {
			return fmt.Errorf("policy: %w", err)
		}
	}
	for i, a := range d.Approvers {
		if a == "" || slices.Contains(d.Approvers[:i], a) {
			return fmt.Errorf("policy: approvers must be distinct, non-empty user names (%q)", a)
		}
	}
	for _, h := range d.LinkHosts {
		if !hostname.MatchString(h) {
			return fmt.Errorf("policy: link_hosts: %q is not a host name such as example.org", h)
		}
	}
	for name, s := range d.Bounds {
		if name != BoundDefault && !slices.Contains(BoundActivities, name) {
			return fmt.Errorf("policy: bounds: unknown activity %q (known: %v and %s)", name, BoundActivities, BoundDefault)
		}
		if s <= 0 {
			return fmt.Errorf("policy: bounds.%s must be a positive number of seconds, is %d", name, s)
		}
	}
	for name, s := range d.Supervisor {
		if _, ok := DefaultDetectors[name]; !ok {
			return fmt.Errorf("policy: supervisor: unknown detector %q (known: %s)", name, strings.Join(slices.Sorted(maps.Keys(DefaultDetectors)), " "))
		}
		if s <= 0 {
			return fmt.Errorf("policy: supervisor.%s must be a positive number of seconds, is %d", name, s)
		}
	}
	if _, err := d.Location(); err != nil {
		return fmt.Errorf("policy: time_zone %q: %v, want an IANA zone such as Europe/Berlin", d.TimeZone, err)
	}
	if err := d.validateLabels(); err != nil {
		return err
	}
	for i, r := range d.Routines {
		if err := r.Validate("policy"); err != nil {
			return err
		}
		if (r.Files != FilesPullRequest || r.Pass != PassTemplate) && (r.Files != FilesReport || r.Pass != PassScan) {
			return fmt.Errorf("policy: routine %q: a routine of policy.yaml is a pass over the projects, files pull-request with pass template or files report with pass scan, and a project's own routine goes in its project file", r.Name)
		}
		for _, t := range r.Schedule {
			if t.Merges != 0 || t.On == OnPushMain {
				return fmt.Errorf("policy: routine %q: %s counts one project's work, a trigger of a project's own routine: a routine of policy.yaml runs on cron or on each configuration version", r.Name, t.Words())
			}
		}
		if slices.ContainsFunc(d.Routines[:i], func(o Routine) bool { return o.Name == r.Name }) {
			return fmt.Errorf("policy: routine %q: given twice", r.Name)
		}
	}
	for name, c := range d.Classes {
		if name == "" || name == ClassChat {
			return fmt.Errorf("policy: a capability class may not be named %q", name)
		}
		if len(c.Models) == 0 {
			return fmt.Errorf("policy: class %s allows no models", name)
		}
		if slices.Contains(c.Models, "") {
			return fmt.Errorf("policy: class %s lists an empty model", name)
		}
		if c.Time != nil {
			if err := c.Time.validate(); err != nil {
				return fmt.Errorf("policy: class %s: %w", name, err)
			}
		}
		if c.VisionModel != "" && !slices.Contains(VisionModels, c.VisionModel) {
			return fmt.Errorf("policy: class %s vision_model %q: want one of %v", name, c.VisionModel, VisionModels)
		}
		if _, ok := c.Tools[ToolAnalyzeImage]; ok && c.VisionModel == "" {
			return fmt.Errorf("policy: class %s lists %s but names no vision_model, which its looks call", name, ToolAnalyzeImage)
		}
		for tool, tc := range c.Tools {
			if slices.Contains(FreeTools, tool) {
				if tc != (ToolCap{}) {
					return fmt.Errorf("policy: class %s tool %s is free: list it as {}, without max_requests or max_eur", name, tool)
				}
				continue
			}
			if !slices.Contains(PaidTools, tool) {
				return fmt.Errorf("policy: class %s lists unknown tool %q (paid: %v, free: %v)", name, tool, PaidTools, FreeTools)
			}
			if tc.MaxRequests <= 0 || tc.MaxEUR <= 0 {
				return fmt.Errorf("policy: class %s tool %q needs a positive max_requests and max_eur", name, tool)
			}
			if err := d.Prices.validate(tool); err != nil {
				return fmt.Errorf("policy: class %s lists %s: %w", name, tool, err)
			}
		}
	}
	return nil
}

// validate is the prices of one paid tool, run from Document.Validate
// for each tool a class lists: Firecrawl's credits, Replicate's models
// and whole seconds, fal's megapixels.
func (p ToolPrices) validate(tool string) error {
	switch tool {
	case ToolWebScrape, ToolWebSearch:
		f := p.Firecrawl
		if f.EURPerCredit <= 0 || f.ScrapeCredits <= 0 || f.SearchCredits <= 0 {
			return errors.New("prices.firecrawl needs a positive eur_per_credit, scrape_credits and search_credits")
		}
	case ToolReplicate:
		r := p.Replicate
		if len(r.Models) == 0 {
			return errors.New("prices.replicate needs at least one model")
		}
		if r.MaxSeconds < ReplicateMinSeconds || r.MaxSeconds != math.Trunc(r.MaxSeconds) {
			return fmt.Errorf("prices.replicate.max_seconds must be whole seconds, at least %d", ReplicateMinSeconds)
		}
		for model, sku := range r.Models {
			if rate := r.EURPerSecond[sku]; rate <= 0 {
				return fmt.Errorf("prices.replicate model %s runs on %q, which has no positive eur_per_second", model, sku)
			}
		}
	case ToolFal:
		if p.Fal.MaxMegapixels <= 0 {
			return errors.New("prices.fal needs a positive max_megapixels")
		}
	}
	return nil
}

// ToolCap is the most generous cap any of classes grants tool; false when
// none lists it.
func (d Document) ToolCap(classes []string, tool string) (ToolCap, bool) {
	var best ToolCap
	found := false
	for _, c := range classes {
		if tc, ok := d.Classes[c].Tools[tool]; ok {
			best.MaxRequests = max(best.MaxRequests, tc.MaxRequests)
			best.MaxEUR = max(best.MaxEUR, tc.MaxEUR)
			found = true
		}
	}
	return best, found
}

// AllowsTool reports whether any of classes lists tool, paid or free.
func (d Document) AllowsTool(classes []string, tool string) bool {
	_, ok := d.ToolCap(classes, tool)
	return ok
}

// Tools are the tools a session of a card of source with classes and tool image
// image may call, sorted: what the gateway lists to the task and the brief
// names.
func (d Document) Tools(classes []string, source, image string) []string {
	var out []string
	for _, tool := range append(slices.Clone(PaidTools), FreeTools...) {
		if d.AllowsTool(classes, tool) && CardToolRefusal(source, image, tool) == "" {
			out = append(out, tool)
		}
	}
	slices.Sort(out)
	return out
}

// AllowsModel reports whether any of classes may call model.
func (d Document) AllowsModel(classes []string, model string) bool {
	for _, c := range classes {
		if cl, ok := d.Classes[c]; ok && slices.Contains(cl.Models, model) {
			return true
		}
	}
	return false
}

// ClassChat is the capability of a project's chat task, which no policy
// class may take: its models are the operator's and the compaction's.
const ClassChat = "chat"

// FactoryModel is the alias factoryd calls for purpose on a task of
// classes: the first of classes that names one; "" when none does. The
// digest's and the naming's are Small, on any task. The project agent's
// (operator) is the chat block's model, a human's own turn's
// (PurposeModels has every turn's); the compaction's is Small, for a chat
// task only; a chat task's look is the chat block's vision model, a
// session's its class's. The text facts' (asked-question, several-asks) and
// the field repair's are Small, on any task, and the architect's Premium.
func (d Document) FactoryModel(classes []string, purpose string) string {
	chat := slices.Contains(classes, ClassChat)
	if purpose == PurposeDigest || purpose == PurposeTitle || purpose == PurposeAskedQuestion || purpose == PurposeSeveralAsks || purpose == PurposeFieldRepair {
		return Small
	}
	if purpose == PurposeArchitect {
		return Premium
	}
	if purpose == PurposeVision && chat {
		return d.ChatOf(ProjectConfig{}).VisionModel
	}
	if purpose == PurposeOperator || purpose == PurposeCompact || purpose == PurposeResearch {
		switch {
		case !chat:
			return ""
		case purpose == PurposeCompact:
			return Small
		case purpose == PurposeResearch:
			return Big
		}
		return d.ChatOf(ProjectConfig{}).Model
	}
	for _, c := range classes {
		cl := d.Classes[c]
		var alias string
		switch purpose {
		case PurposeReview, PurposeTrack, PurposeAnswerScreener, PurposeThinIssue, PurposeIntentCheck:
			alias = cl.ReviewModel
		case PurposeSupervisor, PurposeGateSupervisor, PurposeBrief:
			alias = cl.SupervisorModel
		case PurposeAudit:
			alias = cl.AuditModel
		case PurposeCheckin:
			alias = cmp.Or(cl.CheckinModel, cl.ReviewModel)
		case PurposeVision:
			alias = cl.VisionModel
		}
		if alias != "" {
			return alias
		}
	}
	return ""
}

// BriefClasses are the classes a card's brief is written under: the card's
// own, or every class of the policy, by name, for a human card that holds
// none.
func (d Document) BriefClasses(classes []string) []string {
	if len(classes) > 0 {
		return classes
	}
	return slices.Sorted(maps.Keys(d.Classes))
}

// PurposeModels are the aliases factoryd may call for purpose on a task
// of classes: the chat's turn classes for the chat's operator calls, every
// class's alias of the purpose for the rungs' check-in calls and the brief
// writer's on the chat task,
// FactoryModel's one otherwise, none where it names none; under an
// AnswerPurposes purpose each with its AnswerLadder, sorted, once each.
func (d Document) PurposeModels(classes []string, purpose string) []string {
	if purpose == PurposeOperator && slices.Contains(classes, ClassChat) {
		return d.ChatOf(ProjectConfig{}).Models()
	}
	var aliases []string
	if forCard(classes, purpose) {
		aliases = d.classModels(purpose)
	} else if m := d.FactoryModel(classes, purpose); m != "" {
		aliases = []string{m}
	}
	if !slices.Contains(AnswerPurposes, purpose) {
		return aliases
	}
	var out []string
	for _, a := range aliases {
		out = append(out, AnswerLadder(purpose, a)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// forCard reports whether a call of purpose on a task of classes runs on
// the project's chat task for a card: the rungs' check-in calls and the
// card editor's, on the alias of the card's class.
func forCard(classes []string, purpose string) bool {
	return (purpose == PurposeCheckin || purpose == PurposeBrief) && slices.Contains(classes, ClassChat)
}

// HeldClass is the class a call is held under when its provider names a
// reset, and that provider's entry: for a call forCard, the first of the
// card's classes whose alias of the purpose is the call's model, a class
// the project's chat task holds none of; for any other call, the task's
// own (ProviderLimitOf).
func (d *Document) HeldClass(classes []string, purpose, model string, card []string) (string, *ProviderLimit) {
	if !forCard(classes, purpose) {
		return d.ProviderLimitOf(classes)
	}
	var runs []string
	for _, name := range card {
		if model != "" && d.FactoryModel([]string{name}, purpose) == model {
			runs = append(runs, name)
		}
	}
	return d.ProviderLimitOf(runs)
}

// classModels are the aliases of purpose of every class, sorted, once each:
// the rungs judge and the card editor reads a card's case on the project's
// chat task, whose class holds no such model of its own, with the alias of
// the card's class.
func (d Document) classModels(purpose string) []string {
	var out []string
	for name := range d.Classes {
		if m := d.FactoryModel([]string{name}, purpose); m != "" {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// FactoryModels are the aliases factoryd may call on a task of classes,
// Big beside Premium, sorted, once each.
func (d Document) FactoryModels(classes []string) []string {
	var out []string
	for _, p := range Purposes {
		out = append(out, d.PurposeModels(classes, p)...)
	}
	return withFallback(out)
}

// Models are the aliases any of classes may call, Big beside Premium,
// sorted, once each.
func (d Document) Models(classes []string) []string {
	var out []string
	for _, c := range classes {
		out = append(out, d.Classes[c].Models...)
	}
	return withFallback(out)
}

// SessionModel is the alias a plan or report session of a task of classes
// runs on: the first of classes that names one; "" when none
// does.
func (d Document) SessionModel(classes []string) string {
	for _, c := range classes {
		if m := d.Classes[c].SessionModel; m != "" {
			return m
		}
	}
	return ""
}

// TrackValues are what a card's track gives it beside its budget
// (Budget.TrackEUR): a direct card's line bound and the agent time of each
// planner session.
type TrackValues struct {
	// Direct is the direct track's values.
	Direct DirectTrack `yaml:"direct" json:"direct"`
	// Plan is the plan track's values.
	Plan PlanTrack `yaml:"plan" json:"plan"`
}

// DirectTrack is the direct track's values.
type DirectTrack struct {
	// LineBound is the changed lines, added plus deleted, tests included,
	// lock files left out (LockFile), a direct card plans at most: the
	// track step and the planner size cards by it, and the merge gate
	// records the final diff against it.
	LineBound int `yaml:"line_bound" json:"line_bound"`
}

// LockFiles are the base names of the files package managers write from
// a change's own manifests: their lines measure nothing a review reads.
var LockFiles = []string{"go.sum", "go.work.sum", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "bun.lock", "bun.lockb",
	"Cargo.lock", "poetry.lock", "uv.lock", "Pipfile.lock", "Gemfile.lock", "gradle.lockfile", "packages.lock.json", "composer.lock"}

// LockFile reports whether p is a package manager's lock file, whose
// lines no change's line count holds.
func LockFile(p string) bool { return slices.Contains(LockFiles, path.Base(p)) }

// PlanTrack is the plan track's values.
type PlanTrack struct {
	// SessionTime is the agent time of each planner session.
	SessionTime time.Duration `yaml:"session_time" json:"session_time"`
}

// PlanRunSessions is the most planner sessions one planning run holds,
// and PlanSessionStart the time each takes beside its agent time: its
// pod's start and its end.
const (
	PlanRunSessions  = 4
	PlanSessionStart = 2 * time.Minute
)

func (v TrackValues) validate() error {
	if v.Direct.LineBound <= 0 {
		return errors.New("policy: tracks.direct.line_bound must be positive")
	}
	if v.Plan.SessionTime < time.Minute || v.Plan.SessionTime > MaxAgentTime {
		return fmt.Errorf("policy: tracks.plan.session_time must lie between 1m and %s, is %s", MaxAgentTime, v.Plan.SessionTime)
	}
	return nil
}

// ClampBudget is a new direct card's budget: the default when none (or a
// non-positive one) was requested, never more than the task maximum.
func (b Budget) ClampBudget(requested float64) float64 {
	if requested <= 0 {
		requested = b.TaskDefaultEUR
	}
	return min(requested, b.TaskMaxEUR)
}

// TrackEUR is a card's budget on track when its filer asks for none:
// plan_eur on the plan track, task_default_eur on any other.
func (b Budget) TrackEUR(track string) float64 {
	if track == TrackPlan {
		return b.PlanEUR
	}
	return b.TaskDefaultEUR
}

// CardBudget is a new card's budget: the one asked for, else its track's
// (TrackEUR), at most the project's card maximum and the policy's task
// maximum.
func CardBudget(b Budget, p *ProjectBudget, track string, requested float64) float64 {
	eur := requested
	if eur <= 0 {
		eur = b.TrackEUR(track)
	}
	if p != nil && p.TaskMaxEUR > 0 {
		eur = min(eur, p.TaskMaxEUR)
	}
	return min(eur, b.TaskMaxEUR)
}
