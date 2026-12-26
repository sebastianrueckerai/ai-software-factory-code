package policy

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// SpendRailBegin and SpendRailEnd bracket the generated spend-rail table in
// the manual page. RewriteSpendRails replaces everything from the one line
// through the other.
const (
	SpendRailBegin = "<!-- spend-rail: begin -->"
	SpendRailEnd   = "<!-- spend-rail: end -->"
)

// spendRow is one authored row of the spend-rail table: the yaml key of a
// cap, what the cap stops, what 0 and an absent key read as, and the text
// the card and the agent see when it trips, quoted from the code.
type spendRow struct {
	key   string
	stops string
	zero  string
	trip  string
}

// spendRailRows is the catalogue of the flat caps, one row per key of
// limits, budget, escalation.pool, escalation.card_draw and
// chat.monthly_eur, in the schema's path order. The matrix rows beside it
// cover the blocks a row per key cannot state.
var spendRailRows = []spendRow{
	{"limits.sessions",
		"how many agent sessions a task gets before the ladder judges the stop at the round cap: its first rung reads the findings, and a human is asked after the rungs. A human may grant more",
		"0 is refused: \"policy: limits.sessions must be positive, is %d\". The key is required, absent never loads",
		"the card reads \"the session cap is reached: the findings go back to the loop and the ladder judges this stop\""},
	{"limits.agent_time",
		"the agent's working time across all sessions of a task. Waiting on checks or on a reviewer does not count. A class, process or project may set its own, the most specific wins",
		"0 is refused: \"policy: limits.agent_time must lie between 1m and 72h0m0s, is %s\"",
		"the session stops on \"the task's wall-clock cap is reached\" and the card reads \"the agent time is used up: the ladder judges this stop before a human is asked\""},
	{"limits.check_in",
		"how long a session runs before it must check in with the supervisor, at least 10m",
		"0 and absent read the same: no check-in. This is one of the caps a missing key reads as zero",
		"the session stops into a check-in conversation (trip kind check_in) whose own caps can send its ask to a human"},
	{"limits.supervisor_timeout",
		"one supervisor or review model call, 30s to 15m",
		"0 is refused: \"policy: limits.supervisor_timeout must lie between 30s and 15m0s, is %s\"",
		"the call is cut at the bound. A typed answer's first call cut there is asked once more at low thinking depth. When that call is cut too, the gate's reason reads \"the model did not answer within %s\". No line names it to the agent. It also bounds the gate activity SuperviseGate at the timeout plus two minutes"},
	{"limits.stronger_after",
		"how many returns from the same stage a task takes on its model before the next return climbs to the stronger rung",
		"0 and absent read the same: the first return climbs",
		"\"factoryd: this session continues on the stronger model, %s: %s. Carry on from where you are.\""},
	{"limits.steps",
		"one agent session's model turns (opencode's agent steps)",
		"0 and absent read DefaultSteps 200",
		"\"CRITICAL - MAXIMUM STEPS REACHED\" opens the message the harness appends at the cap, which the model's next call reads. The worker pod gets the cap as its STEPS env"},
	{"limits.nudge_after",
		"how many identical tool calls in a row (same tool, same input) earn the running session a message to change approach, at least 2",
		"0 and absent read DefaultNudgeAfter 3",
		"\"You repeated the same call %s (%s). Change approach, then continue.\""},
	{"limits.nudges",
		"how many nudge messages one repetition gets, at least 1. The next run of the same call trips the supervisor",
		"0 and absent read DefaultNudges 1",
		"after its nudges the same call trips: \"%s: the same call %d times in a row after %s\""},
	{"limits.same_call",
		"how many identical tool calls in one session, in a row or not, trip the same_call detector, at least 2 and above nudge_after",
		"0 and absent read DefaultSameCall 4",
		"in a row: \"%s: the same call %d times in a row after %s\". Across the session: \"tool %s called %d times with the same arguments %s after %s\""},
	{"limits.review_diff_kib",
		"the most diff, in KiB, one model review call reads, and the part size when a bigger diff reads in parts",
		"0 and absent read DefaultReviewDiffKiB 48",
		"no line the agent reads: the review reads a bigger diff in parts of this size, as many as it needs"},
	{"limits.checkin_calls",
		"how many model calls one check-in conversation gets. Every call carries the same tools, so the provider's cache keeps the prefix; the last one forces the answer tool, and an evidence tool it asks for instead runs nothing and gets one more call",
		"0 and absent read DefaultCheckinCalls 20",
		"\"check-in call cap reached after %d calls\", a failed check-in, the factory's own failure, under the reason kind checkin_call_cap: at a session's start the session runs unjudged, a scheduled check-in continues, any other opens a checkin_failed case"},
	{"limits.checkin_time",
		"how long one check-in conversation may run before it fails, which is the factory's own failure: at a session's start the session runs unjudged, a scheduled check-in continues, any other opens a checkin_failed case. Each call asks the output limit that fits a third of it, at most 16384 tokens (`factoryd.CallTokens`, 6516 at 10m)",
		"0 and absent read the per-call fallback: CheckinCallTime 90s for each of the call cap's calls, at most MaxCheckinTime 30m",
		"\"check-in time cap reached after %s\" with the cap as a duration string, under the reason kind checkin_time_cap"},
	{"limits.checkin_tail_kib",
		"the parent session record's tail cut into the check-in's statement",
		"0 and absent read DefaultCheckinTailKiB 24",
		"no trip: it shapes the statement the check-in reads"},
	{"limits.checkin_handover_chars",
		"the cap of a note that starts a session, a check-in's handover or a rung's or a human's answer (code-written parts after the note stay whole), matching the session's last-message cut",
		"0 and absent read DefaultCheckinHandoverChars 2000",
		"no trip: the handover note is cut at the cap"},
	{"limits.case_turn_time",
		"how long the project agent's turn on a case at rung 2 runs before its last call, 1m to 30m. That call offers only `answer` and `hand_up` and must call one, on the wake's text and the start of each result the turn read. A call cut at its output limit before it wrote anything is made again at low thinking depth. The last call follows when a call that already ran at low depth is cut again before it wrote anything, and a call runs at low depth after any cut or timeout of the turn. It follows a reply in text that leaves the case open too. A last call whose tool calls leave the case open gets another with their results, up to 5 more, such as after a refused `hand_up` or an answer held for its `confirm`; a case the last of them does not end goes to a human at once. Each call of the turn asks the output limit that fits a third of it, at most 16384 tokens (`factoryd.CallTokens`, 6516 at 10m)",
		"0 and absent read DefaultCaseTurnTime 10m",
		"the wake's first line reads \"This turn has %s; past it, its last call may only end the case.\", the last call reads \"This turn ends here, as %s: this is its last call.\", and a case it leaves open reads \"The factory agent did not answer: %s, and its last call %s.\""},
	{"limits.warn_at",
		"the percent of a card's budget spent when factoryd tells the running agent to wrap up and push, 1 to 99",
		"0 and absent read DefaultWarnAt 80",
		"\"factoryd: %.0f percent of this card's budget is spent, %s of %s EUR are left for its calls (the model review and the audit hold %s EUR of it). Finish what runs and end the session with your last message, so the factory pushes your work.\" A report session, which pushes nothing, as the prover's or a screening's, ends with \"File what you have now with the filing tool of your step: only what it files outlives the session.\""},
	{"limits.plan_warn_at",
		"the same for a planner session",
		"0 and absent read DefaultPlanWarnAt 67",
		"\"factoryd: %.0f percent of this card's budget is spent, %s of %s EUR are left for its calls (the model review and the audit hold %s EUR of it). File your answer now with the filing tool of your step, with what you have read: an answer filed late is better than none.\""},
	{"limits.no_push_spend",
		"the percent of what a card had left at a session's start that the session spends with nothing pushed, at which the session supervisor is called, 1 to 99",
		"0 and absent read DefaultNoPushSpend 60",
		"the supervisor is called on \"this session spent %s EUR of the %s EUR the card had left at its start (%.0f percent, the line is %.0f) and no work is pushed\""},
	{"limits.gate_reserve_eur",
		"the EUR held out of a card's budget for its gates: the whole of a model review and of an audit at the models the gates use. A session's calls fit budget - spent - this reserve; factoryd's gate calls see the full budget - spent",
		"0 and absent read DefaultGateReserveEUR 0.40",
		"the session's call is refused with decision refused_budget, the reason ending \"; the card spent %s EUR, and %s EUR is held for the review and the audit\". The card's money stop reads \"the remaining budget cannot fund a call\" with the state naming the spent and held EUR; the review and the audit run without a fund"},
	{"budget.task_default_eur",
		"a direct card's budget when its filer asks for none, and every card's the code files",
		"0 is refused: \"policy: budget.task_default_eur and task_max_eur must be positive\"",
		"a call the budget cannot fit meets the gateway's refusal, decision refused_budget"},
	{"budget.plan_eur",
		"a plan card's budget when its filer asks for none, and what a direct card turned plan-track is topped up to",
		"required; 0 and above task_max_eur are refused: \"policy: budget.plan_eur %g: want above 0 up to task_max_eur %g\"",
		"a call the budget cannot fit meets the gateway's refusal, decision refused_budget"},
	{"budget.task_max_eur",
		"the most a task may be given. A card's budget is its intake's ask cut at this",
		"0 is refused as task_default_eur's. A session floor above it is refused: \"policy: a session floor of %g exceeds budget.task_max_eur %g, which no card could fund\"",
		"the cut is silent. A floor above it refuses the whole file at load, so nothing runs"},
	{"budget.day_eur",
		"all tasks together per UTC day",
		"0 stops all spend. A negative one is refused: \"policy: budget.day_eur must not be negative (0 stops all spend)\"",
		"the gateway refuses with decision refused_day_cap. The card reads \"the day cap cannot fund a call: Answer, and the attempt waits on its own for the UTC day's headroom, or reset the day's count in the console's status panel, or raise the day cap in policy.yaml by a commit.\" with the state \"%s EUR of the day's %s EUR is free\""},
	{"budget.month_eur",
		"all tasks together per UTC calendar month; the same key in a project's file, projects/<project>.yaml, caps that project's tasks together",
		"0 stops all spend. A negative one is refused as the day's",
		"the gateway refuses with decision refused_month_cap, the reason ending \"; the month cap budget.month_eur in policy.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit\". The card reads \"the month cap cannot fund a call: Reset the month's count in the console's status panel, or raise the month cap in policy.yaml by a commit, and answer, or wait for the next UTC month and answer.\" The project cap, that same key, refuses with decision refused_project_cap, the reason ending \"; the project cap budget.month_eur in projects/<project>.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit\"; the card reads \"the project's month cap is reached\" and its ask \"The project's month cap is reached\""},
	{"budget.session_floor_cheap_eur",
		"the least free budget a session on the cheap rung needs to start",
		"0 and absent read the same: no floor beyond the session's opening calls. These are the caps a missing key reads as zero",
		"the card reads \"the remaining budget cannot fund a call: Raise the budget and answer, or close the card.\" with the state \"The card spent %s EUR of its %s EUR budget, %s EUR is held for the review and the audit, which need %s EUR\"; the board's ask names the amount to add"},
	{"budget.session_floor_frontier_eur",
		"the least free budget a session on the frontier rung (above the ladder's start) needs to start",
		"0 and absent read the same: no floor beyond the session's opening calls. This is one of the caps a missing key reads as zero",
		"the same card as the cheap rung's floor, the frontier floor weighed"},
	{"budget.premium_month_eur",
		"the calls on Premium together per UTC calendar month, inside the caps above",
		"0 and absent read the same: Premium has no cap of its own",
		"\"free headroom %s EUR (%s) fits %d of the call's %d output tokens after a request of %d bytes (%s %.0f prompt tokens); the premium cap budget.premium_month_eur in policy.yaml cannot pay for it\", decision refused_premium_cap. The gateway serves the call on Big instead, and a human resets the month's premium count in the console's status panel"},
	{"escalation.pool.sessions",
		"the sessions all escalation rungs together may grant in a project per UTC month",
		"0 and absent read the same: the part takes policy.yaml's figure, there 30 sessions",
		"\"the escalation pool leaves room for %s this month\""},
	{"escalation.pool.agent_time",
		"the agent time all escalation rungs together may extend in a project per UTC month",
		"0 and absent read the same: the part takes policy.yaml's figure, there 30h",
		"\"the escalation pool leaves room for %s this month\""},
	{"escalation.pool.eur",
		"the money all escalation rungs together may grant in a project per UTC month",
		"0 and absent read the same: the part takes policy.yaml's figure, there 60 EUR",
		"\"the escalation pool leaves room for %s this month\""},
	{"escalation.card_draw.sessions",
		"the sessions the code and the check-in may draw from the pool for one card over its whole life",
		"0 and absent read the same: the part takes policy.yaml's figure, there 2 sessions",
		"\"the card's draw bound leaves room for %s\""},
	{"escalation.card_draw.agent_time",
		"the agent time the code and the check-in may draw from the pool for one card over its whole life",
		"0 and absent read the same: the part takes policy.yaml's figure, there 1h",
		"\"the card's draw bound leaves room for %s\""},
	{"escalation.card_draw.eur",
		"the money the code and the check-in may draw from the pool for one card over its whole life",
		"0 and absent read the same: the part takes policy.yaml's figure, there 4 EUR",
		"\"the card's draw bound leaves room for %s\""},
	{"tracks.direct.line_bound",
		"the changed lines, added plus deleted, tests included, lock files left out, a direct card plans at most, plus the lines of its opened proofs",
		"required; 0 is refused: \"policy: tracks.direct.line_bound must be positive\"",
		"the track step and the planner size cards by it; no session check measures it, and the merge gate records each card's final diff against it"},
	{"tracks.plan.session_time",
		"the agent time of each planner session; a planning run holds at most 4",
		"required; 0 is refused: \"policy: tracks.plan.session_time must lie between 1m and 72h0m0s, is %s\"",
		"the session stops at its time, and the planning run asks a human for more room"},
	{"chat.monthly_eur",
		"the judgment budget: the project's chat task's budget each UTC month, which pays the chat, rung 1, rung 2, the check-in's judgment and the card editor",
		"0 and absent read the same: the policy's figure, which DefaultChat sets at 10",
		"a wake reads \"the chat of %s stands at its judgment budget of %s EUR: the judgment budget is used up\". The board shows \"the judgment budget is spent: the chat stands until it is raised or the month turns\". A chat call the budget cannot fit meets the gateway's refused_budget"},
}

// spendRailMatrix is the two matrix rows: one for every classes.<c>.tools
// block, one for envelope_default. A row per class or per resource would
// say the same thing many times, so each names the block.
var spendRailMatrix = []spendRow{
	{"classes.<c>.tools",
		"the gateway tools a task of the class may call: a paid tool with its per-task caps (max_requests, max_eur), a free tool as {}",
		"a tool the class does not list is not allowed at all, which is not a cap of 0. A paid tool's caps are refused at load when not positive",
		"the requests cap: \"%s: %d of %d calls used on %s: go on without it\", decision refused_tool_requests. The money cap: \"%s: %s EUR used and a worst case of %s EUR exceed the cap of %s EUR on %s by %s EUR: go on without it\", decision refused_tool_eur"},
	{"envelope_default",
		"what a project's tasks may commission in the agent cloud without a human: EUR per calendar month (reservations and accrued cost together), the server types, how many servers at once, the longest lease, the largest volume. It is also the most any project file's envelope may set",
		"monthly_eur 0 is refused at load: \"envelope_default.monthly_eur must be positive\". volume_max_gb 0 means no volumes",
		"\"pending human approval %d: the request is beyond the project's envelope (%s). Nothing was created or charged. Poll with resource_request_status (request_id %d); once approved, call commission_server again with the same arguments.\" with the violation, e.g. \"the project already holds %d of its %d servers\" or \"the reservation of %s EUR on top of %s EUR this month exceeds the envelope's %s EUR a month by %s EUR\""},
}

// SpendRailTable renders the manual's spend-rail section from the policy
// schema and the catalogue: one markdown row per key, the flat caps in the
// schema's path order then the two matrix rows, between the section's
// marker lines. A schema and a catalogue that disagree refuse the build.
func SpendRailTable() (string, error) {
	s, err := kindPolicy.schema()
	if err != nil {
		return "", err
	}
	keys, anchors, err := spendRailWalk(s)
	if err != nil {
		return "", err
	}
	rows, err := joinSpendRails(keys, anchors)
	if err != nil {
		return "", err
	}
	return string(renderSpendRails(rows)), nil
}

// RewriteSpendRails replaces the spend-rail section in doc, from its begin
// marker line through its end marker line, with the section this build
// renders. Either marker missing, or the end before the begin, is an error.
func RewriteSpendRails(doc []byte) ([]byte, error) {
	table, err := SpendRailTable()
	if err != nil {
		return nil, err
	}
	i, j := bytes.Index(doc, []byte(SpendRailBegin)), bytes.Index(doc, []byte(SpendRailEnd))
	if i < 0 || j < 0 {
		return nil, errors.New("spend rail: the document carries no spend-rail markers")
	}
	if j < i {
		return nil, errors.New("spend rail: the end marker stands before the begin marker")
	}
	rest := doc[j+len(SpendRailEnd):]
	if k := bytes.IndexByte(rest, '\n'); k >= 0 {
		rest = rest[k+1:]
	} else {
		rest = nil
	}
	out := make([]byte, 0, i+len(table)+len(rest))
	out = append(out, doc[:i]...)
	out = append(out, table...)
	return append(out, rest...), nil
}

// spendRailWalk reads the policy schema's spend-rail key paths: the
// property names of limits, budget, escalation.pool,
// escalation.card_draw, tracks.direct and tracks.plan, and chat.monthly_eur, each path's names in its
// PropertyOrder. It returns the flat keys in path order and the matrix
// anchors it found: a classes map whose Class schema has a tools property,
// and an envelope_default property.
func spendRailWalk(s *jsonschema.Schema) ([]string, []string, error) {
	if s == nil {
		return nil, nil, errors.New("spend rail: no policy schema")
	}
	prop := func(node *jsonschema.Schema, key string) (*jsonschema.Schema, error) {
		if node == nil || node.Properties[key] == nil {
			return nil, fmt.Errorf("spend rail: the policy schema has no %s", key)
		}
		return node.Properties[key], nil
	}
	var keys []string
	prefix := func(pre string, node *jsonschema.Schema) {
		for _, key := range node.PropertyOrder {
			keys = append(keys, pre+"."+key)
		}
	}
	limits, err := prop(s, "limits")
	if err != nil {
		return nil, nil, err
	}
	budget, err := prop(s, "budget")
	if err != nil {
		return nil, nil, err
	}
	escalation, err := prop(s, "escalation")
	if err != nil {
		return nil, nil, err
	}
	pool, err := prop(escalation, "pool")
	if err != nil {
		return nil, nil, err
	}
	draw, err := prop(escalation, "card_draw")
	if err != nil {
		return nil, nil, err
	}
	chat, err := prop(s, "chat")
	if err != nil {
		return nil, nil, err
	}
	if _, err := prop(chat, "monthly_eur"); err != nil {
		return nil, nil, err
	}
	prefix("limits", limits)
	prefix("budget", budget)
	prefix("escalation.pool", pool)
	prefix("escalation.card_draw", draw)
	tracks, err := prop(s, "tracks")
	if err != nil {
		return nil, nil, err
	}
	for _, track := range []string{"direct", "plan"} {
		node, err := prop(tracks, track)
		if err != nil {
			return nil, nil, err
		}
		prefix("tracks."+track, node)
	}
	keys = append(keys, "chat.monthly_eur")

	var anchors []string
	classes, err := prop(s, "classes")
	if err != nil {
		return nil, nil, err
	}
	if classes.AdditionalProperties != nil && classes.AdditionalProperties.Properties["tools"] != nil {
		anchors = append(anchors, "classes.<c>.tools")
	}
	if s.Properties["envelope_default"] != nil {
		anchors = append(anchors, "envelope_default")
	}
	return keys, anchors, nil
}

// joinSpendRails pairs the walked keys and matrix anchors with the
// catalogue and returns the rows to render, the flat rows in the keys'
// order then the matrix rows. A key on either side alone, or a matrix
// anchor the schema lacks, is an error naming it.
func joinSpendRails(keys, anchors []string) ([]spendRow, error) {
	byKey := make(map[string]spendRow, len(spendRailRows))
	for _, r := range spendRailRows {
		byKey[r.key] = r
	}
	var out []spendRow
	var errs []error
	for _, key := range keys {
		r, ok := byKey[key]
		if !ok {
			errs = append(errs, fmt.Errorf("spend rail: schema key %s has no catalogue row", key))
			continue
		}
		out = append(out, r)
	}
	for _, r := range spendRailRows {
		if !slices.Contains(keys, r.key) {
			errs = append(errs, fmt.Errorf("spend rail: catalogue row %s is not in the schema", r.key))
		}
	}
	for _, r := range spendRailMatrix {
		if !slices.Contains(anchors, r.key) {
			errs = append(errs, fmt.Errorf("spend rail: matrix anchor %s is not in the schema", r.key))
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return append(out, spendRailMatrix...), nil
}

// renderSpendRails writes rows as the marked markdown table, deterministic
// bytes.
func renderSpendRails(rows []spendRow) []byte {
	var b bytes.Buffer
	b.WriteString(SpendRailBegin + "\n")
	b.WriteString("| key | what it stops | 0 and absent read as | what it says when it trips |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	for _, r := range rows {
		b.WriteString("| " + strings.Join([]string{r.key, r.stops, r.zero, r.trip}, " | ") + " |\n")
	}
	b.WriteString(SpendRailEnd + "\n")
	return b.Bytes()
}
