package messenger_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/discordtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telegramtest"
)

// deliverWhen is the time every inbox row of the rig is born at.
var deliverWhen = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

// deliverRig is a store with the project demo (sf/code) and other (sf/other),
// the cards T-1 (no issue, waiting for a human) and T-7 (issue 7), and fake
// Telegram and Discord APIs.
type deliverRig struct {
	t   *testing.T
	ctx context.Context
	s   *factoryd.PGStore
	tg  *telegramtest.Server
	dc  *discordtest.Server
	// tree is the policy the rig recorded.
	tree policy.Tree
}

func newDeliverRig(t *testing.T, name string) *deliverRig {
	t.Helper()
	r := &deliverRig{t: t, ctx: context.Background(), tg: telegramtest.New(t), dc: discordtest.New(t)}
	r.s = pgStore(t, name, `TRUNCATE messenger_codes, messenger_links, notify_levels, notify_deliveries, chat_messages, chat_proposals, tasks, events, projects CASCADE;
		DELETE FROM policy_activations; DELETE FROM policy_versions`)
	tree := policy.Tree{Document: policy.Document{Approvers: []string{"anna"}},
		Projects: map[string]policy.ProjectConfig{"demo": {Repository: "sf/code"}, "other": {Repository: "sf/other"}}}
	r.tree = tree
	if _, _, err := policy.Record(r.ctx, r.s.DB(), name+"-test", tree); err != nil {
		t.Fatal(err)
	}
	r.exec(`INSERT INTO projects (name) VALUES ('demo'), ('other')`)
	r.exec(`INSERT INTO tasks (id, status, budget_eur, track, repository, issue_number) VALUES
		('T-1', 'waiting-human', 0, 'direct', 'sf/code', 0), ('T-7', 'running', 0, 'direct', 'sf/code', 7)`)
	return r
}

func (r *deliverRig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.s.DB().ExecContext(r.ctx, q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *deliverRig) scan(q string, args []any, dest ...any) {
	r.t.Helper()
	if err := r.s.DB().QueryRowContext(r.ctx, q, args...).Scan(dest...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

// bind connects login's chat on venue and returns the link's id.
func (r *deliverRig) bind(login, venue, address string) int64 {
	r.t.Helper()
	if _, ok, err := r.s.ConsumeMessengerCode(r.ctx, deliverCode(r.t, r.s, login), venue, address, "u-"+login); err != nil || !ok {
		r.t.Fatalf("bind %s: %v %v", login, ok, err)
	}
	links := deliverLinks(r.t, r.s, login)
	if len(links) != 1 {
		r.t.Fatalf("the links of %s = %+v", login, links)
	}
	return links[0].ID
}

// msg files an assistant row of an inbox and returns its id.
func (r *deliverRig) msg(repo, content, kind, task string) int64 {
	r.t.Helper()
	var id int64
	r.scan(`INSERT INTO chat_messages (repository, login, role, content, kind, task_id, at)
		VALUES ($1, 'factory', 'assistant', $2, $3, $4, $5) RETURNING id`, []any{repo, content, kind, task, deliverWhen}, &id)
	return id
}

func (r *deliverRig) queue(message, link int64) {
	r.t.Helper()
	if err := r.s.QueueDelivery(r.ctx, message, link); err != nil {
		r.t.Fatal(err)
	}
}

// markSent turns the delivery of message on link into a sent row with ref.
func (r *deliverRig) markSent(message, link int64, ref string) {
	r.exec(`UPDATE notify_deliveries SET state = 'sent', ref = $3, sent_at = now() WHERE message_id = $1 AND link_id = $2`, message, link, ref)
}

// row is the delivery of message on link; next is the zero time for a row that is not pending.
func (r *deliverRig) row(message, link int64) (state string, tries int, lastError string, next time.Time) {
	r.t.Helper()
	var at any
	r.scan(`SELECT state, tries, last_error, next_try FROM notify_deliveries WHERE message_id = $1 AND link_id = $2`,
		[]any{message, link}, &state, &tries, &lastError, &at)
	next, _ = at.(time.Time) // a sent row waits until infinity: no time
	return
}

// rows counts the deliveries of message.
func (r *deliverRig) rows(message int64) int {
	var n int
	r.scan(`SELECT count(*) FROM notify_deliveries WHERE message_id = $1`, []any{message}, &n)
	return n
}

// sender is a Sender on the fake venues; writers name who writes what.
func (r *deliverRig) sender(writers map[string][]string) *factoryd.Sender {
	return &factoryd.Sender{Store: r.s, PublicURL: "https://console.example",
		Telegram: &factoryd.Telegram{Token: "bot-key", BaseURL: r.tg.URL},
		Discord:  &factoryd.Discord{BotToken: "bot-token", BaseURL: r.dc.URL},
		Writes: func(_ context.Context, repository, login string) (bool, error) {
			return slices.Contains(writers[repository], login), nil
		}}
}

func (r *deliverRig) pass(sd *factoryd.Sender) {
	r.t.Helper()
	if err := sd.Pass(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func deliverEqual(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func refusalOf(status int, words string, retryAfter int) telegramtest.Refusal {
	return telegramtest.Refusal{Status: status, Description: words, RetryAfter: retryAfter}
}

func refusalOfDiscord(status int, words string, retryAfter int) discordtest.Refusal {
	return discordtest.Refusal{Status: status, Message: words, RetryAfter: retryAfter}
}
