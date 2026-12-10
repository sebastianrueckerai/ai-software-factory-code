package messenger_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/discordtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestTheAuthorizePageAsksForIdentifyAlone(t *testing.T) {
	d := &factoryd.Discord{ClientID: "cid", PublicURL: "https://console.example"}
	u, err := url.Parse(d.AuthorizeURL("st-1"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme+"://"+u.Host+u.Path != "https://discord.com/oauth2/authorize" ||
		q.Get("client_id") != "cid" || q.Get("response_type") != "code" ||
		q.Get("redirect_uri") != "https://console.example/messengers/discord/callback" ||
		q.Get("scope") != "identify" || q.Get("state") != "st-1" {
		t.Fatalf("the authorize page = %q", d.AuthorizeURL("st-1"))
	}
}

func TestADiscordCallbackBecomesTheMembersDMAndARebindReplacesIt(t *testing.T) {
	ctx := context.Background()
	api := discordtest.New(t)
	s := pgStore(t, "deliverdiscord", `TRUNCATE messenger_codes, messenger_links, notify_levels, notify_deliveries CASCADE`)
	d := &factoryd.Discord{ClientID: "cid", ClientSecret: "s3cret", BotToken: "bot-token",
		BaseURL: api.URL, PublicURL: "https://console.example", Store: s}

	if err := d.Connect(ctx, "sebastian", "abc"); err != nil {
		t.Fatal(err)
	}
	links := deliverLinks(t, s, "sebastian")
	if len(links) != 1 || links[0].Venue != factoryd.VenueDiscord || links[0].Address != "dm-1" || links[0].VenueUser != "42" {
		t.Fatalf("the bind = %+v", links)
	}
	want := []string{
		"POST /oauth2/token authorization_code abc",
		"GET /users/@me Bearer user-token",
		`POST /users/@me/channels Bot bot-token {"recipient_id":"42"}`}
	if got := api.Lines(); !slices.Equal(got, want) {
		t.Fatalf("the first connect called %q, want %q", got, want)
	}
	reqs := api.Requests()
	if reqs[0].Form.Get("client_id") != "cid" || reqs[0].Form.Get("client_secret") != "s3cret" ||
		reqs[0].Form.Get("redirect_uri") != "https://console.example/messengers/discord/callback" {
		t.Fatalf("the token exchange sent %v", reqs[0].Form)
	}
	if reqs[2].ContentType != "application/json" {
		t.Fatalf("the DM create's content type = %q, want application/json", reqs[2].ContentType)
	}

	if err := d.Connect(ctx, "sebastian", "zzz"); err != nil {
		t.Fatal(err)
	}
	if links = deliverLinks(t, s, "sebastian"); len(links) != 1 || links[0].Address != "dm-2" {
		t.Fatalf("after the second connect = %+v, want the one link to dm-2", links)
	}
	if got := api.Lines()[3]; got != "POST /oauth2/token authorization_code zzz" {
		t.Fatalf("the second connect began with %q", got)
	}
}

func TestAMemberSharingNoServerWithTheBotIsToldToJoinAndKeepsTheirLink(t *testing.T) {
	ctx := context.Background()
	api := discordtest.New(t)
	s := pgStore(t, "deliverdiscordnoshare", `TRUNCATE messenger_codes, messenger_links CASCADE`)
	d := &factoryd.Discord{ClientSecret: "s3cret", BotToken: "bot-token", BaseURL: api.URL, Store: s}
	if err := d.Connect(ctx, "sebastian", "abc"); err != nil {
		t.Fatal(err)
	}
	api.RefuseDM(&discordtest.Refusal{Status: http.StatusForbidden, Message: "Missing Access"})
	err := d.Connect(ctx, "sebastian", "abc")
	if !errors.Is(err, factoryd.ErrNoSharedServer) {
		t.Fatalf("the DM without a shared server = %v, want ErrNoSharedServer", err)
	}
	if links := deliverLinks(t, s, "sebastian"); len(links) != 1 || links[0].Address != "dm-1" {
		t.Fatalf("the refused connect left %+v, want the earlier link", links)
	}
	api.RefuseDM(&discordtest.Refusal{Status: http.StatusInternalServerError, Message: "boom"})
	if err := d.Connect(ctx, "sebastian", "abc"); err == nil || errors.Is(err, factoryd.ErrNoSharedServer) {
		t.Fatalf("a server error on the DM = %v, want a plain error", err)
	}
}

func TestADiscordNotificationCarriesItsLinkButtonAndItsRefEditsIt(t *testing.T) {
	ctx := context.Background()
	api := discordtest.New(t)
	d := &factoryd.Discord{BotToken: "bot-token", ClientSecret: "s3cret", BaseURL: api.URL}
	ref, err := d.Send(ctx, "dm-1", "api: the card asks a question", "Open the card", "https://console.example/cards/T-1")
	if err != nil || ref != "m-1" {
		t.Fatalf("the send = %q, %v", ref, err)
	}
	if err := d.Edit(ctx, "dm-1", ref, "api: answered by sebastian", "Open the card", "https://console.example/cards/T-1"); err != nil {
		t.Fatal(err)
	}
	const button = `"components":[{"components":[{"label":"Open the card","style":5,"type":2,"url":"https://console.example/cards/T-1"}],"type":1}]`
	want := []string{
		`POST /channels/dm-1/messages Bot bot-token {` + button + `,"content":"api: the card asks a question"}`,
		`PATCH /channels/dm-1/messages/m-1 Bot bot-token {` + button + `,"content":"api: answered by sebastian"}`}
	if got := api.Lines(); !slices.Equal(got, want) {
		t.Fatalf("the notification went %q, want %q", got, want)
	}

	api.RefuseChannel("rated", discordtest.Refusal{Status: 429, Message: "You are being rate limited.", RetryAfter: 7})
	_, err = d.Send(ctx, "rated", "x", "Open the card", "https://console.example/cards/T-1")
	var de *factoryd.DiscordError
	if !errors.As(err, &de) || de.Status != 429 || de.RetryAfter != 7 || err.Error() != "discord: 429: You are being rate limited." {
		t.Fatalf("the rate limit = %v", err)
	}
}

func TestARefusedDiscordCallNeverNamesTheSecrets(t *testing.T) {
	ctx := context.Background()
	api := discordtest.New(t)
	s := pgStore(t, "deliverdiscordrefused", `TRUNCATE messenger_codes, messenger_links CASCADE`)
	d := &factoryd.Discord{ClientSecret: "s3cret", BotToken: "bot-token", BaseURL: api.URL, Store: s}

	// Discord's own words may carry a secret back at us
	api.RefuseAll(&discordtest.Refusal{Status: 401, Message: "invalid secret s3cret for bot-token"})
	err := d.Connect(ctx, "sebastian", "abc")
	var de *factoryd.DiscordError
	if !errors.As(err, &de) || de.Status != 401 || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "bot-token") ||
		de.Message != "invalid secret <secret> for <token>" {
		t.Fatalf("the refused connect = %v", err)
	}

	// a refusal that is no JSON keeps its text, trimmed, with the secrets gone
	api.RefuseAll(&discordtest.Refusal{Status: 502, Raw: "  <html>bad gateway s3cret</html>\n"})
	err = d.Connect(ctx, "sebastian", "abc")
	if !errors.As(err, &de) || de.Status != 502 || de.Message != "<html>bad gateway <secret></html>" {
		t.Fatalf("the refusal without JSON = %v", err)
	}

	// so may the URL of a connection that fails
	bad := &factoryd.Discord{ClientSecret: "s3cret", BotToken: "bot-token", BaseURL: "http://127.0.0.1:1/s3cret", Store: s}
	_, err = bad.Send(ctx, "c", "x", "l", "u")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("the failed connection = %v", err)
	}
}

// deliverTrips notes the URL of the one call it serves.
type deliverTrips struct{ url string }

func (f *deliverTrips) RoundTrip(r *http.Request) (*http.Response, error) {
	f.url = r.URL.String()
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"m-1"}`)), Header: http.Header{}}, nil
}

// Discord serves its API under discord.com/api and its browser pages under
// discord.com; a fake server carries its own path and cannot catch a wrong
// default.
func TestTheDefaultDiscordBaseCarriesTheAPIPrefix(t *testing.T) {
	trips := &deliverTrips{}
	d := &factoryd.Discord{Client: &http.Client{Transport: trips}}
	if _, err := d.Send(context.Background(), "c1", "x", "l", "u"); err != nil {
		t.Fatal(err)
	}
	if trips.url != "https://discord.com/api/channels/c1/messages" {
		t.Fatalf("the default base = %s", trips.url)
	}
}
