package factoryd

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

const (
	// CINamespacePrefix begins the namespace of each CI job's pod; the job's
	// id follows.
	CINamespacePrefix = "factory-agents-ci-"
	// RunLoginsSecret holds, in the namespace of a job of a project's main, the
	// logins of that one run.
	RunLoginsSecret = "run-logins" // #nosec G101 -- a secret's name
)

// The jobs of a project's main run that ask factoryd: they hold a RunLogin.
const (
	JobStaging = "staging"
	JobPromote = "promote"
	JobRevert  = "revert"
)

// RunLogin is who a request of a project's main run comes from: job Job of the
// run of Commit in Project. The spawner writes it beside its token into the
// Secret of the job's namespace, the only place that holds the token: it ends
// with the namespace.
type RunLogin struct{ Project, Job, Commit string }

// Secret is the data of RunLoginsSecret for l, with a new token of job jobID.
func (l RunLogin) Secret(jobID int64) map[string]string {
	return map[string]string{"factory-token": fmt.Sprintf("%d.%s", jobID, rand.Text()), "project": l.Project, "job": l.Job, "commit": l.Commit}
}

// SecretData reads a Secret (kube.InClusterKube).
type SecretData interface {
	GetSecretData(ctx context.Context, namespace, name string) (map[string]string, error)
}

var runTokenRe = regexp.MustCompile(`^([0-9]{1,18})\.[A-Z2-7]{26}$`)

// ReadRunLogin is the login of token for project; false when no live run of it
// holds the token.
func ReadRunLogin(ctx context.Context, k SecretData, project, token string) (RunLogin, bool, error) {
	m := runTokenRe.FindStringSubmatch(token)
	if m == nil {
		return RunLogin{}, false, nil
	}
	data, err := k.GetSecretData(ctx, CINamespacePrefix+m[1], RunLoginsSecret)
	if errors.Is(err, kernel.ErrNotFound) || errors.Is(err, kube.ErrForbidden) { // factoryd's right to read ends with the namespace
		return RunLogin{}, false, nil
	}
	if err != nil {
		return RunLogin{}, false, err
	}
	l := RunLogin{Project: data["project"], Job: data["job"], Commit: data["commit"]}
	return l, l.Project == project && subtle.ConstantTimeCompare([]byte(token), []byte(data["factory-token"])) == 1, nil
}

// MayAsk reports whether r comes from a run of project p's main: its bearer is
// the token of a live run, or the FACTORY_READ_TOKEN of a project whose
// workflow still reads that Actions secret.
func MayAsk(r *http.Request, k SecretData, p kernel.Project) (bool, error) {
	token := BearerOf(r)
	if p.ReadTokenMatches(token) {
		return true, nil
	}
	_, ok, err := ReadRunLogin(r.Context(), k, p.Name, token)
	return ok, err
}

// BearerOf is the token that r presents.
func BearerOf(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}
