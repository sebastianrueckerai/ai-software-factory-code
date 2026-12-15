package intake_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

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
