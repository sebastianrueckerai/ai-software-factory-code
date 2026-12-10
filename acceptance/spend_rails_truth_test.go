package acceptance

// The row-truth test of the spend-rail plan (plan #1548, card 4): beside
// the drift tests in spend_rails_test.go, which hold the table's shape,
// TestAccRowTruthAllCaps holds the rows whose zero or trip column quotes
// code text to the code's real strings, in the four tables the plan
// named: wantTrip (the trip text), wantText (the zero column's text),
// zeroNamed (the caps a missing key reads as zero) and refused (the
// gateway's decision constants). Every string here was traced to the
// code before it landed - policy.go's validate lines, holds.go's
// refusals, escalation.go's defaults, store.go's draw bounds,
// workflow_stages.go's and supervise.go's and limits.go's stops,
// activities.go's and question.go's cap cards, checkin.go's stops,
// wake.go's and wakes.go's chat budget, the board template, the step-cap
// marker opencode_record_test.go pins, and cloud.go's and agent.go's
// envelope template. Where a row and the code disagree the code is
// right: the catalogue row in internal/policy/manual.go was fixed and
// the page regenerated, never this test weakened. limits.supervisor_calls
// quotes a validate line but decides nothing today, so it stays with the
// judgement; the rows that quote nothing (limits.check_in,
// limits.review_diff_kib, the check-in shapers, limits.checkin_sessions,
// budget.session_floor_frontier_eur) do too - the first and last of those
// by their place in zeroNamed.

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// zeroNamed are the caps the page marks as one a missing key reads as
// zero: limits.check_in (policy.go: no check-in) and the two session
// floors (no floor beyond the opening calls). No other row may claim it.
var zeroNamed = []string{
	"limits.check_in", "budget.session_floor_cheap_eur", "budget.session_floor_frontier_eur",
}

// refused names the decision constants of internal/policy/holds.go a
// row's trip column carries where the gateway decides; the tool caps'
// two are literals of FitTool, not constants, so they stand as strings.
var refused = map[string][]string{
	"limits.gate_reserve_eur":  {policy.RefusedBudget},
	"budget.task_default_eur":  {policy.RefusedBudget},
	"budget.plan_eur":          {policy.RefusedBudget},
	"budget.day_eur":           {policy.RefusedDayCap},
	"budget.month_eur":         {policy.RefusedMonthCap, policy.RefusedProjectCap},
	"budget.premium_month_eur": {policy.RefusedPremiumCap},
	"chat.monthly_eur":         {policy.RefusedBudget},
	"classes.<c>.tools":        {"refused_tool_requests", "refused_tool_eur"},
}

// wantTrip is the code's real text each row's trip column must quote.
var wantTrip = map[string][]string{
	"limits.sessions":           {`"the session cap is reached: the findings go back to the loop and the ladder judges this stop"`},
	"limits.agent_time":         {`"the task's wall-clock cap is reached"`, `"the agent time is used up: the ladder judges this stop before a human is asked"`},
	"limits.supervisor_timeout": {`"the model did not answer within %s"`}, // supervisor.go's answerTimeout; no line names it to the agent
	"limits.stronger_after":     {`"factoryd: this session continues on the stronger model, %s: %s. Carry on from where you are."`},
	"limits.steps":              {`"CRITICAL - MAXIMUM STEPS REACHED"`},
	"limits.nudge_after":        {`"You repeated the same call %s (%s). Change approach, then continue."`},
	"limits.nudges":             {`"%s: the same call %d times in a row after %s"`},
	"limits.same_call":          {`"%s: the same call %d times in a row after %s"`, `"tool %s called %d times with the same arguments %s after %s"`},
	"limits.checkin_calls":      {`"check-in call cap reached after %d calls"`},
	"limits.checkin_time":       {`"check-in time cap reached after %s"`},
	"limits.warn_at":            {`"factoryd: %.0f percent of this card's budget is spent, %s of %s EUR are left for its calls (the model review and the audit hold %s EUR of it). Finish what runs and end the session with your last message, so the factory pushes your work."`},
	"limits.plan_warn_at":       {`"factoryd: %.0f percent of this card's budget is spent, %s of %s EUR are left for its calls (the model review and the audit hold %s EUR of it). File your answer now with the filing tool of your step, with what you have read: an answer filed late is better than none."`},
	"limits.gate_reserve_eur":   {`"; the card spent %s EUR, and %s EUR is held for the review and the audit"`, "refused_budget"},
	"limits.no_push_spend":      {`"this session spent %s EUR of the %s EUR the card had left at its start (%.0f percent, the line is %.0f) and no work is pushed"`},
	"budget.task_default_eur":   {"refused_budget"},
	"budget.plan_eur":           {"refused_budget"},
	"budget.task_max_eur":       nil, // the cut is silent; only the load refuses
	"tracks.direct.line_bound":  nil, // the supervisor's size trip quotes no line of its own
	"tracks.plan.session_time":  nil, // the session ends at its time without a line naming the key
	"budget.day_eur": {`"the day cap cannot fund a call: Answer, and the attempt waits on its own for the UTC day's headroom, or reset the day's count in the console's status panel, or raise the day cap in policy.yaml by a commit."`,
		`"%s EUR of the day's %s EUR is free"`},
	"budget.month_eur": {`"; the month cap budget.month_eur in policy.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"`,
		`"the month cap cannot fund a call: Reset the month's count in the console's status panel, or raise the month cap in policy.yaml by a commit, and answer, or wait for the next UTC month and answer."`,
		`"; the project cap budget.month_eur in projects/<project>.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"`,
		`"the project's month cap is reached"`, `"The project's month cap is reached"`},
	"budget.session_floor_cheap_eur": {`"the remaining budget cannot fund a call: Raise the budget and answer, or close the card."`,
		`"The card spent %s EUR of its %s EUR budget, %s EUR is held for the review and the audit, which need %s EUR"`},
	"budget.premium_month_eur": {`"free headroom %s EUR (%s) fits %d of the call's %d output tokens after a request of %d bytes (%s %.0f prompt tokens); the premium cap budget.premium_month_eur in policy.yaml cannot pay for it"`},
	"chat.monthly_eur": {`"the chat of %s stands at its judgment budget of %s EUR: the judgment budget is used up"`,
		`"the judgment budget is spent: the chat stands until it is raised or the month turns"`},
	"escalation.pool.sessions":        {`"the escalation pool leaves room for %s this month"`},
	"escalation.pool.agent_time":      {`"the escalation pool leaves room for %s this month"`},
	"escalation.pool.eur":             {`"the escalation pool leaves room for %s this month"`},
	"escalation.card_draw.sessions":   {`"the card's draw bound leaves room for %s"`},
	"escalation.card_draw.agent_time": {`"the card's draw bound leaves room for %s"`},
	"escalation.card_draw.eur":        {`"the card's draw bound leaves room for %s"`},
	"classes.<c>.tools": {`"%s: %d of %d calls used on %s: go on without it"`,
		`"%s: %s EUR used and a worst case of %s EUR exceed the cap of %s EUR on %s by %s EUR: go on without it"`},
	"envelope_default": {`"pending human approval %d: the request is beyond the project's envelope (%s). Nothing was created or charged. Poll with resource_request_status (request_id %d); once approved, call commission_server again with the same arguments."`,
		`"the project already holds %d of its %d servers"`,
		`"the reservation of %s EUR on top of %s EUR this month exceeds the envelope's %s EUR a month by %s EUR"`},
}

// wantText is the zero column's text: the validate line, the load
// refusal or the default a 0 or absent key reads as, each traced to
// policy.go's validate, escalation.go's defaults or policy.go's
// Default* constants. The zero-named caps carry no text: their zero
// column's claim is zeroNamed's alone.
var wantText = map[string][]string{
	"limits.sessions":                 {`"policy: limits.sessions must be positive, is %d"`},
	"limits.agent_time":               {`"policy: limits.agent_time must lie between 1m and 72h0m0s, is %s"`},
	"limits.supervisor_timeout":       {`"policy: limits.supervisor_timeout must lie between 30s and 15m0s, is %s"`},
	"limits.stronger_after":           {"the first return climbs"},
	"limits.steps":                    {"DefaultSteps 200"},
	"limits.nudge_after":              {"DefaultNudgeAfter 3"},
	"limits.nudges":                   {"DefaultNudges 1"},
	"limits.same_call":                {"DefaultSameCall 4"},
	"limits.checkin_calls":            {"DefaultCheckinCalls 20"},
	"limits.checkin_time":             {"CheckinCallTime 90s", "MaxCheckinTime 30m"},
	"limits.warn_at":                  {"DefaultWarnAt 80"},
	"limits.plan_warn_at":             {"DefaultPlanWarnAt 67"},
	"limits.no_push_spend":            {"DefaultNoPushSpend 60"},
	"limits.gate_reserve_eur":         {"DefaultGateReserveEUR 0.40"},
	"budget.task_default_eur":         {`"policy: budget.task_default_eur and task_max_eur must be positive"`},
	"budget.plan_eur":                 {`"policy: budget.plan_eur %g: want 0 (task_default_eur) up to task_max_eur %g"`},
	"tracks.direct.line_bound":        {`"policy: tracks.direct.line_bound must be positive"`},
	"tracks.plan.session_time":        {"20m", `"policy: tracks.plan.session_time must not be negative"`},
	"budget.task_max_eur":             {`"policy: a session floor of %g exceeds budget.task_max_eur %g, which no card could fund"`},
	"budget.day_eur":                  {`"policy: budget.day_eur must not be negative (0 stops all spend)"`},
	"budget.month_eur":                {"refused as the day's"},
	"budget.premium_month_eur":        {"Premium has no cap of its own"},
	"chat.monthly_eur":                {"DefaultChat sets at 10"},
	"escalation.pool.sessions":        {"there 30 sessions"},
	"escalation.pool.agent_time":      {"there 30h"},
	"escalation.pool.eur":             {"there 60 EUR"},
	"escalation.card_draw.sessions":   {"there 2 sessions"},
	"escalation.card_draw.agent_time": {"there 1h"},
	"escalation.card_draw.eur":        {"there 4 EUR"},
	"classes.<c>.tools":               {"refused at load when not positive"},
	"envelope_default":                {`"envelope_default.monthly_eur must be positive"`, "volume_max_gb 0 means no volumes"},
}

// TestAccRowTruthAllCaps holds the doc's quoting rows to the code's real strings. Every entry row
// carries its wantTrip quotes and wantText, every zero-named cap's zero column names what a missing key reads as, and the tables agree.
func TestAccRowTruthAllCaps(t *testing.T) {
	rows, byKey := readManualSpendRails(t)
	if len(wantTrip) != 32 || len(wantText) != 31 || len(zeroNamed) != 3 {
		t.Fatalf("the row-truth tables hold %d trip, %d text and %d zero-named keys, want 32, 31 and 3",
			len(wantTrip), len(wantText), len(zeroNamed))
	}
	for key, trips := range wantTrip {
		row, ok := byKey[key]
		if !ok {
			t.Errorf("the page holds no row %s", key)
			continue
		}
		for _, want := range trips {
			if !strings.Contains(row.cells[2], want) {
				t.Errorf("the row %s's trip column lacks %s", key, want)
			}
		}
		for _, decision := range refused[key] {
			if !strings.Contains(row.cells[2], decision) {
				t.Errorf("the row %s's trip column lacks the decision %s", key, decision)
			}
		}
	}
	for key, texts := range wantText {
		row, ok := byKey[key]
		if !ok {
			t.Errorf("the page holds no row %s", key)
			continue
		}
		for _, want := range texts {
			if !strings.Contains(row.cells[1], want) {
				t.Errorf("the row %s's zero column lacks %s", key, want)
			}
		}
	}
	for _, key := range zeroNamed {
		row, ok := byKey[key]
		if !ok {
			t.Errorf("the page holds no row %s", key)
			continue
		}
		if !strings.Contains(row.cells[1], "a missing key reads as zero") {
			t.Errorf("the row %s's zero column does not name the cap a missing key reads as zero", key)
		}
	}
	for _, row := range rows {
		if strings.Contains(row.cells[1], "a missing key reads as zero") && !slices.Contains(zeroNamed, row.key) {
			t.Errorf("the row %s claims a missing key reads as zero, which it does not", row.key)
		}
	}
	for key := range refused {
		if _, ok := wantTrip[key]; !ok {
			t.Errorf("the refused table names %s, which holds no trip entry", key)
		}
	}
	for key := range wantText {
		if _, ok := wantTrip[key]; !ok {
			t.Errorf("the wantText table names %s, which holds no trip entry", key)
		}
		if slices.Contains(zeroNamed, key) {
			t.Errorf("the wantText table names %s, which a missing key reads as zero", key)
		}
	}
	// the zero-named caps that quote (the cheap floor) are entries; the
	// rest (check_in, the frontier floor) quote nothing and stay out
	for _, key := range zeroNamed {
		if _, ok := wantTrip[key]; ok != (key == "budget.session_floor_cheap_eur") {
			t.Errorf("the zero-named cap %s holds a trip entry but should not, or the other way", key)
		}
	}
}
