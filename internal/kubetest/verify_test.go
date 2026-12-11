package kubetest_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// call sends one request with the server's token over its CA, as a pod's
// client does, and returns the status and the decoded body.
func call(t *testing.T, s *kubetest.Server, method, path, contentType, body string) (int, map[string]any) {
	t.Helper()
	ca, err := os.ReadFile(filepath.Join(s.Dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := os.ReadFile(filepath.Join(s.Dir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("ca.crt holds no certificate")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, err := http.NewRequest(method, s.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out) // a log answers text
	if out == nil {
		out = map[string]any{"text": string(raw)}
	}
	return res.StatusCode, out
}

func names(list map[string]any) []string {
	var out []string
	items, _ := list["items"].([]any)
	for _, it := range items {
		out = append(out, it.(map[string]any)["metadata"].(map[string]any)["name"].(string))
	}
	return out
}

// Kubernetes API concepts, "Retrieving large results sets in chunks": a
// list with limit answers that many items and a continue token, and the
// next request with that token answers the rest, without a token.
func TestAListAnswersInChunksWithAContinueToken(t *testing.T) {
	s := kubetest.New(t)
	for _, p := range []string{"a", "b", "c"} {
		s.Put("/api/v1/namespaces/ns/pods/"+p, `{}`)
	}
	_, first := call(t, s, "GET", "/api/v1/pods?limit=2", "", "")
	cont, _ := first["metadata"].(map[string]any)["continue"].(string)
	if got := strings.Join(names(first), ","); got != "a,b" || cont == "" {
		t.Fatalf("first chunk %s, continue %q; want a,b and a token", got, cont)
	}
	_, rest := call(t, s, "GET", "/api/v1/pods?limit=2&continue="+cont, "", "")
	if got := strings.Join(names(rest), ","); got != "c" || rest["metadata"].(map[string]any)["continue"] != nil {
		t.Fatalf("second chunk %s, metadata %v; want c and no token", got, rest["metadata"])
	}
}

// Kubernetes "Labels and Selectors": "key=value" selects that value, a
// bare key every value, "!key" its absence, and a comma ANDs the terms.
// Field selectors take "field=value" and "field!=value".
func TestSelectorsSelectAsTheDocumentationSays(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/a", `{"metadata":{"labels":{"task":"t1","tier":"x"}}}`)
	s.Put("/api/v1/namespaces/b", `{"metadata":{"labels":{"task":""}}}`)
	s.Put("/api/v1/namespaces/c", `{"metadata":{"labels":{"other":"y"}}}`)
	s.Put("/api/v1/namespaces/ns/pods/p1", `{"status":{"phase":"Running"}}`)
	s.Put("/api/v1/namespaces/ns/pods/p2", `{"status":{"phase":"Succeeded"}}`)
	for sel, want := range map[string]string{
		"labelSelector=task%3Dt1":            "a",
		"labelSelector=task":                 "a,b",
		"labelSelector=task%3D":              "b",
		"labelSelector=%21task":              "c",
		"labelSelector=task%2Ctier%3Dx":      "a",
		"labelSelector=task%21%3Dt1":         "b,c",
		"fieldSelector=metadata.name%3Db":    "b",
		"fieldSelector=metadata.name%21%3Db": "a,c",
	} {
		if _, list := call(t, s, "GET", "/api/v1/namespaces?"+sel, "", ""); strings.Join(names(list), ",") != want {
			t.Errorf("%s: %v, want %s", sel, names(list), want)
		}
	}
	if _, list := call(t, s, "GET", "/api/v1/pods?fieldSelector=status.phase%21%3DSucceeded%2Cstatus.phase%21%3DFailed", "", ""); strings.Join(names(list), ",") != "p1" {
		t.Errorf("pods not ended: %v, want p1", names(list))
	}
}

// API concepts, "Resource URIs" and the failure Status: a missing object is
// 404 NotFound, a second create of a name 409 AlreadyExists, a request
// without the current token 401 Unauthorized, each with a Status object.
func TestFailuresAnswerAStatusWithTheirCode(t *testing.T) {
	s := kubetest.New(t)
	if code, st := call(t, s, "GET", "/api/v1/namespaces/ns/pods/gone", "", ""); code != 404 || st["kind"] != "Status" || st["reason"] != "NotFound" {
		t.Errorf("missing: %d %v", code, st)
	}
	body := `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"p"}}`
	if code, obj := call(t, s, "POST", "/api/v1/namespaces/ns/pods", "application/json", body); code != 201 ||
		obj["metadata"].(map[string]any)["namespace"] != "ns" || obj["metadata"].(map[string]any)["uid"] == nil {
		t.Errorf("create: %d %v", code, obj)
	}
	if code, st := call(t, s, "POST", "/api/v1/namespaces/ns/pods", "application/json", body); code != 409 || st["reason"] != "AlreadyExists" {
		t.Errorf("second create: %d %v", code, st)
	}
	if code, _ := call(t, s, "DELETE", "/api/v1/namespaces/ns/pods/p", "", ""); code != 200 {
		t.Errorf("delete: %d", code)
	}
	if code, _ := call(t, s, "DELETE", "/api/v1/namespaces/ns/pods/p", "", ""); code != 404 {
		t.Errorf("second delete: %d", code)
	}
	s.SetToken("rotated")
	if code, _ := call(t, s, "GET", "/api/v1/namespaces", "", ""); code != 200 {
		t.Errorf("the rotated token from Dir: %d, want 200", code)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "token"), []byte("kubetest-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, st := call(t, s, "GET", "/api/v1/namespaces", "", ""); code != 401 || st["reason"] != "Unauthorized" {
		t.Errorf("the token before the rotation: %d %v, want 401", code, st)
	}
}

// Server-side apply: the request is a PATCH of application/apply-patch+yaml
// with a fieldManager, it creates an absent object, and an apply that
// changes nothing leaves the resourceVersion as it was.
func TestServerSideApplyCreatesAndKeepsTheVersionOfANoOp(t *testing.T) {
	s := kubetest.New(t)
	const path = "/api/v1/namespaces/ns/configmaps/c?fieldManager=m"
	const ct = "application/apply-patch+yaml"
	body := `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":"1"}}`
	version := func(o map[string]any) any { return o["metadata"].(map[string]any)["resourceVersion"] }
	code, created := call(t, s, "PATCH", path, ct, body)
	if code != 201 {
		t.Fatalf("first apply: %d %v", code, created)
	}
	if code, same := call(t, s, "PATCH", path, ct, body); code != 200 || version(same) != version(created) {
		t.Errorf("no-op apply: %d, version %v, want %v", code, version(same), version(created))
	}
	if _, changed := call(t, s, "PATCH", path, ct, `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":"2"}}`); version(changed) == version(created) {
		t.Errorf("changing apply kept the version %v", version(changed))
	}
	if code, _ := call(t, s, "PATCH", path, "application/json", body); code != 415 {
		t.Errorf("apply as JSON: %d, want 415", code)
	}
	if code, _ := call(t, s, "PATCH", "/api/v1/namespaces/ns/configmaps/c", ct, body); code != 400 {
		t.Errorf("apply without a fieldManager: %d, want 400", code)
	}
}

// PodLogOptions: tailLines keeps the last lines, limitBytes cuts what is
// sent, and a pod that does not exist has no log.
func TestAPodLogTakesTailLinesAndLimitBytes(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/ns/pods/p", `{}`)
	s.SetLog("/api/v1/namespaces/ns/pods/p", "a\nb\nc\n")
	for q, want := range map[string]string{"": "a\nb\nc\n", "?tailLines=2": "b\nc\n", "?tailLines=2&limitBytes=3": "b\nc", "?tailLines=0": ""} {
		if _, got := call(t, s, "GET", "/api/v1/namespaces/ns/pods/p/log"+q, "", ""); got["text"] != want {
			t.Errorf("log%s = %q, want %q", q, got["text"], want)
		}
	}
	if code, _ := call(t, s, "GET", "/api/v1/namespaces/ns/pods/gone/log", "", ""); code != 404 {
		t.Errorf("a missing pod's log: %d", code)
	}
}

func TestASetPodStatusGivesThePodItsPhaseAndItsAddress(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/ns/pods/p", `{}`)
	s.SetPodStatus("/api/v1/namespaces/ns/pods/p", "Running", "10.244.0.7")
	_, got := call(t, s, "GET", "/api/v1/namespaces/ns/pods/p", "", "")
	if got["status"].(map[string]any)["phase"] != "Running" || got["status"].(map[string]any)["podIP"] != "10.244.0.7" {
		t.Errorf("pod status = %v, want phase Running with podIP 10.244.0.7", got["status"])
	}
}

func TestAnAppendedLogReachesTheReadsAfterItsLines(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/ns/pods/p", `{}`)
	s.SetLog("/api/v1/namespaces/ns/pods/p", "start\n")
	s.AppendLog("/api/v1/namespaces/ns/pods/p", "mid\n")
	if _, got := call(t, s, "GET", "/api/v1/namespaces/ns/pods/p/log", "", ""); got["text"] != "start\nmid\n" {
		t.Errorf("log = %q, want %q", got["text"], "start\nmid\n")
	}
	s.AppendLog("/api/v1/namespaces/ns/pods/p", "end\n")
	if _, got := call(t, s, "GET", "/api/v1/namespaces/ns/pods/p/log?tailLines=1", "", ""); got["text"] != "end\n" {
		t.Errorf("tail = %q, want %q", got["text"], "end\n")
	}
}

func TestADeletedNamespaceTakesItsContentsWithIt(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/ns", `{}`)
	s.Put("/api/v1/namespaces/ns/pods/p", `{}`)
	s.SetLog("/api/v1/namespaces/ns/pods/p", "line\n")
	call(t, s, "DELETE", "/api/v1/namespaces/ns", "", "")
	if _, ok := s.Object("/api/v1/namespaces/ns/pods/p"); ok {
		t.Error("a namespace's delete left its pod behind")
	}
	if code, _ := call(t, s, "GET", "/api/v1/namespaces/ns/pods/p/log", "", ""); code != 404 {
		t.Errorf("a deleted pod's log: %d, want 404", code)
	}
}
