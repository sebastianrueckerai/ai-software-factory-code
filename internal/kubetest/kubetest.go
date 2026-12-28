// Package kubetest is a fake Kubernetes API server over HTTPS for tests:
// objects by their REST path, lists with label and field selectors and in
// chunks, create, delete, server-side apply, a pod's log, SubjectAccessReviews
// a test scripts the answers of, the bearer token checked on every request,
// and scripted faults. Dir holds the token and the CA certificate as a pod's
// service-account mount does, so a client under test connects and
// authenticates through its real code.
//
// It does not check that an object's namespace exists, deletes at once
// where the API server may finish a delete later, and ends a followed log
// at its end.
package kubetest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Server is one fake API server.
type Server struct {
	URL  string // https://Host:Port
	Host string
	Port string
	// Dir holds the files of a service-account mount: token and ca.crt.
	Dir string

	t        testing.TB
	mu       sync.Mutex
	token    string
	version  int
	objects  map[string]map[string]any // by object path
	logs     map[string]string         // by pod path
	requests []Request
	faults   []Fault
	// allows are the SubjectAccessReviews a test answers yes, by question;
	// every other question answers no.
	allows map[review]bool
}

// review is one SubjectAccessReview's question: whether user may verb
// resource, as kubectl names it (TYPE or TYPE.GROUP), in namespace.
type review struct{ user, verb, resource, namespace string }

// Request is one request the server received, before its fault or answer.
type Request struct {
	Method      string
	Path        string
	Query       url.Values
	ContentType string
	Body        []byte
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

// Throttle answers 429 Too Many Requests with the Retry-After header,
// none when retryAfter is "", as the API server's priority and fairness
// does.
func Throttle(retryAfter string) Fault {
	return func(w http.ResponseWriter, _ *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		writeStatus(w, http.StatusTooManyRequests, "TooManyRequests", "too many requests, please try again later")
	}
}

// New starts a server that the test's end stops.
func New(t testing.TB) *Server {
	s := &Server{t: t, token: "kubetest-token", objects: map[string]map[string]any{}, logs: map[string]string{}, allows: map[review]bool{}, Dir: t.TempDir()}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // a client that refuses the certificate is a test's own finding
	// No keep-alives: a session in a synctest bubble cannot carry a
	// connection's idle reader in an IO wait across a bubble wait.
	srv.Config.SetKeepAlivesEnabled(false)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	var err error
	if s.Host, s.Port, err = net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://")); err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(s.Dir, "ca.crt"), ca, 0o600); err != nil {
		t.Fatal(err)
	}
	s.SetToken(s.token)
	return s
}

// SetToken makes tok the one token the server accepts and writes it to
// Dir, as a projected token's rotation does.
func (s *Server) SetToken(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = tok
	if err := os.WriteFile(filepath.Join(s.Dir, "token"), []byte(tok+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// Fail answers the next requests with the faults, one each, in order; a
// nil fault lets its request through.
func (s *Server) Fail(faults ...Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = append(s.faults, faults...)
}

// Allow answers yes to the SubjectAccessReview of user on verb resource in
// namespace, as a grant does, resource as kubectl names it (TYPE or
// TYPE.GROUP); a question no Allow names answers no.
func (s *Server) Allow(user, verb, resource, namespace string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allows[review{user, verb, resource, namespace}] = true
}

// Requests are the requests received so far. What a request without a fault
// made or deleted shows no later than the request.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Put stores the object of JSON at its path, as if a client had created
// it: its name and namespace come from the path, and a uid and a
// resourceVersion are set when it has none.
func (s *Server) Put(path, obj string) {
	r, ok := parse(path)
	if !ok || r.name == "" || r.sub != "" {
		s.t.Fatalf("kubetest: %s is no object's path", path)
	}
	var o map[string]any
	if err := json.Unmarshal([]byte(obj), &o); err != nil {
		s.t.Fatalf("kubetest: %s: %v", path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := metadata(o)
	meta["name"] = r.name
	if r.ns != "" {
		meta["namespace"] = r.ns
	}
	if meta["uid"] == nil {
		meta["uid"] = fmt.Sprintf("uid-%s", r.name)
	}
	if meta["resourceVersion"] == nil {
		meta["resourceVersion"] = s.nextVersion()
	}
	s.objects[r.key()] = o
}

// Object is the stored Object at path, and whether it exists.
func (s *Server) Object(path string) (map[string]any, bool) {
	r, ok := parse(path)
	if !ok {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[r.key()]
	return o, ok
}

// Delete removes the object at its path, as a client's delete does; a
// namespace's delete takes its contents with it.
func (s *Server) Delete(path string) {
	r, ok := parse(path)
	if !ok || r.name == "" || r.sub != "" {
		s.t.Fatalf("kubetest: %s is no object's path", path)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[r.key()]; !ok {
		return
	}
	delete(s.objects, r.key())
	delete(s.logs, r.key())
	if r.resource == "namespaces" {
		for k := range s.objects {
			if strings.Contains(k, "/namespaces/"+r.name+"/") {
				delete(s.objects, k)
				delete(s.logs, k)
			}
		}
	}
}

// SetLog sets the log of the pod at podPath to text.
func (s *Server) SetLog(podPath, text string) {
	r, ok := parse(podPath)
	if !ok {
		s.t.Fatalf("kubetest: %s is no pod's path", podPath)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs[r.key()] = text
}

// SetPodStatus sets the phase and the pod IP of the pod at podPath, as a
// node reports them once the pod runs; a start reads the phase and the
// address back through its client, which answers the real code.
func (s *Server) SetPodStatus(podPath, phase, ip string) {
	r, ok := parse(podPath)
	if !ok || r.name == "" || r.resource != "pods" || r.sub != "" {
		s.t.Fatalf("kubetest: %s is no pod's path", podPath)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[r.key()]
	if !ok {
		s.t.Fatalf("kubetest: pod %s does not exist", podPath)
	}
	st, _ := o["status"].(map[string]any)
	if st == nil {
		st = map[string]any{}
		o["status"] = st
	}
	st["phase"] = phase
	if ip != "" {
		st["podIP"] = ip
	}
}

// AppendLog appends text to the pod's log at podPath, as its container
// writes it over the pod's life; the log's next read answers it too, so a
// follower sees it after the lines it has already read.
func (s *Server) AppendLog(podPath, text string) {
	r, ok := parse(podPath)
	if !ok {
		s.t.Fatalf("kubetest: %s is no pod's path", podPath)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs[r.key()] += text
}

// EndPod ends the pod at podPath as the kubelet reports an ended
// container: the phase is phase, reason the pod's own (DeadlineExceeded,
// Evicted, "" for none), and the pod's first container terminated with
// exitCode, Completed on zero and Error otherwise.
func (s *Server) EndPod(podPath, phase, reason string, exitCode int32) {
	r, ok := parse(podPath)
	if !ok || r.name == "" || r.resource != "pods" || r.sub != "" {
		s.t.Fatalf("kubetest: %s is no pod's path", podPath)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[r.key()]
	if !ok {
		s.t.Fatalf("kubetest: pod %s does not exist", podPath)
	}
	st, _ := o["status"].(map[string]any)
	if st == nil {
		st = map[string]any{}
		o["status"] = st
	}
	st["phase"] = phase
	if reason != "" {
		st["reason"] = reason
	}
	ended := "Error"
	if exitCode == 0 {
		ended = "Completed"
	}
	name := "container"
	if spec, _ := o["spec"].(map[string]any); spec != nil {
		if cs, _ := spec["containers"].([]any); len(cs) > 0 {
			name, _ = cs[0].(map[string]any)["name"].(string)
		}
	}
	st["containerStatuses"] = []any{map[string]any{"name": name,
		"state": map[string]any{"terminated": map[string]any{"exitCode": exitCode, "reason": ended}}}}
}

// AwaitPods answers the paths of the pods a client created in namespace
// ns with names of prefix, in the order of their creation, waiting for n
// of them: fewer when not all came in 10 seconds. The pods' status and
// log are then the test's to set.
func (s *Server) AwaitPods(ns, prefix string, n int) []string {
	created := "/api/v1/namespaces/" + ns + "/pods"
	var paths []string
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		paths = nil
		for _, r := range s.Requests() {
			if r.Method != http.MethodPost || r.Path != created {
				continue
			}
			var pod struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			}
			if json.Unmarshal(r.Body, &pod) == nil && strings.HasPrefix(pod.Metadata.Name, prefix) {
				paths = append(paths, created+"/"+pod.Metadata.Name)
			}
		}
		if len(paths) >= n || time.Now().After(end) {
			return paths
		}
	}
}

func (s *Server) nextVersion() string {
	s.version++
	return strconv.Itoa(s.version)
}

// ref is a REST path taken apart: the group and version's prefix
// (/api/v1 or /apis/<group>/<version>), the namespace for a namespaced
// path, the resource, the object's name and a subresource.
type ref struct{ gv, ns, resource, name, sub string }

func parse(p string) (ref, bool) {
	var r ref
	var rest []string
	switch segs := strings.Split(strings.Trim(p, "/"), "/"); {
	case len(segs) >= 3 && segs[0] == "api" && segs[1] == "v1":
		r.gv, rest = "/api/v1", segs[2:]
	case len(segs) >= 4 && segs[0] == "apis":
		r.gv, rest = "/apis/"+segs[1]+"/"+segs[2], segs[3:]
	default:
		return r, false
	}
	if len(rest) >= 3 && rest[0] == "namespaces" {
		r.ns, rest = rest[1], rest[2:]
	}
	// the namespace object itself: /api/v1/namespaces/<ns>
	if len(rest) == 0 && r.ns != "" {
		r.resource, r.name = "namespaces", r.ns
		r.ns = ""
		return r, true
	}
	if len(rest) > 3 {
		return r, false
	}
	rest = append(rest, "", "")
	r.resource, r.name, r.sub = rest[0], rest[1], rest[2]
	return r, r.resource != ""
}

func (r ref) key() string {
	k := r.gv
	if r.ns != "" {
		k += "/namespaces/" + r.ns
	}
	return k + "/" + r.resource + "/" + r.name
}

func metadata(o map[string]any) map[string]any {
	meta, _ := o["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		o["metadata"] = meta
	}
	return meta
}

// writeStatus answers with a metav1.Status, the body the API server sends
// with every failure.
func writeStatus(w http.ResponseWriter, code int, reason, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{ // the client reads what arrives
		"kind": "Status", "apiVersion": "v1", "metadata": map[string]any{},
		"status": "Failure", "message": message, "reason": reason, "code": code,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // the client reads what arrives
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	// one hold of the lock from the record to the answer: who reads a request
	// in Requests finds what it made
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(),
		ContentType: r.Header.Get("Content-Type"), Body: body})
	if len(s.faults) > 0 {
		fault := s.faults[0]
		s.faults = s.faults[1:]
		if fault != nil {
			// a fault may call the server
			s.mu.Unlock()
			defer s.mu.Lock()
			fault(w, r)
			return
		}
	}
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "Unauthorized")
		return
	}
	ref, ok := parse(r.URL.Path)
	if !ok {
		writeStatus(w, http.StatusNotFound, "NotFound", "the server could not find the requested resource")
		return
	}
	switch {
	case r.Method == http.MethodGet && ref.sub == "log":
		s.podLog(w, r, ref)
	case r.Method == http.MethodGet && ref.name == "":
		s.list(w, r, ref)
	case r.Method == http.MethodGet && ref.sub == "":
		if o, ok := s.objects[ref.key()]; ok {
			writeJSON(w, http.StatusOK, o)
			return
		}
		notFound(w, ref)
	case r.Method == http.MethodPost && ref.gv == "/apis/authorization.k8s.io/v1" && ref.resource == "subjectaccessreviews" && ref.name == "":
		s.subjectAccessReview(w, body)
	case r.Method == http.MethodPost && ref.name == "":
		s.create(w, ref, body)
	case r.Method == http.MethodDelete && ref.name != "" && ref.sub == "":
		if _, ok := s.objects[ref.key()]; !ok {
			notFound(w, ref)
			return
		}
		delete(s.objects, ref.key())
		delete(s.logs, ref.key())
		// a namespace's delete takes its contents with it, as the API
		// server's does
		if ref.resource == "namespaces" {
			for k := range s.objects {
				if strings.Contains(k, "/namespaces/"+ref.name+"/") {
					delete(s.objects, k)
					delete(s.logs, k)
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
	case r.Method == http.MethodPut && ref.name != "" && ref.sub == "":
		var o map[string]any
		old, ok := s.objects[ref.key()]
		if !ok {
			notFound(w, ref)
			return
		}
		if err := json.Unmarshal(body, &o); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
			return
		}
		if v := metadata(o)["resourceVersion"]; v != nil && v != metadata(old)["resourceVersion"] {
			writeStatus(w, http.StatusConflict, "Conflict", "the object has been modified; please apply your changes to the latest version and try again")
			return
		}
		metadata(o)["resourceVersion"] = s.nextVersion()
		s.objects[ref.key()] = o
		writeJSON(w, http.StatusOK, o)
	case r.Method == http.MethodPatch && ref.name != "" && ref.sub == "":
		s.apply(w, r, ref, body)
	default:
		writeStatus(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "the server does not allow this method on the requested resource")
	}
}

// subjectAccessReview answers one SubjectAccessReview as the API server
// does a user no grant covers: allowed when the test allowed the question
// (Allow), denied otherwise.
func (s *Server) subjectAccessReview(w http.ResponseWriter, body []byte) {
	var sar struct {
		Spec map[string]any `json:"spec"`
	}
	if err := json.Unmarshal(body, &sar); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	attrs, _ := sar.Spec["resourceAttributes"].(map[string]any)
	field := func(key string) string { v, _ := attrs[key].(string); return v }
	user, _ := sar.Spec["user"].(string)
	resource := field("resource")
	if group := field("group"); group != "" {
		resource += "." + group
	}
	status := map[string]any{"allowed": false, "reason": ""}
	if s.allows[review{user, field("verb"), resource, field("namespace")}] {
		status = map[string]any{"allowed": true, "reason": "RBAC: allowed by kubetest"}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"kind": "SubjectAccessReview", "apiVersion": "authorization.k8s.io/v1",
		"metadata": map[string]any{"creationTimestamp": nil}, "spec": sar.Spec, "status": status})
}

func notFound(w http.ResponseWriter, r ref) {
	writeStatus(w, http.StatusNotFound, "NotFound", fmt.Sprintf("%s %q not found", r.resource, r.name))
}

func (s *Server) create(w http.ResponseWriter, r ref, body []byte) {
	var o map[string]any
	if err := json.Unmarshal(body, &o); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	meta := metadata(o)
	name, _ := meta["name"].(string)
	if name == "" {
		writeStatus(w, http.StatusUnprocessableEntity, "Invalid", "metadata.name: Required value: name or generateName is required")
		return
	}
	r.name = name
	if _, ok := s.objects[r.key()]; ok {
		writeStatus(w, http.StatusConflict, "AlreadyExists", fmt.Sprintf("%s %q already exists", r.resource, name))
		return
	}
	if r.ns != "" {
		meta["namespace"] = r.ns
	}
	meta["uid"] = fmt.Sprintf("uid-%s", name)
	meta["resourceVersion"] = s.nextVersion()
	meta["creationTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	s.objects[r.key()] = o
	writeJSON(w, http.StatusCreated, o)
}

// apply is a server-side apply: the fields of the body set over the
// object's, the object made when there is none. Its resourceVersion
// changes only when the object does.
func (s *Server) apply(w http.ResponseWriter, req *http.Request, r ref, body []byte) {
	if ct := req.Header.Get("Content-Type"); ct != "application/apply-patch+yaml" {
		writeStatus(w, http.StatusUnsupportedMediaType, "UnsupportedMediaType", fmt.Sprintf("the body of the request was in an unknown format - accepted media types include: application/apply-patch+yaml; got %q", ct))
		return
	}
	if req.URL.Query().Get("fieldManager") == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "PatchOptions.meta.k8s.io \"\" is invalid: fieldManager: Required value: is required for apply patch")
		return
	}
	var patch map[string]any
	if err := json.Unmarshal(body, &patch); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	if patch["apiVersion"] == nil || patch["kind"] == nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "apiVersion and kind must be set in an apply patch")
		return
	}
	old, exists := s.objects[r.key()]
	o := map[string]any{}
	if exists {
		o = deepCopy(old)
	}
	merge(o, patch)
	meta := metadata(o)
	meta["name"] = r.name
	if r.ns != "" {
		meta["namespace"] = r.ns
	}
	if !exists {
		meta["uid"] = fmt.Sprintf("uid-%s", r.name)
		meta["resourceVersion"] = s.nextVersion()
		s.objects[r.key()] = o
		writeJSON(w, http.StatusCreated, o)
		return
	}
	meta["resourceVersion"] = metadata(old)["resourceVersion"]
	if !reflect.DeepEqual(o, old) {
		meta["resourceVersion"] = s.nextVersion()
	}
	s.objects[r.key()] = o
	writeJSON(w, http.StatusOK, o)
}

func deepCopy(o map[string]any) map[string]any {
	b, _ := json.Marshal(o)
	var c map[string]any
	_ = json.Unmarshal(b, &c) // a stored object always marshals
	return c
}

func merge(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				merge(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

// list answers a collection: across every namespace on a path without
// one, filtered by labelSelector and fieldSelector, ordered by namespace
// and name, and in chunks of limit with a continue token.
func (s *Server) list(w http.ResponseWriter, req *http.Request, r ref) {
	q := req.URL.Query()
	labels, err := selector(q.Get("labelSelector"), true)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "unable to parse requirement: "+err.Error())
		return
	}
	fields, err := selector(q.Get("fieldSelector"), false)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid field selector: "+err.Error())
		return
	}
	var keys []string
	for k, o := range s.objects {
		or, _ := parse(k)
		if or.gv != r.gv || or.resource != r.resource || (r.ns != "" && or.ns != r.ns) {
			continue
		}
		if labels.matches(o, true) && fields.matches(o, false) {
			keys = append(keys, or.ns+"/"+or.name+"\x00"+k)
		}
	}
	slices.Sort(keys)
	if c := q.Get("continue"); c != "" {
		after, err := base64.RawURLEncoding.DecodeString(c)
		if err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "continue key is not valid")
			return
		}
		keys = slices.DeleteFunc(keys, func(k string) bool { return k <= string(after) })
	}
	meta := map[string]any{"resourceVersion": strconv.Itoa(s.version)}
	if n, _ := strconv.Atoi(q.Get("limit")); n > 0 && len(keys) > n {
		meta["continue"] = base64.RawURLEncoding.EncodeToString([]byte(keys[n-1]))
		meta["remainingItemCount"] = len(keys) - n
		keys = keys[:n]
	}
	items := make([]any, 0, len(keys))
	for _, k := range keys {
		_, key, _ := strings.Cut(k, "\x00")
		items = append(items, s.objects[key])
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "List", "apiVersion": "v1", "metadata": meta, "items": items})
}

// requirement is one term of a selector: key = value, key != value, or,
// for labels, key exists.
type requirement struct {
	key, op, value string
}

type requirements []requirement

func selector(sel string, labels bool) (requirements, error) {
	var out requirements
	if sel == "" {
		return out, nil
	}
	for _, term := range strings.Split(sel, ",") {
		var r requirement
		switch k, v, ok := strings.Cut(term, "!="); {
		case ok:
			r = requirement{k, "!=", v}
		default:
			k, v, ok := strings.Cut(term, "=")
			switch {
			case ok:
				r = requirement{k, "=", strings.TrimPrefix(v, "=")}
			case labels:
				r = requirement{term, "exists", ""}
			default:
				return nil, fmt.Errorf("%q: a field selector term is field=value or field!=value", term)
			}
		}
		if r.key == "" || strings.ContainsAny(r.key, " ()") {
			return nil, fmt.Errorf("%q: found unsupported term", term)
		}
		out = append(out, r)
	}
	return out, nil
}

func (rs requirements) matches(o map[string]any, labels bool) bool {
	for _, r := range rs {
		var v string
		var has bool
		if labels {
			ls, _ := metadata(o)["labels"].(map[string]any)
			var x any
			x, has = ls[r.key]
			v, _ = x.(string)
		} else {
			v, has = field(o, r.key)
		}
		switch r.op {
		case "=":
			if !has || v != r.value {
				return false
			}
		case "!=":
			if has && v == r.value {
				return false
			}
		case "exists":
			if !has {
				return false
			}
		}
	}
	return true
}

// field is the value at a dotted path of the object, as a field selector
// reads it.
func field(o map[string]any, path string) (string, bool) {
	var cur any = o
	for _, p := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		if cur, ok = m[p]; !ok {
			return "", false
		}
	}
	switch v := cur.(type) {
	case string:
		return v, true
	case nil:
		return "", false
	default:
		return fmt.Sprint(v), true
	}
}

// podLog answers a pod's log: the last tailLines lines, at most
// limitBytes of them.
func (s *Server) podLog(w http.ResponseWriter, req *http.Request, r ref) {
	if r.resource != "pods" {
		notFound(w, r)
		return
	}
	pod := r
	pod.sub = ""
	if _, ok := s.objects[pod.key()]; !ok {
		notFound(w, pod)
		return
	}
	text := s.logs[pod.key()]
	q := req.URL.Query()
	if q.Has("tailLines") {
		n, err := strconv.Atoi(q.Get("tailLines"))
		if err != nil || n < 0 {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "tailLines must be a non-negative integer")
			return
		}
		lines := strings.SplitAfter(text, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		text = strings.Join(lines[max(0, len(lines)-n):], "")
	}
	if q.Has("limitBytes") {
		n, err := strconv.Atoi(q.Get("limitBytes"))
		if err != nil || n < 1 {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "limitBytes must be a positive integer")
			return
		}
		text = text[:min(len(text), n)]
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.Copy(w, bytes.NewBufferString(text)) // the client reads what arrives
}
