package factoryd

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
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

// DeployBranch holds what each environment of a project runs: its commits are the
// record of the rolls, their judgements and their reverts.
const DeployBranch = "deploy"

// RollSubject is the subject of the commit on DeployBranch that rolls env to
// commit. While it is the newest of env, nobody has judged that roll or taken it
// back.
func RollSubject(env, commit string) string {
	return fmt.Sprintf("Roll %s to %s", env, textutil.ShortSHA(commit))
}

// JobSmoke is the job of a project's main run that tests staging. It asks
// factoryd nothing.
const JobSmoke = "smoke"

// Rolls reports whether the red ones of jobs, a project's main run, ran from the
// roll of staging on. The repair of a red main alone runs these again, from
// staging: a re-run of the red job itself rolls prod again or finds staging's
// image taken back.
func Rolls(jobs []forge.ActionJob) bool {
	return slices.ContainsFunc(jobs, func(j forge.ActionJob) bool { return j.Name == JobStaging }) &&
		slices.ContainsFunc(forge.RedJobs(jobs), func(j forge.ActionJob) bool {
			return (j.Name == JobStaging || AfterTheRoll(j)) && !j.Started.IsZero()
		})
}

// AfterTheRoll reports whether j is a job of a project's main run that needs the
// roll of staging.
func AfterTheRoll(j forge.ActionJob) bool {
	return j.Name == JobSmoke || j.Name == JobPromote || j.Name == JobRevert
}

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

// BearerOf is the token that r presents.
func BearerOf(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}
