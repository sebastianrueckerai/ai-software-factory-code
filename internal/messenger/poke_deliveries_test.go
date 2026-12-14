package messenger_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A member's effective level joins them to a project's recipients, and the poke transaction
// writes one outbox row per connection whose level passes the row's level. A repeat or a
// project with messengers false writes none, and a queued row's outbox row follows its landing id.
func TestAPokeWritesOneOutboxRowPerConnectionWhoseLevelPassesIt(t *testing.T) {
	no := false
	tree := policy.Tree{Document: policy.Document{Approvers: []string{"anna"}},
		Projects: map[string]policy.ProjectConfig{
			"code":  {Repository: "sf/code", Notify: []string{"sebastian", "bob", "carla"}},
			"quiet": {Repository: "sf/quiet", Notify: []string{"sebastian"}, Messengers: &no},
		}}
	r := newPokeRig(t, "poke", tree)
	ctx, s := r.ctx, r.s
	bind := func(login, venue, address string) {
		t.Helper()
		code, err := s.IssueMessengerCode(ctx, login)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.ConsumeMessengerCode(ctx, code, venue, address, "u-"+login); err != nil || !ok {
			t.Fatalf("bind %s: %v %v", login, ok, err)
		}
	}
	// sebastian all on telegram and discord, bob derived needs-you on
	// telegram, carla of the notify list at off, dana all without the
	// list, eric all with no connection
	bind("sebastian", factoryd.VenueTelegram, "1")
	bind("sebastian", factoryd.VenueDiscord, "d1")
	bind("bob", factoryd.VenueTelegram, "2")
	bind("carla", factoryd.VenueTelegram, "3")
	bind("dana", factoryd.VenueTelegram, "4")
	for login, level := range map[string]string{"sebastian": "all", "carla": "off", "dana": "all", "eric": "all"} {
		if err := s.SetNotifyLevel(ctx, login, "sf/code", level); err != nil {
			t.Fatal(err)
		}
	}
	deliveries := func(content string) map[string][]string {
		t.Helper()
		rows, err := s.DB().QueryContext(ctx, `SELECT l.login, l.venue FROM notify_deliveries d JOIN messenger_links l ON l.id = d.link_id
			JOIN chat_messages m ON m.id = d.message_id WHERE m.content = $1 ORDER BY l.login, l.venue`, content)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string][]string{}
		for rows.Next() {
			var login, venue string
			if err := rows.Scan(&login, &venue); err != nil {
				t.Fatal(err)
			}
			out[login] = append(out[login], venue)
		}
		return out
	}
	due := func() []factoryd.Delivery {
		t.Helper()
		rows, err := s.DeliveriesDue(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	askEvent := func(repository, task, question string) kernel.Event {
		return kernel.Event{Repository: repository, TaskID: task, Kind: factoryd.EventQuestionAsked,
			Detail: map[string]any{"question": question, "choices": []string{"Postgres", "SQLite"}}}
	}
	// the first pass starts at the newest event: a primer event moves the
	// cursor there without poking
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-9", Kind: factoryd.EventCardCommented, Actor: "sebastian", Via: factoryd.ViaButton})
	r.pass()
	r.record(askEvent("sf/code", "t-1", "Which store?"))
	r.record(askEvent("sf/quiet", "t-2", "Quiet?"))
	r.pass()
	got := deliveries("A card needs you. Which store?")
	want := map[string][]string{"sebastian": {factoryd.VenueDiscord, factoryd.VenueTelegram}, "bob": {factoryd.VenueTelegram}, "dana": {factoryd.VenueTelegram}}
	if len(got) != len(want) {
		t.Fatalf("the ask's deliveries = %v, want %v", got, want)
	}
	for login, venues := range want {
		if !slices.Equal(got[login], venues) {
			t.Fatalf("%s's ask deliveries = %v, want %v", login, got[login], venues)
		}
	}
	// carla keeps her inbox row at off, eric holds no connection, the
	// quiet project writes none
	for _, login := range []string{"carla", "eric"} {
		if rows := r.inbox("sf/code", login); len(rows) != 1 {
			t.Fatalf("%s's inbox = %+v, want the row without a delivery", login, rows)
		}
	}
	if rows := r.inbox("sf/quiet", "sebastian"); len(rows) != 1 {
		t.Fatalf("sebastian's inbox on the quiet project = %+v, want the row", rows)
	}
	if d := due(); len(d) != 4 {
		t.Fatalf("the due rows = %d, want 4 (the quiet project none)", len(d))
	}

	// a repeat counts on its row and pages nobody again
	r.record(askEvent("sf/code", "t-1", "Which store?"))
	r.pass()
	if d := due(); len(d) != 4 {
		t.Fatalf("after the repeat = %d rows, want the same 4", len(d))
	}

	// an inform reaches only all
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: factoryd.EventAllChildrenDone, Detail: map[string]any{"cards": float64(2)}})
	r.pass()
	rows, err := s.DB().QueryContext(ctx, `SELECT l.login FROM notify_deliveries d JOIN messenger_links l ON l.id = d.link_id
		JOIN chat_messages m ON m.id = d.message_id WHERE m.kind = $1 ORDER BY l.login, l.venue`, factoryd.MessagePoke)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var informed []string
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			t.Fatal(err)
		}
		informed = append(informed, login)
	}
	if want := []string{"dana", "sebastian", "sebastian"}; !slices.Equal(informed, want) {
		t.Fatalf("the inform's deliveries = %v, want %v", informed, want)
	}
	if d := due(); len(d) != 7 {
		t.Fatalf("after the inform = %d rows, want 7", len(d))
	}

	// a queued row's outbox row follows the row to its landing id
	r.line.busy["sebastian"] = true
	r.record(askEvent("sf/code", "t-3", "Late?"))
	r.pass()
	var old int64
	if err := s.DB().QueryRowContext(ctx, `SELECT m.id FROM chat_messages m WHERE m.content = 'A card needs you. Late?' AND m.login = 'sebastian'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	late := func() (logins []string, ids []int64) {
		for _, d := range due() {
			if d.Content == "A card needs you. Late?" {
				logins, ids = append(logins, d.Login), append(ids, d.MessageID)
			}
		}
		slices.Sort(logins)
		return
	}
	if logins, _ := late(); !slices.Equal(logins, []string{"bob", "dana"}) {
		t.Fatalf("the landed rows before the landing = %v, want bob and dana", logins)
	}
	if len(r.line.landed["sebastian"]) != 1 || r.line.landed["sebastian"][0] != old {
		t.Fatalf("landed = %v, want the queued row %d", r.line.landed["sebastian"], old)
	}
	for _, id := range r.line.landed["sebastian"] {
		if _, err := s.StartQueued(ctx, "sf/code", "sebastian", id); err != nil {
			t.Fatal(err)
		}
	}
	logins, ids := late()
	if !slices.Equal(logins, []string{"bob", "dana", "sebastian", "sebastian"}) {
		t.Fatalf("the rows after the landing = %v, want sebastian's two connections added", logins)
	}
	if slices.Contains(ids, old) {
		t.Fatalf("the outbox row still names the queued id %d", old)
	}
}
