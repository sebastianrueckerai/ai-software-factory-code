package messenger_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

var deliverAllWrite = map[string][]string{"sf/code": {"bob", "alice", "carla", "gina", "hana", "ira"}, "sf/other": {"bob"}}

func TestADueRowSendsOnceToItsVenueWithItsCardLink(t *testing.T) {
	r := newDeliverRig(t, "deliversend")
	bob, gina, hana := r.bind("bob", factoryd.VenueTelegram, "1"), r.bind("gina", factoryd.VenueDiscord, "d-9"), r.bind("hana", factoryd.VenueTelegram, "5")
	headsUp := r.msg("sf/code", "the run finished", factoryd.MessagePoke, "T-7")
	openAsk := r.msg("sf/code", "the card asks a question", factoryd.MessageEscalation, "T-1")
	r.queue(headsUp, bob)
	r.queue(headsUp, gina)
	r.queue(openAsk, hana)

	sd := r.sender(deliverAllWrite)
	r.pass(sd)

	// T-7 has issue 7 of sf/code, so its link names demo/7; T-1 has none, so its link names the task id
	deliverEqual(t, "telegram", r.tg.Lines(), []string{
		"sendMessage 1 demo: the run finished Open the card https://console.example/#card=demo/7",
		"sendMessage 5 demo: the card asks a question Open the card https://console.example/#card=T-1"})
	deliverEqual(t, "discord", r.dc.Lines(), []string{
		`POST /channels/d-9/messages Bot bot-token {"components":[{"components":[{"label":"Open the card","style":5,"type":2,"url":"https://console.example/#card=demo/7"}],"type":1}],"content":"demo: the run finished"}`})
	var ref string
	r.scan(`SELECT ref FROM notify_deliveries WHERE message_id = $1 AND link_id = $2`, []any{headsUp, gina}, &ref)
	if state, _, _, _ := r.row(headsUp, bob); state != "sent" {
		t.Fatalf("bob's row = %s", state)
	}
	if state, _, _, _ := r.row(headsUp, gina); state != "sent" || ref != "m-1" {
		t.Fatalf("gina's row = %s with ref %q, want sent with the venue's m-1", state, ref)
	}

	// a sent row is not sent again
	r.pass(sd)
	if n := len(r.tg.Lines()) + len(r.dc.Lines()); n != 3 {
		t.Fatalf("the second pass called again: %d calls in all", n)
	}
}

func TestASettledAskSaysNothingNewAndItsSentCopyIsEditedOnce(t *testing.T) {
	r := newDeliverRig(t, "deliversettle")
	bob := r.bind("bob", factoryd.VenueTelegram, "1")
	// T-gone has no row: its ask moved on
	sentAsk := r.msg("sf/code", "the card asks a question", factoryd.MessageEscalation, "T-gone")
	r.queue(sentAsk, bob)
	r.markSent(sentAsk, bob, "77")
	settledRow := r.msg("sf/code", "the card asks a question", factoryd.MessageEscalation, "T-gone")
	r.queue(settledRow, bob)

	sd := r.sender(deliverAllWrite)
	r.pass(sd)

	deliverEqual(t, "telegram", r.tg.Lines(), []string{
		"editMessageText 1 77 demo: the card asks a question · moved on · 12:00 Open the card https://console.example/#card=T-gone"})
	if n := r.rows(settledRow); n != 0 {
		t.Fatalf("the settled pending row survived: %d rows", n)
	}
	var edited any
	r.scan(`SELECT edited_at FROM notify_deliveries WHERE ref = '77'`, nil, &edited)
	if edited == nil {
		t.Fatal("the settle edit was not stamped")
	}
	r.pass(sd)
	if n := len(r.tg.Lines()); n != 1 {
		t.Fatalf("the second pass called again: %d calls", n)
	}
}

func TestASentAskWhoseVenueLeftTheConfigKeepsItsEditForLater(t *testing.T) {
	r := newDeliverRig(t, "deliverunmade")
	karl := r.bind("karl", factoryd.VenueTelegram, "8")
	ask := r.msg("sf/code", "the card asks a question", factoryd.MessageEscalation, "T-gone")
	r.queue(ask, karl)
	r.markSent(ask, karl, "88")
	pending := r.msg("sf/code", "the run finished", factoryd.MessagePoke, "T-7")
	r.queue(pending, karl)

	naked := &factoryd.Sender{Store: r.s, PublicURL: "https://console.example",
		Writes: func(context.Context, string, string) (bool, error) { return true, nil }}
	r.pass(naked)

	var edited any
	r.scan(`SELECT edited_at FROM notify_deliveries WHERE ref = '88'`, nil, &edited)
	if edited != nil {
		t.Fatalf("the edit was stamped though no venue was there: %v", edited)
	}
	// a pending row of the unmade venue waits a minute and counts no try
	state, tries, _, next := r.row(pending, karl)
	if state != "pending" || tries != 0 || next.Before(time.Now().Add(50*time.Second)) {
		t.Fatalf("the row of the unmade venue = %s %d %v, want pending, no try, a minute out", state, tries, next)
	}
	if n := len(r.tg.Lines()); n != 0 {
		t.Fatalf("the telegram API saw %d calls", n)
	}
}

func TestAHumanWhoNoLongerWritesTheProjectLosesTheirRowAndTheirLevel(t *testing.T) {
	r := newDeliverRig(t, "deliverentitled")
	frank := r.bind("frank", factoryd.VenueTelegram, "6")
	if err := r.s.SetNotifyLevel(r.ctx, "frank", "sf/other", "all"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetNotifyLevel(r.ctx, "frank", "sf/code", "all"); err != nil {
		t.Fatal(err)
	}
	lost := r.msg("sf/other", "the run finished", factoryd.MessagePoke, "T-7")
	r.queue(lost, frank)

	r.pass(r.sender(map[string][]string{"sf/code": {"frank"}}))

	if n := r.rows(lost); n != 0 {
		t.Fatalf("frank's row survived the lost access: %d rows", n)
	}
	levels, err := r.s.NotifyLevelsOf(r.ctx, "frank")
	if err != nil || len(levels) != 1 || levels["sf/code"] != "all" {
		t.Fatalf("frank's levels = %v, %v; want sf/code alone", levels, err)
	}
	if n := len(r.tg.Lines()); n != 0 {
		t.Fatalf("the telegram API saw %d calls", n)
	}
}

func TestAnUnreadableWriterCheckHoldsEveryRowBack(t *testing.T) {
	r := newDeliverRig(t, "deliverblind")
	ira := r.bind("ira", factoryd.VenueTelegram, "7")
	held := r.msg("sf/code", "the run finished again", factoryd.MessagePoke, "T-7")
	r.queue(held, ira)
	blind := r.sender(nil)
	blind.Writes = func(context.Context, string, string) (bool, error) { return false, errors.New("no writers") }

	r.pass(blind)

	state, tries, _, next := r.row(held, ira)
	if state != "pending" || tries != 0 || next.Before(time.Now().Add(20*time.Second)) {
		t.Fatalf("the held row = %s %d %v, want pending, no try, half a minute out", state, tries, next)
	}
	if n := len(r.tg.Lines()); n != 0 {
		t.Fatalf("the held row sent: %d calls", n)
	}
}

func TestASecondSendToAChatTheSenderJustWroteWaitsASecondWithoutATry(t *testing.T) {
	r := newDeliverRig(t, "deliverrate")
	bob := r.bind("bob", factoryd.VenueTelegram, "1")
	first, second := r.msg("sf/code", "the run finished", factoryd.MessagePoke, "T-7"), r.msg("sf/code", "the run finished again", factoryd.MessagePoke, "T-7")
	r.queue(first, bob)
	sd := r.sender(deliverAllWrite)
	r.pass(sd)
	r.queue(second, bob)
	r.pass(sd)

	state, tries, _, next := r.row(second, bob)
	if state != "pending" || tries != 0 || next.Before(time.Now()) {
		t.Fatalf("the rate row = %s %d %v, want pending, no try, a second out", state, tries, next)
	}
	if n := len(r.tg.Lines()); n != 1 {
		t.Fatalf("the rate row sent: %d calls", n)
	}
}

func TestRefusedSendsTakeTheirOwnPaths(t *testing.T) {
	r := newDeliverRig(t, "deliverrefused")
	r.tg.RefuseChat("2", refusalOf(429, "Too Many Requests: retry after 7", 7))
	for _, chat := range []string{"3", "3b", "3c"} {
		r.tg.RefuseChat(chat, refusalOf(500, "boom", 0))
	}
	r.tg.RefuseChat("4", refusalOf(403, "Forbidden: bot was blocked by the user", 0))
	r.tg.RefuseChat("9", refusalOf(400, "Bad Request: chat not found", 0))
	r.dc.RefuseChannel("d-rated", refusalOfDiscord(429, "slow down", 11))
	r.dc.RefuseChannel("d-gone", refusalOfDiscord(404, "Unknown Channel", 0))
	alice, carla, dana, eric, judy, ugo := r.bind("alice", factoryd.VenueTelegram, "2"), r.bind("carla", factoryd.VenueTelegram, "3"),
		r.bind("dana", factoryd.VenueTelegram, "3b"), r.bind("eric", factoryd.VenueTelegram, "4"), r.bind("judy", factoryd.VenueTelegram, "3c"),
		r.bind("ugo", factoryd.VenueTelegram, "9")
	rita, sam := r.bind("rita", factoryd.VenueDiscord, "d-rated"), r.bind("sam", factoryd.VenueDiscord, "d-gone")
	stumble := r.msg("sf/code", "the run stumbled", factoryd.MessagePoke, "T-8")
	for _, l := range []int64{alice, carla, dana, eric, ugo, rita, sam} {
		r.queue(stumble, l)
	}
	// dana's row has used its five waits: the next failure closes it
	r.exec(`UPDATE notify_deliveries SET tries = 5 WHERE message_id = $1 AND link_id = $2`, stumble, dana)
	// judy's row enters on its fifth try: the last wait is still owed
	rung := r.msg("sf/code", "the run stumbled", factoryd.MessagePoke, "T-8")
	r.queue(rung, judy)
	r.exec(`UPDATE notify_deliveries SET tries = 4 WHERE message_id = $1 AND link_id = $2`, rung, judy)

	r.pass(r.sender(map[string][]string{"sf/code": {"alice", "carla", "dana", "eric", "judy", "ugo", "rita", "sam"}}))

	// the venue's own rate limit is a wait it names, not a try
	if state, tries, _, next := r.row(stumble, alice); state != "pending" || tries != 0 || next.Before(time.Now().Add(6*time.Second)) {
		t.Fatalf("the telegram 429 row = %s %d %v, want pending, no try, seven seconds out", state, tries, next)
	}
	if state, tries, _, next := r.row(stumble, rita); state != "pending" || tries != 0 || next.Before(time.Now().Add(10*time.Second)) {
		t.Fatalf("the discord 429 row = %s %d %v, want pending, no try, eleven seconds out", state, tries, next)
	}
	// a busy venue backs off by the ladder: 30 s after the first try, 40 min after the fifth, then the row fails closed
	if state, tries, why, next := r.row(stumble, carla); state != "pending" || tries != 1 || next.Before(time.Now().Add(29*time.Second)) || why != "telegram: 500: boom" {
		t.Fatalf("the 500 row = %s %d %v %q", state, tries, next, why)
	}
	if state, tries, why, _ := r.row(stumble, dana); state != "failed" || tries != 6 || why != "telegram: 500: boom" {
		t.Fatalf("the exhausted row = %s %d %q", state, tries, why)
	}
	if state, tries, _, next := r.row(rung, judy); state != "pending" || tries != 5 || next.Before(time.Now().Add(39*time.Minute)) {
		t.Fatalf("the fifth try = %s %d %v", state, tries, next)
	}
	// another refusal a retry cannot fix fails the row at once
	if state, tries, why, _ := r.row(stumble, ugo); state != "failed" || tries != 1 || why != "telegram: 400: Bad Request: chat not found" {
		t.Fatalf("the 400 row = %s %d %q", state, tries, why)
	}
	// a chat that is gone loses its link and its row
	for _, gone := range []struct {
		login string
		link  int64
	}{{"eric", eric}, {"sam", sam}} {
		if links := deliverLinks(t, r.s, gone.login); len(links) != 0 {
			t.Fatalf("%s's link survived the refused chat: %+v", gone.login, links)
		}
		var n int
		r.scan(`SELECT count(*) FROM notify_deliveries WHERE link_id = $1`, []any{gone.link}, &n)
		if n != 0 {
			t.Fatalf("%s's row survived the refused chat", gone.login)
		}
	}
}

func TestLongTextIsCutAtTheVenuesCapKeepingWholeRunes(t *testing.T) {
	r := newDeliverRig(t, "deliverclip")
	bob, gina := r.bind("bob", factoryd.VenueTelegram, "1"), r.bind("gina", factoryd.VenueDiscord, "d-1")
	long := r.msg("sf/code", strings.Repeat("ä", 5000), factoryd.MessagePoke, "T-7")
	r.queue(long, bob)
	r.queue(long, gina)
	r.pass(r.sender(map[string][]string{"sf/code": {"bob", "gina"}}))

	reqs := r.tg.Requests()
	if len(reqs) != 1 || reqs[0].Text != "demo: "+strings.Repeat("ä", 4096-len("demo: ")) {
		t.Fatalf("telegram got %d requests; text is %d runes", len(reqs), len([]rune(reqs[0].Text)))
	}
	dreqs := r.dc.Requests()
	if len(dreqs) != 1 || !strings.Contains(dreqs[0].Body, `"content":"demo: `+strings.Repeat("ä", 2000-len("demo: "))+`"}`) {
		t.Fatalf("discord got %d requests; body is %d bytes", len(dreqs), len(dreqs[0].Body))
	}
}

func TestTheSenderLoopSendsDueRowsUntilItsContextEnds(t *testing.T) {
	r := newDeliverRig(t, "deliverloop")
	bob := r.bind("bob", factoryd.VenueTelegram, "1")
	m := r.msg("sf/code", "the run finished", factoryd.MessagePoke, "T-7")
	r.queue(m, bob)
	sd := r.sender(deliverAllWrite)
	ctx, stop := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { sd.Loop(ctx, 10*time.Millisecond); close(done) }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if state, _, _, _ := r.row(m, bob); state == "sent" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the loop did not send the row in 15 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the loop did not end with its context")
	}
}
