package messenger_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// deliverCode issues login's connect code or stops the test.
func deliverCode(t *testing.T, s *factoryd.PGStore, login string) string {
	t.Helper()
	code, err := s.IssueMessengerCode(context.Background(), login)
	if err != nil {
		t.Fatalf("IssueMessengerCode(%s): %v", login, err)
	}
	return code
}

// deliverLinks reads login's links or stops the test.
func deliverLinks(t *testing.T, s *factoryd.PGStore, login string) []factoryd.MessengerLink {
	t.Helper()
	links, err := s.MessengerLinks(context.Background(), login)
	if err != nil {
		t.Fatalf("MessengerLinks(%s): %v", login, err)
	}
	return links
}

func TestAConnectCodeBindsItsLoginOnceAndOnlyWhileItLives(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliverlinks", `TRUNCATE messenger_codes, messenger_links CASCADE`)

	// 128 random bits in unpadded base64url are 22 characters
	first := deliverCode(t, s, "sebastian")
	if len(first) != 22 {
		t.Fatalf("the code %q is not 22 characters", first)
	}
	// one live code per login: the second replaces the first
	second := deliverCode(t, s, "sebastian")
	if second == first {
		t.Fatal("the second code equals the first")
	}
	if _, ok, err := s.ConsumeMessengerCode(ctx, first, factoryd.VenueTelegram, "4242", "7"); err != nil || ok {
		t.Fatalf("the replaced code = %v, %v; want it refused", ok, err)
	}
	login, ok, err := s.ConsumeMessengerCode(ctx, second, factoryd.VenueTelegram, "4242", "7")
	if err != nil || !ok || login != "sebastian" {
		t.Fatalf("the live code = %q, %v, %v; want sebastian", login, ok, err)
	}
	links := deliverLinks(t, s, "sebastian")
	if len(links) != 1 || links[0].Venue != factoryd.VenueTelegram || links[0].Address != "4242" || links[0].VenueUser != "7" || links[0].Login != "sebastian" {
		t.Fatalf("the link = %+v", links)
	}
	if _, ok, _ := s.ConsumeMessengerCode(ctx, second, factoryd.VenueTelegram, "4242", "7"); ok {
		t.Fatal("the code worked twice")
	}

	// a code is dead once its ten minutes are over
	late := deliverCode(t, s, "anna")
	if _, err := s.DB().ExecContext(ctx, `UPDATE messenger_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ConsumeMessengerCode(ctx, late, factoryd.VenueTelegram, "99", "9"); ok {
		t.Fatal("the expired code worked")
	}
	if links := deliverLinks(t, s, "anna"); len(links) != 0 {
		t.Fatalf("the expired code bound %+v", links)
	}
}

func TestARebindReplacesTheMembersLinkAndAnotherMemberStealsTheAddress(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliverrebind", `TRUNCATE messenger_codes, messenger_links CASCADE`)

	if _, ok, err := s.ConsumeMessengerCode(ctx, deliverCode(t, s, "sebastian"), factoryd.VenueTelegram, "4242", "7"); err != nil || !ok {
		t.Fatalf("bind: %v %v", ok, err)
	}
	// one link per member and venue: a second chat replaces the first
	if _, ok, err := s.ConsumeMessengerCode(ctx, deliverCode(t, s, "sebastian"), factoryd.VenueTelegram, "5151", "7"); err != nil || !ok {
		t.Fatalf("re-bind: %v %v", ok, err)
	}
	if links := deliverLinks(t, s, "sebastian"); len(links) != 1 || links[0].Address != "5151" {
		t.Fatalf("the re-bind left %+v, want the one link to 5151", links)
	}
	// the same member may hold one link on each venue
	if err := s.BindMessenger(ctx, "sebastian", factoryd.VenueDiscord, "dm-1", "42"); err != nil {
		t.Fatal(err)
	}
	if links := deliverLinks(t, s, "sebastian"); len(links) != 2 {
		t.Fatalf("one link per venue = %+v, want two", links)
	}

	// another member binding the same address wins it
	if _, ok, err := s.ConsumeMessengerCode(ctx, deliverCode(t, s, "anna"), factoryd.VenueTelegram, "5151", "8"); err != nil || !ok {
		t.Fatalf("anna's bind: %v %v", ok, err)
	}
	links := deliverLinks(t, s, "sebastian")
	if len(links) != 1 || links[0].Venue != factoryd.VenueDiscord {
		t.Fatalf("sebastian kept the stolen address: %+v", links)
	}
	link, ok, err := s.MessengerLinkOf(ctx, factoryd.VenueTelegram, "5151")
	if err != nil || !ok || link.Login != "anna" {
		t.Fatalf("the owner of 5151 = %+v, %v, %v; want anna", link, ok, err)
	}
	if _, ok, err := s.MessengerLinkOf(ctx, factoryd.VenueTelegram, "4242"); err != nil || ok {
		t.Fatalf("the address nobody holds = %v, %v", ok, err)
	}

	if err := s.UnlinkMessenger(ctx, "anna", factoryd.VenueTelegram); err != nil {
		t.Fatalf("UnlinkMessenger: %v", err)
	}
	if links := deliverLinks(t, s, "anna"); len(links) != 0 {
		t.Fatalf("the unlink left %+v", links)
	}
}

func TestLevelRowsUpsertReadAndDelete(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliverlevels", `TRUNCATE notify_levels CASCADE`)

	for _, l := range []struct{ repo, level string }{{"sf/code", factoryd.LevelAll}, {"sf/infra", factoryd.LevelOff}} {
		if err := s.SetNotifyLevel(ctx, "sebastian", l.repo, l.level); err != nil {
			t.Fatalf("SetNotifyLevel: %v", err)
		}
	}
	if err := s.SetNotifyLevel(ctx, "sebastian", "sf/code", factoryd.LevelNeedsYou); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNotifyLevel(ctx, "anna", "sf/code", factoryd.LevelAll); err != nil {
		t.Fatal(err)
	}
	levels, err := s.NotifyLevelsOf(ctx, "sebastian")
	if err != nil {
		t.Fatalf("NotifyLevelsOf: %v", err)
	}
	if len(levels) != 2 || levels["sf/code"] != factoryd.LevelNeedsYou || levels["sf/infra"] != factoryd.LevelOff {
		t.Fatalf("the levels = %v, want sf/code needs-you (replaced) and sf/infra off, none of anna's", levels)
	}
	if err := s.DeleteNotifyLevel(ctx, "sebastian", "sf/infra"); err != nil {
		t.Fatalf("DeleteNotifyLevel: %v", err)
	}
	if levels, _ = s.NotifyLevelsOf(ctx, "sebastian"); len(levels) != 1 || levels["sf/code"] != factoryd.LevelNeedsYou {
		t.Fatalf("after the delete = %v", levels)
	}
}

func TestPokeRecipientsAreTheBaseAndEveryoneWhoOptedIn(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliverrecipients", `TRUNCATE notify_levels CASCADE`)
	for _, l := range []struct{ login, repo, level string }{
		{"carol", "sf/code", factoryd.LevelNeedsYou}, {"dave", "sf/code", factoryd.LevelAll}, {"erin", "sf/code", factoryd.LevelOff},
		{"frank", "sf/other", factoryd.LevelAll}, {"anna", "sf/code", factoryd.LevelAll}} {
		if err := s.SetNotifyLevel(ctx, l.login, l.repo, l.level); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.PokeRecipients(ctx, "sf/code", []string{"zed", "anna"})
	if err != nil {
		t.Fatal(err)
	}
	// the base keeps its order and appears once; opted-in humans follow, by login; off and other projects' do not join
	if want := []string{"zed", "anna", "carol", "dave"}; !slices.Equal(got, want) {
		t.Fatalf("PokeRecipients = %q, want %q", got, want)
	}
}

func TestAnExplicitLevelDecidesWhoGetsACopyOfARowAndWithoutOneTheDerivedDefaultDoes(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliverlevelplan", `TRUNCATE messenger_codes, messenger_links, notify_levels, notify_deliveries, chat_messages, chat_conversations CASCADE`)
	for i, login := range []string{"ann", "ben", "cat", "dan", "eve"} {
		if _, ok, err := s.ConsumeMessengerCode(ctx, deliverCode(t, s, login), factoryd.VenueTelegram, fmt.Sprint(i+1), "u"); err != nil || !ok {
			t.Fatalf("bind %s: %v %v", login, ok, err)
		}
	}
	for login, level := range map[string]string{"ann": factoryd.LevelAll, "ben": factoryd.LevelNeedsYou, "cat": factoryd.LevelOff} {
		if err := s.SetNotifyLevel(ctx, login, "sf/code", level); err != nil {
			t.Fatal(err)
		}
	}
	copies := func(rowLevel string) []string {
		t.Helper()
		var got []string
		for i, login := range []string{"ann", "ben", "cat", "dan", "eve"} {
			plan := factoryd.PokeDelivery{RowLevel: rowLevel, On: true, Derived: []string{"dan"}}
			m := factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: rowLevel + " " + login, Conversation: int64(i + 1)}
			id, err := s.AddAsk(ctx, "sf/code", login, m, plan)
			if err != nil {
				t.Fatal(err)
			}
			var n int
			if err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM notify_deliveries WHERE message_id = $1`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				got = append(got, login)
			}
		}
		return got
	}
	// a needs-you row reaches those at needs-you or above: ann (all), ben (needs-you), dan (derived), not cat (off) nor eve (neither)
	if got, want := copies(factoryd.LevelNeedsYou), []string{"ann", "ben", "dan"}; !slices.Equal(got, want) {
		t.Fatalf("a needs-you row reached %q, want %q", got, want)
	}
	// an all row reaches only those who chose all: the derived default is needs-you
	if got, want := copies(factoryd.LevelAll), []string{"ann"}; !slices.Equal(got, want) {
		t.Fatalf("an all row reached %q, want %q", got, want)
	}
	// a plan that is off, or names no level, queues nothing
	off := factoryd.PokeDelivery{RowLevel: factoryd.LevelNeedsYou, On: false, Derived: []string{"dan"}}
	id, err := s.AddAsk(ctx, "sf/code", "ann", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk, Content: "quiet", Conversation: 9}, off)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM notify_deliveries WHERE message_id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("an off plan queued %d copies, %v", n, err)
	}
}
