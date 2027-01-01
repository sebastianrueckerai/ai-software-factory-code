package console

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// recommended is the action an analysis recommends, with its arguments.
type recommended struct {
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
	Answer string         `json:"answer,omitempty"`
}

// toolInput holds every tool's arguments; each tool reads its own.
type toolInput struct {
	TaskID string `json:"task_id,omitempty"`
	// Key is a card's key in a plan, which the plan read reads the brief of
	Key string `json:"key,omitempty"`
	// Request is the pending approval request that approve_merge,
	// deny_merge or request_changes decides, as the offer captured it, so
	// a press decides the request the human read and refuses a newer one.
	Request     int64   `json:"request,omitempty"`
	CaseID      int64   `json:"case_id,omitempty"`
	Title       string  `json:"title,omitempty"`
	Body        string  `json:"body,omitempty"`
	Track       string  `json:"track,omitempty"`
	TrackReason string  `json:"track_reason,omitempty"`
	Text        string  `json:"text,omitempty"`
	Topic       string  `json:"topic,omitempty"`
	EUR         float64 `json:"eur,omitempty"`
	// Sessions and Money are give_room's count of sessions' worth and its
	// money, which normalized sets to their defaults when left out.
	Sessions    int      `json:"sessions,omitempty"`
	Money       bool     `json:"money,omitempty"`
	Question    int      `json:"question,omitempty"`
	Holdout     int      `json:"holdout,omitempty"`
	Decision    string   `json:"decision,omitempty"`
	Note        string   `json:"note,omitempty"`
	Minutes     int      `json:"minutes,omitempty"`
	WaitsFor    string   `json:"waits_for,omitempty"`
	Action      string   `json:"action,omitempty"`
	Criterion   string   `json:"criterion,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Revision    int      `json:"revision,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	Accent      string   `json:"accent,omitempty"`
	Login       string   `json:"login,omitempty"`
	N           int      `json:"n,omitempty"`
	Step        int      `json:"step,omitempty"`
	Thread      int64    `json:"thread,omitempty"`
	Ref         string   `json:"ref,omitempty"`
	Path        string   `json:"path,omitempty"`
	Heading     string   `json:"heading,omitempty"`
	SHA         string   `json:"sha,omitempty"`
	WithDiff    bool     `json:"with_diff,omitempty"`
	Remote      string   `json:"remote,omitempty"`
	From        int      `json:"from,omitempty"`
	To          int      `json:"to,omitempty"`
	Query       string   `json:"query,omitempty"`
	Before      int64    `json:"before,omitempty"`
	URL         string   `json:"url,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Rung        string   `json:"rung,omitempty"`
	RungReason  string   `json:"rung_reason,omitempty"`
	CarryPR     int64    `json:"carry_pr,omitempty"`
	RoadmapItem int      `json:"roadmap_item,omitempty"`
	RefileOf    int64    `json:"refile_of,omitempty"`
	Acceptance  []string `json:"acceptance,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
	By          string   `json:"by,omitempty"`
	FromDate    string   `json:"from_date,omitempty"`
	ToDate      string   `json:"to_date,omitempty"`
	State       string   `json:"state,omitempty"`
	Deployment  string   `json:"deployment,omitempty"`
	Namespace   string   `json:"namespace,omitempty"`
	Since       string   `json:"since,omitempty"`
	Until       string   `json:"until,omitempty"`
	ID          int64    `json:"id,omitempty"`
	Verdict     string   `json:"verdict,omitempty"`
	DependsOn   string   `json:"depends_on,omitempty"`
	ReleaseCard string   `json:"release_card,omitempty"`
	Remove      bool     `json:"remove,omitempty"`
	OffMain     bool     `json:"off_main,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	Autonomy    string   `json:"autonomy,omitempty"`
	Content     string   `json:"content,omitempty"`
	QueueCap    int      `json:"queue_cap,omitempty"`
	Command     string   `json:"command,omitempty"` // inspect's shell command
	// Old and New are a document edit's passage and its replacement,
	// BaseSHA256 the hash the document was read with; Find narrows a
	// document read to the lines that hold it, Regex makes Find a pattern,
	// From and To read a line range.
	// Ask and Choices are an escalation's question and answers, and the
	// ask tool's question too; Why and Info the question format's why and
	// what-would-change-your-mind, Recommendation its suggested answer,
	// all the writer's own.
	Outcome        string   `json:"outcome,omitempty"`
	Ask            string   `json:"ask,omitempty"`
	Why            string   `json:"why,omitempty"`
	Info           string   `json:"info,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
	Choices        []string `json:"choices,omitempty"`
	// Act is an escalation's act: the exact command or press a human does
	// outside the factory.
	Act string `json:"act,omitempty"`
	// Refutations are an answer's word on a case that open review findings
	// of its card are wrong, each with its evidence, which Act reads
	Refutations []answers.Refutation `json:"refutations,omitempty"`
	// Confirm runs the project agent's answer of an action that cannot be
	// undone (cases.Action.Final), which the answer tool without it holds
	Confirm bool `json:"confirm,omitempty"`
	// Choice is the ask's bound choice, Args the bound tool call's
	// arguments, as the ask tool binds them; for escalate, the choice it
	// would pick; for answer, the value of the choice a human card's
	// question takes.
	Choice string          `json:"choice,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	// Tool, Need and Image are request_image's ask: the tool, what for
	// and the image it goes into; Image is new_card's image too, and
	// Tool the ask's bound tool.
	Tool  string `json:"tool,omitempty"`
	Need  string `json:"need,omitempty"`
	Image string `json:"image,omitempty"`
	// Found is the analysis attach_analysis records inside an
	// ask, or hand_up with the case it hands up.
	Found string `json:"found,omitempty"`
	// Recommended is hand_up's typed recommendation: the action
	// rung 2 asks the human to take, with its arguments.
	Recommended *recommended `json:"recommended,omitempty"`
	Old         string       `json:"old,omitempty"`
	New         string       `json:"new,omitempty"`
	BaseSHA256  string       `json:"base_sha256,omitempty"`
	Find        string       `json:"find,omitempty"`
	Regex       bool         `json:"regex,omitempty"`
	// Answers are every open question of a plan revision, answered at
	// once by the answer tool.
	Answers []PlanAnswerInput `json:"answers,omitempty"`
	// Name names a routine; the routine tools' other arguments are its
	// keys, BriefText its brief's text and SkipUndo a Skip once's undo.
	Name      string           `json:"name,omitempty"`
	Schedule  []policy.Trigger `json:"schedule,omitempty"`
	Files     json.RawMessage  `json:"files,omitempty"` // the answer's list of paths, a routine's one word
	BriefText string           `json:"brief_text,omitempty"`
	WhileOpen string           `json:"while_open,omitempty"`
	Missed    string           `json:"missed,omitempty"`
	Tell      string           `json:"tell,omitempty"`
	SkipUndo  bool             `json:"undo,omitempty"`
	// The view tools' arguments (282), one per control of the screen
	// board_view works; Find is the find's words, a call that names it
	// with empty text clearing them.
	Queued       string `json:"queued,omitempty"`
	QueuedOnly   string `json:"queued_only,omitempty"`
	Progress     string `json:"progress,omitempty"`
	ProgressOnly string `json:"progress_only,omitempty"`
	Done         string `json:"done,omitempty"`
	DoneOnly     string `json:"done_only,omitempty"`
	Routines     string `json:"routines,omitempty"`
	Within       int    `json:"within,omitempty"`
	Unit         string `json:"unit,omitempty"`
	Card         string `json:"card,omitempty"`
	Tab          string `json:"tab,omitempty"`
	Theme        string `json:"theme,omitempty"`
	// Pattern is the grep read's regular expression.
	Pattern string `json:"pattern,omitempty"`
	// Detail, Symbol and Depth are the outline and uses reads' arguments.
	Detail detailArg `json:"detail,omitempty"`
	Symbol string    `json:"symbol,omitempty"`
	Depth  int       `json:"depth,omitempty"`
	// undo marks an undo's run, which only chatUndo sets: unexported, no
	// arguments carry it
	undo bool

	// Shown is a give_room proposal's guard, the room the card left when
	// its line was read, by cases.RoomGuard's names, which Act weighs at
	// Do it.
	Shown map[string]string `json:"shown,omitempty"`
	// Seen is the state a write's offer judged (pinSeen), which its run
	// compares.
	Seen string `json:"seen,omitempty"`
}

// PlanAnswerInput is one answer of the answer tool's answers list: the
// question's number on the plan card, the number of the offered answer it
// takes or the agent's own words as its text, and the decision when the
// question is the plan's confirmation.
type PlanAnswerInput struct {
	Question int    `json:"question"`
	Choice   int    `json:"choice,omitempty"`
	Text     string `json:"text"`
	Decision string `json:"decision,omitempty"`
}

// setNote is a set tool's result on issue: field is set, or on an undo
// back to v.
func (in toolInput) setNote(field string, issue int64, v string) string {
	if in.undo {
		return fmt.Sprintf("The %s of #%d is back to %q.", field, issue, v)
	}
	return fmt.Sprintf("The %s of #%d is set.", field, issue)
}

// inverse is an applied action's undo: the tool of tools, internal ones
// included, that undoes it, with its arguments.
type inverse struct {
	tool string
	args toolInput
}

// chatTool is one of the project agent's tools: a read, or a console
// action (write) it runs through the action's own function, as the agent
// at its call and as the human at their press.
// Its about is one short sentence, what it reads or does; the manual's
// factory topic carries the depth.
type chatTool struct {
	name, title, about string
	params             map[string]any // the arguments' JSON Schema properties
	required           []string
	write              bool
	// moves the human's view or the thread's wakes and writes no factory
	// row: no write's check or confirm, and no read either
	moves    bool
	priced   bool // one model call over the conversation's own attachment: its result stays in replay, re-running re-spends
	internal bool // an undo's inverse only: the agent is not offered it
	// memberOnly is a write the human alone decides: the turn proposes
	// it whatever the chat's confirm list says — even at full auto, even
	// when a custom list leaves it out — and only their Do it runs it.
	// The pool's money, a hold and a plan's promises are never an agent's
	// decision.
	memberOnly bool
	// check is a write's one check of the factory's state and the call
	// (checkWrite): the offer runs it, a proposal's and an ask's bound
	// choice's, and every run runs it again. Each refusal names the state
	// and the fitting action. At the offer it may hold the state it judged
	// in in (pinSeen), which a later run compares.
	check func(t *turn, in *toolInput) error
	run   func(t *turn, in toolInput) (string, *inverse, error)
}

// detailArg is outline's detail, a word, and code_stats' detail, a boolean:
// the second reads as "true" or "false".
type detailArg string

func (d *detailArg) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*d = detailArg(s)
		return nil
	}
	var v bool
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*d = detailArg(strconv.FormatBool(v))
	return nil
}

// def is the tool's schema, its sentence marked (needs OK) when the
// chat's confirm names it.
func (tool chatTool) def(confirm bool) factoryd.OperatorTool {
	props := tool.params
	if props == nil {
		props = map[string]any{} // nil would marshal to null, which is no schema object
	}
	params := map[string]any{"type": "object", "properties": props}
	if len(tool.required) > 0 {
		params["required"] = tool.required
	}
	about := tool.about
	if confirm {
		about = strings.TrimSuffix(about, ".") + " (needs OK)."
	}
	return factoryd.OperatorTool{Name: tool.name, Description: about, Parameters: params}
}

func str(about string) map[string]any { return map[string]any{"type": "string", "description": about} }

func stepParam(about string) map[string]any {
	return map[string]any{"type": "integer", "description": about, "minimum": 1}
}

func enum(about string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": about, "enum": values}
}

// fallback is parameter p with its default v, which a call that leaves p
// out or empty takes.
func fallback(v any, p map[string]any) map[string]any {
	p["default"] = v
	return p
}

var (
	taskParam   = str("card's task id, issue number or console link")
	routineName = str("routine name: lowercase letters, digits and dashes")
	nParam      = fallback(20, map[string]any{"type": "integer", "description": "how many", "minimum": 1, "maximum": 100})
	textParam   = str("the text")
	sessionN    = stepParam("session number")
	docPath     = str("file path in the document repository")
	docWrite    = str("file path under docs/")
)

// chatTools are the tools the agent is offered, in policy.ChatTools'
// order: request_image where factoryd files tool cards, github_export
// where it keeps exports,
// github_sync where it syncs them, the routine tools where it runs
// routines.
func (c *Console) chatTools() []chatTool {
	return slices.DeleteFunc(slices.Clone(tools), func(t chatTool) bool {
		return t.internal || t.name == "request_image" && c.cfg.RequestImage == nil ||
			t.name == "github_export" && c.cfg.Mirrors == nil ||
			t.name == "github_sync" && c.cfg.GitHubSync == nil || strings.HasPrefix(t.name, "web_") && c.cfg.Web == nil ||
			strings.HasPrefix(t.name, "routine") && c.cfg.Routines == nil
	})
}

// agentTools are the chat's tools a project without agents has no use
// for: its sandbox images, which it has none of, its level, which its
// project file sets, and a new card, which a human files there as an issue.
var agentTools = []string{"project_images", "request_image", "set_autonomy", "new_card"}

// docTools are the tools of the project's document repository.
var docTools = []string{"read_doc", "write_doc", "show_doc"}

func (c *Console) chatTool(name string) (chatTool, bool) {
	i := slices.IndexFunc(c.chatTools(), func(t chatTool) bool { return t.name == name })
	if i < 0 {
		return chatTool{}, false
	}
	return c.chatTools()[i], true
}

// isRead is true for the name of a read tool: its result is the project
// as it was at the call.
func isRead(name string) bool {
	i := slices.IndexFunc(tools, func(t chatTool) bool { return t.name == name })
	return i >= 0 && tools[i].reads()
}

// reads says the tool reads the factory and changes nothing.
func (tool chatTool) reads() bool { return !tool.write && !tool.moves }

// isPriced is true for the name of a tool whose every call spends a
// model look over the conversation's own attachment: its answer never
// goes stale, and running it again re-spends.
func isPriced(name string) bool {
	i := slices.IndexFunc(tools, func(t chatTool) bool { return t.name == name })
	return i >= 0 && tools[i].priced
}

// card is the tool's card, refused unless it is the chat project's.
func (t *turn) card(in toolInput) (kernel.Task, error) {
	if strings.TrimSpace(in.TaskID) == "" {
		return kernel.Task{}, refuseAgent(http.StatusBadRequest, "`task_id` is empty: name the card by its task id, issue number or console link.")
	}
	return t.c.cardIn(t.r.Context(), t.a, in.TaskID)
}

// normalized is a call's arguments as the tools read them: a number given
// for a text parameter, an issue number say, as its text, and each
// parameter with a default that the call leaves out or empty set to it.
func (tool chatTool) normalized(args string) string {
	var m map[string]any
	if json.Unmarshal([]byte(cmp.Or(args, "{}")), &m) != nil || m == nil {
		return args
	}
	changed := false
	for k, p := range tool.params {
		p, _ := p.(map[string]any)
		v, set := m[k]
		if n, ok := v.(float64); ok && p["type"] == "string" {
			m[k], changed = strconv.FormatFloat(n, 'f', -1, 64), true
		}
		if d, ok := p["default"]; ok && (!set || v == nil || v == "") {
			m[k], changed = d, true
		}
	}
	if !changed {
		return args
	}
	b, err := json.Marshal(m)
	if err != nil {
		return args
	}
	return string(b)
}

// byTaskID names in's cards by their task ids, those a typed action's
// args and recommended args name too: a card named by a console link or
// its <project>/<number> is the card it names, and one named by its issue
// number, "#5" or 5, is the chat project's card of that issue.
func (t *turn) byTaskID(in *toolInput) error {
	for _, id := range []*string{&in.TaskID, &in.DependsOn, &in.Card, &in.ReleaseCard} {
		if err := t.cardID(id); err != nil {
			return err
		}
	}
	if r := in.Recommended; r != nil {
		own := *r
		own.Args = maps.Clone(r.Args)
		if _, err := t.argCards(own.Args); err != nil {
			return err
		}
		in.Recommended = &own
	}
	var args map[string]any
	if json.Unmarshal(in.Args, &args) == nil {
		changed, err := t.argCards(args)
		if err != nil {
			return err
		}
		if changed {
			in.Args, _ = json.Marshal(args)
		}
	}
	return nil
}

// argCards names the cards of a typed action's args, its task_id and
// depends_on, by their task ids, and says whether one changed.
func (t *turn) argCards(args map[string]any) (bool, error) {
	changed := false
	for _, key := range []string{"task_id", "depends_on"} {
		var id string
		switch v := args[key].(type) {
		case string:
			id = v
		case float64:
			id = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			continue
		}
		if err := t.cardID(&id); err != nil {
			return false, err
		}
		if id != args[key] {
			args[key], changed = id, true
		}
	}
	return changed, nil
}

// cardID names card id by its task id as byTaskID does.
func (t *turn) cardID(id *string) error {
	*id = linkedCard(*id)
	if strings.Contains(*id, "/") {
		k, err := t.c.cardIn(t.r.Context(), t.a, *id)
		if err == nil {
			*id = k.ID
		}
		return err
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(*id, "#"), 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	k, ok, err := t.c.cfg.Tasks.TaskByIssue(t.r.Context(), t.p.Repository, n)
	switch {
	case err != nil:
		log.Printf("console: card #%d of %s: %v", n, t.p.Name, err)
		return refuse(http.StatusInternalServerError, "cannot read the task")
	case !ok:
		if why, err := t.c.cfg.Tasks.IntakeRefusals(t.r.Context(), t.p.Repository, n); err == nil && len(why) > 0 {
			return refuse(http.StatusConflict, fmt.Sprintf("Issue #%d has no card. %s", n, why[len(why)-1].Reason))
		}
		return refuse(http.StatusNotFound, fmt.Sprintf("Project %s has no card #%d: find the card you mean by the words of its title.", t.p.Name, n))
	}
	*id = k.ID
	return nil
}

// linkedCard is the card console link s names, the card=<id> of its
// fragment without the drawer's :<section>: "https://…/#card=t-1:receipt"
// and "#card=t-1" name t-1, "#card=code/7" names code/7. Any other s is
// itself. The host decides nothing: cardIn keeps a card of another
// project out.
func linkedCard(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return s
	}
	id, ok := strings.CutPrefix(u.Fragment, "card=")
	if id, _, _ = strings.Cut(id, ":"); !ok || id == "" {
		return s
	}
	return id
}

// refuseTrack refuses a new_card without a track or the one line why
// the card takes it.
func refuseTrack(in toolInput) error {
	switch {
	case trackLabels[in.Track] == "":
		return refuse(http.StatusBadRequest, "track: direct builds at once, plan plans first, human is a person's card.")
	case strings.TrimSpace(in.TrackReason) == "":
		return refuse(http.StatusBadRequest, "Pass `track_reason`: one line on why the card runs on track "+in.Track+".")
	}
	return nil
}

// retry is how a chat tool's refused call is kept, so the next call sends
// the corrected short fields alone and not the long text again (keptCall).
type retry struct {
	// key are the arguments a retry names as its kept call did: the card
	// or the case it is about
	key []string
	// long are the arguments, args.<name> for one in args, whose absence
	// marks a call as a retry
	long []string
	// action is the action a call names to take part, "" for any
	action string
	// kept ends a refusal by the tool's own checks (keptRefusal); none
	// refuses a retry of no whole call, and without it a retry with nothing
	// kept runs as sent
	kept, none string
}

// retries are the tools whose refused calls are kept.
var retries = map[string]retry{
	"new_card": {long: []string{"title", "body"},
		kept: "The card is kept. A call without `title` and `body` retries it with the fields you send laid over it.",
		none: "No refused card is kept in this thread. Send the whole card with its `title`, `why`, `summary`, `body`, `acceptance`, `track` and `track_reason`."},
	"edit": {key: []string{"task_id"}, long: []string{"title", "body"},
		kept: "The edit is kept. A call with the same `task_id` and without `title` and `body` retries it with the fields you send laid over it."},
	"answer": {key: []string{"task_id", "case_id", "action"}, long: []string{"args.title", "args.body"}, action: cases.ActFileCard,
		kept: "The answer is kept. A call with the same `task_id`, `case_id` and `action` and without `title` and `body` in `args` retries it with the fields you send laid over it.",
		none: "No refused `file_card` answer is kept for this case. Send the whole answer with `args` holding `title`, `why`, `summary` and `body`."},
	"escalate": {long: []string{"ask"},
		kept: "The ask is kept. A call without `ask` retries it with the fields you send laid over it.",
		none: "No refused ask is kept in this thread. Send the whole ask with its `ask`, `why`, `info`, `recommendation` and `choices`."},
	"routine_write": {key: []string{"name"}, long: []string{"brief_text"},
		kept: "The routine is kept. A call with the same `name` and without `brief_text` retries it with the fields you send laid over it."},
}

// keptRefusal is err, the refusal of tool name's call in by the tool's
// own checks, ending with the sentence that says how a retry lays its
// fields over the call (retry). A failure (5xx or no refusal), a refusal
// of state (stateRefusal) and an answer of another action name no retry;
// admitTool's refusals never reach it.
func keptRefusal(name string, in toolInput, err error) error {
	r, ok := retries[name]
	var no *refusal
	if !ok || r.action != "" && in.Action != r.action || !errors.As(err, &no) || no.status >= http.StatusInternalServerError || errors.As(err, new(stateRefusal)) {
		return err
	}
	return refuseAgent(no.status, strings.TrimSuffix(no.msg, ".")+". "+r.kept)
}

// keptCall is in, tool's call with args, as it runs: a call that sends
// none of the tool's long arguments retries the refused calls of its key
// back to the last call that ran or the last whole one, each field it
// sends laid over theirs, and a call with one is whole and inherits
// nothing. A retry of no whole call is refused where the tool has a none,
// and a retry with nothing kept runs as sent where it has none.
func (t *turn) keptCall(tool chatTool, args string, in toolInput) (toolInput, error) {
	r, ok := retries[tool.name]
	whole := func(m map[string]any) bool {
		return slices.ContainsFunc(r.long, func(path string) bool { return !blank(argAt(m, path)) })
	}
	chain := []map[string]any{fields(args)}
	if !ok || r.action != "" && chain[0]["action"] != r.action || whole(chain[0]) {
		return in, nil
	}
	rows, err := t.c.cfg.Chat.ChatMessages(t.r.Context(), t.p.Repository, t.owner, t.conv, chatContextMax)
	if err != nil {
		return in, err
	}
	key := t.retryKey(r, chain[0])
	based := false
look:
	for _, row := range slices.Backward(append(rows, messenger.ChatMessage{ToolCalls: t.calls})) {
		for _, c := range slices.Backward(row.ToolCalls) {
			m := fields(tool.normalized(c.Arguments))
			switch {
			case c.Name != tool.name || t.retryKey(r, m) != key:
				continue
			case !strings.HasPrefix(c.Result, "Refused: "):
				break look
			}
			if chain, based = append(chain, m), whole(m); based {
				break look
			}
		}
	}
	switch {
	case r.none != "" && !based:
		return in, refuseAgent(http.StatusBadRequest, r.none)
	case len(chain) == 1:
		return in, nil
	}
	merged := map[string]any{}
	for _, m := range slices.Backward(chain) {
		lay(merged, m)
	}
	b, err := json.Marshal(merged)
	var out toolInput
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	return out, err
}

// retryKey is the key r names in call m, its card as its task id.
func (t *turn) retryKey(r retry, m map[string]any) string {
	var key []string
	for _, k := range r.key {
		v := ""
		if !blank(m[k]) {
			v = fmt.Sprint(m[k])
		}
		if k == "task_id" {
			_ = t.cardID(&v) // a card that does not resolve keeps its words
		}
		key = append(key, v)
	}
	return strings.Join(key, "\x00")
}

// fields are a call's arguments, none for args that do not decode.
func fields(args string) map[string]any {
	var m map[string]any
	json.Unmarshal([]byte(cmp.Or(args, "{}")), &m) // #nosec G104 -- args that do not decode send nothing
	return m
}

// argAt is m's argument at path, args.title the title in args.
func argAt(m map[string]any, path string) any {
	head, rest, nested := strings.Cut(path, ".")
	if sub, ok := m[head].(map[string]any); nested && ok {
		return argAt(sub, rest)
	} else if nested {
		return nil
	}
	return m[head]
}

// lay lays src's arguments that send something over dst's, into the
// objects they nest in.
func lay(dst, src map[string]any) {
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			d, _ := dst[k].(map[string]any)
			if d == nil {
				d = map[string]any{}
				dst[k] = d
			}
			lay(d, sub)
		} else if !blank(v) {
			dst[k] = v
		}
	}
}

// blank says v, an argument as it decodes, sends nothing: null, blank
// text, an empty list or zero.
func blank(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	case float64:
		return v == 0
	}
	return false
}

// refuseCard is new_card's judgement of the card with in's title and
// body, at the proposal and at the run: the filing flags. Its links pass the filing door (cardBrief).
func (t *turn) refuseCard(in toolInput, body string) error {
	if flags := filingFlags(in.Title, body); len(flags) > 0 {
		return refuse(http.StatusBadRequest, flaggedCard(flags))
	}
	return nil
}

// cardBody is the issue body new_card files from in, before its
// attachments: the body and the acceptance items.
func cardBody(in toolInput) string {
	body := in.Body
	if len(in.Acceptance) > 0 {
		body += "\n\nAcceptance:"
		for _, a := range in.Acceptance {
			body += "\n- " + a
		}
	}
	return body
}

// describe is one line saying what a proposal of tool with in would do,
// after the tool's check passed at its offer (checkWrite), which keeps
// on in what the run compares: an approve_merge's with its warning, an
// answer's Merge it of a human card with the pull request's head.
func (t *turn) describe(tool chatTool, in *toolInput) (string, error) {
	in.Seen = "" // an offer judges the state of now
	if err := t.checkWrite(tool, in, true); err != nil {
		return "", err
	}
	switch tool.name {
	case "routine_write", "routine_delete":
		return t.describeRoutine(tool, *in)
	case "set_pool":
		return sanitize.Inbound(t.poolDesc(tool.title)), nil
	}
	parts := []string{tool.title}
	var k kernel.Task
	if in.TaskID != "" {
		var err error
		if k, err = t.card(*in); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("#%d %s %q", k.IssueNumber, k.ID, brief.CardTitle(k)))
	}
	if in.DependsOn != "" {
		d, err := t.card(toolInput{TaskID: in.DependsOn})
		if err != nil {
			return "", err
		}
		edge := "depends on"
		if in.Remove {
			edge = "no longer depends on"
		}
		parts = append(parts, fmt.Sprintf("%s #%d %s %q", edge, d.IssueNumber, d.ID, brief.CardTitle(d)))
	}
	if in.EUR > 0 {
		parts = append(parts, fmt.Sprintf("%s EUR", textutil.EUR(in.EUR)))
	}
	if tool.name == "give_room" {
		f, err := t.c.cfg.RoomFacts(t.r.Context(), k)
		if err != nil {
			log.Printf("console: the room facts of %s: %v", k.ID, err)
			return "", refuse(http.StatusServiceUnavailable, "The card's room could not be read, so nothing runs. Try again.")
		}
		parts = append(parts, cases.RoomFor(f, in.Sessions, in.Money).Summary(f))
	}
	if in.CaseID > 0 {
		parts = append(parts, fmt.Sprintf("case %d", in.CaseID))
	}
	for _, f := range []struct{ key, v string }{{"name", in.Name}, {"tool", in.Tool}, {"need", in.Need}, {"title", in.Title}, {"why", in.Why}, {"body", in.Body}, {"track", in.Track}, {"track_reason", in.TrackReason},
		{"image", in.Image}, {"action", in.Action},
		{"summary", in.Summary}, {"accent", in.Accent}, {"text", in.Text}, {"note", in.Note}, {"remote", in.Remote}, {"login", in.Login}, {"mode", in.Mode},
		{"verdict", in.Verdict}, {"autonomy", in.Autonomy}, {"path", in.Path}, {"old", in.Old}, {"new", in.New}, {"content", in.Content},
		{"release_card", in.ReleaseCard}, {"reason", in.Reason}} {
		switch {
		case f.v == "":
		case tool.name == "answer_criteria":
			// the press decides a plan's promises on these words as the human's
			parts = append(parts, f.key+" "+f.v)
		default:
			parts = append(parts, f.key+" "+textutil.Truncate(f.v, 120))
		}
	}
	if in.OffMain {
		parts = append(parts, "off_main")
	}
	if in.CarryPR > 0 {
		parts = append(parts, fmt.Sprintf("carries #%d", in.CarryPR))
	}
	if len(in.Attachments) > 0 {
		parts = append(parts, "attachments "+strings.Join(in.Attachments, ", "))
	}
	if len(in.Acceptance) > 0 {
		items := make([]string, len(in.Acceptance))
		for i, a := range in.Acceptance {
			items[i] = textutil.Truncate(a, 120)
		}
		parts = append(parts, "acceptance "+strings.Join(items, "; "))
	}
	if tool.name == "routine_skip" && in.SkipUndo {
		parts = append(parts, "undo the pending skip")
	}
	if tool.name == "set_autonomy" {
		if in.QueueCap > 0 {
			parts = append(parts, fmt.Sprintf("queue cap %d", in.QueueCap))
		} else {
			v, _ := t.c.inForce(t.r.Context())
			parts = append(parts, fmt.Sprintf("queue cap %d stays", v.Tree.QueueCapOf(t.p.Repository)))
		}
	}
	if tool.name == "tell_card" {
		branch, k, _, err := t.tellRoute(*in)
		if err != nil {
			return "", err
		}
		return sanitize.Inbound(toldLine(strings.Join(parts, ", "), branch, k)), nil
	}
	if in.Revision > 0 {
		parts = append(parts, fmt.Sprintf("revision %d", in.Revision))
	}
	if tool.name == "answer" {
		if in.Choice != "" {
			parts = append(parts, "choice "+in.Choice)
		}
		bt, _, err := t.c.cfg.Tasks.BoardTask(t.r.Context(), in.TaskID)
		if err != nil {
			return "", err
		}
		if len(bt.Choices) > 0 {
			parts = append(parts, "choices "+numbered(bt.Choices))
		}
		if in.Question > 0 && in.Revision > 0 {
			qs, err := t.c.cfg.Tasks.PlanQuestions(t.r.Context(), k.ID, in.Revision)
			if err != nil {
				return "", err
			}
			if in.Question <= len(qs) {
				parts = append(parts, "question "+factoryd.QuestionLine(in.Question, qs[in.Question-1]))
			}
		}
		if in.Holdout > 0 {
			parts = append(parts, fmt.Sprintf("extra promise %d", in.Holdout))
		}
		if in.Decision != "" {
			parts = append(parts, "decision "+in.Decision)
		}
		var args struct {
			Head string `json:"head"`
		}
		if json.Unmarshal(in.Args, &args) == nil && args.Head != "" {
			parts = append(parts, fmt.Sprintf("merges %s of pull request #%d", textutil.ShortSHA(args.Head), k.PRNumber))
		}
		if len(in.Answers) > 0 {
			lines := make([]string, 0, len(in.Answers))
			for _, ans := range in.Answers {
				w := strings.Join(strings.Fields(ans.Text), " ")
				if ans.Choice != 0 {
					w = strings.TrimSpace(fmt.Sprintf("choice %d %s", ans.Choice, w))
				}
				if ans.Decision != "" {
					w = ans.Decision + ": " + w
				}
				lines = append(lines, fmt.Sprintf("question %d: %s", ans.Question, textutil.Truncate(w, 120)))
			}
			parts = append(parts, strings.Join(lines, ", "))
		}
	}
	desc := strings.Join(parts, ", ")
	if tool.name == "approve_merge" {
		steps, err := t.c.readTimeline(t.r.Context(), k.ID)
		if err != nil {
			return "", err
		}
		desc += mergeWarning(steps)
	}
	if tool.name == "promote_resource" || tool.name == "release_resource" {
		res, _, err := t.c.cfg.Resources.Commission(t.r.Context(), in.ID)
		if err != nil {
			return "", refuse(http.StatusInternalServerError, "cannot read the resource registry")
		}
		desc += ", " + res.Kind + " " + strconv.FormatInt(res.ID, 10) + " of " + res.Repo
	}
	if at := pressChecks[tool.name]; at != "" {
		desc = strings.TrimSuffix(desc, ".") + ". " + at + "."
	}
	return sanitize.Inbound(desc), nil
}

// mergeShown bounds the review findings a merge's warning names.
const mergeShown = 5

// mergeWarning is the warning a merge proposal ends with, after a card's
// timeline steps: the newest review's findings, each on one line, and the
// checks of the newest run neither green nor skipped, or the run's state
// when it is not green and names no such check; "" for none.
func mergeWarning(steps []map[string]any) string {
	var w strings.Builder
	if m := newest(steps, "model_review"); m != nil {
		findings, _ := m["findings"].([]any)
		var shown []string
		for i, f := range findings {
			if i == mergeShown {
				shown = append(shown, fmt.Sprintf("and %d more", len(findings)-i))
				break
			}
			shown = append(shown, textutil.Truncate(strings.Join(strings.Fields(fmt.Sprint(f)), " "), 200))
		}
		if len(shown) > 0 {
			fmt.Fprintf(&w, " The review has %s: %s.", textutil.Plural(len(findings), "open finding", "open findings"), strings.Join(shown, "; "))
		}
	}
	if m := newest(steps, "checks"); m != nil {
		failing := redJobs(m)
		state, _ := m["state"].(string)
		switch {
		case len(failing) > 0:
			w.WriteString(" Failing checks: " + strings.Join(failing, ", ") + ".")
		case state != "" && state != "success":
			w.WriteString(" Checks: " + state + ".")
		}
	}
	if w.Len() == 0 {
		return ""
	}
	return ". Warning:" + w.String()
}

// exportToken is the project's export with the login and token the
// projects page's form stored, which the chat's export pushes with:
// refused where the console refuses the export and without a token,
// naming the form.
func (t *turn) exportToken() (factoryd.Mirror, error) {
	if err := t.c.exportable(t.r.Context(), t.a, t.p); err != nil {
		return factoryd.Mirror{}, err
	}
	m, ok, err := t.c.cfg.Mirrors.MirrorToken(t.r.Context(), t.p.Name, factoryd.MirrorExport)
	switch {
	case err != nil:
		log.Printf("console: the export of %s: %v", t.p.Name, err)
		return m, refuse(http.StatusInternalServerError, "cannot read the project's export")
	case !ok || m.Token == "":
		return m, refuse(http.StatusConflict, t.p.Name+" has no GitHub token for an export. "+t.c.exportForm(t.p.Name))
	}
	return m, nil
}

// numbered is a question's choices on one line, each with its number, so
// the human may answer "the second".
func numbered(choices []string) string {
	parts := make([]string, len(choices))
	for i, c := range choices {
		parts[i] = fmt.Sprintf("%d. %s", i+1, c)
	}
	return strings.Join(parts, "; ")
}

// planQuestions are the questions of plan card t's newest revision; none
// for a card that is no plan.
func (c *Console) planQuestions(ctx context.Context, t kernel.Task) ([]plans.PlanQuestion, error) {
	if t.Track != policy.TrackPlan {
		return nil, nil
	}
	rev, ok, err := c.cfg.Tasks.PlanRevision(ctx, t.ID, 0)
	if err != nil || !ok {
		return nil, err
	}
	return c.cfg.Tasks.PlanQuestions(ctx, t.ID, rev.Revision)
}

// answer answers the question card in waits on: a plan's open questions by
// their revision and numbers, all of them in one call when in names a list
// of answers, which a newer revision refuses; any other question with the
// typed action and the money in names (doAnswerAs), or with in's text
// alone. A file_card's brief passes the filing door on the turn's try.
func (t *turn) answer(in toolInput) (string, error) {
	if in.Action != cases.ActFileCard {
		return t.answerIn(t.r.Context(), in)
	}
	say, err := t.answerIn(brief.WithTry(t.r.Context(), t.briefTry(cases.ActFileCard)), in)
	t.briefDone(cases.ActFileCard, err)
	return say, err
}

func (t *turn) answerIn(ctx context.Context, in toolInput) (string, error) {
	a := t.a
	if in.Choice != "" {
		return t.answerChoice(ctx, in)
	}
	// the one door whose action field names its act: its final act waits
	// for a confirm of the call Act held
	key := heldKey{in.TaskID, in.CaseID, in.Action, canonicalArgs(in.Args)}
	var held bool
	a.hold, a.held = !in.Confirm || !t.held[key], &held
	defer func() {
		if held {
			if t.held == nil {
				t.held = map[heldKey]bool{}
			}
			t.held[key] = true
		}
	}()
	if in.CaseID != 0 {
		a.refutations = in.Refutations
		return t.c.doAnswerCase(ctx, a, in.TaskID, in.CaseID, in.Text, in.Action, in.Args)
	}
	if len(in.Refutations) > 0 {
		return "", refuseAgent(http.StatusBadRequest, "`refutations` ride an answer on a case: give its `case_id`.")
	}
	k, err := t.card(in)
	if err != nil {
		return "", err
	}
	if in.Holdout != 0 {
		return t.decideHoldout(ctx, k, in)
	}
	qs, err := t.c.planQuestions(ctx, k)
	if err != nil {
		return "", err
	}
	open := slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return !q.Answered() })
	switch {
	case len(in.Answers) > 0 && !open:
		return "", wrongState(k, t.c.capFactsOf(ctx, k), "an open plan question")
	case len(in.Answers) > 0 || open:
		a := t.planActor()
		if in.Revision == 0 {
			return "", refuse(http.StatusBadRequest, "A plan's question is answered with its revision (revision), from the plan tool.")
		}
		if err := t.planOnRungs(k, in); err != nil {
			return "", err
		}
		if len(in.Answers) > 0 {
			return t.c.doAnswerPlanQuestions(ctx, a, in.TaskID, in.Revision, in.Answers)
		}
		if in.Question == 0 && (in.Decision == plans.DecisionConfirm || in.Decision == factoryd.DecisionRevise) {
			// a decision that names no question decides the confirmation
			in.Question = confirmationOf(qs)
		}
		return t.c.doAnswerPlanQuestion(ctx, a, in.TaskID, in.Revision, in.Question, in.Decision, in.Text)
	case in.Question > 0 || in.Decision != "":
		return "", wrongState(k, t.c.capFactsOf(ctx, k), "an open plan question")
	case in.Action != "" || len(in.Args) > 0:
		return t.c.doAnswerAs(ctx, a, in.TaskID, in.Text, in.Action, in.Args)
	}
	return t.c.doAnswer(ctx, t.a, in.TaskID, in.Text)
}

// answerFiles describes the answer tool's files.
const answerFiles = "With a choice `go`: the files to change, each as its path from the root of the repository."

// answerFilesParam is the answer tool's files.
func answerFilesParam() map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": answerFiles}
}

// answerChoice answers the question of human card in, or its case, with the
// choice in names by its value, in's text the note beside it.
func (t *turn) answerChoice(ctx context.Context, in toolInput) (string, error) {
	k, err := t.card(in)
	if answer, _ := cases.ChoiceTarget(in.Choice); err == nil && answer == cases.AnswerGo && in.Files != nil {
		var files []string
		if json.Unmarshal(in.Files, &files) != nil {
			return "", refuseAgent(http.StatusBadRequest, "`files` is no list. Write it as a list of paths, such as [\"deploy/app.yaml\"], then call `answer` again.")
		}
		in.Args, err = json.Marshal(map[string][]string{"files": files})
	}
	switch {
	case err != nil:
		return "", err
	case in.Action != "":
		return "", refuseAgent(http.StatusBadRequest, "Pass either `choice` or `action`, never both. `choice` answers a human card's question, and `action` answers any other case.")
	case k.Kind != "human":
		return "", refuseAgent(http.StatusBadRequest, fmt.Sprintf("Card #%d is an agent card, and `choice` answers a human card's question. Pass `action`, or your words alone as `text`.", k.IssueNumber))
	case in.CaseID != 0:
		return t.c.doAnswerCase(ctx, t.a, k.ID, in.CaseID, in.Text, in.Choice, in.Args)
	}
	return t.c.doAnswerAs(ctx, t.a, k.ID, in.Text, in.Choice, in.Args)
}

// heldKey is an answer as the turn knows it held: its card, its case,
// its action and its arguments.
type heldKey struct {
	task   string
	caseID int64
	action string
	args   string
}

// canonicalArgs is args with its keys in order, so two calls of the same
// arguments make one key.
func canonicalArgs(args json.RawMessage) string {
	var v any
	if json.Unmarshal(args, &v) != nil {
		return string(args)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// confirmationOf is the number of qs's confirmation question, 0 for none.
func confirmationOf(qs []plans.PlanQuestion) int {
	return slices.IndexFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionConfirmation }) + 1
}

// decideHoldout keeps or drops the extra promise in.Holdout of plan k's
// revision in.Revision through the door a human's press uses, in.Text the
// reason the event records.
func (t *turn) decideHoldout(ctx context.Context, k kernel.Task, in toolInput) (string, error) {
	a := t.planActor()
	verb := map[string]string{factoryd.DecisionKeep: "okay", factoryd.DecisionDrop: "drop"}[in.Decision]
	switch {
	case in.Action != "":
		return "", refuseAgent(http.StatusBadRequest, fmt.Sprintf("Pass either `action` or `holdout`, never both. `action` answers the card's ask, and its action `%s` names promises in `holdouts`. To keep or drop one extra promise, pass `holdout`, the plan's `revision`, `decision` %s or %s and your reason as `text`.",
			cases.ActDropPromise, factoryd.DecisionKeep, factoryd.DecisionDrop))
	case in.Revision == 0:
		return "", refuseAgent(http.StatusBadRequest, "An extra promise is kept or dropped with its plan's `revision`, which the statement of the plan's confirmation names.")
	case verb == "":
		return "", refuseAgent(http.StatusBadRequest, fmt.Sprintf("An extra promise is kept or dropped with `decision` %s or %s.", factoryd.DecisionKeep, factoryd.DecisionDrop))
	}
	read := func(k kernel.Task) error { return t.holdoutRead(ctx, k, in.Revision, in.Holdout) }
	if err := t.c.doDecideHoldout(ctx, a, in.TaskID, in.Revision, in.Holdout, verb, in.Text, read); err != nil {
		return "", err
	}
	done := "Kept"
	if verb == "drop" {
		done = "Dropped"
	}
	return fmt.Sprintf("%s extra promise %d of plan #%d.", done, in.Holdout, k.IssueNumber), nil
}

// holdoutRead refuses a decision on extra promise idx of plan k's
// revision while the thread the model holds lacks its facts, with each
// open one's facts; an idx none of the open ones has is the door's to
// refuse.
func (t *turn) holdoutRead(ctx context.Context, k kernel.Task, revision, idx int) error {
	proofs, err := t.c.cfg.Tasks.PlanProofs(ctx, k.ID)
	if err != nil {
		return err
	}
	open := factoryd.OpenHoldouts(proofs, revision)
	i := slices.IndexFunc(open, func(p gateresults.PlanProof) bool { return p.Idx == idx })
	if i < 0 {
		return nil
	}
	th, _, err := t.c.cfg.Chat.Conversation(ctx, t.p.Repository, t.owner, t.conv)
	if err != nil {
		return err
	}
	rows, err := t.c.cfg.Chat.ChatMessages(ctx, t.p.Repository, t.owner, t.conv, chatContextMax)
	if err != nil {
		return err
	}
	line := cardfaces.HoldoutFactOf(open[i]).Line()
	for _, row := range append(liveRows(th, rows), messenger.ChatMessage{ToolCalls: t.calls}) {
		if strings.Contains(row.Content, line) || slices.ContainsFunc(row.ToolCalls, func(c messenger.ChatToolCall) bool { return strings.Contains(c.Result, line) }) {
			return nil
		}
	}
	return refuseAgent(http.StatusConflict, fmt.Sprintf("Extra promise %d of plan #%d is decided on its claim, inputs and expected values, which this thread does not hold yet: read them here, then keep or drop it. ", idx, k.IssueNumber)+factoryd.HoldoutOffer(revision, open))
}

// fileForCase files the card of in as the file_card of the live case of card
// in.TaskID, through Act: every field new_card takes rides in the action's
// args, and the thread's images upload to the issue once it is filed.
func (t *turn) fileForCase(in toolInput, body string, ups []upload, try int) (string, *inverse, error) {
	ctx := brief.WithTry(t.r.Context(), try)
	k, err := t.card(in)
	if err != nil {
		return "", nil, err
	}
	live, err := t.c.newestCase(ctx, k)
	if err != nil {
		return "", nil, err
	}
	args := map[string]any{"title": in.Title, "why": in.Why, "summary": in.Summary, "body": body, "track": in.Track, "track_reason": in.TrackReason,
		"rung": in.Rung, "rung_reason": in.RungReason, "image": in.Image, "carry_pr": in.CarryPR, "roadmap_item": in.RoadmapItem, "refile_of": in.RefileOf}
	ctx = context.WithValue(ctx, uploadsKey{}, func(ctx context.Context, repo kernel.Repo, issue int64) string {
		path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/assets", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), issue)
		return t.c.uploadAssets(metrics.Detached(ctx), t.a, repo.String(), path, ups)
	})
	say, err := t.c.boardAct(ctx, t.a, k, live, cases.Resolution{Action: cases.ActFileCard, Args: args})
	return say, nil, err
}

// issueRef names card id as the agent reads it: #issue when it has one,
// else its task id.
func issueRef(id string, issue int64) string {
	if issue > 0 {
		return fmt.Sprintf("#%d", issue)
	}
	return id
}

// humanActionNames are the names of the actions the human may take.
func humanActionNames() []string {
	var names []string
	for _, a := range cases.Actions {
		if a.Rungs[3] {
			names = append(names, a.Name)
		}
	}
	return names
}

// actionNames are the names of the actions rung 2 or the human may take
// but the room, which give_room gives: the answer tool's actions.
func actionNames() []string {
	var names []string
	for _, a := range cases.Actions {
		if (a.Rungs[2] || a.Rungs[3]) && a.Name != cases.ActExtend {
			names = append(names, a.Name)
		}
	}
	return names
}

// cardLine is t on one line for the agent.
func cardLine(t kernel.Task) string {
	s := fmt.Sprintf("#%d %s %q %s (%s)", t.IssueNumber, t.ID, brief.CardTitle(t), t.Status, cardfaces.StatusMeaning(t.Status))
	if t.Gate != "" {
		s += fmt.Sprintf(", gate %s (%s)", t.Gate, cardfaces.GateMeaning(t.Gate))
	}
	if t.BudgetEUR > 0 {
		s += fmt.Sprintf(", %s of %s EUR", textutil.EUR(t.EnforcedSpent()), textutil.EUR(t.BudgetEUR))
	}
	if (t.Status == "queued" || t.Status == "in-review") && strings.HasPrefix(t.QueueReason, sessionfacts.NodeWaitReason) {
		s += ", " + t.QueueReason
	}
	return s
}

// boardLine is card k on one line as the agent's board read lists it.
func boardLine(k card) string {
	s := cardLine(k.Task)
	if k.Provider {
		s += ", " + providerWords
	}
	if h := k.Helper; h != nil {
		s += fmt.Sprintf(", its %s %s is %s", h.Source, h.ID, h.Status)
	}
	if k.HoldLine != "" {
		s += ", " + k.HoldLine
	}
	if w := endWords(k); w != "" {
		s += ", " + w
	}
	return s
}

// endWords is why human card k ended, in the stored UTC words, as its face
// in Done says it: the factory's close of its ask, else a closed card's
// reason; "" for an agent card, an open one or a done one.
func endWords(k card) string {
	switch {
	case k.Kind != "human" || !kernel.Final(k.Status):
		return ""
	case k.Closed.Reason != "":
		return "needed you no more: " + k.Closed.Reason
	case k.Status != "closed" || k.ClosingReason == "":
		return ""
	case strings.HasPrefix(k.ClosingReason, "closed "):
		return k.ClosingReason
	}
	return "closed: " + k.ClosingReason
}

// boardListed bounds each list of the board the agent reads: a column's
// cards, the approval requests and the notes.
const boardListed = 25

// findTerms is what a find of the cards takes, as the board's find box
// does.
const findTerms = "A find matches a card when every term matches it. A term is a word of the card's face (its title, #N, its task id, pr #N) " +
	"or a fact as key:value (status:failed, stage:verifying, is:failed|blocked|stale|provider|near|retrying, plan:558, by:<login>, model:small, pr:612)."

// foundText is the find q over project p's cards, open and finished of
// every age, as the board's find box matches them, for the agent. a is
// the chat's actor, as boardText's is.
func (c *Console) foundText(r *http.Request, p kernel.Project, a actor, q string) (string, error) {
	if strings.TrimSpace(q) == "" {
		return "", refuse(http.StatusBadRequest, "The find needs a query. "+findTerms)
	}
	d, err := c.boardOf(r, boardFilter{Project: p.Name, Q: q, Ever: true}, a)
	if errors.Is(err, errNoProject) {
		return "Project " + p.Name + ": " + noBoard + ".", nil
	}
	if err != nil {
		return "", err
	}
	var cards []card
	for _, col := range d.Columns {
		for _, n := range col.Needs {
			if n.Approval == nil {
				cards = append(cards, n.Card)
			}
		}
		cards = append(cards, col.Cards...)
	}
	return foundWords(p.Name, q, cards), nil
}

// foundWords is find q's cards of project for the agent: up to
// boardListed of them, each as the board read lists it, then how many
// more matched.
func foundWords(project, q string, cards []card) string {
	if len(cards) == 0 {
		return fmt.Sprintf("No card of project %s, open or finished, matches %q. %s Drop a term or change one.", project, q, findTerms)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Cards matching %q (%d):", q, len(cards))
	shown := min(len(cards), boardListed)
	for _, k := range cards[:shown] {
		b.WriteString("\n  " + boardLine(k))
	}
	if len(cards) > shown {
		fmt.Fprintf(&b, "\n  and %d more: add a term to narrow the find.", len(cards)-shown)
	}
	return b.String()
}

// boardText is project p's board as the session's human sees it, for the
// agent: each column with its cards and the approval requests waiting. a
// is the chat's actor, whose human its approval cards read a healed
// head's checks as.
func (c *Console) boardText(r *http.Request, p kernel.Project, a actor) (string, error) {
	d, err := c.boardOf(r, boardFilter{Project: p.Name}, a)
	if errors.Is(err, errNoProject) {
		return "Project " + p.Name + ": " + noBoard + ".", nil
	}
	if err != nil {
		return "", err
	}
	return boardWords(d), nil
}

// boardWords is board d's text for the agent, each list bounded at
// boardListed: the open cards apart from the finished ones, so no count
// of open cards takes in a card that ended.
func boardWords(d boardData) string {
	var b strings.Builder
	// listed writes up to boardListed of the whole's lines and counts the rest
	listed := func(prefix string, lines []string, whole int) {
		shown := min(len(lines), boardListed)
		for _, l := range lines[:shown] {
			b.WriteString(prefix + l)
		}
		if whole > shown {
			fmt.Fprintf(&b, "%sand %d more", prefix, whole-shown)
		}
	}
	list := func(title string, whole int, cards []card) {
		fmt.Fprintf(&b, "%s (%d):", title, whole)
		lines := make([]string, len(cards))
		for i, k := range cards {
			lines[i] = boardLine(k)
		}
		listed("\n  ", lines, whole)
		b.WriteString("\n")
	}
	if h := d.Status.Hold; h != nil {
		fmt.Fprintf(&b, "Production held for %s: %s.\n", h.For, h.Reason)
	}
	if d.Status.Pool.Words != "" {
		fmt.Fprintf(&b, "Pool (%s, %s UTC): %s.\n", d.Status.Pool.Policy, d.Status.Pool.Month, d.Status.Pool.Words)
	}
	b.WriteString("Open cards:\n")
	var approvals []*approvalCard
	for _, col := range d.Columns {
		if col.Finished != "" {
			continue
		}
		cards := col.Cards
		for _, n := range col.Needs {
			if n.Approval != nil {
				approvals = append(approvals, n.Approval)
				continue
			}
			cards = append(cards, n.Card)
		}
		list(col.Title, len(cards), cards)
	}
	if i := slices.IndexFunc(d.Columns, func(col column) bool { return col.Finished != "" }); i >= 0 {
		fmt.Fprintf(&b, "Finished cards, ended in the last %d days and open no more:\n", finishedSince/(24*time.Hour))
		for _, col := range d.Columns[i:] {
			if col.Finished != "" {
				list(col.Title, col.Count(), col.Cards)
			}
		}
	}
	fmt.Fprintf(&b, "Approval requests waiting (%d):", len(approvals))
	requests := make([]string, len(approvals))
	for i, a := range approvals {
		requests[i] = fmt.Sprintf("%s request %d of %s", a.Kind, a.ID, a.TaskID)
		if a.Issue > 0 {
			requests[i] += fmt.Sprintf(" (#%d)", a.Issue)
		}
		if a.PRNumber > 0 {
			requests[i] += fmt.Sprintf(", pull request #%d", a.PRNumber)
		}
	}
	listed("\n  ", requests, len(requests))
	listed("\nNote: ", d.Problems, len(d.Problems))
	return b.String()
}

// limit is in's n, 20 when unset, at most 100.
func (in toolInput) limit() int {
	if in.N <= 0 {
		return 20
	}
	return min(in.N, 100)
}

// pending is the pending approval request of card in's in the chat's
// project whose kind is one of kinds, the card, and whether one pends.
func (t *turn) pending(in toolInput, kinds ...string) (kernel.ApprovalRequest, kernel.Task, bool, error) {
	k, err := t.card(in)
	if err != nil {
		return kernel.ApprovalRequest{}, k, false, err
	}
	all, err := t.c.cfg.Approvals.ApprovalRequests(t.r.Context(), "pending")
	if err != nil {
		log.Printf("console: approvals: %v", err)
		return kernel.ApprovalRequest{}, k, false, refuse(http.StatusInternalServerError, "cannot read the approval requests")
	}
	i := slices.IndexFunc(all, func(q kernel.ApprovalRequest) bool {
		return q.TaskID == k.ID && slices.Contains(kinds, q.Kind) && q.Project == t.p.Repository
	})
	if i < 0 {
		return kernel.ApprovalRequest{}, k, false, nil
	}
	return all[i], k, true, nil
}

// mergeRequest is the pending merge approval request of card id in the
// chat's project, refused while its case climbs its rungs (mergeOnRungs),
// and refused when the call's offer captured another request (Request).
func (t *turn) mergeRequest(in toolInput) (kernel.ApprovalRequest, error) {
	q, k, ok, err := t.pending(in, kernel.ApprovalMerge)
	if err == nil && !ok {
		err = wrongState(k, t.c.capFactsOf(t.r.Context(), k), "a pending merge request")
	}
	if err == nil && in.Request != 0 && q.ID != in.Request {
		var spec factoryd.MergeSpec
		json.Unmarshal(q.Spec, &spec) // #nosec G104 -- a spec that does not decode names no head
		err = refuse(http.StatusConflict, fmt.Sprintf("A newer merge request of #%d is pending since the offer: request %d at head %s, not request %d. Offer the choice again for the new head.",
			k.IssueNumber, q.ID, textutil.ShortSHA(spec.HeadSHA), in.Request))
	}
	if err == nil {
		err = t.mergeOnRungs(k, q)
	}
	return q, err
}

// planRequest is the id of plan card in's pending plan request, 0 for
// none, refused when the call's offer captured another one (Request).
func (t *turn) planRequest(in toolInput) (int64, error) {
	q, k, ok, err := t.pending(in, kernel.ApprovalPlan)
	switch {
	case err != nil || in.Request == 0 || ok && q.ID == in.Request:
		return q.ID, err
	case !ok:
		return 0, refuse(http.StatusConflict, fmt.Sprintf("Plan request %d of #%d was pending at the offer and is not pending now. Read the plan, then offer the choice again.", in.Request, k.IssueNumber))
	}
	var spec plans.PlanSpec
	json.Unmarshal(q.Spec, &spec) // #nosec G104 -- a spec that does not decode names no revision
	return 0, refuse(http.StatusConflict, fmt.Sprintf("A newer plan request of #%d is pending since the offer: request %d for revision %d, not request %d. Offer the choice again for the new revision.",
		k.IssueNumber, q.ID, spec.Revision, in.Request))
}

// mergeOnRungs refuses a decision on card k's merge request q while its
// case climbs its rungs: the merge reaches a human only through the
// case's face, once a rung hands it up. In rung 2's wake the refusal names
// the case's own ends.
func (t *turn) mergeOnRungs(k kernel.Task, q kernel.ApprovalRequest) error {
	c, climbs, err := t.c.climbing(t.r.Context(), q)
	switch {
	case err != nil:
		log.Printf("console: the cases of %s: %v", q.TaskID, err)
		return refuse(http.StatusServiceUnavailable, "The card's cases could not be read, so nothing was decided. Try again.")
	case !climbs:
		return nil
	case t.ownCase(c.ID):
		return refuse(http.StatusConflict, fmt.Sprintf("The merge request of #%d is case %d: decide it with `answer` and `case_id` %d, or hand it up with `hand_up`, `case_id` %d and the recommended action.",
			k.IssueNumber, c.ID, c.ID, c.ID))
	}
	return t.caseHeld(k, c)
}

// ownCase says this turn read the wake of case id, its own or one it
// landed: the one turn that acts on it while it climbs, the ladder's one
// judgment of its card, whose cost the case's step books.
func (t *turn) ownCase(id int64) bool {
	return slices.Contains(t.wakeCases, id)
}

// caseHeld refuses an act on card k's case c, which climbs its rungs, in a
// turn that is not c's own wake: it decides c no more than it hands c up.
// It names when that wake comes: again once an action comes on offer
// (WakeAgain), and the due of an open case's step, when it goes to a
// human.
func caseHeld(k kernel.Task, c cases.Case) error {
	if c.OwnerRung < 2 {
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Case %d of #%d is with its check-in at rung %d: leave it, and it wakes you as rung 2 if the check-in hands it up.", c.ID, k.IssueNumber, c.OwnerRung))
	}
	door := fmt.Sprintf("`answer` or `hand_up` and `case_id` %d", c.ID)
	if cardfaces.PlanCase(c) {
		door = fmt.Sprintf("`answer`, `revision` %d and `question` %d, or with `hand_up` and `case_id` %d", cardfaces.FactInt(c, "revision"), cardfaces.FactInt(c, "index"), c.ID)
	}
	when := "Its wake comes again when an action it lacks comes on offer"
	if c.Kind == casekinds.CaseMergeApproval {
		when += ", such as `approve_merge` on green checks"
	}
	if c.Status == cases.CaseOpen && c.NextWakeAt != nil {
		next := "it goes to a human"
		if c.OwnerRung == 0 {
			next = "the factory looks at it again"
		}
		when += fmt.Sprintf("; at %s %s", kernel.Moment{At: *c.NextWakeAt, Layout: kernel.LayoutClock}.Words(), next)
	}
	return refuseAgent(http.StatusConflict, fmt.Sprintf("Case %d of #%d is decided in its own wake, not in this turn: leave it, and decide it there with %s. %s.", c.ID, k.IssueNumber, door, when))
}

// heldCase refuses in.CaseID, a case of card k that climbs its rungs, in
// a turn that is not its own wake (caseHeld); nil for no case, the turn's
// own, or one at the human or ended, which the act's own door judges.
func (t *turn) heldCase(k kernel.Task, id int64) error {
	if id == 0 || t.ownCase(id) {
		return nil
	}
	c, err := t.c.cfg.CaseByID(t.r.Context(), id)
	if err != nil || c.TaskID != k.ID || c.Status != cases.CaseOpen {
		return nil
	}
	return t.caseHeld(k, c)
}

// caseHeld is the package's caseHeld in this turn: a case of the plan
// revision whose case the turn holds is one judgment with it, which the
// turn's answer takes; the refusal of any other case names the cases the
// turn holds and how it ends them.
func (t *turn) caseHeld(k kernel.Task, c cases.Case) error {
	var held int64
	revision := cardfaces.FactInt(c, "revision")
	if cardfaces.PlanCase(c) {
		held = t.heldRevision(k, revision)
	}
	if held != 0 {
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Case %d is question %d of revision %d of plan #%d, one judgment with case %d, which this turn holds: "+
			"its answer goes in the same `answer` call as the others, with `revision` %d and `answers`. A question this turn does not answer climbs to its own wake once the turn ends, where `hand_up` hands it up.",
			c.ID, cardfaces.FactInt(c, "index"), revision, k.IssueNumber, held, revision))
	}
	err := caseHeld(k, c)
	if t.a.caseWake() && len(t.wakeCases) > 0 {
		return refuseAgent(http.StatusConflict, err.Error()+" "+t.wakeEnd())
	}
	return err
}

// heldRevision is the case of this turn's wakes that is a question of
// revision of plan k, 0 for none: the turn holds the revision's one
// judgment, every open question of it.
func (t *turn) heldRevision(k kernel.Task, revision int) int64 {
	for _, id := range t.wakeCases {
		c, err := t.c.cfg.CaseByID(t.r.Context(), id)
		if err == nil && c.TaskID == k.ID && cardfaces.PlanCase(c) && cardfaces.FactInt(c, "revision") == revision {
			return id
		}
	}
	return 0
}

// planOnRungs refuses, in a turn that holds no question of the answer's
// revision, an answer to a question of plan k whose case climbs its rungs
// (caseHeld): the question reaches a human only through the case's face,
// once a rung hands it up. The open questions of one revision are one
// judgment, which the turn holding any of them answers whole.
func (t *turn) planOnRungs(k kernel.Task, in toolInput) error {
	if t.heldRevision(k, in.Revision) != 0 {
		return nil
	}
	open, err := t.c.cfg.OpenCasesOf(t.r.Context(), k.ID)
	if err != nil {
		log.Printf("console: the cases of %s: %v", k.ID, err)
		return refuse(http.StatusServiceUnavailable, "The plan's cases could not be read, so nothing was answered. Try again.")
	}
	asked := []int{in.Question}
	for _, a := range in.Answers {
		asked = append(asked, a.Question)
	}
	for _, q := range asked {
		i := slices.IndexFunc(open, func(c cases.Case) bool {
			return cardfaces.PlanCase(c) && c.Status == cases.CaseOpen && cardfaces.FactInt(c, "revision") == in.Revision && cardfaces.FactInt(c, "index") == q
		})
		if i >= 0 {
			return t.caseHeld(k, open[i])
		}
	}
	return nil
}

// criteriaRequest is the pending criteria or criteria_rerun approval
// request of plan id in the chat's project.
func (t *turn) criteriaRequest(in toolInput) (kernel.ApprovalRequest, error) {
	q, k, ok, err := t.pending(in, kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun)
	if err == nil && !ok {
		err = wrongState(k, t.c.capFactsOf(t.r.Context(), k), "a pending criteria request")
	}
	return q, err
}

// criteriaWordRefusal is answer_criteria's refusal in rung 2's own turn on
// a case (caseWake). A card with no pending criteria request that the
// action could decide gets its own state: its merge's case, else the
// cases the turn holds. Else rung 2's on its case's kind: a criteria
// card's merge where the card's merge request pends and the action may
// judge one, else a plan's criteria case, which at full auto its own
// answer settles.
func (t *turn) criteriaWordRefusal(in toolInput) string {
	kind := casekinds.CasePlanCriteria
	if q, k, merge, err := t.pending(in, kernel.ApprovalMerge); err == nil {
		_, _, criteria, cerr := t.pending(in, kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun)
		if cerr == nil && !criteria && (in.Action == "confirm" || !merge || k.Parent == "") {
			end := t.wakeEnd()
			if merge {
				if held := t.mergeOnRungs(k, q); held != nil {
					end = held.Error()
				}
			}
			return fmt.Sprintf("Card #%d has no pending criteria request, so `%s` decides nothing on it. %s", k.IssueNumber, cases.ActAnswerCriteria, end)
		}
		if merge && in.Action != "confirm" {
			kind = casekinds.CaseMergeApproval
		}
	}
	why := cases.CriteriaWordRefusal(kind, t.a.level)
	if why == "" {
		return "This turn holds the plan's criteria case: settle it with `answer` and `" + cases.ActAnswerCriteria + "` (verdict `waive`) or `" + cases.ActConfirmCriteria + "`."
	}
	return strings.ToUpper(why[:1]) + why[1:] + "."
}

// askedWords are the human's own rows of this turn's thread since the
// card an earlier turn filed last, oldest first, among the rows a turn
// reads, a row still queued behind the turn left out: the words a plan
// the turn files keeps as its request, for the card is the agent's
// writing, and the rows before that filing asked for that card. A wake's
// turn, which no human started, has none.
func (t *turn) askedWords() (string, error) {
	if t.a.wake {
		return "", nil
	}
	rows, err := t.c.cfg.Chat.ChatMessages(t.r.Context(), t.p.Repository, t.owner, t.conv, chatContextMax)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		return "", refuse(http.StatusServiceUnavailable, "The thread could not be read, so nothing was filed. Try again.")
	}
	var said []string
	from, filed := 0, -1
	for _, m := range rows {
		switch {
		case m.Role == "assistant" && slices.ContainsFunc(m.ToolCalls, func(c messenger.ChatToolCall) bool { return c.Name == "new_card" && c.Status == 0 && c.Proposal == "" }):
			filed = len(said)
		case m.Role == "user" && m.Kind == "" && !m.Queued && strings.TrimSpace(m.Content) != "":
			if filed >= 0 {
				from, filed = filed, -1
			}
			said = append(said, strings.TrimSpace(m.Content))
		}
	}
	return strings.Join(said[from:], "\n\n"), nil
}

// planActor is the actor of a plan answer this turn gives: the turn's own,
// the agent's at its call and the human's at their press, so a call passes
// the agent's rules for the project's level. The agent's names the
// thread it acts in.
func (t *turn) planActor() actor {
	a := t.a
	if a.decider == "agent" {
		a.thread = cmp.Or(a.thread, t.conv)
	}
	return a
}

func eventLines(events []kernel.Event) string {
	if len(events) == 0 {
		return "No events."
	}
	lines := make([]string, len(events))
	for i, e := range events {
		lines[i] = eventLine(e)
	}
	return strings.Join(lines, "\n")
}

// orWords joins words the way a sentence lists them: "a, b or c".
func orWords(ws ...string) string {
	if len(ws) < 2 {
		return strings.Join(ws, "")
	}
	return strings.Join(ws[:len(ws)-1], ", ") + " or " + ws[len(ws)-1]
}

// orderWords are a menu's order words for the view tool, newest naming
// the default, as its refusal and schema name them.
func orderWords(m menuSpec) []string {
	ws := []string{"newest"}
	for _, o := range m.Orders {
		if o.Value != "" {
			ws = append(ws, o.Value)
		}
	}
	return ws
}

// showWords are a menu's show words for the view tool, all naming the
// default; queued's also takes plan:n, as its menu offers per plan (C13).
func showWords(m menuSpec) []string {
	ws := []string{"all"}
	for _, o := range m.Onlys {
		if o.Value != "" {
			ws = append(ws, o.Value)
		}
	}
	if m.Name == "queued" {
		ws = append(ws, "plan:n")
	}
	return ws
}

// takeOrder reads the call's order word for one menu: "" leaves the
// page's choice, newest clears it, a word the menu does not carry is
// refused naming the words it does, for the tool works the menu and a
// word it does not offer names no control.
func takeOrder(m menuSpec, w string) (set bool, v string, err error) {
	if w == "" {
		return false, "", nil
	}
	if w == "newest" {
		return true, "", nil
	}
	for _, o := range m.Orders {
		if o.Value == w {
			return true, w, nil
		}
	}
	return false, "", refuse(http.StatusBadRequest, fmt.Sprintf("The %s order must be %s.", m.Name, orWords(orderWords(m)...)))
}

// takeShow reads the call's show word for one menu, all naming the
// default and queued's taking plan:n for the plan with that number.
func takeShow(m menuSpec, w string) (set bool, v string, err error) {
	if w == "" {
		return false, "", nil
	}
	if m.Name == "queued" && strings.HasPrefix(w, "plan:") {
		if _, e := strconv.ParseInt(strings.TrimPrefix(w, "plan:"), 10, 64); e == nil {
			return true, w, nil
		}
		return false, "", refuse(http.StatusBadRequest, fmt.Sprintf("The %s show must be %s.", m.Name, orWords(showWords(m)...)))
	}
	if w == "all" {
		return true, "", nil
	}
	for _, o := range m.Onlys {
		if o.Value == w {
			return true, w, nil
		}
	}
	return false, "", refuse(http.StatusBadRequest, fmt.Sprintf("The %s show must be %s.", m.Name, orWords(showWords(m)...)))
}

// pageFilter is the board's filter the human's page stands on (282):
// the view field the chat's POST carries, read as the URL's query is,
// under the chat's own project.
func (t *turn) pageFilter() boardFilter {
	v, _ := url.ParseQuery(strings.TrimPrefix(t.pageQuery, "?"))
	f := boardFilter{Project: t.p.Name, Q: strings.TrimSpace(v.Get("q"))}
	readCols(&f, v.Get)
	return f
}

// viewNote says what the board now shows, in the words of its controls,
// for the view tools' stored answer (282).
func (f boardFilter) viewNote() string {
	var parts []string
	if f.Q != "" {
		parts = append(parts, fmt.Sprintf("find %q", f.Q))
	}
	for _, m := range colMenus {
		c := f.col(m.Name)
		var ws []string
		for _, o := range m.Orders {
			if o.Value != "" && o.Value == c.Order {
				ws = append(ws, o.Label)
			}
		}
		for _, o := range m.Onlys {
			if o.Value != "" && o.Value == c.Only {
				ws = append(ws, o.Label)
			}
		}
		if strings.HasPrefix(c.Only, "plan:") {
			ws = append(ws, "from "+c.Only)
		}
		if len(ws) > 0 {
			parts = append(parts, columnTitles[m.Col]+" "+strings.Join(ws, " and "))
		}
	}
	switch f.Routines {
	case "none":
		parts = append(parts, "no routines")
	case "within":
		parts = append(parts, "routines within "+f.Period())
	}
	if len(parts) == 0 {
		return "The board now shows every card, the default view."
	}
	return "The board now shows " + strings.Join(parts, ", ") + "."
}

// tabNames are the drawer's tabs by name, from drawerTabs itself.
var tabNames = func() (ns []string) {
	for _, d := range drawerTabs {
		ns = append(ns, d.Name)
	}
	return ns
}()

// setView is the board view and reset tools' run (282): the page's view
// and the call's words merge into one filter whose query the human's
// screen alone then holds, as a click holds it, nothing stored. Reset
// instead clears every control to the board's default and closes the
// drawer, leaving the human's theme theirs.
func (t *turn) setView(in toolInput, reset bool) (string, *inverse, error) {
	var f boardFilter
	var e map[string]any
	if reset {
		f = boardFilter{Project: t.p.Name}
		e = map[string]any{"card": ""}
	} else {
		f = t.pageFilter()
		e = map[string]any{}
		for _, m := range colMenus {
			var order, only string
			switch m.Name {
			case "queued":
				order, only = in.Queued, in.QueuedOnly
			case "progress":
				order, only = in.Progress, in.ProgressOnly
			case "done":
				order, only = in.Done, in.DoneOnly
			}
			c := f.col(m.Name)
			if set, v, err := takeOrder(m, order); err != nil {
				return "", nil, err
			} else if set {
				c.Order = v
			}
			if set, v, err := takeShow(m, only); err != nil {
				return "", nil, err
			} else if set {
				c.Only = v
			}
			f.setCol(m.Name, c)
		}
		if t.present["find"] {
			f.Q = strings.TrimSpace(in.Find)
		}
		switch in.Routines {
		case "":
		case "all":
			f.Routines = ""
		case "none", "within":
			f.Routines = in.Routines
		default:
			return "", nil, refuse(http.StatusBadRequest, "The routines must be all, within or none.")
		}
		if in.Within != 0 || t.present["within"] {
			if in.Within < 1 || in.Within > 999 {
				return "", nil, refuse(http.StatusBadRequest, "The period must be 1 to 999.")
			}
			if f.Routines != "within" {
				return "", nil, refuse(http.StatusBadRequest, "The within and unit words need routines within.")
			}
			f.Within = in.Within
		}
		if in.Unit != "" {
			if _, ok := periodUnits[in.Unit]; !ok {
				return "", nil, refuse(http.StatusBadRequest, "The unit must be days or hours.")
			}
			if f.Routines != "within" {
				return "", nil, refuse(http.StatusBadRequest, "The within and unit words need routines within.")
			}
			f.Unit = in.Unit
		}
		// the routines control's own defaults, which the page query's
		// reader gives a routines=within it stands on
		if f.Routines == "within" {
			if f.Within < 1 {
				f.Within = 1
			}
			if f.Unit == "" {
				f.Unit = "days"
			}
		}
		if in.Tab != "" {
			if !slices.Contains(tabNames, in.Tab) {
				return "", nil, refuse(http.StatusBadRequest, "The tab must be "+orWords(tabNames...)+".")
			}
			if in.Card == "" {
				return "", nil, refuse(http.StatusBadRequest, "The tab needs the card it opens.")
			}
			e["tab"] = in.Tab
		}
		if in.Card != "" {
			task, err := t.c.cardIn(t.r.Context(), t.a, in.Card)
			if err != nil {
				return "", nil, err
			}
			e["card"] = factoryd.CardLink(t.p.Name, task.ID, task.IssueNumber)
		}
		switch in.Theme {
		case "":
		case "dark", "light":
			e["theme"] = in.Theme
		default:
			return "", nil, refuse(http.StatusBadRequest, "The theme must be dark or light.")
		}
	}
	e["query"] = f.query()
	t.viewEvent = e
	if reset {
		return "The board is back to its default view and the drawer is closed.", nil, nil
	}
	note := f.viewNote()
	if card, ok := e["card"].(string); ok {
		note = strings.TrimSuffix(note, ".") + ", the card " + card + " open in the drawer."
	}
	if th, ok := e["theme"].(string); ok {
		note = strings.TrimSuffix(note, ".") + ", the " + th + " theme."
	}
	return note, nil, nil
}

// boardViewParams are the board view tool's controls (282), one per
// control of the screen, the menus' words read from the menus themselves.
func boardViewParams() map[string]any {
	p := map[string]any{
		"find":     str("find words, empty clears"),
		"routines": enum("routines to show", "all", "within", "none"),
		"within":   map[string]any{"type": "integer", "description": "period length", "minimum": 1, "maximum": 999},
		"unit":     enum("period unit", "days", "hours"),
		"card":     str("card to open: task id, issue number or console link"),
		"tab":      enum("card tab", tabNames...),
		"theme":    enum("theme", "dark", "light"),
	}
	for _, m := range colMenus {
		title := strings.ToLower(columnTitles[m.Col][:1]) + columnTitles[m.Col][1:]
		p[m.Name] = enum(title+" order", orderWords(m)...)
		p[m.Name+"_only"] = enum(title+" show", showWords(m)...)
	}
	return p
}

// tools are the project agent's tools in policy.ChatTools' order. The
// table is built in init: its runs reach code that reads it, a cycle Go
// refuses in a variable's initializer.
var tools []chatTool

func init() {
	tools = []chatTool{
		{name: policy.ToolManual, title: "Read the manual",
			about:  prompts.ManualAbout,
			params: map[string]any{"topic": str("a topic of the list")},
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.manual(in.Topic)
				return s, nil, err
			}},
		{name: "board", title: "Read the board",
			about: "The project's board: each column's cards and approval requests in Needs you.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.c.boardText(t.r, t.p, t.a)
				return s, nil, err
			}},
		{name: "find_cards", title: "Find cards", required: []string{"query"},
			params: map[string]any{"query": str("words, #N, a task id or key:value facts")},
			about:  "The project's cards of any age matching a find, as on the board.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.c.foundText(t.r, t.p, t.a, in.Query)
				return s, nil, err
			}},
		{name: "card", title: "Read a card", params: map[string]any{"task_id": taskParam}, required: []string{"task_id"},
			about: "One card in full: steps and flags, the card continuing it, what it names, its model calls.",
			run:   func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.cardText(in); return s, nil, err }},
		{name: "history", title: "Read the history", params: map[string]any{"task_id": taskParam, "n": nParam},
			about: "The project's events, or one card's with task_id: what was done to which card, by whom, how.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				if in.TaskID == "" {
					events, err := t.c.cfg.Events.ProjectEvents(t.r.Context(), t.p.Repository, 0, in.limit())
					return eventLines(events), nil, err
				}
				k, err := t.card(in)
				if err != nil {
					return "", nil, err
				}
				events, err := t.c.cfg.Events.TaskEvents(t.r.Context(), k.ID, in.limit())
				return eventLines(events), nil, err
			}},
		{name: "card_step", title: "Read a card's step",
			params:   map[string]any{"task_id": taskParam, "step": stepParam("step number in the card read")},
			required: []string{"task_id", "step"},
			about:    "One step of a card in full.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				k, err := t.card(in)
				if err != nil {
					return "", nil, err
				}
				s, err := t.c.cfg.CardStep(t.r.Context(), k.ID, in.Step, "card", func(_ string, n int) string {
					if n == 0 {
						return ""
					}
					return fmt.Sprintf("session_steps task %s n %d", k.ID, n)
				})
				if no := cardfaces.ErrNoStep(""); errors.As(err, &no) {
					return "", nil, refuse(http.StatusNotFound, string(no))
				}
				return s, nil, err
			}},
		{name: "board_digest", title: "Read the board digest",
			about: "The project's board in a few lines: live cards with flags, the queue, slots, node memory, plans and caps.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				b, err := t.c.cfg.BoardDigest(t.r.Context(), t.p.Repository)
				if err != nil {
					return "", nil, err
				}
				return b.Render(), nil, nil
			}},
		{name: "costs", title: "Read the costs",
			params: map[string]any{"by": enum("the whole ledger, grouped by this", "day", "card", "tier"),
				"from_date": str("first UTC day, YYYY-MM-DD (default the month's first)"),
				"to_date":   str("last UTC day, YYYY-MM-DD (default today)")},
			about: "The project's spend this month against its cap, or the ledger by day, card or tier with cap resets.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				if in.By != "" {
					s, err := t.c.costsByText(t.r.Context(), t.a, in.By, in.FromDate, in.ToDate)
					return s, nil, err
				}
				s, err := t.c.spendLine(t.r.Context(), t.p)
				return "The project's " + s + ".", nil, err
			}},
		{name: "diff", title: "Read a pull request's diff", params: map[string]any{"task_id": taskParam,
			"from": stepParam("first line to read"), "to": stepParam("last line to read"),
			"ask": str("what a small digest answers (default the raw read)")}, required: []string{"task_id"},
			about: "A card's pull request diff, lines from and to, else its first 20 KB.",
			run:   func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.diff(in); return s, nil, err }},
		{name: "plan", title: "Read a plan", params: map[string]any{"task_id": taskParam, "key": str("card key")},
			required: []string{"task_id"},
			about:    "A card's plan, newest revision: sha256, questions, cards; with key, one card's brief.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.planText(in); return s, nil, err }},
		{name: "pr", title: "Read a pull request",
			params:   map[string]any{"task_id": taskParam, "with_diff": map[string]any{"type": "boolean", "description": "add the diff"}},
			required: []string{"task_id"},
			about:    "A card's pull request: checks, reviews, audit and changed files.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.prText(in); return s, nil, err }},
		{name: "file", title: "Read a file",
			params: map[string]any{"ref": fallback("main", str("a branch, tag or commit")), "path": str("file path"),
				"from": stepParam("first line to read"), "to": stepParam("last line to read"),
				"ask": str("what a small digest answers (default the raw read)")},
			required: []string{"path"},
			about:    "A file at a ref, lines from and to, else its first 64 KiB, near files if none.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.fileText(in); return s, nil, err }},
		{name: "tree", title: "Read the tree",
			params: map[string]any{"ref": fallback("main", str("a branch, tag or commit")), "path": str("a path prefix (default the whole tree)")},
			about:  "Every repository file at a ref, cut at 500 lines.",
			run:    func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.treeText(in); return s, nil, err }},
		{name: "grep", title: "Search the files",
			params: map[string]any{"pattern": str("text to find, a regular expression"), "ref": fallback("main", str("a branch, tag or commit")),
				"path": str("a path prefix (default the whole tree)")},
			required: []string{"pattern"},
			about:    "Files at a ref whose lines match a pattern, at most 50, each as the path file opens.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.grepText(in); return s, nil, err }},
		{name: "outline", title: "Outline the code",
			params: map[string]any{"ref": str("a branch, tag or commit"), "path": str("file, directory or path:line (default the whole tree)"),
				"detail": fallback("signatures", enum("what each declaration shows", "names", "signatures", "docs", "code")), "from": stepParam("first item to show")},
			required: []string{"ref"},
			about:    "Declarations of a file or directory at a ref, with line ranges and use counts.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.outlineText(in); return s, nil, err }},
		{name: "uses", title: "Read callers and callees",
			params: map[string]any{"ref": str("a branch, tag or commit"), "symbol": str("path:line from an outline, or a name"),
				"depth": fallback(1, map[string]any{"type": "integer", "description": "tree depth", "minimum": 1, "maximum": 3}), "from": stepParam("first item to show")},
			required: []string{"ref", "symbol"},
			about:    "Callers and callees of a declaration at a ref, by path:line or name, up to depth 3.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.usesText(in); return s, nil, err }},
		{name: "web_search", title: "Search the web",
			params:   map[string]any{"query": str("search query"), "limit": fallback(5, stepParam("results to show, at most 10"))},
			required: []string{"query"},
			about:    "The pages a web search finds for a query, each a title, url and snippet.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.webSearch(in); return s, nil, err }},
		{name: "web_scrape", title: "Read a web page",
			params:   map[string]any{"url": str("page's http(s) address"), "ask": str("what the digest answers (default the page's gist)")},
			required: []string{"url"},
			about:    "One web page, reduced to what answers your ask, never the raw page.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.webScrape(in); return s, nil, err }},
		{name: "research", title: "Research a question",
			params:   map[string]any{"ask": str("question to research")},
			required: []string{"ask"},
			about:    "A researcher reads the repository, documents and web, and answers with a sourced report.",
			run:      (*turn).researchTool},
		{name: "session", title: "Read a session", params: map[string]any{"task_id": taskParam, "n": sessionN}, required: []string{"task_id"},
			about: "One session of a card: outcome, summary, supervisor trips, model calls and changed files.",
			run:   func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.sessionText(in); return s, nil, err }},
		{name: "session_steps", title: "List a session's steps",
			params: map[string]any{"task_id": taskParam, "n": sessionN, "from": fallback(1, stepParam("first step")),
				"to": stepParam("last step (default and most: from + 99)")},
			required: []string{"task_id"},
			about:    "A session's steps, one line each.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.stepsText(in); return s, nil, err }},
		{name: "session_step", title: "Read a session's steps",
			params: map[string]any{"task_id": taskParam, "n": sessionN, "from": fallback(1, stepParam("first step")),
				"to":  stepParam("last step (default from, most from + 19)"),
				"ask": str("what a small digest answers (default the raw read)")},
			required: []string{"task_id"},
			about:    "A session's steps in full.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.stepText(in); return s, nil, err }},
		{name: "session_search", title: "Search a card's sessions",
			params: map[string]any{"task_id": taskParam, "query": str("text to find, any case"),
				"n": stepParam("one session's number (default all)")},
			required: []string{"task_id", "query"},
			about:    "Search a card's sessions for text, at most 20 hits.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.searchText(in); return s, nil, err }},
		{name: "ci", title: "Read CI",
			params: map[string]any{"ref": fallback("main", str("a branch")), "sha": str("a commit (default the ref's head)")},
			about:  "The CI result of main, a branch or a commit.",
			run:    func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.ciText(in); return s, nil, err }},
		{name: "alerts", title: "Read the alerts",
			params: map[string]any{"state": fallback("open", enum("open: without a verdict, all: every alert", "open", "all"))},
			about:  "The factory's alerts, newest first.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.c.alertsText(t.r.Context(), t.a, cmp.Or(in.State, "open"))
				return s, nil, err
			}},
		{name: "deployment_health", title: "Read a Deployment",
			params:   map[string]any{"deployment": str("Deployment name"), "namespace": str("a project namespace (default the first holding it)")},
			required: []string{"deployment"},
			about:    "A Deployment in the project's namespaces only: pods, restarts, terminations and events, no logs.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.c.deploymentHealthText(t.r.Context(), t.p, in.Deployment, in.Namespace)
				return s, nil, err
			}},
		{name: policy.ToolInspect, title: "Inspect the project",
			params:   map[string]any{"command": str("the shell command, one line")},
			required: []string{"command"},
			about:    factoryd.InspectAbout,
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				if t.p.GateName() == kernel.FactoryGate {
					if err := t.c.factoryAccess(t.r.Context(), t.a); err != nil {
						var denied *refusal
						if errors.As(err, &denied) && denied.status == http.StatusForbidden {
							err = refuse(http.StatusForbidden, "inspect through the factory's gate reads every project's data: ask a factory writer")
						}
						return "", nil, err
					}
				}
				s, err := t.c.cfg.Inspect(t.r.Context(), t.p, in.Command)
				var no *factoryd.HealthRefusal
				switch {
				case errors.Is(err, factoryd.ErrInspectBusy):
					return "", nil, refuse(http.StatusTooManyRequests, err.Error())
				case errors.As(err, &no):
					return "", nil, refuse(no.Status, no.Msg)
				case err != nil:
					log.Printf("console: inspect: %v", err)
					return "", nil, refuse(http.StatusBadGateway, "the inspection did not run: "+errText(err))
				}
				return s, nil, nil
			}},
		{name: "code_stats", title: "Read the code statistics",
			params: map[string]any{"path": str(codehealth.PathAbout),
				"detail": map[string]any{"type": "boolean", "description": codehealth.DetailAbout}},
			required: []string{"path"},
			about:    codehealth.ToolAbout,
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.c.cfg.CodeStats.Stats(t.r.Context(), t.p.Repository, in.Path, in.Detail == "true", time.Now())
				var no codehealth.Refusal
				if errors.As(err, &no) {
					return "", nil, refuse(http.StatusNotFound, string(no))
				}
				return s, nil, err
			}},
		{name: "cluster_facts", title: "Read what the cluster did",
			params: map[string]any{"task_id": taskParam, "n": sessionN, "since": str("window start, RFC 3339"), "until": str("window end, RFC 3339, at most 24 hours after since")},
			about:  "What the cluster did to a card's session (task_id, n), or the platform's incidents of a window.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.clusterFactsText(in)
				return s, nil, err
			}},
		{name: "resources", title: "Read the resources",
			about: "The commissioned cloud resources by project.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.c.resourcesText(t.r.Context(), t.a)
				return s, nil, err
			}},
		{name: "settings", title: "Read the settings",
			about: "Every project's settings.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.c.projectsText(t.r.Context(), t.a)
				return s, nil, err
			}},
		{name: "policy", title: "Read the policy",
			about: "The policy in force: limits, budgets, risk classes and approvers.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.c.policyText(t.r.Context(), t.a)
				return s, nil, err
			}},
		{name: "project_images", title: "Read the sandbox images",
			about: "The project's sandbox images in force, its open tool cards and cards waiting for an image.",
			run:   func(t *turn, _ toolInput) (string, *inverse, error) { s, err := t.imagesText(); return s, nil, err }},
		{name: "promote_resource", title: "Make a resource standing", write: true, check: (*turn).checkResource,
			params: map[string]any{"id": map[string]any{"type": "integer", "description": "resource id", "minimum": 1}}, required: []string{"id"},
			about: "Make a leased resource standing, owned by its project.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doPromoteResource(t.r.Context(), t.a, in.ID)
				return note, nil, err
			}},
		{name: "release_resource", title: "Release a resource", write: true, check: (*turn).checkResource,
			params: map[string]any{"id": map[string]any{"type": "integer", "description": "resource id", "minimum": 1}}, required: []string{"id"},
			about: "End a resource's lease now, so the collector deletes it.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doReleaseResource(t.r.Context(), t.a, in.ID)
				return note, nil, err
			}},
		{name: "new_card", title: "File a card", write: true, check: (*turn).checkNewCard,
			params: map[string]any{"title": str(writingguide.TitleLine), "why": str(writingguide.WhyLine), "summary": str(writingguide.SummaryLine),
				"body":    str("Markdown, left out with the title to retry a kept card"),
				"task_id": str("card whose case this filing answers"),
				"acceptance": map[string]any{"type": "array", "minItems": 1, "maxItems": factoryd.MaxCardAcceptance,
					"items":       map[string]any{"type": "string"},
					"description": "acceptance tests, one line each"},
				"track":        enum("how the card's work runs", policy.TrackDirect, policy.TrackPlan, factoryd.LabelHuman),
				"track_reason": str("why that track, one line"),
				"rung":         enum("model rung it starts on", alerts.RungCheap, alerts.RungFrontier),
				"rung_reason":  str("why that rung, one line"),
				"image":        str("a pinned sandbox image to run on, none for the default"),
				"carry_pr":     map[string]any{"type": "integer", "minimum": 1, "description": "pull request the card carries: its head is in the clone"},
				"roadmap_item": map[string]any{"type": "integer", "minimum": 1, "description": "roadmap item the card builds: one card per item"},
				"refile_of":    map[string]any{"type": "integer", "minimum": 1, "description": "issue of the closed or failed card it replaces"},
				"attachments": map[string]any{"type": "array", "maxItems": 4, "items": map[string]any{"type": "string"},
					"description": "thread's images to attach (img1, as their rows show)"}},
			about: "File a card on the project. A card nobody asked for needs a roadmap line that grants it.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				ups, err := t.assets(in.Attachments)
				if err != nil {
					return "", nil, err
				}
				body := withAssets(cardBody(in), ups)
				try := t.briefTry("new_card")
				if in.TaskID != "" {
					out, inv, err := t.fileForCase(in, body, ups, try)
					t.briefDone("new_card", err)
					return out, inv, err
				}
				a := t.a
				if in.Track == policy.TrackPlan {
					if a.asked, err = t.askedWords(); err != nil {
						return "", nil, err
					}
				}
				repo, issue, err := t.c.doFileCard(t.r.Context(), a, t.p.Name, brief.Text{Title: in.Title, Why: in.Why, Summary: in.Summary, Body: body}, try,
					in.Track, in.TrackReason, "", in.Rung, in.RungReason, in.Image, in.CarryPR, in.RoadmapItem, in.RefileOf)
				t.briefDone("new_card", err)
				if err != nil {
					return "", nil, err
				}
				path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/assets", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), issue)
				return fmt.Sprintf("Filed %s#%d on track %s.", repo, issue, in.Track) + t.c.uploadAssets(metrics.Detached(t.r.Context()), t.a, repo.String(), path, ups), nil, nil
			}},
		{name: "request_image", title: "Ask for a sandbox tool", write: true, check: (*turn).checkRequestImage,
			params: map[string]any{
				"tool":  map[string]any{"type": "string", "maxLength": policy.MaxToolName, "description": "Debian package or binary name"},
				"need":  map[string]any{"type": "string", "maxLength": policy.MaxToolNeed, "description": "what the project's cards need it for"},
				"image": str("image to add it to, none for one named after the tool")},
			required: []string{"tool", "need"},
			about:    "Ask for a tool card that adds a tool to one of the project's sandbox images.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.requestImage(in)
				return s, nil, err
			}},
		{name: "answer", title: "Answer a card", write: true, check: (*turn).checkAnswer, params: map[string]any{"task_id": taskParam, "text": textParam,
			"case_id": map[string]any{"type": "integer", "minimum": 1,
				"description": "a case's number, none for the card's own ask"},
			"action": map[string]any{"type": "string", "enum": actionNames(),
				"description": "the act this answer performs on the card's case, continue when none"},
			"choice":  str("The value of the choice you take on a human card's question. Put your note in `text`. Leave `action` out."),
			"files":   answerFilesParam(),
			"confirm": map[string]any{"type": "boolean", "description": "true runs an answer whose earlier call was held"},
			"args": map[string]any{"type": "object", "description": "action's arguments, none for retry and replan",
				"properties": map[string]any{
					"model":      map[string]any{"type": "string", "enum": []string{"same", "stronger", "cheaper"}, "description": "handover's model"},
					"action":     map[string]any{"type": "string", "enum": []string{"request_changes", "reject"}, "description": "deny_merge's request_changes returns the card to its agent, reject fails it"},
					"task_id":    map[string]any{"type": "string", "description": "card a dependency edge changes, none for this one"},
					"depends_on": map[string]any{"type": "string", "description": "card a dependency edge names: task id, issue number or console link"},
					"title":      str(writingguide.TitleLine),
					"why":        str(writingguide.WhyLine),
					"summary":    str(writingguide.SummaryLine),
					"body":       map[string]any{"type": "string", "description": "file_card's text, left out with title to retry a kept one"},
					"criterion":  map[string]any{"type": "string", "description": "answer_criteria's criterion"},
					"verdict":    map[string]any{"type": "string", "enum": []string{"met", "not_met", "waive"}, "description": "answer_criteria's verdict"},
					"holdouts":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "extra promises by number: those drop_promise drops, those return_test sends back, or every one of the ask, which settle keeps"}}},
			"decision": map[string]any{"type": "string", "enum": []string{plans.DecisionConfirm, factoryd.DecisionRevise, factoryd.DecisionKeep, factoryd.DecisionDrop},
				"description": "confirm accepts the plan, revise asks for changes in text"},
			"question":    map[string]any{"type": "integer", "description": "a plan question's number", "minimum": 1},
			"refutations": factoryd.RefutationsProperty,
			"holdout":     map[string]any{"type": "integer", "minimum": 1, "description": "an extra promise's number to keep or drop, reason in text"},
			"revision":    map[string]any{"type": "integer", "description": "plan's revision, for its questions and extra promises", "minimum": 1},
			"answers": map[string]any{"type": "array", "description": "every open question's answer at once",
				"items": map[string]any{"type": "object", "properties": map[string]any{
					"question": map[string]any{"type": "integer", "description": "question number", "minimum": 1},
					"choice":   map[string]any{"type": "integer", "description": "offered answer's number"},
					"text":     map[string]any{"type": "string", "description": "your words"},
					"decision": map[string]any{"type": "string", "enum": []string{plans.DecisionConfirm, factoryd.DecisionRevise},
						"description": "its decision when this one is the plan's confirmation"}},
					"required": []string{"question"}}}},
			required: []string{"task_id"},
			about:    "Answer a card's case or a plan's open questions, or confirm a plan by your own decision.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.answer(in)
				return note, nil, err
			}},
		{name: "comment", title: "Comment on a card", write: true, check: (*turn).checkComment,
			params: map[string]any{"task_id": taskParam, "text": textParam,
				"attachments": map[string]any{"type": "array", "maxItems": 4, "items": map[string]any{"type": "string"},
					"description": "thread's images to attach (img1, as their rows show)"}},
			required: []string{"task_id", "text"},
			about:    "Comment on a card's issue.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				ups, err := t.assets(in.Attachments)
				if err != nil {
					return "", nil, err
				}
				var assets, repository string
				if len(ups) > 0 {
					card, err := t.card(in)
					if err != nil {
						return "", nil, err
					}
					repo, err := kernel.SplitRepo(card.Repository)
					if err != nil {
						return "", nil, err
					}
					assets, repository = fmt.Sprintf("/api/v1/repos/%s/%s/issues/comments/", url.PathEscape(repo.Owner), url.PathEscape(repo.Name)), card.Repository
				}
				posted, note, err := t.c.doComment(t.r.Context(), t.a, in.TaskID, withAssets(in.Text, ups))
				if err == nil {
					note += t.c.uploadAssets(metrics.Detached(t.r.Context()), t.a, repository, fmt.Sprintf("%s%d/assets", assets, posted), ups)
				}
				return note, &inverse{"delete_comment", toolInput{TaskID: in.TaskID, N: int(posted)}}, err
			}},
		{name: "tell_card", title: "Tell a card", write: true, check: (*turn).checkTell, params: map[string]any{"task_id": taskParam, "text": textParam},
			required: []string{"task_id", "text"},
			about:    "Tell a card one text, routed by its state to its running or next session, merge request or question.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.runTellCard(in)
				return note, nil, err
			}},
		{name: "retry", title: "Retry a card", write: true, check: (*turn).checkRetry, params: map[string]any{"task_id": taskParam}, required: []string{"task_id"},
			about: "Start a failed card again once a work slot is free: a work card files once as its replacement, and a failed plan runs its last step again.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doRetry(t.r.Context(), t.a, in.TaskID)
				return note, nil, err
			}},
		{name: "request_changes", title: "Ask for changes to a plan", write: true, check: (*turn).checkRequestChanges, params: map[string]any{"task_id": taskParam, "text": textParam},
			required: []string{"task_id", "text"},
			about:    "Ask the planner for changes to a plan.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doRequestChanges(t.r.Context(), t.planActor(), in.TaskID, in.Text)
				return note, nil, err
			}},
		{name: "approve_merge", title: "Approve a merge", write: true, check: (*turn).checkMerge, params: map[string]any{"task_id": taskParam}, required: []string{"task_id"},
			about: "Approve a card's pending merge request: factoryd merges it.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doApprove(t.r.Context(), t.a, in.Request)
				return note, nil, err
			}},
		{name: "deny_merge", title: "Deny a merge", write: true, check: (*turn).checkMerge,
			params: map[string]any{"task_id": taskParam, "note": str("why"),
				"action": fallback("request_changes", enum("request_changes returns it to its agent, reject fails it", "request_changes", "reject"))},
			required: []string{"task_id", "note"},
			about:    "Deny a card's merge request with a reason, or close a pull request factoryd opened with it.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doDeny(t.r.Context(), t.a, in.Request, in.Action, in.Note)
				return note, nil, err
			}},
		{name: "rerun_checks", title: "Re-run a pull request's checks", write: true, check: (*turn).checkMerge, params: map[string]any{"task_id": taskParam}, required: []string{"task_id"},
			about: "Re-run the red checks of a pull request factoryd opened, from its pending merge request.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doRerun(t.r.Context(), t.a, in.Request)
				return note, nil, err
			}},
		{name: "answer_criteria", title: "Answer a plan's criteria", write: true, memberOnly: true, check: (*turn).checkCriteria,
			params: map[string]any{"task_id": taskParam,
				"action":    enum("met or not_met on a human row, waive any row, confirm", "waive", "confirm", "met", "not_met"),
				"criterion": str("criterion a waive, met or not_met names"),
				"reason":    str("a waive's or not_met's reason, a met's words, or a confirm's line that main meets the promises")},
			required: []string{"task_id", "action"},
			about:    "Decide a plan's criteria: the plan's ask, or its integration card's merge.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				switch in.Action {
				case "waive":
					note, err := t.c.doDecide(t.r.Context(), t.a, in.Request, in.Criterion, "waived", in.Reason)
					return note, nil, err
				case "confirm":
					note, err := t.c.doConfirmCriteria(t.r.Context(), t.a, in.Request, in.Reason)
					return note, nil, err
				}
				note, err := t.c.doDecide(t.r.Context(), t.a, in.Request, in.Criterion, in.Action, in.Reason)
				return note, nil, err
			}},
		{name: "set_accent", title: "Set a card's accent", write: true, check: (*turn).checkAccent,
			params:   map[string]any{"task_id": taskParam, "accent": enum("colour, empty removes it", append([]string{""}, kernel.Accents...)...)},
			required: []string{"task_id"},
			about:    "Set a card's colour label.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				was, err := t.c.doSetAccent(t.r.Context(), t.a, in.TaskID, in.Accent)
				return in.setNote("accent", was.IssueNumber, in.Accent), &inverse{"set_accent", toolInput{TaskID: in.TaskID, Accent: was.Accent}}, err
			}},
		{name: "invite", title: "Invite a human", write: true, check: (*turn).checkInvite,
			params: map[string]any{"login": str("Forgejo login")}, required: []string{"login"},
			about: "Make a Forgejo account a writer of the project's repository.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doInvite(t.r.Context(), t.a, in.Login)
				return note, nil, err
			}},
		{name: "github_export", title: "Export to GitHub", write: true, check: (*turn).checkExport,
			params: map[string]any{"remote": str("GitHub repository, owner/name"),
				"mode": fallback(factoryd.ModeMirror, enum("export mode", factoryd.ModeMirror, factoryd.ModePullRequests))},
			required: []string{"remote"},
			about:    "Export the project's repository to GitHub, in place of its last export.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				m, err := t.exportToken()
				if err != nil {
					return "", nil, err
				}
				note, err := t.c.doGithubExport(t.r.Context(), t.a, t.p, in.Remote, m.Username, m.Token, in.Mode)
				return note, nil, err
			}},
		{name: "github_sync", title: "Sync from GitHub", write: true, check: (*turn).checkSync, params: map[string]any{},
			about: "Bring the GitHub export's moved default branch back as a pull request to main.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doGithubSync(t.r.Context(), t.a, t.p)
				return note, nil, err
			}},
		{name: "close", title: "Close a card", write: true, check: (*turn).checkClose,
			params: map[string]any{"task_id": taskParam, "note": str("why, commented first")}, required: []string{"task_id"},
			about: "Close a card's issue, which ends the card.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				k, err := t.card(in)
				if err != nil {
					return "", nil, err
				}
				note, err := t.c.doClose(t.r.Context(), t.closeDecider(k), in.TaskID, in.Note)
				return note, nil, err
			}},
		{name: "edit", title: "Edit a card", write: true, check: (*turn).checkEdit,
			params: map[string]any{"task_id": taskParam, "title": str(writingguide.TitleLine), "why": str(writingguide.WhyLine), "summary": str(writingguide.SummaryLine),
				"body": str("new text, left out with the title to retry a kept edit")},
			required: []string{"task_id"},
			about:    "Edit a card's brief: a field left out keeps its value.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doEdit(t.r.Context(), t.a, in.TaskID, brief.Text{Title: in.Title, Why: in.Why, Summary: in.Summary, Body: in.Body})
				return note, nil, err
			}},
		{name: "give_room", title: "Give a card more room", write: true, check: (*turn).checkRoom,
			params: map[string]any{"task_id": taskParam,
				"sessions": fallback(1, map[string]any{"type": "integer", "minimum": 1, "maximum": cases.MaxRoomSessions,
					"description": "sessions' worth of time and money the card gets"}),
				"money": fallback(true, map[string]any{"type": "boolean", "description": "with the money for them, false for time and starts alone"}),
				"text":  textParam},
			required: []string{"task_id", "text"},
			about:    "Give a card more sessions' worth of time and money, at its stop or ahead of time.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				args := map[string]any{"sessions": in.Sessions, "money": in.Money}
				for k, v := range in.Shown {
					args[k] = v
				}
				note, err := t.c.doExtend(t.r.Context(), t.a, in.TaskID, args, in.Text)
				return note, nil, err
			}},
		{name: "set_dependency", title: "Set a dependency", write: true, check: (*turn).checkDependency,
			params: map[string]any{"task_id": taskParam, "depends_on": str("card it waits for: task id, issue number or console link"),
				"remove": map[string]any{"type": "boolean", "description": "removes the dependency"}},
			required: []string{"task_id", "depends_on"},
			about:    "Make a card wait until another is merged.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doSetDependency(t.r.Context(), t.a, in.TaskID, in.DependsOn, in.Remove)
				return note, &inverse{"set_dependency", toolInput{TaskID: in.TaskID, DependsOn: in.DependsOn, Remove: !in.Remove}}, err
			}},
		{name: "hold_card", title: "Hold a card", write: true, memberOnly: true, check: (*turn).checkHold,
			params: map[string]any{"task_id": taskParam,
				"release_card": str("card whose merge or done releases it, any plan"),
				"reason":       str("why the card waits, one line the board shows")},
			required: []string{"task_id", "reason"},
			about:    "Hold a queued or running card: a running one stops and keeps its work.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doHoldCard(t.r.Context(), t.a, in.TaskID, in.ReleaseCard, in.Reason)
				return note, nil, err
			}},
		{name: "release_hold", title: "Release a hold", write: true, memberOnly: true, check: (*turn).checkRelease,
			params: map[string]any{"task_id": taskParam}, required: []string{"task_id"},
			about: "End a card's hold: it queues for a work slot again.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doReleaseHold(t.r.Context(), t.a, in.TaskID)
				return note, nil, err
			}},
		{name: "replan", title: "Replan a card", write: true, check: (*turn).checkReplan,
			params: map[string]any{"task_id": taskParam, "note": str("why it goes back: the planner reads it"),
				"off_main": map[string]any{"type": "boolean", "description": "take the plan's merged cards off main first"}}, required: []string{"task_id", "note"},
			about: "Send a card or its plan back to the planner, which plans on top of what was built.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doReplan(t.r.Context(), t.planActor(), in.TaskID, in.Note, in.OffMain)
				return note, nil, err
			}},
		{name: "set_pool", title: "Set the pool", write: true, memberOnly: true, check: (*turn).checkPool,
			params: map[string]any{"action": enum("set the pool or top up the standing one", poolSet, poolTopUp),
				"eur":    map[string]any{"type": "number", "description": "the pool in EUR, or the raise on a top-up", "exclusiveMinimum": 0},
				"reason": str("why this number, one line")},
			required: []string{"action", "eur", "reason"},
			about:    "Set or top up the project's escalation pool by pull request on its file.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				ch := poolChange{action: in.Action, eur: in.EUR, reason: in.Reason}
				if t.pool != nil {
					// a confirmed press runs the captured change: the
					// operation, the reason and the source stay the row's,
					// the amount the one thing a correction changed
					ch.action, ch.reason, ch.source = t.pool.Action, t.pool.Reason, t.pool.Source
				} else {
					path := policy.ProjectFile(t.p.Name)
					_, source, present, err := t.c.infraFile(t.r.Context(), path)
					switch {
					case err != nil:
						return "", nil, err
					case !present:
						return "", nil, refuse(http.StatusNotFound, "There is no file "+path+" on infra's main.")
					}
					ch.source = source
				}
				res, err := t.c.doSetPool(t.r.Context(), t.p.Name, ch, t.a)
				if err != nil {
					return "", nil, err
				}
				return t.poolWords(res), nil, nil
			}},
		{name: "read_doc", title: "Read a document",
			params: map[string]any{"path": docPath, "find": str("lines holding this text, case-insensitive"),
				"from":  stepParam("first line to read"),
				"to":    stepParam("last line to read"),
				"regex": map[string]any{"type": "boolean", "description": "find is a regular expression"},
				"ask":   str("what a small digest answers (default the raw read)")},
			required: []string{"path"},
			about:    "Any file of the project's document repository with its base_sha256 and line count.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.docText(in)
				return s, nil, err
			}},
		{name: "write_doc", title: "Write a document", write: true, check: (*turn).checkDoc,
			params: map[string]any{"path": docWrite,
				"old":         str("passage to replace, as read"),
				"new":         str("passage replacing old, empty removes it"),
				"content":     str("a new file's content"),
				"base_sha256": str("read_doc's base_sha256")},
			required: []string{"path"},
			about:    "Commit an edit of one passage, or a new file, to the project's document repository.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doWriteDoc(t.r.Context(), t.a, t.cfg.DocRepo, t.p.Repository, in.Path, docEdit{Old: in.Old, New: in.New, Content: in.Content, Base: in.BaseSHA256})
				return note, nil, err
			}},
		{name: "show_doc", moves: true, title: "Show a document",
			params:   map[string]any{"path": docPath, "heading": str("heading to open at")},
			required: []string{"path"},
			about:    "Open a document of the project's document repository in the human's document view.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				repo, err := t.c.docRepoOf(t.cfg.DocRepo, in.Path)
				if err != nil {
					return "", nil, err
				}
				if _, _, present, err := t.c.docFile(t.r.Context(), repo, in.Path); err != nil {
					return "", nil, err
				} else if !present {
					tree, err := t.c.docTree(t.r.Context(), repo)
					if err != nil {
						return "", nil, err
					}
					return "", nil, refuse(http.StatusNotFound, fmt.Sprintf("There is no document %s on master. The nearest: %s.", in.Path, strings.Join(nearestDocs(tree, in.Path), ", ")))
				}
				t.viewEvent = map[string]any{"doc": in.Path}
				open := in.Path + " is open in your document view."
				if in.Heading != "" {
					t.viewEvent["heading"] = in.Heading
					open = fmt.Sprintf("%s is open in your document view, at %q.", in.Path, in.Heading)
				}
				return open, nil, nil
			}},
		{name: "set_autonomy", title: "Set the autonomy level", write: true, check: (*turn).checkAutonomy,
			params: map[string]any{"autonomy": enum("the autonomy state", policy.AutonomyStates...),
				"queue_cap": map[string]any{"type": "integer", "description": "how many cards may wait unstarted, unset keeps it", "minimum": 1}},
			required: []string{"autonomy"},
			about:    "Set the project's autonomy state and queue cap by pull request on its project file.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				if err := t.c.doSetAutonomy(t.r.Context(), t.p.Name, in.Autonomy, in.QueueCap, t.a); err != nil {
					return "", nil, err
				}
				return fmt.Sprintf("The project runs at %s now%s.", in.Autonomy, capNote(in.QueueCap)), nil, nil
			}},
		{name: "routines", title: "Read the routines",
			about: "The project's routines: each one's schedule, next run, last run and open card.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.routinesText()
				return s, nil, err
			}},
		{name: "routine_write", title: "Write a routine", write: true, check: checkRoutine("routine_write"),
			params: map[string]any{"name": routineName, "title": str(writingguide.TitleLine), "why": str(writingguide.WhyLine),
				"schedule": map[string]any{"type": "array", "description": "triggers that start a run, empty for Run now alone",
					"items": map[string]any{"type": "object", "description": "exactly one of cron, merges or on", "properties": map[string]any{
						"cron":   str("five fields in the factory's zone, day and weekday ANDed"),
						"merges": map[string]any{"type": "integer", "description": "a run every n merged cards of the project", "minimum": 1},
						"on":     enum("a run on each such event", policy.RoutineEvents...)}}},
				"files":      enum("what a run files", policy.FilesHuman, policy.FilesAgent, policy.FilesReport),
				"brief_text": str("card body, Markdown, unset keeps it and retries a kept call"),
				"while_open": enum("what a run does while the last card is open, unset keeps it", policy.WhileOpenHold, policy.WhileOpenFile),
				"missed":     enum("what a run does when the factory was down, unset keeps it", policy.MissedValues...),
				"tell":       enum("whether a filing tells the inbox, unset keeps it", policy.TellValues...)},
			required: []string{"name"},
			about:    "Create or change a project routine by pull request on its project file.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.writeRoutine(in)
				return s, nil, err
			}},
		{name: "routine_delete", title: "Delete a routine", write: true, check: checkRoutine("routine_delete"),
			params: map[string]any{"name": routineName}, required: []string{"name"},
			about: "Delete a project routine by pull request on its project file.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.deleteRoutine(in)
				return s, nil, err
			}},
		{name: "routine_run", title: "Run a routine now", write: true, check: (*turn).checkRoutineRun,
			params: map[string]any{"name": routineName}, required: []string{"name"},
			about: "Run a project routine now, as the board's Run now does.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doRoutineRun(t.r.Context(), t.a, t.p.Name, in.Name)
				return note, nil, err
			}},
		{name: "routine_skip", title: "Skip a routine's next run", write: true, check: (*turn).checkRoutineSkip,
			params:   map[string]any{"name": routineName, "undo": map[string]any{"type": "boolean", "description": "clears a pending skip"}},
			required: []string{"name"},
			about:    "Skip a project routine's next run, or undo a pending skip.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doRoutineSkip(t.r.Context(), t.a, t.p.Name, in.Name, in.SkipUndo)
				return note, nil, err
			}},
		{name: "notes_read", title: "Read the scratchpad",
			about: "The project's scratchpad, shared by every chat thread.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.notesText()
				return s, nil, err
			}},
		{name: "notes_write", title: "Write the scratchpad", write: true, check: (*turn).checkNotes,
			params: map[string]any{"text": str("a note to append"),
				"old": str("a passage to replace"), "new": str("passage replacing old, empty removes it")},
			about: "Append a note to the scratchpad, or replace one passage of it.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.writeNotes(in.Text, in.Old, in.New)
				return s, nil, err
			}},
		{name: "escalate", title: "Escalate to the humans", write: true, check: (*turn).checkEscalate,
			params: map[string]any{"ask": str("question the humans answer, left out to retry a kept ask"),
				"why":            str(writingguide.WhyLine),
				"info":           str("facts a reader needs, with what would change your mind"),
				"recommendation": str("answer you would pick and where you read it"),
				"choice":         str("which of choices you would pick, as written"),
				"choices": map[string]any{"type": "array", "minItems": 2, "maxItems": factoryd.MaxChoices, "items": map[string]any{"type": "string", "maxLength": writingguide.MaxChoice},
					"description": "answers the humans may press, each once"},
				"act":     str("command or press a human does that the factory cannot"),
				"task_id": str("card or plan the ask is about")},
			about: "Ask the humans for a decision, with its why and info.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.escalate(in)
				return s, nil, err
			}},
		{name: "attach_analysis", title: "Attach an analysis to an ask", write: true, check: (*turn).checkAnalysis,
			params: map[string]any{"task_id": taskParam,
				"found":          str("what you learned about the ask, facts with their numbers"),
				"recommendation": str("answer you would pick and where you read it")},
			required: []string{"task_id", "found"},
			about:    "Record what you found beside a card's open ask; it moves no case.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.attachAnalysis(in)
				return s, nil, err
			}},
		{name: handUpTool, title: "Hand a case to a human", write: true, check: (*turn).checkHandUp,
			params: map[string]any{"task_id": taskParam,
				"case_id": map[string]any{"type": "integer", "minimum": 1,
					"description": "the case your wake holds"},
				"found":          str("what you learned about the case, facts with their numbers"),
				"recommendation": str("answer you would pick and where you read it"),
				"recommended": map[string]any{"type": "object", "description": "what the human is asked to take: an action or a plan answer",
					"properties": map[string]any{
						"action": map[string]any{"type": "string", "enum": humanActionNames()},
						"args":   map[string]any{"type": "object", "description": "the action's arguments, in the form that answer or give_room accepts"},
						"answer": map[string]any{"type": "string", "description": "a plan question's choice, confirm or revise, or a human card's choice by its value"}}}},
			required: []string{"task_id", "found"},
			about:    "Hand the case your wake holds to a human, with what you found and recommend. It cannot be undone; `answer` decides it, your reasons in its text.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.handUpCase(in)
				return s, nil, err
			}},
		{name: "active_threads", title: "Read the project's threads",
			about: "The project's active threads, every human's with its owner named, then the scratchpad's tail.",
			run: func(t *turn, _ toolInput) (string, *inverse, error) {
				s, err := t.activeThreads()
				return s, nil, err
			}},
		{name: "chat_search", title: "Search the project's threads",
			params: map[string]any{"query": str("text to find, any case"),
				"thread": map[string]any{"type": "integer", "description": "number of one of your own threads, to search it alone", "minimum": 1}},
			required: []string{"query"},
			about:    "Search every thread of the project, every human's, for text, at most 20 hits.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.chatSearch(in); return s, nil, err }},
		{name: "inbox", title: "Read the inbox",
			params: map[string]any{"query": str("a word to filter by, 2 to 200 characters"),
				"before": map[string]any{"type": "integer", "description": "a row id: older rows, the open asks left out", "minimum": 1}},
			about: "The factory's thread: open asks first, then the newest rows, filtered by query, paged by before.",
			run:   func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.inboxText(in); return s, nil, err }},
		{name: "board_view", moves: true, title: "Board view",
			about:  "Works the board's view controls as a click does: menus, find, routines, card, theme.",
			params: boardViewParams(),
			run:    func(t *turn, in toolInput) (string, *inverse, error) { return t.setView(in, false) },
		},
		{name: "board_view_reset", moves: true, title: "Board view reset",
			about: "Resets the board's view controls and closes the drawer.",
			run:   func(t *turn, in toolInput) (string, *inverse, error) { return t.setView(toolInput{}, true) },
		},
		{name: "watch_card", moves: true, title: "Watch a card",
			params:   map[string]any{"task_id": taskParam},
			required: []string{"task_id"},
			about:    "Watch a card: its end wakes this thread.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.watchCard(in); return s, nil, err }},
		{name: "unwatch_card", moves: true, title: "End a watch",
			params:   map[string]any{"task_id": taskParam},
			required: []string{"task_id"},
			about:    "End this thread's watch on a card.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.unwatchCard(in); return s, nil, err }},
		{name: "set_timer", moves: true, title: "Set a timer",
			params: map[string]any{"minutes": map[string]any{"type": "integer", "description": "minutes from now", "minimum": 1, "maximum": 1440},
				"note":      map[string]any{"type": "string", "minLength": 1, "maxLength": timerNoteMax, "description": fmt.Sprintf("note the wake carries, at most %d characters", timerNoteMax)},
				"waits_for": enum("human needs an open ask of this thread", messenger.TimerWaits...),
				"task_id":   str("card it ends with: task id, issue number or link")},
			required: []string{"minutes", "note", "waits_for"},
			about:    "Wake this thread later with a note, at a time or after the human's answer once its ask closed.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.setTimer(in); return s, nil, err }},
		{name: "delete_comment", write: true, check: (*turn).checkCard, internal: true,
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				note, err := t.c.doDeleteComment(t.r.Context(), t.a, in.TaskID, int64(in.N))
				return note, nil, err
			}},
		{name: "analyze_image", title: "Look at an image",
			params: map[string]any{"name": str("image name, img1 as its row shows"),
				"ask": map[string]any{"type": "string", "maxLength": 2000, "description": "what to look for (default what the image shows)"}},
			required: []string{"name"},
			priced:   true,
			about:    "One look at an image a human sent: the vision model's answer to a question about it.",
			run:      func(t *turn, in toolInput) (string, *inverse, error) { s, err := t.lookImage(in); return s, nil, err }},
		{name: "read_attachment", title: "Read a sent document",
			params: map[string]any{"name": str("document name, doc1 as its row shows"), "find": str("lines holding this text, case-insensitive"),
				"from":  stepParam("first line to read"),
				"to":    stepParam("last line to read"),
				"regex": map[string]any{"type": "boolean", "description": "find is a regular expression"}},
			required: []string{"name"},
			about:    "A document a human sent, with its base_sha256 and line count.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.readAttachment(in)
				return s, nil, err
			}},
		{name: "summarize_attachment", title: "Summarise a sent document",
			params:   map[string]any{"name": str("document name, doc1 as its row shows"), "ask": str("what the summary answers (default what the document says)")},
			required: []string{"name"},
			priced:   true,
			about:    "One model call over a document a human sent: its answer to a question about it.",
			run: func(t *turn, in toolInput) (string, *inverse, error) {
				s, err := t.summarizeAttachment(in)
				return s, nil, err
			}},
	}
	tools = append(tools, chatTool{name: "ask", title: "Ask the human",
		params: map[string]any{"ask": str("question, with its state and numbers"),
			"choices": map[string]any{"type": "array", "minItems": 2, "maxItems": factoryd.MaxChoices, "items": map[string]any{"type": "string", "maxLength": writingguide.MaxChoice},
				"description": "answers the human may press"},
			"tool":   str("write tool the bound press runs, none for a plain ask"),
			"args":   map[string]any{"type": "object", "description": "bound tool's arguments as it reads them"},
			"choice": str("choice whose press runs the bound tool call")},
		required: []string{"ask", "choices"},
		about:    "Ask the thread's human a question with choices to press, where one choice may run a tool call.",
		run: func(t *turn, in toolInput) (string, *inverse, error) {
			s, err := t.askMember(in)
			return s, nil, err
		}})
	tools = append(tools, readReplyTool())
	slices.SortStableFunc(tools, func(a, b chatTool) int {
		return cmp.Compare(chatOrder(a.name), chatOrder(b.name))
	})
}

// chatOrder is name's place in policy.ChatTools, after them for a tool that
// no agent is offered.
func chatOrder(name string) int {
	if i := slices.Index(policy.ChatTools, name); i >= 0 {
		return i
	}
	return len(policy.ChatTools)
}

// imagesText is the project_images read: the project's pins in force,
// each with its tools, egress, short digest and key; its open tool cards;
// its cards that wait for an image, each with the image and its tool card.
func (t *turn) imagesText() (string, error) {
	ctx := t.r.Context()
	cards, err := t.c.cfg.Tasks.BoardTasks(ctx, t.p.Repository)
	if err != nil {
		return "", err
	}
	parks, err := t.c.cfg.Tasks.ProjectImageParks(ctx, t.p.Name)
	if err != nil {
		return "", err
	}
	var pinned, open, waiting []string
	for _, name := range slices.Sorted(maps.Keys(t.p.Images)) {
		pin := t.p.Images[name]
		egress := cmp.Or(strings.Join(pin.Egress, ", "), "none")
		pinned = append(pinned, fmt.Sprintf("  %s: tools %s; egress %s; digest %s; key %s", name, strings.Join(pin.Tools, ", "), egress, pin.Digest[:min(len(pin.Digest), len("sha256:")+12)], pin.Key))
	}
	issue := map[string]int64{}
	for _, k := range cards {
		issue[k.ID] = k.IssueNumber
		if k.ToolImage != "" && k.Status != "merged" {
			open = append(open, fmt.Sprintf("  #%d %s %q: %s", k.IssueNumber, k.ID, brief.CardTitle(k.Task), k.Status))
		}
	}
	for _, p := range parks {
		card, tool := p.Task, "no tool card"
		if n := issue[p.Task]; n > 0 {
			card = fmt.Sprintf("#%d %s", n, p.Task)
		}
		if p.ToolTask != "" {
			tool = fmt.Sprintf("tool card #%d", p.ToolIssue)
		}
		waiting = append(waiting, fmt.Sprintf("  %s: image %s, %s", card, p.Target, tool))
	}
	var b strings.Builder
	for i, part := range []struct {
		head  string
		lines []string
	}{{"Pinned images", pinned}, {"Open tool cards", open}, {"Cards in waiting-image", waiting}} {
		if i > 0 {
			b.WriteString("\n")
		}
		if len(part.lines) == 0 {
			b.WriteString(part.head + ": none.")
			continue
		}
		b.WriteString(part.head + ":\n" + strings.Join(part.lines, "\n"))
	}
	return b.String(), nil
}

// requestImage is request_image: the human's ask for a tool on the tool
// card of one of the project's images (factoryd's Runner.RequestImage),
// which it files or joins. A filing meets the chat's admission, as
// new_card's does, and is recorded as the chat's filing.
func (t *turn) requestImage(in toolInput) (string, error) {
	ctx, tool := t.r.Context(), strings.TrimSpace(in.Tool)
	admit := func(title string) error {
		return t.c.chatFiling(ctx, t.a, t.p, 0, func(tree policy.Tree) string {
			return factoryd.QueueRefusal(ctx, t.c.cfg.Tasks, tree, t.p.Repository, title)
		})
	}
	ask, err := t.c.cfg.RequestImage(ctx, t.p.Repository, tool, strings.TrimSpace(in.Need), strings.TrimSpace(in.Image), t.a.approver(), admit)
	var no factoryd.ErrImageRequest
	var admission *refusal
	switch {
	case errors.As(err, &admission):
		return "", err
	case errors.As(err, &no):
		return "", refuse(http.StatusConflict, string(no))
	case err != nil:
		log.Printf("console: the tool card of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		return "", refuse(http.StatusBadGateway, "The tool card could not be filed: "+errText(err)+". Ask again, or file the tool card by hand.")
	}
	card := ask.Card
	what := fmt.Sprintf("The ask joined tool card #%d %s %q, which no session has started.", card.IssueNumber, card.ID, brief.CardTitle(card))
	if ask.Filed {
		what = fmt.Sprintf("Filed tool card #%d %s %q.", card.IssueNumber, card.ID, brief.CardTitle(card))
		t.c.record(ctx, t.a, t.p.Repository, card.ID, card.IssueNumber, kernel.EventCardFiled,
			map[string]any{"track": card.Track, "title": brief.CardTitle(card), "image": ask.Target, "tool": tool})
	}
	return what + " After it merges, the factory builds, signs and pins the image; cards can then name it in image.", nil
}

// diffLimit bounds the diff the agent reads.
const diffLimit = 20 << 10

// diff is the diff of card in's pull request, read as the human: short
// read whole, long cut at 20 KB with the line to read on from, or its
// lines from..to as one numbered window under the same cap.
func (t *turn) diff(in toolInput) (string, error) {
	k, err := t.card(in)
	if err != nil {
		return "", err
	}
	if k.PRNumber == 0 {
		return "", noPullRequest(k)
	}
	repo, err := kernel.SplitRepo(k.Repository)
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "the task names no repository")
	}
	var raw []byte
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d.diff", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), k.PRNumber)
	if err := t.c.as(t.r.Context(), t.a.s, http.MethodGet, path, nil, http.StatusOK, &raw); err != nil {
		return "", &forgejoRefusal{what: "read the pull request's diff", err: err,
			say: "The diff could not be read: %s. Try the diff tool again, or open the pull request on Forgejo."}
	}
	if in.Ask != "" {
		label := fmt.Sprintf("the diff of task %s", k.ID)
		if len(raw) > diffLimit {
			label = fmt.Sprintf("%s (the first %s of %s)", label, imageSize(int64(diffLimit)), imageSize(int64(len(raw))))
			raw = raw[:diffLimit]
		}
		return t.withDigest(label, in.Ask, string(raw))
	}
	if s, ok := lineWindow(fmt.Sprintf("card #%d's diff", k.IssueNumber), raw, in.From, in.To, diffLimit); ok {
		return s, nil
	}
	if len(raw) > diffLimit {
		next := strings.Count(string(raw[:diffLimit]), "\n") + 1
		return string(raw[:diffLimit]) + fmt.Sprintf("\n(cut at 20 KB of %s bytes; read on from line %d)", answered(raw, len(raw)), next), nil
	}
	return string(raw), nil
}

// toolNotes are what the tools' sentences leave to the manual, each
// stated once.
var toolNotes = `  diff, pr, file and ci read Forgejo; alerts, resources, settings and policy read what their console pages show.
  card is a card's state in one call: status, gate, spend, sessions, model calls per alias, dependencies, the question it waits on, its pull request and requests, and which of pr, plan and session holds the rest.
  A card's sessions are numbered from 1, the first; n names one, the newest by default.
  new_card's tracks: the track decides the card's budget, its agent time and its line bound, and no later step decides it again. direct builds the change at once, within the direct track's line bound; the merge gate measures its final diff once, and no size asks a human. plan plans first and files the plan's cards as direct cards. human is a person's. A direct or plan card needs 1 to 10 acceptance tests, one line each, in acceptance. Its rung: cheap for routine, well-specified work, frontier for hard work, a plan or factoryd's own package; none is cheap. roadmap_item names the docs/roadmap.md item the card builds: the pull's own filings carry it, one card per item: a card that cites it holds it, open or done, unless it is closed or failed and refile_of names its issue, which takes the item over; a closed intake refuses it.
  github_export's mode mirror pushes main; pull_requests opens a GitHub pull request per merged card.
  answer takes a plan's open questions with the plan's revision, every one at once in answers; any other question takes text, one of its choices word for word or free.
  answer's action takes its args: handover a model, and retry and replan none.
  give_room gives a card sessions' worth of time and money, each raise worked out from the card's own sessions: at a cap it answers the stop, on a live card it gives room ahead of time, and at a question it is refused. On your own decision the month's escalation pool bounds it and counts it; once the human confirmed it, the pool does not. Its money never passes the project's money left this month.
  write_doc commits straight to master: an edit of one passage that is in the file once, or a new file.
  The scratchpad steers nothing: what becomes direction moves into the roadmap with write_doc.
  ask questions this conversation's human and ends the turn. The ask is open until the human presses a choice, a human writes in this thread, or a later ask replaces it.
  escalate asks the humans who are not in this conversation; a choice in their inbox or a reply in a thread of their own answers it.
  attach_analysis records what you found inside a card's open ask; the humans read it with the question, and no case moves.
  hand_up, in a wake that holds a case, hands that case to a human; answer decides it, your reasons in its text.
  inbox reads the factory's thread: what woke the agent and what waits on a human. Its first page holds every open ask, and before pages the other rows.
  analyze_image looks at an image a human sent, once per question; cite what you saw, and look again rather than guess. A human's image is spend they approved; the judgment budget still bounds the looks.
  read_attachment reads the thread's documents in chunks, never the whole file: the head first, then from and to, or find.
  for a long document, summarize_attachment first and read_attachment's ranges only where its answer points.
  file, diff, read_doc and session_step answer an ask with one small digest of the read; read the raw slice where its answer points.
  inspect runs each command in a fresh pod beside the project's gate, which ends with it: nothing a command writes is there for the next call, so clone and read in one command.
  for a file you cannot name, tree first and grep for its words.
  web_search and web_scrape spend the judgment budget per call: search wide, read a page only when its snippet promises, and name the url you scraped.
  research hands one question to a researcher on a cheaper tier: reach for it when a question needs many reads across the repository, the documents or the web; one grep or one file read is faster made directly.
`

func (t *turn) systemText() (string, error) {
	v, ok := t.c.inForce(t.r.Context())
	if !ok {
		return "", refuse(http.StatusInternalServerError, "no policy in force")
	}
	var b strings.Builder
	b.WriteString(manual.Loop + "; a human steers through the chat, and every tool here is one of the console's actions.\n\n")
	b.WriteString("Card flow:\n" + manual.Flow + "\nCard states:\n")
	for _, s := range cardfaces.Statuses {
		fmt.Fprintf(&b, "  %s: %s\n", s, cardfaces.StatusMeaning(s))
	}
	b.WriteString("\nGates:\n")
	proc, hasProc := v.Tree.Processes[t.p.Process]
	gateOrder := []string{gateresults.GateIntake, gateresults.GateSession}
	if hasProc {
		for _, s := range proc.Stages {
			gateOrder = append(gateOrder, s.Name)
		}
	}
	gateOrder = append(gateOrder, gateresults.GateHuman)
	for _, g := range gateOrder {
		fmt.Fprintf(&b, "  %s: %s\n", g, cardfaces.GateMeaning(g))
	}
	b.WriteString("\nPlans:\n" + manual.Plans)
	b.WriteString("\nSandbox images:\n" + manual.Images + "\n")
	b.WriteString("\nThe tools:\n" + toolNotes)
	b.WriteString("\nAutonomy states:\n")
	for _, s := range policy.AutonomyStates {
		fmt.Fprintf(&b, "  %s: %s\n", s, policy.AutonomyMeaning[s])
	}
	b.WriteString("\nProcess")
	if t.p.Process != "" {
		fmt.Fprintf(&b, " %s", t.p.Process)
	}
	b.WriteString(":\n")
	if hasProc {
		for _, name := range policy.TrackNames {
			if tr, ok := proc.Tracks.Track(name); ok {
				fmt.Fprintf(&b, "  track %s, class %s\n", name, tr.Class)
			}
		}
		fmt.Fprintf(&b, "  merge rule: %s\n", t.p.MergeRule)
	}
	fmt.Fprintf(&b, "  approvers: %s\n", strings.Join(v.ApproversOf(t.p.Repository), ", "))
	if _, eur := v.ProjectCap(t.p.Repository); !math.IsInf(eur, 1) {
		fmt.Fprintf(&b, "  project month cap: %s EUR\n", textutil.EUR(eur))
	}
	b.WriteString(limitLines(v.Tree.Document))
	fmt.Fprintf(&b, "\nChat bounds:\n  message size: %d KiB\n  model calls: as many as the task's budget holds\n", chatMessageMax>>10)
	return b.String(), nil
}

// limitLines are the policy's task budget and limits, one indented line
// each, as the manual's factory topic and the policy read show them.
func limitLines(d policy.Document) string {
	l := d.Limits
	checkIn := "none"
	if l.CheckIn > 0 {
		checkIn = l.CheckIn.String()
	}
	after, nudges := l.Nudge()
	return fmt.Sprintf("  task budget: %s EUR default, %s EUR maximum\n  sessions per card: %d\n  agent time: %s\n  check-in: %s\n"+
		"  check-in calls per conversation: %d\n  supervisor timeout: %s\n  returns before the stronger model: %d\n  steps per session: %d\n"+
		"  identical calls before a nudge: %d, nudges: %d\n  identical calls that trip the supervisor: %d\n",
		textutil.EUR(d.Budget.TaskDefaultEUR), textutil.EUR(d.Budget.TaskMaxEUR), l.Sessions, l.AgentTime, checkIn,
		l.CheckinCallCap(), l.SupervisorTimeout, l.StrongerAfter, l.StepCap(), after, nudges, l.SameCallAfter())
}
