package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// DeployAsk is what a job of a project's main run asks of DeployBranch: roll
// environment Env (staging, prod) to the image Digest, built from Commit, or
// with Revert take back the roll that brought Digest there. Note ends the
// commit's message.
type DeployAsk struct {
	Commit, Env, Digest, Note string
	Revert                    bool
}

// DeployAnswer is what became of a DeployAsk. Superseded: main moved past the
// commit, whose own run rolls staging.
type DeployAnswer struct {
	Outcome    string `json:"outcome"`
	Superseded bool   `json:"superseded"`
}

// errUndeployable is a DeployAsk that no second try can meet.
var errUndeployable = errors.New("a human repairs the branch " + DeployBranch)

var (
	imageDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	digestLineRe  = regexp.MustCompile(`(?m)^( *digest: )(sha256:[0-9a-f]{64})$`)
	baseLineRe    = regexp.MustCompile(`(?m)^resources: \[\.\./base\]$`)
)

const (
	kustomizationFile = "/kustomization.yaml"
	rollBase          = "deploy/base"
	revertSubject     = "Revert the roll of "
)

// Deploy commits a to p's DeployBranch, which Flux applies. The branch holds
// each environment with a copy of the base of its own, so a change of the base
// reaches prod with prod's roll. A roll already there commits nothing: an ask
// may come again.
func (r *Registrar) Deploy(ctx context.Context, p kernel.Project, a DeployAsk) (DeployAnswer, error) {
	r.deployMu.Lock()
	defer r.deployMu.Unlock()
	d := deployBranch{f: r.Forgejo.As(r.ProjectsUser, r.Forgejo.ProjectsToken), repo: p.Repo()}
	head, err := d.f.BranchHeadSHA(ctx, d.repo.Owner, d.repo.Name, DeployBranch)
	if err != nil {
		return DeployAnswer{}, fmt.Errorf("the branch %s, which the hourly reconcile makes: %w", DeployBranch, err)
	}
	have, err := d.files(ctx, head)
	if err != nil {
		return DeployAnswer{}, err
	}
	if a.Revert {
		return d.revert(ctx, a, have)
	}
	return d.roll(ctx, a, have)
}

type deployBranch struct {
	f    *forge.Forgejo
	repo kernel.Repo
}

// files are the files of deploy/ at ref, by their path in the repository.
func (d deployBranch) files(ctx context.Context, ref string) (map[string][]byte, error) {
	tree, err := (&forge.ConfigTree{Forgejo: d.f, Token: d.f.ProjectsToken, Repo: d.repo, Dir: "deploy"}).Files(ctx, ref)
	if errors.Is(err, forge.ErrNoDirectory) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the files of deploy/ at %s: %w", ref, err)
	}
	out := make(map[string][]byte, len(tree))
	for name, b := range tree {
		out["deploy/"+name] = b
	}
	return out, nil
}

func digestIn(files map[string][]byte, env string) string {
	if m := digestLineRe.FindSubmatch(files["deploy/"+env+kustomizationFile]); m != nil {
		return string(m[2])
	}
	return ""
}

func (d deployBranch) roll(ctx context.Context, a DeployAsk, have map[string][]byte) (DeployAnswer, error) {
	dir := "deploy/" + a.Env
	if a.Env == "staging" {
		head, err := d.f.BranchHeadSHA(ctx, d.repo.Owner, d.repo.Name, "main")
		if err != nil {
			return DeployAnswer{}, err
		}
		if head != a.Commit {
			return DeployAnswer{Outcome: "main moved past " + textutil.ShortSHA(a.Commit) + "; its own run rolls staging", Superseded: true}, nil
		}
	} else if digestIn(have, "staging") != a.Digest {
		return DeployAnswer{Outcome: "staging no longer runs " + a.Digest + "; the run that rolled it on promotes"}, nil
	}
	built, err := d.files(ctx, a.Commit)
	if err != nil {
		return DeployAnswer{}, err
	}
	want := map[string][]byte{}
	for name, b := range built {
		if strings.HasPrefix(name, dir+"/") {
			want[name] = b
		} else if rest, ok := strings.CutPrefix(name, rollBase+"/"); ok {
			want[dir+"/base/"+rest] = b
		}
	}
	k := want[dir+kustomizationFile]
	if !baseLineRe.Match(k) || !digestLineRe.Match(k) {
		return DeployAnswer{}, fmt.Errorf("%s%s of %s lacks the line 'resources: [../base]' or a line 'digest: sha256:...': %w", dir, kustomizationFile, textutil.ShortSHA(a.Commit), errUndeployable)
	}
	k = baseLineRe.ReplaceAll(k, []byte("resources: [base]"))
	want[dir+kustomizationFile] = digestLineRe.ReplaceAll(k, []byte("${1}"+a.Digest))
	msg := fmt.Sprintf("Roll %s to %s\n\n%s of main %s; %s@%s", a.Env, textutil.ShortSHA(a.Commit), dir, a.Commit, d.repo, a.Digest)
	if a.Note != "" {
		msg += ", " + a.Note
	}
	changed, err := d.commit(ctx, dir, msg, have, want)
	if err != nil {
		return DeployAnswer{}, err
	}
	if !changed {
		return DeployAnswer{Outcome: a.Env + " already runs " + a.Digest}, nil
	}
	return DeployAnswer{Outcome: a.Env + " rolled to " + a.Digest + " on " + DeployBranch}, nil
}

// revert brings a.Env back to the state before its newest roll while that roll
// is a.Digest's.
func (d deployBranch) revert(ctx context.Context, a DeployAsk, have map[string][]byte) (DeployAnswer, error) {
	dir := "deploy/" + a.Env
	if digestIn(have, a.Env) != a.Digest {
		return DeployAnswer{Outcome: a.Env + " no longer runs " + a.Digest + "; nothing to revert"}, nil
	}
	rolled, subject, err := d.f.LatestCommitSubject(ctx, d.repo.Owner, d.repo.Name, DeployBranch, dir)
	if err != nil {
		return DeployAnswer{}, err
	}
	if strings.HasPrefix(subject, revertSubject) {
		return DeployAnswer{Outcome: a.Env + "'s newest commit already reverts a roll; nothing to revert"}, nil
	}
	parent, err := d.f.CommitParent(ctx, d.repo.Owner, d.repo.Name, rolled)
	if err != nil {
		return DeployAnswer{}, err
	}
	if parent == "" {
		return DeployAnswer{}, fmt.Errorf("%s's roll to %s is the first commit of %s: there is no earlier digest to return to: %w", a.Env, a.Digest, DeployBranch, errUndeployable)
	}
	before, err := d.files(ctx, parent)
	if err != nil {
		return DeployAnswer{}, err
	}
	want := map[string][]byte{}
	for name, b := range before {
		// the state before a first roll reads the shared base
		if strings.HasPrefix(name, dir+"/") || strings.HasPrefix(name, rollBase+"/") && baseLineRe.Match(before[dir+kustomizationFile]) {
			want[name] = b
		}
	}
	msg := fmt.Sprintf("%s%s to %s\n\n%s of main %s did not hold", revertSubject, a.Env, textutil.ShortSHA(a.Commit), dir, a.Commit)
	if a.Note != "" {
		msg += ": " + a.Note
	}
	if _, err := d.commit(ctx, dir, msg+fmt.Sprintf("; %s@%s runs no more", d.repo, a.Digest), have, want); err != nil {
		return DeployAnswer{}, err
	}
	return DeployAnswer{Outcome: a.Env + " returned from " + a.Digest + " on " + DeployBranch}, nil
}

// commit brings dir of DeployBranch, which holds have, to the files of want
// under it, adds want's others, and drops the shared base once no environment
// reads it.
func (d deployBranch) commit(ctx context.Context, dir, msg string, have, want map[string][]byte) (bool, error) {
	readsBase := func(files map[string][]byte) bool {
		for name, b := range files {
			if ok, _ := path.Match("deploy/*"+kustomizationFile, name); ok && bytes.Contains(b, []byte("../base")) {
				return true
			}
		}
		return false
	}
	others := map[string][]byte{}
	for name, b := range have {
		if !strings.HasPrefix(name, dir+"/") {
			others[name] = b
		}
	}
	keepBase := readsBase(others) || readsBase(want)
	var gone []string
	for name := range have {
		if _, ok := want[name]; !ok && (strings.HasPrefix(name, dir+"/") || strings.HasPrefix(name, rollBase+"/") && !keepBase) {
			gone = append(gone, name)
		}
	}
	slices.Sort(gone)
	changes, err := d.f.FileChanges(ctx, d.repo, DeployBranch, want, gone)
	if err != nil || len(changes) == 0 {
		return false, err
	}
	_, err = d.f.CommitFiles(ctx, d.repo.Owner, d.repo.Name, DeployBranch, "", forge.Attribution{Role: "deploy"}, msg, changes)
	return err == nil, err
}

// deployJobs are the environments each job of a project's main run may roll
// (false) and revert (true).
var deployJobs = map[string]map[bool][]string{
	factoryd.JobStaging: {false: {"staging"}},
	factoryd.JobPromote: {false: {"prod"}},
	factoryd.JobRevert:  {true: {"staging", "prod"}},
}

// DeployRoute serves POST /projects/{name}/deploy with the form fields env,
// digest, note and revert. The bearer is the token of a live run of the
// project's main (factoryd.ReadRunLogin; 401 otherwise), whose commit and job
// decide what it may ask (403 otherwise). 409: only a human can repair it. 502:
// ask again.
func (r *Registrar) DeployRoute(logins factoryd.SecretData) factoryd.Route {
	return factoryd.Route{Pattern: "POST /projects/{name}/deploy", Bearer: factoryd.BearerNone, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := req.PathValue("name")
		login, ok, err := factoryd.ReadRunLogin(req.Context(), logins, name, factoryd.BearerOf(req))
		var p kernel.Project
		if err == nil && ok {
			p, err = r.stored(req.Context(), name)
		}
		if err != nil {
			log.Printf("project %q deploy: %v", name, err) // #nosec G706 -- %q escapes every control character
			http.Error(w, "cannot read the run's login", http.StatusBadGateway)
			return
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, 4<<10)
		a := DeployAsk{Commit: login.Commit, Env: req.PostFormValue("env"), Digest: req.PostFormValue("digest"),
			Note: strings.Join(strings.Fields(req.PostFormValue("note")), " "), Revert: req.PostFormValue("revert") == "true"}
		if !imageDigestRe.MatchString(a.Digest) {
			http.Error(w, "digest must be sha256: and 64 hex digits", http.StatusBadRequest)
			return
		}
		if !slices.Contains(deployJobs[login.Job][a.Revert], a.Env) || !slices.ContainsFunc(p.Environments, func(e kernel.Environment) bool { return e.Path == "deploy/"+a.Env }) {
			http.Error(w, fmt.Sprintf("the job %s may not ask this of environment %q", login.Job, a.Env), http.StatusForbidden)
			return
		}
		// a job that is cancelled leaves no half of a roll: one commit is all
		answer, err := r.Deploy(req.Context(), p, a)
		if err != nil {
			log.Printf("project %s deploy: %v", p.Name, err)
			code := http.StatusBadGateway
			if errors.Is(err, errUndeployable) {
				code = http.StatusConflict
			}
			http.Error(w, err.Error(), code)
			return
		}
		log.Printf("project %s: deploy: %s", p.Name, answer.Outcome)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(answer) // #nosec G104 -- best-effort response write
	})}
}
