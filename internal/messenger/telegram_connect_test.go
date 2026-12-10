package messenger_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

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

// deliverTook is the calls the fake saw after the first n.
func deliverTook(api *telegramtest.Server, n int) []string { return api.Lines()[n:] }

func TestBootReadsTheBotsNameAndPointsTheWebhookAtTheConsole(t *testing.T) {
	api := telegramtest.New(t)
	api.SetBotName("factory_bot")
	tg := &factoryd.Telegram{Token: "bot-key", BaseURL: api.URL}
	if err := tg.Boot(context.Background(), "https://console.example"); err != nil {
		t.Fatal(err)
	}
	if tg.Name != "factory_bot" {
		t.Fatalf("the bot's name = %q", tg.Name)
	}
	want := []string{"getMe", "setWebhook https://console.example/messengers/telegram " + factoryd.TelegramSecret("bot-key")}
	if got := api.Lines(); !slices.Equal(got, want) {
		t.Fatalf("boot called %q, want %q", got, want)
	}
	if secret := factoryd.TelegramSecret("bot-key"); len(secret) != 64 || secret == factoryd.TelegramSecret("other-key") {
		t.Fatalf("the secret %q is not a distinct hash of the token", secret)
	}
	reqs := api.Requests()
	if reqs[0].Token != "bot-key" || reqs[1].Secret != factoryd.TelegramSecret("bot-key") {
		t.Fatalf("boot sent %+v", reqs)
	}
}

func TestAPrivateChatBindsWithItsCodeAndStopsWithStop(t *testing.T) {
	ctx := context.Background()
	api := telegramtest.New(t)
	s := pgStore(t, "delivertelegram", `TRUNCATE messenger_codes, messenger_links, notify_levels, notify_deliveries CASCADE`)
	tg := &factoryd.Telegram{Token: "bot-key", BaseURL: api.URL, PublicURL: "https://console.example", Store: s}

	code := deliverCode(t, s, "sebastian")
	if err := deliverUpdate(t, tg, 4242, "private", "/start "+code); err != nil {
		t.Fatal(err)
	}
	links := deliverLinks(t, s, "sebastian")
	if len(links) != 1 || links[0].Venue != factoryd.VenueTelegram || links[0].Address != "4242" || links[0].VenueUser != "7" {
		t.Fatalf("the bind = %+v", links)
	}
	if got, want := api.Lines(), []string{"sendMessage 4242 Connected to sebastian. Opt in per project in the console."}; !slices.Equal(got, want) {
		t.Fatalf("the connect said %q, want %q", got, want)
	}

	n := len(api.Lines())
	if err := deliverUpdate(t, tg, 99, "private", "/start nope"); err != nil {
		t.Fatal(err)
	}
	if got, want := deliverTook(api, n), []string{"sendMessage 99 That code is missing, used or expired. Get a new one in the console."}; !slices.Equal(got, want) {
		t.Fatalf("the bad code said %q, want %q", got, want)
	}
	if links := deliverLinks(t, s, "sebastian"); len(links) != 1 {
		t.Fatalf("the bad code touched the link: %+v", links)
	}

	// a group gets nothing, even with a live code; a stray private message gets the fixed line
	n = len(api.Lines())
	if err := deliverUpdate(t, tg, 500, "group", "/start "+deliverCode(t, s, "anna")); err != nil {
		t.Fatal(err)
	}
	if got := deliverTook(api, n); len(got) != 0 {
		t.Fatalf("the group drew %q", got)
	}
	if links := deliverLinks(t, s, "anna"); len(links) != 0 {
		t.Fatalf("a group bound %+v", links)
	}
	if err := deliverUpdate(t, tg, 4242, "private", "hello?"); err != nil {
		t.Fatal(err)
	}
	if got, want := deliverTook(api, n), []string{"sendMessage 4242 This bot only carries notifications; it never reads replies. The console: https://console.example"}; !slices.Equal(got, want) {
		t.Fatalf("the stray message said %q, want %q", got, want)
	}
	// an update with no message (an edit, a join) is no error and says nothing
	n = len(api.Lines())
	if err := tg.Update(ctx, []byte(`{"edited_channel_post":{}}`)); err != nil {
		t.Fatal(err)
	}
	if err := tg.Update(ctx, []byte(`not json`)); err == nil {
		t.Fatal("a body that is no JSON passed")
	}
	if got := deliverTook(api, n); len(got) != 0 {
		t.Fatalf("the empty update drew %q", got)
	}

	n = len(api.Lines())
	if err := deliverUpdate(t, tg, 4242, "private", "/stop"); err != nil {
		t.Fatal(err)
	}
	if got, want := deliverTook(api, n), []string{"sendMessage 4242 Disconnected."}; !slices.Equal(got, want) {
		t.Fatalf("the stop said %q, want %q", got, want)
	}
	if links := deliverLinks(t, s, "sebastian"); len(links) != 0 {
		t.Fatalf("after the stop = %+v", links)
	}
	// a stop from a chat nobody holds still answers
	n = len(api.Lines())
	if err := deliverUpdate(t, tg, 31337, "private", "/stop"); err != nil {
		t.Fatal(err)
	}
	if got, want := deliverTook(api, n), []string{"sendMessage 31337 Disconnected."}; !slices.Equal(got, want) {
		t.Fatalf("the stop of a stranger said %q, want %q", got, want)
	}
}

func TestANotificationCarriesItsLinkButtonAndItsRefEditsIt(t *testing.T) {
	ctx := context.Background()
	api := telegramtest.New(t)
	tg := &factoryd.Telegram{Token: "bot-key", BaseURL: api.URL}
	ref, err := tg.Send(ctx, "4242", "api: the card asks a question", "Open the card", "https://console.example/cards/T-1")
	if err != nil || ref != "1" {
		t.Fatalf("the send = %q, %v; want the venue's first message id", ref, err)
	}
	if err := tg.Edit(ctx, "4242", ref, "api: answered by sebastian", "Open the card", "https://console.example/cards/T-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"sendMessage 4242 api: the card asks a question Open the card https://console.example/cards/T-1",
		"editMessageText 4242 1 api: answered by sebastian Open the card https://console.example/cards/T-1"}
	if got := api.Lines(); !slices.Equal(got, want) {
		t.Fatalf("the notification went %q, want %q", got, want)
	}
	if err := tg.Edit(ctx, "4242", "not-an-id", "x", "l", "u"); err == nil {
		t.Fatal("an edit of a ref that is no message id went out")
	}
}

func TestARefusedTelegramCallNamesItsStatusAndNeverTheToken(t *testing.T) {
	ctx := context.Background()
	api := telegramtest.New(t)
	tg := &factoryd.Telegram{Token: "bot-key", BaseURL: api.URL, PublicURL: "https://console.example"}

	api.RefuseAll(telegramtest.Refusal{Status: 401, Description: "Unauthorized"})
	err := deliverUpdate(t, tg, 4242, "private", "hello")
	var te *factoryd.TelegramError
	if err == nil || strings.Contains(err.Error(), "bot-key") || !asTelegram(err, &te) || te.Status != 401 || te.Description != "Unauthorized" {
		t.Fatalf("the refused call = %v", err)
	}
	if got, want := err.Error(), "telegram: 401: Unauthorized"; got != want {
		t.Fatalf("the refusal reads %q, want %q", got, want)
	}

	api.RefuseAll(telegramtest.Refusal{Status: 429, Description: "Too Many Requests", RetryAfter: 7})
	_, err = tg.Send(ctx, "1", "x", "l", "u")
	if !asTelegram(err, &te) || te.Status != 429 || te.RetryAfter != 7 || err.Error() != "telegram: 429: Too Many Requests: retry in 7s" {
		t.Fatalf("the rate limit = %v", err)
	}

	// a connection that fails carries the URL, and the URL carries the token
	api.Close()
	_, err = tg.Send(ctx, "1", "x", "l", "u")
	if err == nil || strings.Contains(err.Error(), "bot-key") || !strings.Contains(err.Error(), "<token>") {
		t.Fatalf("the failed connection = %v, want the token replaced", err)
	}
}

func asTelegram(err error, out **factoryd.TelegramError) bool {
	e, ok := err.(*factoryd.TelegramError)
	if ok {
		*out = e
	}
	return ok
}
