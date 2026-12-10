//go:build intake_projectalerts

package intake_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

// projectalertsCounted is a transport that counts its round trips.
type projectalertsCounted struct{ n *atomic.Int32 }

func (c projectalertsCounted) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

// The SigNoz client logs in with its account's organization, lists the
// firing alerts as SigNoz sends them, and logs in again once on a 401 (an
// expired access token); every request goes through the HTTP client it
// was given.
func TestTheSigNozClientLogsInAgainOnceWhenItsSessionExpires(t *testing.T) {
	sz := signoztest.New(t)
	at := time.Date(2026, 9, 28, 17, 0, 0, 0, time.UTC)
	sz.SetAlerts(signoztest.Alert{Labels: map[string]string{"alertname": "a", "namespace": "demo-staging"},
		Annotations: map[string]string{"summary": "s"}, StartsAt: at, GeneratorURL: "https://signoz.example/alerts/r-1", Fingerprint: "fp1"})
	var trips atomic.Int32
	c := &factoryd.SigNoz{BaseURL: sz.URL, Email: sz.Email, Password: sz.Password, HTTP: &http.Client{Transport: projectalertsCounted{&trips}}}
	for i := range 2 {
		got, err := c.FiringAlerts(context.Background())
		if err != nil || len(got) != 1 {
			t.Fatalf("read %d = %+v, %v", i, got, err)
		}
		a := got[0]
		if a.Labels["alertname"] != "a" || a.Labels["namespace"] != "demo-staging" || a.Annotations["summary"] != "s" || !a.StartsAt.Equal(at) ||
			a.GeneratorURL != "https://signoz.example/alerts/r-1" || a.Fingerprint != "fp1" || a.Status.State != "active" {
			t.Fatalf("read %d = %+v", i, a)
		}
		sz.Expire()
	}
	var auths []string
	for _, q := range sz.Requests() {
		switch q.Method + " " + q.Path {
		case "GET /api/v1/alerts":
			auths = append(auths, q.Auth)
		case "GET /api/v2/sessions/context":
			if q.Query.Get("email") != sz.Email || q.Query.Get("ref") != sz.URL {
				t.Errorf("the session context's query = %v", q.Query)
			}
		case "POST /api/v2/sessions/email_password":
			var body map[string]string
			if err := json.Unmarshal(q.Body, &body); err != nil || body["email"] != sz.Email || body["password"] != sz.Password || body["orgId"] != sz.OrgID {
				t.Errorf("the login = %s", q.Body)
			}
		}
	}
	if sz.Logins() != 2 || strings.Join(auths, ",") != "Bearer jwt-1,Bearer jwt-1,Bearer jwt-2" {
		t.Fatalf("logins %d, the alerts reads' bearers %v; want 2 and jwt-1, jwt-1 (401), jwt-2", sz.Logins(), auths)
	}
	if n := len(sz.Requests()); n != 7 || int(trips.Load()) != n {
		t.Fatalf("%d requests, %d through the given client; want 7 (two logins of two requests, three reads), all of them", n, trips.Load())
	}
}

// A list SigNoz does not give, and a login it refuses, are errors, never
// an empty list: the sweep that reads it would resolve every row.
func TestAnAlertsListSigNozDoesNotGiveIsAnError(t *testing.T) {
	for name, tc := range map[string]struct {
		faults []signoztest.Fault // after the client's first login
		email  string             // the client's account, the server's when ""
		want   string
	}{
		"a 502":                 {[]signoztest.Fault{signoztest.Status(http.StatusBadGateway, "down")}, "", "GET /api/v1/alerts: status 502"},
		"an error status":       {[]signoztest.Fault{signoztest.Status(http.StatusOK, `{"status":"error","data":[]}`)}, "", `GET /api/v1/alerts: status "error"`},
		"no JSON":               {[]signoztest.Fault{signoztest.Status(http.StatusOK, `<html>`)}, "", `GET /api/v1/alerts: status ""`},
		"a 401 after the login": {[]signoztest.Fault{signoztest.Status(http.StatusUnauthorized, ""), nil, nil, signoztest.Status(http.StatusUnauthorized, "")}, "", "GET /api/v1/alerts: status 401"},
		"an unknown account":    {nil, "nobody@signoz.test", "signoz login: no organization for the account"},
	} {
		t.Run(name, func(t *testing.T) {
			sz := signoztest.New(t)
			sz.SetAlerts(signoztest.Alert{Labels: map[string]string{"alertname": "a"}, Fingerprint: "fp1"})
			c := &factoryd.SigNoz{BaseURL: sz.URL, Email: sz.Email, Password: sz.Password}
			if tc.email != "" {
				c.Email = tc.email
			}
			sz.Fail(append([]signoztest.Fault{nil, nil}, tc.faults...)...)
			got, err := c.FiringAlerts(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) || got != nil {
				t.Fatalf("FiringAlerts = %+v, %v; want an error naming %q", got, err, tc.want)
			}
		})
	}
}
