package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// DeployAsk is what a job of a project's main run asks of DeployBranch: roll
// environment Env (staging, prod) to the image Digest, built from Commit, or
// with Revert take back the roll that brought Digest there, or with Judged
// record that the watch after that roll found no fault. A judged roll is never
// taken back. Note ends the commit's message.
type DeployAsk struct {
	Commit, Env, Digest, Note string
	Revert, Judged            bool
}

// DeployAnswer is what became of a DeployAsk. Superseded: main moved past the
// commit, and main's own run rolls the environment. Held: production is held, and prod
// stays.
type DeployAnswer struct {
	Outcome    string `json:"outcome"`
	Superseded bool   `json:"superseded"`
	Held       bool   `json:"held"`
	// Returned is the digest that a revert brought the environment back to.
	Returned string `json:"returned,omitempty"`
}

// errUndeployable is a DeployAsk that no second try can meet.
var errUndeployable = errors.New("asking again does not help")

var (
	imageDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	digestLineRe  = regexp.MustCompile(`(?m)^( *digest: )(sha256:[0-9a-f]{64})$`)
	baseLineRe    = regexp.MustCompile(`(?m)^resources: \[\.\./base\]$`)
)

const (
	kustomizationFile = "/kustomization.yaml"
	rollBase          = "deploy/base"
	// judgedFile in an environment's directory names the digest that its watch
	// judged good. Flux reads it not, and the next roll drops it.
	judgedFile = "/judged"
	// commitFile there names the commit of main that rolled it, so a roll to the
	// digest that already runs is a commit too, with a time and a judgement of its
	// own.
	commitFile = "/commit"
)

// Deploy commits a to p's DeployBranch, which Flux applies. The branch holds
// each environment with a copy of the base of its own, so a change of the base
// reaches prod with prod's roll. The same ask again gets the same answer and
// commits nothing.
func (r *Registrar) Deploy(ctx context.Context, p kernel.Project, a DeployAsk) (DeployAnswer, error) {
	r.deployMu.Lock()
	defer r.deployMu.Unlock()
	d := deployBranch{f: r.Forgejo.As(r.ProjectsUser, r.Forgejo.ProjectsToken), repo: p.Repo()}
	head, err := d.f.BranchHeadSHA(ctx, d.repo.Owner, d.repo.Name, DeployBranch)
	if errors.Is(err, kernel.ErrNotFound) {
		if _, err := r.ensureDeployBranch(ctx, p); err != nil {
			return DeployAnswer{}, fmt.Errorf("the branch %s is gone: %w", DeployBranch, err)
		}
		head, err = d.f.BranchHeadSHA(ctx, d.repo.Owner, d.repo.Name, DeployBranch)
	}
	if err != nil {
		return DeployAnswer{}, err
	}
	have, err := d.files(ctx, head)
	if err != nil {
		return DeployAnswer{}, err
	}
	dir := "deploy/" + a.Env
	subject := ""
	if _, ok := have[dir+kustomizationFile]; ok {
		if _, subject, err = d.f.LatestCommitSubject(ctx, d.repo.Owner, d.repo.Name, head, dir); err != nil {
			return DeployAnswer{}, err
		}
	}
	rollSubject := fmt.Sprintf("Roll %s to %s", a.Env, textutil.ShortSHA(a.Commit))
	revertSubject := fmt.Sprintf("Revert the roll of %s to %s", a.Env, textutil.ShortSHA(a.Commit))
	judgedSubject := fmt.Sprintf("Keep %s at %s", a.Env, textutil.ShortSHA(a.Commit))
	holds := digestIn(have, a.Env) == a.Digest
	mine, judged := subject == rollSubject && holds, subject == judgedSubject && holds
	rolled := DeployAnswer{Outcome: a.Env + " runs " + a.Digest + " on " + DeployBranch}
	returned := func(to string, err error) (DeployAnswer, error) {
		return DeployAnswer{Outcome: a.Env + " returned from " + a.Digest + " on " + DeployBranch, Returned: to}, err
	}
	switch {
	case a.Judged && !mine && !judged:
		return DeployAnswer{Outcome: a.Env + "'s newest roll is not this run's; nothing to record"}, nil
	case a.Judged:
		kept := DeployAnswer{Outcome: a.Env + " keeps " + a.Digest + " on " + DeployBranch}
		if judged {
			return kept, nil
		}
		want := maps.Clone(have)
		want[dir+judgedFile] = []byte(a.Digest + "\n")
		return kept, d.commit(ctx, dir, d.message(judgedSubject, dir, a), have, want)
	case a.Revert && subject == revertSubject:
		return returned(digestIn(have, a.Env), nil)
	case a.Revert && judged:
		return DeployAnswer{Outcome: a.Env + " keeps " + a.Digest + ": the watch after this run's roll found no fault; nothing to revert"}, nil
	case a.Revert && !mine:
		return DeployAnswer{Outcome: a.Env + "'s newest roll is not this run's; nothing to revert"}, nil
	case a.Revert:
		return returned(d.revert(ctx, a, revertSubject, head, have))
	case mine || judged:
		return rolled, nil
	case a.Env == "staging" || digestIn(have, "staging") != a.Digest:
		main, err := d.f.BranchHeadSHA(ctx, d.repo.Owner, d.repo.Name, "main")
		if err != nil {
			return DeployAnswer{}, err
		}
		if main != a.Commit {
			return DeployAnswer{Outcome: "main moved past " + textutil.ShortSHA(a.Commit) + "; its own run rolls " + a.Env, Superseded: true}, nil
		}
		if a.Env != "staging" {
			return DeployAnswer{}, fmt.Errorf("%w: staging does not hold %s, though main is still at %s. This run's roll of staging was taken back. Run the job staging again. It rolls the image, and the job promote follows", errUndeployable, a.Digest, textutil.ShortSHA(a.Commit))
		}
	default:
		hold, err := factoryd.AskRelease(ctx, r.Releases, p.Repository, a.Commit, time.Now())
		if err != nil {
			return DeployAnswer{}, fmt.Errorf("read the hold: %w", err)
		}
		if hold.Held {
			return DeployAnswer{Outcome: "production is held: " + hold.Reason + "; the factory runs the promote job again once the hold ends", Held: true}, nil
		}
	}
	return rolled, d.roll(ctx, a, rollSubject, have)
}

type deployBranch struct {
	f    *forge.Forgejo
	repo kernel.Repo
}

// files are the files of deploy/ at ref, by their path in the repository.
func (d deployBranch) files(ctx context.Context, ref string) (map[string][]byte, error) {
	tree, err := (&forge.ConfigTree{Forgejo: d.f, Token: d.f.ProjectsToken, Repo: d.repo, Dir: "deploy"}).Files(ctx, ref)
	switch {
	case errors.Is(err, forge.ErrNoDirectory):
		return nil, nil
	case errors.Is(err, forge.ErrIrregularFile):
		return nil, fmt.Errorf("%w in deploy/ at %s: %w", err, ref, errUndeployable)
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

func (d deployBranch) roll(ctx context.Context, a DeployAsk, subject string, have map[string][]byte) error {
	dir := "deploy/" + a.Env
	built, err := d.files(ctx, a.Commit)
	if err != nil {
		return err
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
		return fmt.Errorf("%s%s of %s lacks the line 'resources: [../base]' or a line 'digest: sha256:...': %w", dir, kustomizationFile, textutil.ShortSHA(a.Commit), errUndeployable)
	}
	k = baseLineRe.ReplaceAll(k, []byte("resources: [base]"))
	want[dir+kustomizationFile] = digestLineRe.ReplaceAll(k, []byte("${1}"+a.Digest))
	want[dir+commitFile] = []byte(a.Commit + "\n")
	return d.commit(ctx, dir, d.message(subject, dir, a), have, want)
}

func (d deployBranch) message(subject, dir string, a DeployAsk) string {
	msg := fmt.Sprintf("%s\n\n%s of main %s; %s@%s", subject, dir, a.Commit, d.repo, a.Digest)
	if a.Note != "" {
		msg += ", " + a.Note
	}
	return msg
}

// revert brings a.Env back to the files before its newest roll and answers the
// digest they hold.
func (d deployBranch) revert(ctx context.Context, a DeployAsk, subject, head string, have map[string][]byte) (string, error) {
	dir := "deploy/" + a.Env
	_, parent, err := d.f.LatestCommit(ctx, d.repo.Owner, d.repo.Name, head, dir)
	if err != nil {
		return "", err
	}
	var before map[string][]byte
	if parent != "" {
		if before, err = d.files(ctx, parent); err != nil {
			return "", err
		}
	}
	to := digestIn(before, a.Env)
	if to == "" {
		return "", fmt.Errorf("the roll of %s to %s is its first on %s, so there is no earlier digest to return to: %w", a.Env, a.Digest, DeployBranch, errUndeployable)
	}
	want := map[string][]byte{}
	for name, b := range before {
		// the state before a first roll can read the shared base
		if strings.HasPrefix(name, dir+"/") || strings.HasPrefix(name, rollBase+"/") && baseLineRe.Match(before[dir+kustomizationFile]) {
			want[name] = b
		}
	}
	msg := fmt.Sprintf("%s\n\n%s of main %s did not hold", subject, dir, a.Commit)
	if a.Note != "" {
		msg += ": " + a.Note
	}
	return to, d.commit(ctx, dir, msg+fmt.Sprintf("; %s@%s runs no more", d.repo, a.Digest), have, want)
}

// commit brings dir of DeployBranch, which holds have, to the files of want
// under it, adds want's others, and drops the shared base once no environment
// reads it.
func (d deployBranch) commit(ctx context.Context, dir, msg string, have, want map[string][]byte) error {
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
		return err
	}
	_, err = d.f.CommitFiles(ctx, d.repo.Owner, d.repo.Name, DeployBranch, "", forge.Attribution{Role: "deploy"}, msg, changes)
	return err
}

// ensureDeployBranch keeps p's DeployBranch with its protection. Forgejo holds
// every file of a new branch against the rule's protected patterns, so the rule
// comes first without them and gets them once the branch is there: at no moment
// may anybody but ProjectsUser push. The branch starts from main without
// deploy/. So Flux applies nothing until an environment's first roll, and
// after a lost branch what runs stays as it is.
func (r *Registrar) ensureDeployBranch(ctx context.Context, p kernel.Project) (kube.Change, error) {
	repo, run, protection := p.Repo(), &reconcileRun{r: r, p: p}, DeployProtection(r.ProjectsUser)
	has, err := r.Forgejo.ProjectBranchExists(ctx, repo, DeployBranch)
	if err != nil {
		return "", err
	}
	if !has {
		if main, err := r.Forgejo.ProjectBranchExists(ctx, repo, "main"); err != nil || !main {
			return forge.NoMain, err
		}
		bare := protection
		bare.ProtectedFilePatterns = ""
		if _, err := run.protection(ctx, DeployBranch, bare); err != nil {
			return "", err
		}
		if err := r.cutDeployBranch(ctx, repo); err != nil {
			return "", err
		}
	}
	c, err := run.protection(ctx, DeployBranch, protection)
	if !has {
		c = kube.Created
	}
	return c, err
}

func (r *Registrar) cutDeployBranch(ctx context.Context, repo kernel.Repo) error {
	d := deployBranch{f: r.Forgejo.As(r.ProjectsUser, r.Forgejo.ProjectsToken), repo: repo}
	files, err := d.files(ctx, "main")
	if err != nil {
		return err
	}
	changes, err := d.f.FileChanges(ctx, repo, "main", nil, slices.Sorted(maps.Keys(files)))
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		_, err = r.Forgejo.EnsureBranchFrom(ctx, repo, DeployBranch, "main")
		return err
	}
	_, err = d.f.CommitFiles(ctx, repo.Owner, repo.Name, "main", DeployBranch, forge.Attribution{Role: "registration"}, "Start the branch "+DeployBranch+": each environment comes with its first roll", changes)
	return err
}

// deployJobs are the environments each job of a project's main run may roll,
// revert and call judged.
var deployJobs = map[string]map[string][]string{
	factoryd.JobStaging: {"roll": {"staging"}},
	factoryd.JobPromote: {"roll": {"prod"}, "judged": {"prod"}},
	factoryd.JobRevert:  {"revert": {"staging", "prod"}},
}

func (a DeployAsk) kind() string {
	switch {
	case a.Revert && a.Judged:
		return ""
	case a.Revert:
		return "revert"
	case a.Judged:
		return "judged"
	}
	return "roll"
}

// DeployRoute serves POST /projects/{name}/deploy with the form fields env,
// digest, note, revert and judged. The bearer is the token of a live run of the
// project's main (factoryd.ReadRunLogin; 401 otherwise), whose commit and job
// decide what it may ask (403 otherwise). 409: asking again does not help. 502:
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
			Note: strings.Join(strings.Fields(req.PostFormValue("note")), " "), Revert: req.PostFormValue("revert") == "true", Judged: req.PostFormValue("judged") == "true"}
		if !imageDigestRe.MatchString(a.Digest) {
			http.Error(w, "digest must be sha256: and 64 hex digits", http.StatusBadRequest)
			return
		}
		if !slices.Contains(deployJobs[login.Job][a.kind()], a.Env) || !slices.ContainsFunc(p.Environments, func(e kernel.Environment) bool { return e.Path == "deploy/"+a.Env }) {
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
