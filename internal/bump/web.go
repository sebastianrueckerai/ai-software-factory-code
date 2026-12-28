package bump

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Web reaches the makers' hosts, anonymously: one client, and the bearer
// tokens of the registries' repositories it has read.
type Web struct {
	Client *http.Client
	// Tidy runs go mod tidy over goMod in the repository and returns
	// go.mod and go.sum as it wrote them; one that fails leaves both
	// files as they were.
	Tidy func(ctx context.Context, goMod string) (mod, sum string, err error)
	// Pause is the wait before try n+1 after a 429; nil is a second,
	// doubled each time.
	Pause  func(n int) time.Duration
	mu     sync.Mutex
	tokens map[string]string
}

// maxAnswer bounds an answer the program reads whole; a download it hashes
// is streamed.
const maxAnswer = 64 << 20

// get reads u whole. A registry's 401 names where its token is: get takes
// one there and asks again.
func (w *Web) get(ctx context.Context, u string, accept ...string) ([]byte, http.Header, error) {
	res, err := w.do(ctx, http.MethodGet, u, accept)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, nil, fmt.Errorf("GET %s: %w", u, err)
	}
	return b, res.Header, nil
}

// head asks for u's headers alone.
func (w *Web) head(ctx context.Context, u string, accept ...string) (http.Header, error) {
	res, err := w.do(ctx, http.MethodHead, u, accept)
	if err != nil {
		return nil, err
	}
	_ = res.Body.Close()
	return res.Header, nil
}

// sum is the sha256 of the program's own download of u.
func (w *Web) sum(ctx context.Context, u string) (string, error) {
	res, err := w.do(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	h := sha256.New()
	if _, err := io.Copy(h, res.Body); err != nil {
		return "", fmt.Errorf("GET %s: %w", u, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (w *Web) do(ctx context.Context, method, u string, accept []string) (*http.Response, error) {
	key := tokenKey(u)
	loggedIn := false
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "upstream-bump")
		if len(accept) > 0 {
			req.Header.Set("Accept", strings.Join(accept, ", "))
		}
		w.mu.Lock()
		token := w.tokens[key]
		w.mu.Unlock()
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := w.Client.Do(req) // #nosec G107 G704 -- the URLs are the lists' and their makers' APIs
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, u, err)
		}
		if res.StatusCode == http.StatusTooManyRequests && try < 6 {
			_ = res.Body.Close()
			// ghcr.io limits bursts of its tag pages for a moment
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(w.pause(try)):
			}
			continue
		}
		if res.StatusCode == http.StatusUnauthorized && !loggedIn {
			loggedIn = true
			challenge := res.Header.Get("Www-Authenticate")
			_ = res.Body.Close()
			if err := w.login(ctx, key, challenge); err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, u, err)
			}
			continue
		}
		if res.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 200))
			_ = res.Body.Close()
			return nil, &statusError{code: res.StatusCode, text: fmt.Sprintf("%s %s: %s %s", method, u, res.Status, strings.TrimSpace(string(b)))}
		}
		return res, nil
	}
}

// statusError is an answer other than 200 OK.
type statusError struct {
	code int
	text string
}

func (e *statusError) Error() string { return e.text }

// pause is the wait before the next try after a 429: a second, doubled
// each time.
func (w *Web) pause(try int) time.Duration {
	if w.Pause != nil {
		return w.Pause(try)
	}
	return time.Second << try
}

// tokenKey is the registry repository a /v2/ URL reads, which its bearer
// token covers.
func tokenKey(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return u
	}
	repo, _, _ := strings.Cut(strings.TrimPrefix(p.Path, "/v2/"), "/manifests/")
	repo = strings.TrimSuffix(repo, "/tags/list")
	return p.Host + "/" + repo
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// login takes an anonymous bearer token where the challenge names it.
func (w *Web) login(ctx context.Context, key, challenge string) error {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return fmt.Errorf("401, and the answer names no bearer token: %q", challenge)
	}
	q := url.Values{}
	realm := ""
	for _, m := range challengeParam.FindAllStringSubmatch(params, -1) {
		if m[1] == "realm" {
			realm = m[2]
		} else {
			q.Set(m[1], m[2])
		}
	}
	if realm == "" {
		return fmt.Errorf("401, and the challenge names no realm: %q", challenge)
	}
	if q.Get("scope") == "" {
		q.Set("scope", "repository:"+strings.SplitN(key, "/", 2)[1]+":pull")
	}
	b, _, err := w.get(ctx, realm+"?"+q.Encode())
	if err != nil {
		return err
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	err = json.Unmarshal(b, &t)
	token := cmp.Or(t.Token, t.AccessToken)
	if err != nil || token == "" {
		return fmt.Errorf("the token at %s: no token in its answer", realm)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tokens == nil {
		w.tokens = map[string]string{}
	}
	w.tokens[key] = token
	return nil
}

// npmVersions names pkg's versions at the npm registry, as an npm install
// reads them.
func (w *Web) npmVersions(ctx context.Context, pkg string) ([]string, error) {
	u := "https://registry.npmjs.org/" + pkg
	b, _, err := w.get(ctx, u, "application/vnd.npm.install-v1+json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Versions map[string]json.RawMessage `json:"versions"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("GET %s: %w", u, err)
	}
	return slices.Sorted(maps.Keys(doc.Versions)), nil
}

// releaseSpan is how long after a package the others of its release may come to
// the npm registry.
const releaseSpan = time.Hour

// NPMBefore is the time for npm's --before, by which every version that an
// install resolves itself was published: oldest, or releaseSpan after the newest
// of the exact versions that package.json now names and was did not, since npm
// refuses one published later.
func (w *Web) NPMBefore(ctx context.Context, was, now string, oldest time.Time) (time.Time, error) {
	type names struct{ Dependencies, DevDependencies, Overrides map[string]any }
	var had, has names
	for s, v := range map[string]*names{was: &had, now: &has} {
		if err := json.Unmarshal([]byte(s), v); err != nil {
			return time.Time{}, fmt.Errorf("package.json: %w", err)
		}
	}
	before := oldest
	for _, of := range [][2]map[string]any{{had.Dependencies, has.Dependencies}, {had.DevDependencies, has.DevDependencies}, {had.Overrides, has.Overrides}} {
		for pkg, v := range of[1] {
			version, ok := v.(string)
			if !ok || of[0][pkg] == v {
				continue
			}
			u := "https://registry.npmjs.org/" + pkg
			b, _, err := w.get(ctx, u)
			if err != nil {
				return time.Time{}, err
			}
			var doc struct {
				Time map[string]time.Time `json:"time"`
			}
			if err := json.Unmarshal(b, &doc); err != nil {
				return time.Time{}, fmt.Errorf("GET %s: %w", u, err)
			}
			at, ok := doc.Time[version]
			if !ok {
				return time.Time{}, fmt.Errorf("GET %s: no time of version %s", u, version)
			}
			if at = at.Add(releaseSpan); at.After(before) {
				before = at
			}
		}
	}
	return before, nil
}

// goProxy is the Go module proxy the lookup lists module versions at.
const goProxy = "https://proxy.golang.org/"

// goVersions names the versions of Go module path at the module proxy,
// none when the proxy knows no such module. An upper-case letter of the path
// is ! and its lower case, as the proxy protocol escapes it.
func (w *Web) goVersions(ctx context.Context, path string) ([]string, error) {
	var esc strings.Builder
	for _, r := range path {
		if 'A' <= r && r <= 'Z' {
			esc.WriteByte('!')
			r += 'a' - 'A'
		}
		esc.WriteRune(r)
	}
	b, _, err := w.get(ctx, goProxy+esc.String()+"/@v/list")
	var s *statusError
	if errors.As(err, &s) && (s.code == http.StatusNotFound || s.code == http.StatusGone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(b)), nil
}
