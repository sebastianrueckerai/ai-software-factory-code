// Package signoztest is a fake SigNoz over HTTP for tests: the email and
// password login of its v2 sessions API, the Alertmanager list of firing
// alerts, and the v5 query_range of raw log rows and of a scalar count of
// error spans (both empty), each behind the bearer the login hands out, and
// scripted faults. A client under test logs in and reads through its real
// code.
package signoztest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

// Server is one fake SigNoz.
type Server struct {
	URL             string
	Email, Password string
	OrgID           string

	mu       sync.Mutex
	token    string
	logins   int
	alerts   []Alert
	requests []Request
	faults   []Fault
}

// Request is one request the server received.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Auth   string
	Body   []byte
}

// A Fault answers one request in place of the server.
type Fault func(w http.ResponseWriter, r *http.Request)

// Status answers with the status code and the body.
func Status(code int, body string) Fault {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body) // the client reads what arrives
	}
}

// Alert is one firing alert as Alertmanager lists it.
type Alert struct {
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
	// State is the alert's status.state: active when empty, suppressed
	// for a silenced alert.
	State string `json:"-"`
}

// New starts a server that the test's end stops, with one account and one
// organization.
func New(t testing.TB) *Server {
	s := &Server{Email: "factoryd@signoz.test", Password: "signoz-pw", OrgID: "org-1"}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// SetAlerts makes alerts the list of firing alerts.
func (s *Server) SetAlerts(alerts ...Alert) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = alerts
}

// Fail answers the next requests with the faults, one each, in order; a
// nil fault lets its request through.
func (s *Server) Fail(faults ...Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = append(s.faults, faults...)
}

// Requests are the requests received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20)) // a short read fails the request's decode below
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Auth: r.Header.Get("Authorization"), Body: body})
	var fault Fault
	if len(s.faults) > 0 {
		fault, s.faults = s.faults[0], s.faults[1:]
	}
	s.mu.Unlock()
	if fault != nil {
		fault(w, r)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v2/sessions/context":
		s.context(w, r)
	case "POST /api/v2/sessions/email_password":
		s.login(w, body)
	case "GET /api/v1/alerts":
		if s.authorized(w, r) {
			s.mu.Lock()
			type state struct {
				State string `json:"state"`
			}
			type listed struct {
				Alert
				Status state `json:"status"`
			}
			data := []listed{}
			for _, a := range s.alerts {
				data = append(data, listed{a, state{cmp.Or(a.State, "active")}})
			}
			out := map[string]any{"status": "success", "data": data}
			s.mu.Unlock()
			writeJSON(w, http.StatusOK, out)
		}
	case "POST /api/v5/query_range":
		if s.authorized(w, r) {
			s.query(w, body)
		}
	default:
		http.Error(w, "no route "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

func (s *Server) context(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("email") != s.Email {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"exists": false, "orgs": []any{}}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"exists": true, "orgs": []any{map[string]string{"id": s.OrgID}}}})
}

func (s *Server) login(w http.ResponseWriter, body []byte) {
	var in struct{ Email, Password, OrgID string }
	if err := json.Unmarshal(body, &in); err != nil || in.Email != s.Email || in.Password != s.Password || in.OrgID != s.OrgID {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": "error", "error": "invalid credentials"})
		return
	}
	s.mu.Lock()
	s.logins++
	s.token = fmt.Sprintf("jwt-%d", s.logins)
	tok := s.token
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"accessToken": tok}})
}

func (s *Server) authorized(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	ok := s.token != "" && r.Header.Get("Authorization") == "Bearer "+s.token
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": "error", "error": "unauthorized"})
	}
	return ok
}

func (s *Server) query(w http.ResponseWriter, body []byte) {
	var q struct {
		RequestType    string `json:"requestType"`
		CompositeQuery struct {
			Queries []struct {
				Spec struct {
					Signal string
				}
			}
		} `json:"compositeQuery"`
	}
	if err := json.Unmarshal(body, &q); err != nil || len(q.CompositeQuery.Queries) != 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "one builder query expected"})
		return
	}
	spec := q.CompositeQuery.Queries[0].Spec
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case spec.Signal == "logs" && q.RequestType == "raw":
		rows := []any{}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"type": "raw", "data": map[string]any{"results": []any{map[string]any{"queryName": "A", "rows": rows}}}}})
	case spec.Signal == "traces" && q.RequestType == "scalar":
		data := [][]any{}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"type": "scalar", "data": map[string]any{"results": []any{map[string]any{"queryName": "A", "data": data}}}}})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "unsupported query " + spec.Signal + "/" + q.RequestType})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // the client reads what arrives
}
