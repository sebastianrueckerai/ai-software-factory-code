// Package hcloudtest is a fake Hetzner Cloud API over HTTP for tests:
// servers, firewalls, volumes, primary IPs and the pricing catalogue, as
// the API documents them. Lists page with page and per_page and answer
// meta.pagination; label_selector filters them; every request needs the
// bearer token; a failure answers Hetzner's error object
// {"error":{"code","message"}}. A server's create gives it a primary IPv4
// that its delete takes with it, and a firewall applied to a server that
// still exists answers resource_in_use to its delete.
//
// It does not run actions: a create or a delete is done at once, unless
// HoldDeletes keeps deleted servers in status deleting until
// FinishDeletes.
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

	mu         sync.Mutex
	nextID     int64
	servers    map[int64]*server
	firewalls  map[int64]*firewall
	volumes    map[int64]*volume
	primaryIPs map[int64]*primaryIP
	holdDelete bool
	faults     []fault
	requests   []Request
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
	ip         int64
}

type firewall struct {
	ID        int64             `json:"id"`
	Name      string            `json:"name"`
	Labels    map[string]string `json:"labels"`
	Created   time.Time         `json:"created"`
	Rules     []any             `json:"rules"`
	AppliedTo []any             `json:"applied_to"`
}

type volume struct {
	ID      int64             `json:"id"`
	Name    string            `json:"name"`
	Size    int               `json:"size"`
	Server  *int64            `json:"server"`
	Labels  map[string]string `json:"labels"`
	Created time.Time         `json:"created"`
}

type primaryIP struct {
	ID           int64             `json:"id"`
	IP           string            `json:"ip"`
	Type         string            `json:"type"`
	AssigneeID   *int64            `json:"assignee_id"`
	AssigneeType string            `json:"assignee_type"`
	AutoDelete   bool              `json:"auto_delete"`
	Labels       map[string]string `json:"labels"`
	Created      time.Time         `json:"created"`
}

// New starts a project that the test's end stops. Its catalogue prices
// cx33 and a primary IPv4 in fsn1, nbg1 and hel1, and volumes.
func New(t testing.TB) *Cloud {
	c := &Cloud{servers: map[int64]*server{}, firewalls: map[int64]*firewall{}, volumes: map[int64]*volume{}, primaryIPs: map[int64]*primaryIP{}, nextID: 100}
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

// Throttle answers the next request of route 429 rate_limit_exceeded with
// the Retry-After header.
func (c *Cloud) Throttle(route, retryAfter string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults = append(c.faults, fault{route: route, status: http.StatusTooManyRequests, code: "rate_limit_exceeded", message: "limit of 3600 requests per hour reached", retryAfter: retryAfter})
}

// HoldDeletes keeps each server deleted from now on in status deleting,
// still listed and still holding its firewalls, until FinishDeletes.
func (c *Cloud) HoldDeletes(hold bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holdDelete = hold
}

// FinishDeletes removes every server in status deleting.
func (c *Cloud) FinishDeletes() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, s := range c.servers {
		if s.Status == "deleting" {
			c.removeServer(id)
		}
	}
}

// AddVolume adds a volume attached to serverID (0 for none).
func (c *Cloud) AddVolume(name string, size int, serverID int64, labels map[string]string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := &volume{ID: c.id(), Name: name, Size: size, Labels: labels, Created: time.Now().UTC()}
	if serverID != 0 {
		v.Server = &serverID
	}
	c.volumes[v.ID] = v
	return v.ID
}

// AddPrimaryIP adds an unassigned primary IPv4.
func (c *Cloud) AddPrimaryIP(labels map[string]string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.id()
	c.primaryIPs[id] = &primaryIP{ID: id, IP: fmt.Sprintf("192.0.2.%d", id%250+1), Type: "ipv4", Labels: labels, Created: time.Now().UTC()}
	return id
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
		s, ok := c.servers[id]
		if !ok {
			notFound(w, "server", id)
			return
		}
		if c.holdDelete {
			s.Status = "deleting"
		} else {
			c.removeServer(id)
		}
		writeJSON(w, http.StatusOK, map[string]any{"action": action("delete_server", id, "server")})
	case "GET /firewalls":
		var fws []*firewall
		for _, f := range values(c.firewalls) {
			fws = append(fws, c.appliedTo(f))
		}
		list(w, r, "firewalls", fws, func(f *firewall) map[string]string { return f.Labels })
	case "POST /firewalls":
		c.createFirewall(w, body)
	case "GET /firewalls/{id}":
		if f, ok := c.firewalls[id]; ok {
			writeJSON(w, http.StatusOK, map[string]any{"firewall": c.appliedTo(f)})
			return
		}
		notFound(w, "firewall", id)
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
	case "GET /volumes":
		list(w, r, "volumes", values(c.volumes), func(v *volume) map[string]string { return v.Labels })
	case "GET /volumes/{id}":
		if v, ok := c.volumes[id]; ok {
			writeJSON(w, http.StatusOK, map[string]any{"volume": v})
			return
		}
		notFound(w, "volume", id)
	case "POST /volumes/{id}/actions/detach":
		v, ok := c.volumes[id]
		if !ok {
			notFound(w, "volume", id)
			return
		}
		v.Server = nil
		writeJSON(w, http.StatusCreated, map[string]any{"action": action("detach_volume", id, "volume")})
	case "DELETE /volumes/{id}":
		v, ok := c.volumes[id]
		switch {
		case !ok:
			notFound(w, "volume", id)
		case v.Server != nil:
			apiError(w, http.StatusLocked, "locked", "volume with ID '"+strconv.FormatInt(id, 10)+"' is attached")
		default:
			delete(c.volumes, id)
			w.WriteHeader(http.StatusNoContent)
		}
	case "GET /primary_ips":
		list(w, r, "primary_ips", values(c.primaryIPs), func(p *primaryIP) map[string]string { return p.Labels })
	case "GET /primary_ips/{id}":
		if p, ok := c.primaryIPs[id]; ok {
			writeJSON(w, http.StatusOK, map[string]any{"primary_ip": p})
			return
		}
		notFound(w, "primary_ip", id)
	case "DELETE /primary_ips/{id}":
		p, ok := c.primaryIPs[id]
		switch {
		case !ok:
			notFound(w, "primary_ip", id)
		case p.AssigneeID != nil:
			apiError(w, http.StatusUnprocessableEntity, "resource_in_use", "primary IP with ID '"+strconv.FormatInt(id, 10)+"' is assigned")
		default:
			delete(c.primaryIPs, id)
			w.WriteHeader(http.StatusNoContent)
		}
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
		ip := &primaryIP{ID: c.id(), Type: "ipv4", AssigneeID: &s.ID, AssigneeType: "server", AutoDelete: true, Labels: map[string]string{}, Created: s.Created}
		ip.IP = fmt.Sprintf("203.0.113.%d", ip.ID%250+1)
		c.primaryIPs[ip.ID] = ip
		s.ip = ip.ID
		s.PublicNet["ipv4"] = map[string]any{"id": ip.ID, "ip": ip.IP}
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

func (c *Cloud) removeServer(id int64) {
	s := c.servers[id]
	delete(c.servers, id)
	if ip, ok := c.primaryIPs[s.ip]; ok {
		if ip.AutoDelete {
			delete(c.primaryIPs, s.ip)
		} else {
			ip.AssigneeID = nil
		}
	}
	for _, v := range c.volumes {
		if v.Server != nil && *v.Server == id {
			v.Server = nil
		}
	}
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

// selector is a label selector as Hetzner reads one: comma-separated
// terms, each k=v, k==v, k!=v, k, !k, k in (a,b) or k notin (a,b), all of
// which must hold.
type selector []func(map[string]string) bool

func (s selector) matches(labels map[string]string) bool {
	for _, term := range s {
		if !term(labels) {
			return false
		}
	}
	return true
}

func parseSelector(sel string) (selector, error) {
	var out selector
	depth, start := 0, 0
	var terms []string
	for i, r := range sel {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				terms = append(terms, sel[start:i])
				start = i + 1
			}
		}
	}
	if sel != "" {
		terms = append(terms, sel[start:])
	}
	for _, term := range terms {
		term = strings.TrimSpace(term)
		switch {
		case term == "":
			return nil, fmt.Errorf("empty term in %q", sel)
		case strings.Contains(term, "!="):
			k, v, _ := strings.Cut(term, "!=")
			out = append(out, func(l map[string]string) bool { got, ok := l[k]; return !ok || got != v })
		case strings.Contains(term, "=="):
			k, v, _ := strings.Cut(term, "==")
			out = append(out, func(l map[string]string) bool { got, ok := l[k]; return ok && got == v })
		case strings.Contains(term, "="):
			k, v, _ := strings.Cut(term, "=")
			out = append(out, func(l map[string]string) bool { got, ok := l[k]; return ok && got == v })
		case strings.Contains(term, " notin "), strings.Contains(term, " in "):
			op := " in "
			if strings.Contains(term, " notin ") {
				op = " notin "
			}
			k, set, _ := strings.Cut(term, op)
			set = strings.TrimSpace(set)
			if !strings.HasPrefix(set, "(") || !strings.HasSuffix(set, ")") {
				return nil, fmt.Errorf("set of %q is not in parentheses", term)
			}
			vals := strings.Split(set[1:len(set)-1], ",")
			for i := range vals {
				vals[i] = strings.TrimSpace(vals[i])
			}
			k = strings.TrimSpace(k)
			in := op == " in "
			out = append(out, func(l map[string]string) bool {
				got, ok := l[k]
				return (ok && slices.Contains(vals, got)) == in
			})
		case strings.HasPrefix(term, "!"):
			k := term[1:]
			out = append(out, func(l map[string]string) bool { _, ok := l[k]; return !ok })
		default:
			out = append(out, func(l map[string]string) bool { _, ok := l[term]; return ok })
		}
	}
	return out, nil
}
