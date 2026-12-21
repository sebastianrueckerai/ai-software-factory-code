package kubetest_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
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

// Kubernetes "Labels and Selectors": "key=value" selects that value, a
// bare key every value, and a comma ANDs the terms.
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

// A SubjectAccessReview answers allowed for a question the test allowed
// and denied for any other: the account, the verb, the resource, its group
// and the namespace each tell two questions apart.
func TestASubjectAccessReviewAnswersWhatTheTestAllowed(t *testing.T) {
	s := kubetest.New(t)
	allowed := func(user, verb, resource, group, namespace string) bool {
		body := fmt.Sprintf(`{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","spec":{"user":%q,"resourceAttributes":{"namespace":%q,"verb":%q,"resource":%q,"group":%q}}}`,
			user, namespace, verb, resource, group)
		code, out := call(t, s, "POST", "/apis/authorization.k8s.io/v1/subjectaccessreviews", "application/json", body)
		status, _ := out["status"].(map[string]any)
		return code == http.StatusCreated && status["allowed"] == true
	}
	const gate = "system:serviceaccount:ns:gate"
	s.Allow(gate, "list", "pods", "other")
	s.Allow(gate, "create", "deployments.apps", "ns")
	for _, c := range []struct {
		user, verb, resource, group, namespace string
		want                                   bool
	}{
		{gate, "list", "pods", "", "other", true},
		{gate, "list", "pods", "", "third", false},
		{gate, "get", "pods", "", "other", false},
		{gate, "list", "secrets", "", "other", false},
		{"system:serviceaccount:ns:flux", "list", "pods", "", "other", false},
		{gate, "create", "deployments", "apps", "ns", true},
		{gate, "create", "deployments", "", "ns", false},
	} {
		if got := allowed(c.user, c.verb, c.resource, c.group, c.namespace); got != c.want {
			t.Errorf("%s may %s %s.%s in %s = %v", c.user, c.verb, c.resource, c.group, c.namespace, got)
		}
	}
}
