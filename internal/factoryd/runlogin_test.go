package factoryd_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// runSecrets answers GetSecretData from namespace/name, any other with gone.
type runSecrets struct {
	data map[string]map[string]string
	gone error
}

func (s runSecrets) GetSecretData(_ context.Context, namespace, name string) (map[string]string, error) {
	if d, ok := s.data[namespace+"/"+name]; ok {
		return d, nil
	}
	return nil, s.gone
}

// A run's token names its job, whose namespace holds it. It is good for the
// project of the run and ends with the namespace.
func TestARunLoginIsReadFromItsNamespaceAlone(t *testing.T) {
	want := factoryd.RunLogin{Project: "demo", Job: "staging", Commit: "c0ffee0"}
	data := want.Secret(41)
	token := data["factory-token"]
	live := runSecrets{map[string]map[string]string{"factory-agents-ci-41/run-logins": data, "factory-agents-ci-42/run-logins": {"config.json": "{}"}}, kernel.ErrNotFound}
	if got, ok, err := factoryd.ReadRunLogin(t.Context(), live, "demo", token); !ok || err != nil || got != want {
		t.Fatalf("the run's own token: %+v, %v, %v", got, ok, err)
	}
	if other := want.Secret(41)["factory-token"]; other == token {
		t.Fatal("two logins share a token")
	}
	_, secret, _ := strings.Cut(token, ".")
	for name, tc := range map[string]struct {
		s              runSecrets
		project, token string
	}{
		"another project":              {live, "other", token},
		"another secret of the job":    {live, "demo", want.Secret(41)["factory-token"]},
		"a job that holds no token":    {live, "demo", "42." + secret},
		"a namespace that is gone":     {runSecrets{gone: kernel.ErrNotFound}, "demo", token},
		"no right in the namespace":    {runSecrets{gone: fmt.Errorf("%w: GET", kube.ErrForbidden)}, "demo", token},
		"no token":                     {live, "demo", ""},
		"a path in place of the job":   {live, "demo", "../41." + secret},
		"a token of the job's id only": {live, "demo", "41."},
	} {
		if _, ok, err := factoryd.ReadRunLogin(t.Context(), tc.s, tc.project, tc.token); ok || err != nil {
			t.Errorf("%s: %v, %v; want it refused", name, ok, err)
		}
	}
	if _, ok, err := factoryd.ReadRunLogin(t.Context(), runSecrets{gone: errors.New("down")}, "demo", token); ok || err == nil {
		t.Errorf("an API server that is down: %v, %v; want the error", ok, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if ok, err := factoryd.MayAsk(req, live, kernel.Project{Name: "demo"}); !ok || err != nil {
		t.Errorf("MayAsk with the run's token: %v, %v", ok, err)
	}
}
