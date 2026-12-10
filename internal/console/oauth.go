package console

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// errLoggedOut: the session's tokens are gone (refresh refused); the human
// logs in again.
var errLoggedOut = errors.New("forgejo refused the session's refresh token")

func (c *Console) redirectURI() string {
	return strings.TrimSuffix(c.cfg.PublicURL, "/") + "/auth/callback"
}

// loginCookieValue is state.verifier.expiry.mac, the mac an HMAC-SHA256
// over the first three parts under the session key.
func (c *Console) loginCookieValue(state, verifier string, expires time.Time) string {
	v := state + "." + verifier + "." + strconv.FormatInt(expires.Unix(), 10)
	return v + "." + c.mac(v)
}

func (c *Console) mac(v string) string {
	m := hmac.New(sha256.New, c.cfg.SessionKey)
	m.Write([]byte(v)) // #nosec G104 -- a hash write never fails
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// pendingLogin reads the login cookie: its state and verifier when the
// signature holds and it has not expired.
func (c *Console) pendingLogin(r *http.Request) (state, verifier string, ok bool) {
	ck, err := r.Cookie(loginCookie)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(ck.Value, ".")
	if len(parts) != 4 || !hmac.Equal([]byte(parts[3]), []byte(c.mac(strings.Join(parts[:3], ".")))) {
		return "", "", false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// login starts the authorization-code flow with PKCE (S256). The state and
// the verifier travel in a signed host-only cookie, so an anonymous visit
// keeps nothing on the server; the state also goes in the query. A pending
// login is reused, so a page and its event stream, or two tabs, that reach
// /login at once do not overwrite each other's state. No answer of the
// login is stored: a tab the browser restores from its cache asks again.
func (c *Console) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s, err := c.session(r)
	if err != nil {
		log.Printf("console: the session read: %v", err)
		http.Error(w, "cannot read the session", http.StatusServiceUnavailable)
		return
	}
	if s != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	state, verifier, ok := c.pendingLogin(r)
	if !ok {
		state, verifier = randomToken(), randomToken()
		setCookie(w, loginCookie, c.loginCookieValue(state, verifier, time.Now().Add(loginTTL)), int(loginTTL.Seconds()))
	}
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {c.cfg.ClientID},
		"redirect_uri":          {c.redirectURI()},
		"response_type":         {"code"},
		"scope":                 {Scopes},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, strings.TrimSuffix(c.cfg.ForgejoPublicURL, "/")+"/login/oauth/authorize?"+q.Encode(), http.StatusSeeOther)
}

// callback completes the flow: the signed login cookie must hold the
// query's state, the code is exchanged in-cluster with the client secret
// and the cookie's verifier, and only a writer of a project gets a session.
// A state the cookie does not hold, one expired or overwritten by a newer
// login, exchanges nothing and starts again at /login, which a session
// already made answers with the board; the cookie stays for its own login.
func (c *Console) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	state, verifier, ok := c.pendingLogin(r)
	if !ok || q.Get("state") == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	setCookie(w, loginCookie, "", -1)
	if e := q.Get("error"); e != "" {
		log.Printf("console: Forgejo refused a login: %.200q", e) // #nosec G706 -- %q escapes every control character
		http.Error(w, "Forgejo refused the login", http.StatusForbidden)
		return
	}
	s := &session{}
	if err := c.token(r.Context(), s, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {q.Get("code")},
		"redirect_uri":  {c.redirectURI()},
		"code_verifier": {verifier},
	}); err != nil {
		log.Printf("console: code exchange: %v", err)
		http.Error(w, "login failed at the code exchange", http.StatusBadGateway)
		return
	}
	var user struct {
		Login string `json:"login"`
	}
	if err := c.api(r.Context(), s.access, http.MethodGet, "/api/v1/user", nil, http.StatusOK, &user); err != nil || user.Login == "" {
		log.Printf("console: who logged in: %v", err)
		http.Error(w, "login failed reading the user", http.StatusBadGateway)
		return
	}
	s.user = user.Login
	writes, _, err := c.writer(r.Context(), s.user)
	if err != nil {
		log.Printf("console: writers: %v", err)
		http.Error(w, "cannot check repository writers", http.StatusServiceUnavailable)
		return
	}
	if !writes {
		log.Printf("console: %s writes no project: login refused", s.user)
		c.forbidden(w, s.user)
		return
	}
	if err := c.newSession(w, r, s); err != nil {
		log.Printf("console: the login of %s could not be stored: %v", s.user, err)
		http.Error(w, "login failed storing the session", http.StatusServiceUnavailable)
		return
	}
	log.Printf("console: %s logged in", s.user)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// token runs a token request (code exchange or refresh) and stores the
// result on s.
func (c *Console) token(ctx context.Context, s *session, form url.Values) error {
	form.Set("client_id", c.cfg.ClientID)
	form.Set("client_secret", c.cfg.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.cfg.ForgejoURL, "/")+"/login/oauth/access_token",
		strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		if res.StatusCode >= 400 && res.StatusCode < 500 {
			return fmt.Errorf("%w: status %d", errLoggedOut, res.StatusCode)
		}
		return fmt.Errorf("token endpoint: status %d", res.StatusCode)
	}
	var t struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &t); err != nil {
		return fmt.Errorf("token endpoint: %w", err)
	}
	if t.AccessToken == "" {
		return errors.New("token endpoint: no access token")
	}
	if t.RefreshToken == "" {
		// the grant's refresh token is spent, so the session refreshes no more
		return fmt.Errorf("%w: the token endpoint sent no refresh token", errLoggedOut)
	}
	s.access, s.refresh = t.AccessToken, t.RefreshToken
	s.expiry = time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
	return nil
}

// accessToken returns the session's access token, refreshed when it
// expires within a minute (tokenFor).
func (c *Console) accessToken(ctx context.Context, s *session) (string, error) {
	return c.tokenFor(ctx, s, time.Minute)
}

// tokenFor returns the session's access token, refreshed when it expires
// within margin (Forgejo issues 1 h tokens on one grant per human, and each
// token it issues voids the refresh token before). The refresh runs under
// refreshMu from the row: a newer pair there is another request's refresh
// or login of the same human, taken instead of a second grant. The new
// pair goes to every row of the login. s holds the newer
// pair only when storing its own last refresh failed. A session without
// a refresh token, a wake's or a chat token's, answers its token as it is.
func (c *Console) tokenFor(ctx context.Context, s *session, margin time.Duration) (string, error) {
	s.mu.Lock()
	if s.refresh == "" || time.Until(s.expiry) > margin {
		defer s.mu.Unlock()
		return s.access, nil
	}
	s.mu.Unlock()
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	row, ok, err := c.cfg.Sessions.ConsoleSessionByHash(ctx, s.hash)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errLoggedOut
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if row.TokenExpiry.After(s.expiry) {
		access, err := openToken(c.cfg.SessionKey, row.Access, row.Login)
		if err != nil {
			return "", err
		}
		refresh, err := openToken(c.cfg.SessionKey, row.Refresh, row.Login)
		if err != nil {
			return "", err
		}
		s.access, s.refresh, s.expiry = access, refresh, row.TokenExpiry
		if time.Until(s.expiry) > margin {
			return s.access, nil
		}
	}
	if err := c.token(ctx, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.refresh}}); err != nil {
		return "", err
	}
	sealedAccess, sealedRefresh, err := c.sealTokens(s)
	if err != nil {
		return "", err
	}
	if err := c.cfg.Sessions.UpdateConsoleSessionTokens(ctx, s.user, sealedAccess, sealedRefresh, s.expiry); err != nil {
		log.Printf("console: the refreshed tokens of %s could not be stored: %v", s.user, err)
	}
	return s.access, nil
}

// asUser calls the Forgejo API as the request's human (as).
func (c *Console) asUser(r *http.Request, method, path string, payload any, want int, out any) error {
	return c.as(r.Context(), current(r), method, path, payload, want, out)
}

// as calls the Forgejo API as human s, decoding the answer into out when
// non-nil, or keeping it whole in a *[]byte.
func (c *Console) as(ctx context.Context, s *session, method, path string, payload any, want int, out any) error {
	b, err := c.callAs(ctx, s, method, path, payload, want, answerMax)
	if err != nil {
		return err
	}
	return decodeAnswer(method, path, b, out)
}

// callAs is call as human s, every session's way to Forgejo. A refused
// refresh ends the session; Forgejo's 401 to a chat token's session names
// the chat token, whose sealed Forgejo token its human deleted.
func (c *Console) callAs(ctx context.Context, s *session, method, path string, payload any, want int, limit int64) ([]byte, error) {
	tok, err := c.accessToken(ctx, s)
	if err != nil {
		if errors.Is(err, errLoggedOut) {
			c.end(s)
		}
		return nil, err
	}
	b, err := c.call(ctx, tok, method, path, payload, want, limit)
	if ae := (*apiError)(nil); s.chatToken != 0 && errors.As(err, &ae) && ae.status == http.StatusUnauthorized {
		log.Printf("console: chat token %d of %s: %v", s.chatToken, s.user, err)
		return nil, refuse(http.StatusUnauthorized, "the Forgejo token behind chat token "+s.tokenName+" was refused. Make a new chat token.")
	}
	return b, err
}

// apiError is an answer of Forgejo's API other than the one wanted.
type apiError struct {
	method, path string
	status       int
	body         []byte
}

func (e *apiError) Error() string {
	return fmt.Sprintf("forgejo %s %s: status %d: %s", e.method, e.path, e.status, e.body)
}

// reason is Forgejo's own sentence, scrubbed: the body's JSON message, else
// the status text. A body without a message never reaches a human.
func (e *apiError) reason() string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(e.body, &m) == nil && m.Message != "" {
		return scrubText(m.Message)
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", e.status, http.StatusText(e.status)))
}

// anyStatus as the wanted status accepts any 2xx answer.
const anyStatus = 0

// answerMax bounds the answer api reads: it keeps the first answerMax
// bytes of a longer one.
const answerMax = 1 << 20

// upload is a payload api sends as multipart/form-data: the file in the
// form field attachment, as Forgejo's asset endpoints read it.
type upload struct {
	name string
	data []byte
}

func (c *Console) api(ctx context.Context, token, method, path string, payload any, want int, out any) error {
	b, err := c.call(ctx, token, method, path, payload, want, answerMax)
	if err != nil {
		return err
	}
	return decodeAnswer(method, path, b, out)
}

// decodeAnswer puts Forgejo's answer b into out: whole into a *[]byte,
// else as JSON; a nil out drops it.
func decodeAnswer(method, path string, b []byte, out any) error {
	if raw, ok := out.(*[]byte); ok {
		*raw = b
		return nil
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("forgejo %s %s: %w", method, path, err)
		}
	}
	return nil
}

// call is api's request and answer: it sends the call as the token's
// member and reads at most limit bytes of the answer, an apiError for a
// status other than want.
func (c *Console) call(ctx context.Context, token, method, path string, payload any, want int, limit int64) ([]byte, error) {
	var body io.Reader
	contentType := "application/json"
	switch p := payload.(type) {
	case nil:
	case upload:
		var form bytes.Buffer
		mw := multipart.NewWriter(&form)
		part, err := mw.CreateFormFile("attachment", p.name)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(p.data); err != nil {
			return nil, err
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
		body, contentType = &form, mw.FormDataContentType()
	default:
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.cfg.ForgejoURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("forgejo %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, fmt.Errorf("forgejo %s %s: %w", method, path, err)
	}
	if res.StatusCode != want && (want != anyStatus || res.StatusCode/100 != 2) {
		return nil, &apiError{method: method, path: path, status: res.StatusCode, body: []byte(redact.New(token).String(string(bytes.TrimSpace(b))))}
	}
	return b, nil
}
