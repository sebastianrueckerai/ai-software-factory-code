// Package hcloudtest is a fake Hetzner Cloud API over HTTP for tests:
// servers, firewalls and the pricing catalogue, as the API documents them;
// it holds no volume and no primary IP object of its own, so their lists
// are empty.
// Lists page with page and per_page and answer meta.pagination;
// label_selector filters them; every request needs the bearer token; a
// failure answers Hetzner's error object {"error":{"code","message"}}. A
// server's create gives it a primary IPv4, and a firewall applied to a
// server that still exists answers resource_in_use to its delete.
//
// It does not run actions: a create or a delete is done at once.
package hcloudtest

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Token is the one bearer token the fake accepts.
const Token = "hcloudtest-token"

// Cloud is one Hetzner Cloud project.
type Cloud struct {
	URL string // the API's base, as hcloud.Client.BaseURL takes it

	mu        sync.Mutex
	nextID    int64
	servers   map[int64]*server
	firewalls map[int64]*firewall
	faults    []fault
	requests  []Request
	// Pricing is the catalogue GET /pricing answers.
	Pricing map[string]any
}

// Request is one request received.
type Request struct {
	Method, Path string
	Query        map[string][]string
	Body         []byte
}

type fault struct {
	route         string
	status        int
	code, message string
	retryAfter    string
}

type server struct {
	ID         int64             `json:"id"`
	Name       string            `json:"name"`
	Status     string            `json:"status"`
	Labels     map[string]string `json:"labels"`
	Created    time.Time         `json:"created"`
	ServerType map[string]any    `json:"server_type"`
	Datacenter map[string]any    `json:"datacenter"`
	PublicNet  map[string]any    `json:"public_net"`
}

type firewall struct {
	ID        int64             `json:"id"`
	Name      string            `json:"name"`
	Labels    map[string]string `json:"labels"`
	Created   time.Time         `json:"created"`
	Rules     []any             `json:"rules"`
	AppliedTo []any             `json:"applied_to"`
}

// New starts a project that the test's end stops. Its catalogue prices
// cx33, a primary IPv4 and volumes.
func New(t testing.TB) *Cloud {
	c := &Cloud{servers: map[int64]*server{}, firewalls: map[int64]*firewall{}, nextID: 100}
	prices := func(hourly, monthly string) []any {
		var out []any
		for _, loc := range []string{"fsn1", "nbg1", "hel1"} {
			out = append(out, map[string]any{"location": loc,
				"price_hourly":  map[string]any{"net": hourly, "gross": hourly},
				"price_monthly": map[string]any{"net": monthly, "gross": monthly}})
		}
		return out
	}
	c.Pricing = map[string]any{
		"currency":     "EUR",
		"server_types": []any{map[string]any{"id": 116, "name": "cx33", "prices": prices("0.0088", "5.49")}},
		"primary_ips":  []any{map[string]any{"type": "ipv4", "prices": prices("0.0008", "0.50")}},
		"volume":       map[string]any{"price_per_gb_month": map[string]any{"net": "0.044", "gross": "0.044"}},
	}
	srv := httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(srv.Close)
	c.URL = srv.URL + "/v1"
	return c
}

// Fail answers the next request of route ("POST /servers", "DELETE
// /firewalls/{id}" as a pattern of the path's shape) with the error;
// several calls queue in order.
func (c *Cloud) Fail(route string, status int, code, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults = append(c.faults, fault{route: route, status: status, code: code, message: message})
}

// Servers are the names of the project's servers by id, with their
// status.
func (c *Cloud) Servers() map[int64]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[int64]string{}
	for id, s := range c.servers {
		out[id] = s.Name + " " + s.Status
	}
	return out
}

// SetStatus sets server id's status: "off" reads as a machine that stopped
// or died.
func (c *Cloud) SetStatus(id int64, status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.servers[id].Status = status
}

// Firewalls are the names of the project's firewalls by id.
func (c *Cloud) Firewalls() map[int64]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[int64]string{}
	for id, f := range c.firewalls {
		out[id] = f.Name
	}
	return out
}

// Requests are the requests received so far.
func (c *Cloud) Requests() []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// Calls are the requests received so far as "METHOD path", the path
// without the base.
func (c *Cloud) Calls() []string {
	var out []string
	for _, r := range c.Requests() {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func (c *Cloud) id() int64 {
	c.nextID++
	return c.nextID
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // a failed write reaches the client as a cut body
}

func apiError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message, "details": map[string]any{}}})
}

func action(command string, id int64, typ string) map[string]any {
	now := time.Now().UTC()
	return map[string]any{"id": id * 1000, "command": command, "status": "running", "progress": 0, "started": now, "finished": nil,
		"resources": []any{map[string]any{"id": id, "type": typ}}, "error": nil}
}

// shape is the path's route: each number becomes {id}.
func shape(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if _, err := strconv.ParseInt(p, 10, 64); err == nil && p != "" {
			parts[i] = "{id}"
		}
	}
	return strings.Join(parts, "/")
}

func (c *Cloud) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, Request{Method: r.Method, Path: path, Query: r.URL.Query(), Body: body})
	if r.Header.Get("Authorization") != "Bearer "+Token {
		apiError(w, http.StatusUnauthorized, "unauthorized", "unable to authenticate")
		return
	}
	route := r.Method + " " + shape(path)
	if i := slices.IndexFunc(c.faults, func(f fault) bool { return f.route == route }); i >= 0 {
		f := c.faults[i]
		c.faults = slices.Delete(c.faults, i, i+1)
		if f.retryAfter != "" {
			w.Header().Set("Retry-After", f.retryAfter)
		}
		apiError(w, f.status, f.code, f.message)
		return
	}
	var id int64
	if parts := strings.Split(path, "/"); len(parts) > 2 {
		id, _ = strconv.ParseInt(parts[2], 10, 64)
	}
	switch route {
	case "GET /pricing":
		writeJSON(w, http.StatusOK, map[string]any{"pricing": c.Pricing})
	case "GET /servers":
		list(w, r, "servers", values(c.servers), func(s *server) map[string]string { return s.Labels })
	case "POST /servers":
		c.createServer(w, body)
	case "GET /servers/{id}":
		if s, ok := c.servers[id]; ok {
			writeJSON(w, http.StatusOK, map[string]any{"server": s})
			return
		}
		notFound(w, "server", id)
	case "DELETE /servers/{id}":
		if _, ok := c.servers[id]; !ok {
			notFound(w, "server", id)
			return
		}
		delete(c.servers, id)
		writeJSON(w, http.StatusOK, map[string]any{"action": action("delete_server", id, "server")})
	case "GET /firewalls":
		fws := values(c.firewalls)
		for i, f := range fws {
			fws[i] = c.appliedTo(f)
		}
		list(w, r, "firewalls", fws, func(f *firewall) map[string]string { return f.Labels })
	case "GET /firewalls/{id}":
		if f, ok := c.firewalls[id]; ok {
			writeJSON(w, http.StatusOK, map[string]any{"firewall": c.appliedTo(f)})
			return
		}
		notFound(w, "firewall", id)
	case "GET /volumes":
		list(w, r, "volumes", []*server{}, func(*server) map[string]string { return nil })
	case "GET /primary_ips":
		list(w, r, "primary_ips", []*server{}, func(*server) map[string]string { return nil })
	case "POST /firewalls":
		c.createFirewall(w, body)
	case "DELETE /firewalls/{id}":
		f, ok := c.firewalls[id]
		if !ok {
			notFound(w, "firewall", id)
			return
		}
		if len(c.appliedTo(f).AppliedTo) > 0 {
			apiError(w, http.StatusUnprocessableEntity, "resource_in_use", "firewall with ID '"+strconv.FormatInt(id, 10)+"' is still in use")
			return
		}
		delete(c.firewalls, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		apiError(w, http.StatusNotFound, "not_found", "no route for "+route)
	}
}

func notFound(w http.ResponseWriter, kind string, id int64) {
	apiError(w, http.StatusNotFound, "not_found", fmt.Sprintf("%s with ID '%d' not found", kind, id))
}

func values[T any](m map[int64]*T) []*T {
	ids := slices.Sorted(maps.Keys(m))
	out := make([]*T, 0, len(ids))
	for _, id := range ids {
		out = append(out, m[id])
	}
	return out
}

func (c *Cloud) createServer(w http.ResponseWriter, body []byte) {
	var req struct {
		Name       string            `json:"name"`
		ServerType string            `json:"server_type"`
		Location   string            `json:"location"`
		Image      string            `json:"image"`
		Labels     map[string]string `json:"labels"`
		Firewalls  []struct {
			Firewall int64 `json:"firewall"`
		} `json:"firewalls"`
		PublicNet *struct {
			EnableIPv4 bool `json:"enable_ipv4"`
		} `json:"public_net"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "json_error", err.Error())
		return
	}
	if req.Name == "" || req.ServerType == "" || req.Image == "" {
		apiError(w, http.StatusBadRequest, "invalid_input", "invalid input in fields 'name', 'server_type', 'image'")
		return
	}
	for _, s := range c.servers {
		if s.Name == req.Name {
			apiError(w, http.StatusConflict, "uniqueness_error", "server name is already used")
			return
		}
	}
	for _, f := range req.Firewalls {
		if _, ok := c.firewalls[f.Firewall]; !ok {
			apiError(w, http.StatusNotFound, "not_found", fmt.Sprintf("firewall with ID '%d' not found", f.Firewall))
			return
		}
	}
	s := &server{ID: c.id(), Name: req.Name, Status: "initializing", Labels: req.Labels, Created: time.Now().UTC(),
		ServerType: map[string]any{"name": req.ServerType}, Datacenter: map[string]any{"location": map[string]any{"name": req.Location}}}
	var fws []any
	for _, f := range req.Firewalls {
		fws = append(fws, map[string]any{"id": f.Firewall, "status": "applied"})
	}
	s.PublicNet = map[string]any{"ipv4": nil, "firewalls": fws}
	if req.PublicNet == nil || req.PublicNet.EnableIPv4 {
		id := c.id()
		s.PublicNet["ipv4"] = map[string]any{"id": id, "ip": fmt.Sprintf("203.0.113.%d", id%250+1)}
	}
	c.servers[s.ID] = s
	writeJSON(w, http.StatusCreated, map[string]any{"server": s, "action": action("create_server", s.ID, "server"), "next_actions": []any{}, "root_password": nil})
}

func (c *Cloud) createFirewall(w http.ResponseWriter, body []byte) {
	var req struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
		Rules  []any             `json:"rules"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "json_error", err.Error())
		return
	}
	if req.Name == "" {
		apiError(w, http.StatusBadRequest, "invalid_input", "invalid input in field 'name'")
		return
	}
	for _, f := range c.firewalls {
		if f.Name == req.Name {
			apiError(w, http.StatusConflict, "uniqueness_error", "firewall name is already used")
			return
		}
	}
	f := &firewall{ID: c.id(), Name: req.Name, Labels: req.Labels, Created: time.Now().UTC(), Rules: req.Rules, AppliedTo: []any{}}
	if f.Rules == nil {
		f.Rules = []any{}
	}
	c.firewalls[f.ID] = f
	writeJSON(w, http.StatusCreated, map[string]any{"firewall": f, "actions": []any{}})
}

// appliedTo is f with the servers it is applied to, deleting ones too.
func (c *Cloud) appliedTo(f *firewall) *firewall {
	out := *f
	out.AppliedTo = []any{}
	for _, s := range values(c.servers) {
		fws, _ := s.PublicNet["firewalls"].([]any)
		for _, ref := range fws {
			if ref.(map[string]any)["id"] == f.ID {
				out.AppliedTo = append(out.AppliedTo, map[string]any{"type": "server", "server": map[string]any{"id": s.ID}})
			}
		}
	}
	return &out
}

// list answers one page of items that match the request's label_selector,
// under key, with meta.pagination; per_page is 25 by default and 50 at
// most.
func list[T any](w http.ResponseWriter, r *http.Request, key string, items []*T, labels func(*T) map[string]string) {
	sel, err := parseSelector(r.URL.Query().Get("label_selector"))
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_input", "label_selector: "+err.Error())
		return
	}
	matched := []*T{}
	for _, it := range items {
		if sel.matches(labels(it)) {
			matched = append(matched, it)
		}
	}
	page, perPage := 1, 25
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	if n, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && n > 0 {
		perPage = min(n, 50)
	}
	last := max(1, (len(matched)+perPage-1)/perPage)
	from := min((page-1)*perPage, len(matched))
	num := func(n int, ok bool) any {
		if !ok {
			return nil
		}
		return n
	}
	writeJSON(w, http.StatusOK, map[string]any{key: matched[from:min(from+perPage, len(matched))],
		"meta": map[string]any{"pagination": map[string]any{"page": page, "per_page": perPage,
			"previous_page": num(page-1, page > 1), "next_page": num(page+1, page < last), "last_page": last, "total_entries": len(matched)}}})
}

// selector is a label selector of k=v terms, comma-separated, all of
// which must hold: the one form the factory sends.
type selector map[string]string

func (s selector) matches(labels map[string]string) bool {
	for k, v := range s {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

func parseSelector(sel string) (selector, error) {
	out := selector{}
	if sel == "" {
		return out, nil
	}
	for _, term := range strings.Split(sel, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(term), "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%q is no k=v term", term)
		}
		out[k] = v
	}
	return out, nil
}
