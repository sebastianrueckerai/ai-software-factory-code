// Package signoztest is a fake SigNoz over HTTP for tests: the email and
// password login of its v2 sessions API, the Alertmanager list of firing
// alerts, and the v5 query_range of raw log rows and of a scalar count of
// error spans, each behind the bearer the login hands out, and scripted
// faults. A client under test logs in and reads through its real code.
//
// A log query matches a row by the window of its timestamp alone: its
// filter expression is recorded in Requests, not evaluated. A span query
// matches the "service.name = '<name>'" of its filter.
package signoztest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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
	logs     []LogRow
	spans    map[string][]Spans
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

// LogRow is one log line: its node is the resource k8s.node.name, its seq
// the number attribute seq.
type LogRow struct {
	Timestamp time.Time
	Body      string
	Node      string
	Seq       int64
}

// Spans is the count of a service's error spans of one operation and
// status message.
type Spans struct {
	Name, Status string
	Count        int
}

// New starts a server that the test's end stops, with one account and one
// organization.
func New(t testing.TB) *Server {
	s := &Server{Email: "factoryd@signoz.test", Password: "signoz-pw", OrgID: "org-1", spans: map[string][]Spans{}}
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

// AddLogs adds rows to the stored log lines.
func (s *Server) AddLogs(rows ...LogRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, rows...)
}

// SetSpans makes rows the error spans of service, in the order a query
// answers them.
func (s *Server) SetSpans(service string, rows ...Spans) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spans[service] = rows
}

// Expire ends the session the last login opened, so the next bearer
// request is answered 401.
func (s *Server) Expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = ""
}

// Logins is how many logins succeeded.
func (s *Server) Logins() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins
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

var service = regexp.MustCompile(`service\.name = '([^']*)'`)

func (s *Server) query(w http.ResponseWriter, body []byte) {
	var q struct {
		Start, End     int64
		RequestType    string `json:"requestType"`
		CompositeQuery struct {
			Queries []struct {
				Spec struct {
					Signal string
					Filter struct{ Expression string }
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
		for _, l := range s.logs {
			ms := l.Timestamp.UnixMilli()
			if ms < q.Start || ms > q.End {
				continue
			}
			rows = append(rows, map[string]any{"timestamp": l.Timestamp, "data": map[string]any{
				"body": l.Body, "attributes_number": map[string]float64{"seq": float64(l.Seq)}, "resources_string": map[string]string{"k8s.node.name": l.Node}}})
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"type": "raw", "data": map[string]any{"results": []any{map[string]any{"queryName": "A", "rows": rows}}}}})
	case spec.Signal == "traces" && q.RequestType == "scalar":
		m := service.FindStringSubmatch(spec.Filter.Expression)
		data := [][]any{}
		if m != nil {
			for _, sp := range s.spans[m[1]] {
				data = append(data, []any{sp.Name, sp.Status, sp.Count})
			}
		}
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
