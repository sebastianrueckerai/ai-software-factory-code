package messenger_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/discordtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telegramtest"
)

// deliverUpdate hands tg one webhook update of a chat.
func deliverUpdate(t *testing.T, tg *factoryd.Telegram, chat int64, chatType, text string) error {
	t.Helper()
	body, err := json.Marshal(map[string]any{"message": map[string]any{
		"text": text, "chat": map[string]any{"id": chat, "type": chatType}, "from": map[string]any{"id": 7}}})
	if err != nil {
		t.Fatal(err)
	}
	return tg.Update(context.Background(), body)
}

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

// A connect code binds its login's private chat once, only while it lives
// and only as the login's newest code; a group never binds. Another login
// binding the same chat takes it, and /stop unlinks it.
func TestAConnectCodeBindsAPrivateChatOnceAndOnlyWhileItLives(t *testing.T) {
	ctx := context.Background()
	api := telegramtest.New(t)
	s := pgStore(t, "deliver", `TRUNCATE messenger_codes, messenger_links, notify_levels, notify_deliveries CASCADE`)
	tg := &factoryd.Telegram{Token: "bot-key", BaseURL: api.URL, PublicURL: "https://console.example", Store: s}
	bound := func(login string) []string {
		t.Helper()
		var out []string
		for _, l := range deliverLinks(t, s, login) {
			out = append(out, l.Address)
		}
		return out
	}

	replaced := deliverCode(t, s, "sebastian")
	code := deliverCode(t, s, "sebastian")
	if err := deliverUpdate(t, tg, 4242, "private", "/start "+replaced); err != nil || len(bound("sebastian")) != 0 {
		t.Fatalf("a replaced code = %v, bound %v; want no bind", err, bound("sebastian"))
	}
	if err := deliverUpdate(t, tg, 500, "group", "/start "+code); err != nil || len(bound("sebastian")) != 0 {
		t.Fatalf("a group = %v, bound %v; want no bind", err, bound("sebastian"))
	}
	if err := deliverUpdate(t, tg, 4242, "private", "/start "+code); err != nil {
		t.Fatal(err)
	}
	links := deliverLinks(t, s, "sebastian")
	if len(links) != 1 || links[0].Venue != factoryd.VenueTelegram || links[0].Address != "4242" || links[0].VenueUser != "7" {
		t.Fatalf("the bind = %+v", links)
	}
	if _, ok, _ := s.ConsumeMessengerCode(ctx, code, factoryd.VenueTelegram, "99", "9"); ok {
		t.Fatal("the code worked twice")
	}

	late := deliverCode(t, s, "anna")
	if _, err := s.DB().ExecContext(ctx, `UPDATE messenger_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ConsumeMessengerCode(ctx, late, factoryd.VenueTelegram, "4242", "8"); ok {
		t.Fatal("the expired code worked")
	}
	if err := deliverUpdate(t, tg, 4242, "private", "/start "+deliverCode(t, s, "anna")); err != nil {
		t.Fatal(err)
	}
	if got := bound("anna"); len(got) != 1 || got[0] != "4242" || len(bound("sebastian")) != 0 {
		t.Fatalf("anna holds %v, sebastian %v; want the chat anna's alone", got, bound("sebastian"))
	}

	if err := deliverUpdate(t, tg, 4242, "private", "/stop"); err != nil {
		t.Fatal(err)
	}
	if got := bound("anna"); len(got) != 0 {
		t.Fatalf("after the stop anna holds %v", got)
	}
	if err := tg.Update(ctx, []byte(`not json`)); err == nil {
		t.Fatal("a body that is no JSON passed")
	}
}

// A refused or failed call to a venue never names the bot's token or the
// client secret, even when the venue's own words or the URL carry them.
func TestARefusedVenueCallNeverNamesItsSecrets(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "deliver", `TRUNCATE messenger_codes, messenger_links CASCADE`)
	said := func(what string, err error, secrets ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", what)
		}
		for _, secret := range secrets {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s names %q: %v", what, secret, err)
			}
		}
	}

	tapi := telegramtest.New(t)
	tg := &factoryd.Telegram{Token: "bot-key", BaseURL: tapi.URL}
	tapi.RefuseAll(telegramtest.Refusal{Status: 401, Description: "Unauthorized"})
	_, err := tg.Send(ctx, "1", "x", "l", "u")
	var te *factoryd.TelegramError
	if !errors.As(err, &te) || te.Status != 401 {
		t.Fatalf("the refused send = %v, want the venue's 401", err)
	}
	said("telegram's refusal", err, "bot-key")
	tapi.Close()
	_, err = tg.Send(ctx, "1", "x", "l", "u")
	said("telegram's failed connection", err, "bot-key")

	dapi := discordtest.New(t)
	d := &factoryd.Discord{ClientSecret: "s3cret", BotToken: "bot-token", BaseURL: dapi.URL, Store: s}
	dapi.RefuseAll(&discordtest.Refusal{Status: 401, Message: "invalid secret s3cret for bot-token"})
	err = d.Connect(ctx, "sebastian", "abc")
	if !errors.As(err, new(*factoryd.DiscordError)) {
		t.Fatalf("the refused connect = %v, want the venue's refusal", err)
	}
	said("discord's refusal", err, "s3cret", "bot-token")
	dapi.RefuseAll(&discordtest.Refusal{Status: 502, Raw: "<html>bad gateway s3cret</html>"})
	said("discord's refusal without JSON", d.Connect(ctx, "sebastian", "abc"), "s3cret", "bot-token")
	bad := &factoryd.Discord{ClientSecret: "s3cret", BotToken: "bot-token", BaseURL: "http://127.0.0.1:1/s3cret", Store: s}
	_, err = bad.Send(ctx, "c", "x", "l", "u")
	said("discord's failed connection", err, "s3cret", "bot-token")
}
