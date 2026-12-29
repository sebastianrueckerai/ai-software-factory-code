package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// world seeds sf/code. Its done cards, with their life and their bucket:
//
//	k1  Sep 30 08:00 to Oct 2 09:00, 49 h, b5
//	k2  Oct 7 08:00 to Oct 8 09:00, 25 h, b6
//	k3  Oct 8 05:00 to Oct 9 09:00, 28 h, b6
//	kp  Sep 19 08:00 to Sep 20 15:00, 31 h, b3, the previous window
//
// kf failed Oct 6 08:00, kc is the chat task. The ledger, each row at noon:
//
//	k1  big 2.0 (Sep 30), review/big 0.6 and coding-cheap 3.0 (Oct 1) = 5.6
//	k2  big 2.2 (Oct 7)
//	kp  big 1.3 and tool web_scrape 0.20 (Sep 20) = 1.5
//	kc  Oct 7: small 1.0, vision 0.05, tools web_scrape 0.30, web_search 0.10,
//	    fal_run 0.05, replicate_predict 0.01
//
// sf/other holds o1, done Oct 2 with 99 EUR.
func world(t *testing.T) *factoryd.PGStore {
	s := factorydtest.Store(t, "metrics")
	put(t, s, card{id: "k1", repo: "sf/code", created: utc(9, 30, 8, 0), finished: utc(10, 2, 9, 0)})
	put(t, s, card{id: "k2", repo: "sf/code", created: utc(10, 7, 8, 0), finished: utc(10, 8, 9, 0)})
	put(t, s, card{id: "k3", repo: "sf/code", created: utc(10, 8, 5, 0), finished: utc(10, 9, 9, 0)})
	put(t, s, card{id: "kp", repo: "sf/code", created: utc(9, 19, 8, 0), finished: utc(9, 20, 15, 0)})
	put(t, s, card{id: "kf", repo: "sf/code", status: "failed", created: utc(10, 5, 8, 0), finished: utc(10, 6, 8, 0)})
	put(t, s, card{id: "kc", repo: "sf/code", kind: "chat", status: "running"})
	ledgerRow(t, s, "k1", "2026-09-30", "model", "big", 2.0)
	ledgerRow(t, s, "k1", "2026-10-01", "model", "review/big", 0.6)
	ledgerRow(t, s, "k1", "2026-10-01", "model", "coding-cheap", 3.0)
	ledgerRow(t, s, "k2", "2026-10-07", "model", "big", 2.2)
	ledgerRow(t, s, "kp", "2026-09-20", "model", "big", 1.3)
	ledgerRow(t, s, "kp", "2026-09-20", "tool", "web_scrape", 0.20)
	ledgerRow(t, s, "kc", "2026-10-07", "model", "small", 1.0)
	ledgerRow(t, s, "kc", "2026-10-07", "model", "vision", 0.05)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "web_scrape", 0.30)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "web_search", 0.10)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "fal_run", 0.05)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "replicate_predict", 0.01)
	put(t, s, card{id: "o1", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 2, 9, 0)})
	ledgerRow(t, s, "o1", "2026-10-02", "model", "big", 99)

	// Reverts: k1 Oct 3 bare, k2 Oct 10 refiled (alert fp-a raised again at its revert), kp Sep 25 bare.
	// Alerts: fp-p on kp Sep 19 20:00, fixed by kp; fp-a on k1 Oct 7 06:00, fixed by k2.
	exec(t, s, `UPDATE tasks SET reverted_at = $2 WHERE id = $1`, "k1", utc(10, 3, 10, 0))
	exec(t, s, `UPDATE tasks SET reverted_at = $2, alert_fingerprint = 'fp-a' WHERE id = $1`, "k2", utc(10, 10, 12, 0))
	exec(t, s, `UPDATE tasks SET reverted_at = $2, alert_fingerprint = 'fp-p' WHERE id = $1`, "kp", utc(9, 25, 10, 0))
	alertRow(t, s, "alert", "kp", "fp-p", utc(9, 19, 20, 0))
	alertRow(t, s, "alert", "k1", "fp-a", utc(10, 7, 6, 0))
	alertRow(t, s, "alert", "k2", "fp-a", utc(10, 10, 12, 0))
	alertRow(t, s, "escalation", "k3", "", utc(10, 8, 10, 0))

	// Diffs as files, insertions, deletions: k1 3/40/10, k2 5/120/30, k3 10/7/15, kp 2/9/4.
	for id, d := range map[string][3]int{"k1": {3, 40, 10}, "k2": {5, 120, 30}, "k3": {10, 7, 15}, "kp": {2, 9, 4}} {
		exec(t, s, `UPDATE tasks SET files = $2, insertions = $3, deletions = $4 WHERE id = $1`, id, d[0], d[1], d[2])
	}

	// Calls: k1 Oct 1 1000+200 tokens on anthropic 0.6 EUR, k2 Oct 7 3000+400 on anthropic 0.2
	// and a refused call of no deployment, kc Oct 7 on openrouter 0.4, kp Sep 20 500+100.
	for _, a := range []struct {
		task, deployment string
		at               time.Time
		prompt, output   int
		eur              float64
	}{
		{"k1", "anthropic", utc(10, 1, 10, 0), 1000, 200, 0.6},
		{"k2", "anthropic", utc(10, 7, 10, 0), 3000, 400, 0.2},
		{"k2", "", utc(10, 7, 11, 0), 0, 0, 5},
		{"kc", "openrouter", utc(10, 7, 12, 0), 9000, 900, 0.4},
		{"kp", "anthropic", utc(9, 20, 10, 0), 500, 100, 0.3},
	} {
		exec(t, s, `INSERT INTO audit (ts, task_id, decision, reason, deployment, prompt_tokens, output_tokens, call_cost_eur) VALUES ($1, $2, 'allowed', 'x', $3, $4, $5, $6)`,
			a.at, a.task, a.deployment, a.prompt, a.output, a.eur)
	}

	// Human acts: k1 button Oct 1, k2 chat Oct 7 and console Oct 8, a filing of no card Oct 9,
	// kp button Sep 19; the chat task's own chat act does not count.
	record(t, s, "sf/code", "k1", "card_commented", kernel.ViaButton, utc(10, 1, 10, 0), nil)
	record(t, s, "sf/code", "k2", "card_commented", kernel.ViaChat, utc(10, 7, 10, 0), nil)
	record(t, s, "sf/code", "k2", "card_commented", kernel.ViaConsole, utc(10, 8, 8, 0), nil)
	record(t, s, "sf/code", "", "card_filed", kernel.ViaWebhook, utc(10, 9, 12, 0), nil)
	record(t, s, "sf/code", "kc", "card_commented", kernel.ViaChat, utc(10, 7, 9, 0), nil)
	record(t, s, "sf/code", "kp", "card_commented", kernel.ViaButton, utc(9, 19, 9, 0), nil)

	// Statuses: k1 waits on a human Oct 1 15:00 to Oct 2 08:00 (17 h) and its first review
	// closes; k2 waits 09:00 to 11:00 (2 h) and its first review sends it back; kp waits on
	// its poster from Sep 19 12:00 to its end (27 h).
	for _, e := range []struct {
		task, status string
		at           time.Time
	}{
		{"k1", "running", utc(9, 30, 8, 0)}, {"k1", "waiting-human", utc(10, 1, 15, 0)}, {"k1", "running", utc(10, 2, 8, 0)},
		{"k1", "in-review", utc(10, 2, 8, 30)}, {"k1", "closing", utc(10, 2, 8, 50)},
		{"k2", "running", utc(10, 7, 8, 0)}, {"k2", "waiting-human", utc(10, 7, 9, 0)}, {"k2", "running", utc(10, 7, 11, 0)},
		{"k2", "in-review", utc(10, 7, 20, 0)}, {"k2", "running", utc(10, 7, 21, 0)}, {"k2", "in-review", utc(10, 8, 8, 0)}, {"k2", "closing", utc(10, 8, 8, 30)},
		{"kp", "running", utc(9, 19, 8, 0)}, {"kp", "waiting-poster", utc(9, 19, 12, 0)},
	} {
		record(t, s, "sf/code", e.task, kernel.EventTaskStatus, kernel.ViaFactoryd, e.at, map[string]any{"status": e.status})
	}

	// Cases, with their steps (rung, start, EUR) and draws:
	//
	//	c1  k1 Sep 30 13:00 to 18:00, rung 1; step 1 0.05
	//	c2  k1 Oct 1 14:00 to Oct 2 08:00, rung 3; steps 2 0.10, 3 from Oct 1 15:00; extended 1.5
	//	c3  k2 Oct 7 08:30 to 11:00, rung 3; step 3 from 09:00; funded 0.8
	//	c4  kf Oct 5 10:00, withdrawn Oct 6 08:00; step 2 0.30
	//	c5  k3 Oct 8 12:00, open
	//	c6  kp Sep 19 10:00 to 18:00, rung 0; step 0 0.02
	c1 := caseRow(t, s, "k1", "resolved", utc(9, 30, 13, 0), utc(9, 30, 18, 0), 1)
	step(t, s, c1, 1, utc(9, 30, 13, 5), 0.05)
	c2 := caseRow(t, s, "k1", "resolved", utc(10, 1, 14, 0), utc(10, 2, 8, 0), 3)
	step(t, s, c2, 2, utc(10, 1, 14, 5), 0.10)
	step(t, s, c2, 3, utc(10, 1, 15, 0), 0)
	record(t, s, "sf/code", "k1", kernel.EventCardExtended, kernel.ViaFactoryd, utc(10, 2, 8, 0), map[string]any{"case_id": c2, "amount_eur": 1.5})
	c3 := caseRow(t, s, "k2", "resolved", utc(10, 7, 8, 30), utc(10, 7, 11, 0), 3)
	step(t, s, c3, 3, utc(10, 7, 9, 0), 0)
	record(t, s, "sf/code", "k2", kernel.EventCardFunded, kernel.ViaFactoryd, utc(10, 7, 11, 0), map[string]any{"case_id": c3, "amount_eur": 0.8})
	c4 := caseRow(t, s, "kf", "withdrawn", utc(10, 5, 10, 0), utc(10, 6, 8, 0), -1)
	step(t, s, c4, 2, utc(10, 5, 10, 5), 0.30)
	caseRow(t, s, "k3", "open", utc(10, 8, 12, 0), time.Time{}, -1)
	c6 := caseRow(t, s, "kp", "resolved", utc(9, 19, 10, 0), utc(9, 19, 18, 0), 0)
	step(t, s, c6, 0, utc(9, 19, 10, 5), 0.02)

	// The factory's rolls: r0 live Sep 30; r1's two images live Oct 4 23:00 and Oct 5 01:00,
	// so the roll is live in b6; r2 live Oct 9.
	for _, r := range []struct {
		sha, image string
		live       time.Time
	}{{"r0", "factoryd", utc(9, 30, 10, 0)}, {"r1", "factoryd", utc(10, 4, 23, 0)}, {"r1", "gateway", utc(10, 5, 1, 0)}, {"r2", "factoryd", utc(10, 9, 10, 0)}} {
		exec(t, s, `INSERT INTO rolls (sha, pushed_at, applied_at, live_at, image, deployment) VALUES ($1, $2, $2, $2, $3, $3)`, r.sha, r.live, r.image)
	}

	// The project agent's tool calls: Oct 3 one of 6 s, Oct 7 two of 30 s and 90 s, Sep 20 one
	// of 60 s; a human's message and another project's call do not count.
	for _, m := range []struct {
		repo, role, calls string
		at                time.Time
	}{
		{"sf/code", "assistant", `[{"ms": 6000}]`, utc(10, 3, 10, 0)},
		{"sf/code", "assistant", `[{"ms": 30000}, {"ms": 90000}]`, utc(10, 7, 10, 0)},
		{"sf/code", "assistant", `[{"ms": 60000}]`, utc(9, 20, 10, 0)},
		{"sf/code", "user", `[{"ms": 60000}]`, utc(10, 7, 10, 0)},
		{"sf/other", "assistant", `[{"ms": 60000}]`, utc(10, 7, 10, 0)},
	} {
		exec(t, s, `INSERT INTO chat_messages (repository, login, role, tool_calls, at) VALUES ($1, 'x', $2, $3::jsonb, $4)`, m.repo, m.role, m.calls, m.at)
	}
	return s
}

// caseRow opens a case of task at opened, ended at resolved unless that is zero; rung -1 is
// no resolution.
func caseRow(t *testing.T, s *factoryd.PGStore, task, status string, opened, resolved time.Time, rung int) int64 {
	t.Helper()
	var id int64
	if err := s.DB().QueryRowContext(context.Background(), `INSERT INTO cases (task_id, repository, kind, state_key, status, problem, opened_at, resolved_at, resolution)
		VALUES ($1, 'sf/code', 'other', $2, $3, 'p', $4, $5, CASE WHEN $6::int >= 0 THEN jsonb_build_object('rung', $6::int) END) RETURNING id`,
		task, opened.String(), status, opened, nullTime(resolved), rung).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func nullTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}

func step(t *testing.T, s *factoryd.PGStore, caseID int64, rung int, started time.Time, eur float64) {
	t.Helper()
	exec(t, s, `INSERT INTO case_steps (case_id, rung, actor, started_at, cost_eur, outcome) VALUES ($1, $2, 'x', $3, $4, 'resolved')`, caseID, rung, started, eur)
}

// Every figure of the report computes from the factory's rows as a human reads it. Each
// value below is derived by hand from world's rows; the window's done cards are k1, k2
// and k3, the previous window's kp.
func TestEveryFigureOfTheWorld(t *testing.T) {
	r := reportOf(t, world(t), "sf/code")
	// creation to done: median of 49, 25, 28 h; kp 31 h; b5 49 h, b6 median of 25 and 28 h
	same(t, "card cycle", r.CardCycle, metrics.Figure{Value: 28 * hour, Prev: 31 * hour, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 31 * hour, 0, 49 * hour, 26.5 * hour}})
	// reverted done cards: k1 and k2 of 3; kp of 1; b5 k1 of 1, b6 k2 of k2 and k3
	same(t, "change failure", r.ChangeFailure, metrics.Figure{Value: 2.0 / 3, Prev: 1, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 1, 0, 1, 0.5}})
	// k1 bare, k2 refiled; kp bare; by the revert's week: kp b4, k1 b5, k2 b6
	same(t, "reverted and refiled", r.RevertedRefiled, metrics.RevertedRefiled{Reverted: 1, Refiled: 1, Prev: [2]float64{1, 0}, Has: true,
		Weeks: [7]float64{0, 0, 0, 0, 1, 1, 1}})
	// fp-a Oct 7 06:00 to k2 done Oct 8 09:00, 27 h; the refiled fp-a has no fix after it;
	// fp-p Sep 19 20:00 to kp done Sep 20 15:00, 19 h
	same(t, "time to restore", r.TimeToRestore, metrics.Figure{Value: 27 * hour, Prev: 19 * hour, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 19 * hour, 0, 0, 27 * hour}})
	// (1200 + 3400) tokens over 3 cards, the chat task's left out; 600 over kp; b5 1200, b6 3400 / 2
	same(t, "tokens per card", r.TokensPerCard, metrics.Figure{Value: 4600.0 / 3, Prev: 600, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 600, 0, 1200, 1700}})
	// anthropic 0.6 + 0.2, openrouter 0.4 (the chat task's calls count), of 1.2
	same(t, "served by", r.ServedBy, []metrics.MixShare{{Alias: "anthropic", Share: 200.0 / 3}, {Alias: "openrouter", Share: 100.0 / 3}})
	// 4 acts over 3 cards; kp 1 over 1; b5 1 over k1, b6 3 over k2 and k3
	same(t, "interventions", r.Interventions, metrics.Figure{Value: 4.0 / 3, Prev: 1, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 1, 0, 1, 1.5}})
	// k3 of 3 escalated; kp not; b6 k3 of k2 and k3
	same(t, "escalated share", r.EscalatedShare, metrics.Figure{Value: 1.0 / 3, Prev: 0, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 0, 0, 0, 0.5}})
	// cases of the ended cards k1 (c1, c2), k2 (c3), k3 (c5), kf (c4): 5 over 4; kp 1 over 1;
	// b5 2 over k1, b6 3 over k2, k3 and kf
	same(t, "cases per card", r.CasesPerCard, metrics.Figure{Value: 1.25, Prev: 1, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 1, 0, 2, 1}})
	// ended c1 rung 1, c2 and c3 rung 3, c4 withdrawn; c6 rung 0; below the human by week:
	// b3 c6, b5 c1 of c1 and c2, b6 none of c3 and c4
	same(t, "cases by rung", r.CasesByRung, metrics.CasesByRung{Rung: [4]float64{0, 0.25, 0, 0.5}, Withdrawn: 0.25,
		Prev: [5]float64{1, 0, 0, 0, 0}, Has: true, Weeks: [7]float64{0, 0, 0, 1, 0, 0.5, 0}})
	// first rung 3 step to the end: c2 17 h, c3 2 h, median 9.5 h; no human step before
	same(t, "human wait", r.HumanWait, metrics.Figure{Value: 9.5 * hour, Has: true,
		Weeks: [7]float64{0, 0, 0, 0, 0, 17 * hour, 2 * hour}})
	// after: k1's Oct 1 rows 0.6 + 3.0 after c1 and before c2 opened, k2's 2.2 after c3; kp's
	// 1.5 after c6. resolve: steps 0.05 + 0.10, extended 1.5, funded 0.8, the withdrawn c4's
	// 0.30 left out; c6's step 0.02
	same(t, "case money", r.CaseMoney, metrics.CaseMoneyFigure{AfterEUR: 5.8, ResolveEUR: 2.45, Prev: [2]float64{1.5, 0.02}, Has: true, PrevHas: true})
	// waiting on a human over the cards' lives: (17 + 2 + 0) h of (49 + 25 + 28) h; kp 27 of 31 h;
	// b5 k1 17 of 49, b6 2 of 53
	same(t, "human blocked", r.HumanBlocked, metrics.Figure{Value: 19.0 / 102, Prev: 27.0 / 31, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 27.0 / 31, 0, 17.0 / 49, 2.0 / 53}})
	// first reviews: k1 closes, k2 goes back; k3 and kp had none; by the first review's week
	same(t, "review acceptance", r.ReviewAcceptance, metrics.Figure{Value: 0.5, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 0}})
	// rolls by their last image live: r0 b5, r1 and r2 b6
	same(t, "self deploys", r.SelfDeploys, metrics.Figure{Value: 2, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 2}})
	// medians of 3, 5, 10 files, 40, 120, 7 insertions, 10, 30, 15 deletions; kp 2, 9, 4;
	// files b5 3, b6 median of 5 and 10
	same(t, "diff size", r.DiffSize, metrics.DiffSize{Files: 5, Insertions: 40, Deletions: 15, Prev: [3]float64{2, 9, 4}, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 2, 0, 3, 7.5}})
	// 3 calls of 6 + 30 + 90 s = 2.1 min; Sep 20 1 call of 1 min; b5 1, b6 2
	same(t, "chat tool work", r.ChatWork, metrics.ChatWork{Calls: 3, Minutes: 2.1, PrevCalls: 1, PrevMinutes: 1, Weeks: [7]float64{0, 0, 0, 1, 0, 1, 2}})
}

// A card that a revert closed after its merge landed and failed: the change
// failure counts it, and the cards done do not. A card closed with no revert
// counts in neither.
func TestACardThatARevertClosedCountsAsAChangeThatFailed(t *testing.T) {
	s := world(t)
	put(t, s, card{id: "kr", repo: "sf/code", status: "closed", created: utc(10, 8, 5, 0), finished: utc(10, 9, 9, 0)})
	put(t, s, card{id: "kx", repo: "sf/code", status: "closed", created: utc(10, 8, 5, 0), finished: utc(10, 9, 9, 0)})
	exec(t, s, `UPDATE tasks SET reverted_at = $2 WHERE id = $1`, "kr", utc(10, 9, 9, 0))
	r := reportOf(t, s, "sf/code")
	// k1, k2 and kr of k1, k2, k3 and kr; b6 k2 and kr of k2, k3 and kr
	same(t, "change failure", r.ChangeFailure, metrics.Figure{Value: 3.0 / 4, Prev: 1, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 1, 0, 1, 2.0 / 3}})
	// kr is a second bare revert, in b6 beside k2
	same(t, "reverted and refiled", r.RevertedRefiled, metrics.RevertedRefiled{Reverted: 2, Refiled: 1, Prev: [2]float64{1, 0}, Has: true,
		Weeks: [7]float64{0, 0, 0, 0, 1, 1, 2}})
	if r.Throughput.Value != 3 {
		t.Fatalf("%v cards done, want k1, k2 and k3", r.Throughput.Value)
	}
}
