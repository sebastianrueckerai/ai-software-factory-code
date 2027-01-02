package console

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type projectRow struct {
	kernel.Project
	// NotifyList is who gets pinged, NotifyDefault when that is the
	// policy's approvers.
	NotifyList    []string
	NotifyDefault bool
	GatewayYAML   string
	// File links projects/<name>.yaml at the version in force.
	File string
	// Mirror is a factory project's GitHub export, nil for none.
	Mirror *factoryd.Mirror
	// Approver: the viewer approves the project, so sets its export.
	Approver bool
	// Envs are a factory project's environments with their deploy state.
	Envs []envRow
	// Pool is the project's pool status (ProjectPool): the same line the
	// project's face and the policy page read.
	Pool poolLine
}

// envRow is an environment with its deploy state (deployState).
type envRow struct {
	kernel.Environment
	State string
}

// Words is the environment as the projects page and its tool say it.
func (e envRow) Words() string {
	s := e.Namespace + ": " + e.Path
	if e.Hostname != "" {
		s += " at " + e.Hostname
	}
	if e.State != "" {
		s += " (" + e.State + ")"
	}
	return s
}

// fluxReads bounds the Kustomization reads that run at once.
const fluxReads = 8

// envRows are the environments of each factory project of ps with their
// deploy states, by ps's index; the Kustomizations are read at once, at
// most fluxReads at a time, so a slow read does not add up across them.
func (c *Console) envRows(ctx context.Context, ps []kernel.Project) [][]envRow {
	rows := make([][]envRow, len(ps))
	var g errgroup.Group
	g.SetLimit(fluxReads)
	for i, p := range ps {
		if p.Objects != policy.ObjectsFactory {
			continue
		}
		rows[i] = make([]envRow, len(p.Environments))
		for j, e := range p.Environments {
			rows[i][j].Environment = e
			g.Go(func() error {
				rows[i][j].State = c.deployState(ctx, p, e)
				return nil
			})
		}
	}
	_ = g.Wait() // deployState says a failed read in its words
	return rows
}

// fluxPathNotFound starts kustomize-controller's Ready message when the
// source's revision lacks the Kustomization's path.
const fluxPathNotFound = "kustomization path not found"

// fluxNotReconciled stands for Flux's message while it has set none.
const fluxNotReconciled = "Flux has not reconciled it yet"

// deployState is environment e of project p as its Flux Kustomization
// tells it (roadmap 257): ready; not ready with Flux's message once Flux
// has applied it; and not deployed yet while it never has, worded as no
// green build having written e's path when the deploy branch lacks it,
// else with Flux's message. Registration makes the Kustomization once
// the project is minted. "" without a reader.
func (c *Console) deployState(ctx context.Context, p kernel.Project, e kernel.Environment) string {
	if c.cfg.Kustomization == nil {
		return ""
	}
	if !p.Minted() {
		return "no Flux Kustomization yet"
	}
	s, err := c.cfg.Kustomization(ctx, e.Namespace, p.Name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return "no Flux Kustomization yet"
	case err != nil:
		log.Printf("console: the Kustomization %s/%s: %v", e.Namespace, p.Name, err)
		return "deploy state unreadable"
	case s.Ready == "True":
		return "ready"
	case s.Applied != "":
		return "not ready: " + cmp.Or(s.Message, fluxNotReconciled)
	case strings.HasPrefix(s.Message, fluxPathNotFound):
		return "not deployed yet: no green build has written " + e.Path
	}
	return "not deployed yet: " + cmp.Or(s.Message, fluxNotReconciled)
}

// settings shows the open project's file read-only: its
// settings with a link to the file, where every change is made, its
// registration's state and its GitHub export. The bar's select picks the
// project; the envelope's use reads on the resources page instead.
func (c *Console) settings(w http.ResponseWriter, r *http.Request) {
	ps, err := c.cfg.Projects.Projects(r.Context())
	if err != nil {
		log.Printf("console: projects: %v", err)
		http.Error(w, "cannot read the projects", http.StatusInternalServerError)
		return
	}
	v, ok, err := c.cfg.Policies.CurrentPolicy(r.Context())
	if err != nil || !ok {
		log.Printf("console: current policy: loaded %v, %v", ok, err)
		http.Error(w, "cannot read the policy", http.StatusInternalServerError)
		return
	}
	names := make([]string, len(ps))
	pick := -1
	for i, p := range ps {
		names[i] = p.Name
		if p.Name == r.URL.Query().Get("project") {
			pick = i
		}
	}
	if want := r.URL.Query().Get("project"); want != "" && pick < 0 {
		http.NotFound(w, r)
		return
	}
	var row *projectRow
	if pick < 0 && len(ps) > 0 {
		pick = 0
	}
	if pick >= 0 {
		p := ps[pick]
		row = &projectRow{Project: p, NotifyList: p.NotifyOrApprovers(v.ApproversOf(p.Repository)), NotifyDefault: len(p.Notify) == 0,
			GatewayYAML: factoryd.ListenerYAML(p)}
		if p.File {
			row.File = c.fileLink(v, p.Name)
		}
		row.Approver = slices.Contains(v.ApproversOf(p.Repository), current(r).user)
		row.Envs = c.envRows(r.Context(), ps[pick:pick+1])[0]
		row.Pool = c.ProjectPool(r.Context(), v, p, time.Now())
		if c.cfg.Mirrors != nil && p.Objects == policy.ObjectsFactory {
			m, ok, err := c.cfg.Mirrors.Mirror(r.Context(), p.Name, factoryd.MirrorExport)
			if err != nil {
				log.Printf("console: the export of %s: %v", p.Name, err)
				http.Error(w, "cannot read the projects' exports", http.StatusInternalServerError)
				return
			}
			if ok {
				row.Mirror = &m
			}
		}
	}
	s := current(r)
	c.render(w, "settings.html", map[string]any{"User": s.user, "CSRF": s.csrf, "Factory": true, "Row": row, "Project": cmp.Or(r.URL.Query().Get("project"), first(names)),
		"Projects": names,
		"New":      c.cfg.ConfigRepo + "/src/branch/main/" + c.cfg.ConfigDir + "/projects", "Export": c.cfg.Mirrors != nil,
		"Sync": c.cfg.GitHubSync != nil})
}

// first is the list's head, "" when it is empty.
func first(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// projectRun is what the status panel keeps in memory of a new project:
// the last merge Forgejo refused.
type projectRun struct {
	merge string
}

var (
	newProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,35}[a-z0-9]$`)
	treeName       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,35}[a-z0-9])?$`)
)

type newProject struct {
	// Source is the GitHub repository, owner/name, registration copies.
	Name, Process, Template, Autonomy, Source string
}

func (c *Console) newProjectForm(w http.ResponseWriter, r *http.Request) {
	c.renderNewProject(w, r, http.StatusOK, newProject{Autonomy: policy.AutonomyManual}, nil)
}

func (c *Console) renderNewProject(w http.ResponseWriter, r *http.Request, code int, p newProject, refused []string) {
	v, ok, err := c.cfg.Policies.CurrentPolicy(r.Context())
	if err != nil || !ok {
		log.Printf("console: current policy: loaded %v, %v", ok, err)
		http.Error(w, "cannot read the policy", http.StatusInternalServerError)
		return
	}
	s := current(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	c.render(w, "project_new.html", map[string]any{"User": s.user, "CSRF": s.csrf, "Factory": true, "Form": p, "Refused": refused,
		"Processes": slices.Sorted(maps.Keys(v.Tree.Processes)), "Templates": slices.Sorted(maps.Keys(v.Tree.Templates)),
		"Levels": policy.AutonomyStates, "Approver": c.approver(r), "Import": c.cfg.Mirrors != nil})
}

// projectFile is the file section 5 of stage11-design.md shows: the form's
// four fields, one staging namespace deployed from deploy/staging, no
// hostname, every other key the policy's default. A project with a
// template gets the routine of pass update that runs the template's
// factory/update.yaml each night. The registrar starts it once the project
// is ready too (Routines.ProjectReady), and the daily scan for each fix a
// unit moves.
func projectFile(p newProject, user string, day time.Time) []byte {
	var b strings.Builder
	b.WriteString("# yaml-language-server: $schema=../schema/project.schema.json\n")
	fmt.Fprintf(&b, "# Filed from the console by %s on %s.\n", user, day.UTC().Format(time.DateOnly))
	level, rule := autonomyKeys(p.Autonomy)
	fmt.Fprintf(&b, "repository: %s/%s\nmerge_rule: %s\nautonomy: %s\nobjects: factory\nagents: coder\nprocess: %s\n", p.Name, p.Name, rule, level, p.Process)
	if p.Template != "" {
		fmt.Fprintf(&b, "template: %s\n", p.Template)
	}
	fmt.Fprintf(&b, "namespaces: [%s-staging]\nenvironments:\n  - {namespace: %s-staging, path: deploy/staging}\n", p.Name, p.Name)
	if p.Template != "" {
		b.WriteString("routines:\n  - name: update\n    title: Update the dependencies\n" +
			"    why: A dependency held at one version misses its makers' fixes, so each night the factory moves each one that has a newer version.\n" +
			"    schedule:\n      - cron: \"0 1 * * *\"\n" +
			"    files: pull-request\n    pass: update\n    budget_eur: 5\n")
	}
	return []byte(b.String())
}

// createProject writes the new project's file, judges it the loader's way
// against infra's head, and files it as the human: a new branch
// project-<name> off main with the one file, its pull request, and the
// project_filed event that records the pull request. A GitHub repository
// to start from is the name's import row, with its token, put once the
// branch exists, before the pull request, which it records once open.
// A pull request whose opening errs may have opened all the same: the
// open one from the branch is the filing's. The filing starts on a token
// that outlasts it (filingTime) and only while infra has no branch
// project-<name>; any write of it that fails, the file's commit included,
// undoes it (failFiling).
func (c *Console) createProject(w http.ResponseWriter, r *http.Request) {
	p := newProject{Name: r.PostFormValue("name"), Process: r.PostFormValue("process"),
		Template: r.PostFormValue("template"), Autonomy: r.PostFormValue("autonomy"), Source: strings.TrimSpace(r.PostFormValue("source"))}
	token := r.PostFormValue("token")
	var refused []string
	if !newProjectName.MatchString(p.Name) {
		refused = append(refused, "name: a DNS label of 2 to 37 lowercase letters, digits and dashes, a letter or digit at each end")
	}
	if !treeName.MatchString(p.Process) {
		refused = append(refused, "process: one of the configuration's processes")
	}
	if p.Template != "" && !treeName.MatchString(p.Template) {
		refused = append(refused, "template: one of the configuration's templates, or none")
	}
	if !slices.Contains(policy.AutonomyStates, p.Autonomy) {
		refused = append(refused, "autonomy: manual, assisted, autonomous or full auto")
	}
	if p.Source != "" && (c.cfg.Mirrors == nil || !githubRepo.MatchString(p.Source)) {
		refused = append(refused, "GitHub repository: owner/name of a repository on GitHub, or none")
	}
	switch {
	case token != "" && p.Source == "":
		refused = append(refused, "GitHub token: only with a GitHub repository")
	case token != "" && !githubToken.MatchString(token):
		refused = append(refused, "GitHub token: 8 to 255 letters, digits, _ or -")
	}
	if len(refused) > 0 {
		c.renderNewProject(w, r, http.StatusUnprocessableEntity, p, refused)
		return
	}
	user := current(r).user
	file := projectFile(p, user, time.Now())
	refused, err := c.cfg.CheckProject(r.Context(), p.Name, file)
	if err != nil {
		log.Printf("console: check projects/%s.yaml against infra's head: %v", p.Name, err)
		http.Error(w, "The configuration at infra's head could not be read: "+errText(err)+
			". File the project again in a moment.", http.StatusBadGateway)
		return
	}
	if len(refused) > 0 {
		c.renderNewProject(w, r, http.StatusUnprocessableEntity, p, refused)
		return
	}
	switch _, err := c.tokenFor(r.Context(), current(r), filingTime); {
	case errors.Is(err, errLoggedOut):
		c.end(current(r))
		loggedOut(w, r, "Forgejo ended your login, so the console could not file the project.")
		return
	case err != nil:
		log.Printf("console: the Forgejo session of %s: %v", user, err)
		http.Error(w, "cannot refresh your Forgejo session: "+errText(err)+". Try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	infra := c.infraAPI()
	branch := "project-" + p.Name
	switch _, exists, err := c.branchHead(r.Context(), branch); {
	case err != nil:
		log.Printf("console: branch %s of %s: %v", branch, c.cfg.InfraRepo, err)
		http.Error(w, "cannot read infra's branches: "+forgejoCause(err)+". Try again in a moment.", http.StatusBadGateway)
		return
	case exists:
		c.renderNewProject(w, r, http.StatusUnprocessableEntity, p,
			[]string{"name: infra has branch " + branch + " from an earlier filing; delete it to file the name again"})
		return
	}
	var committed struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := c.asUser(r, http.MethodPost, infra+"/contents", map[string]any{
		"branch": "main", "new_branch": branch,
		"message": button(r).attribution().Message("Project " + p.Name + ": add its file"),
		"files": []map[string]string{{"operation": "create", "path": c.cfg.ConfigDir + "/" + policy.ProjectFile(p.Name),
			"content": base64.StdEncoding.EncodeToString(file)}},
	}, http.StatusCreated, &committed); err != nil {
		log.Printf("console: %s could not commit projects/%s.yaml: %v", user, p.Name, err)
		// a refusal in the 4xx range made nothing: a branch that exists
		// then is another filing's
		var ae *apiError
		held := errors.As(err, &ae) && ae.status >= 400 && ae.status < 500
		c.failFiling(w, r, p, undo{none: true, held: held}, http.StatusBadGateway, err, "Forgejo refused to commit the project's file")
		return
	}
	made := committed.Commit.SHA
	if c.cfg.Mirrors != nil {
		var err error
		if p.Source == "" {
			err = c.cfg.Mirrors.DeleteMirror(r.Context(), p.Name, factoryd.MirrorImport)
		} else {
			err = c.cfg.Mirrors.PutMirror(r.Context(), factoryd.Mirror{Project: p.Name, Direction: factoryd.MirrorImport, Remote: p.Source,
				Token: token, State: "pending"})
		}
		if err != nil {
			log.Printf("console: the GitHub import of %s: %v", p.Name, err)
			c.failFiling(w, r, p, undo{commit: made, none: true}, http.StatusInternalServerError, err, "cannot store the GitHub import")
			return
		}
	}
	var pull infraPull
	if err := c.asUser(r, http.MethodPost, infra+"/pulls", map[string]string{"head": branch, "base": "main", "title": "Project " + p.Name},
		http.StatusCreated, &pull); err != nil {
		log.Printf("console: %s could not open the pull request from %s: %v", user, branch, err)
		open, found, rerr := c.openPullFrom(r.Context(), branch)
		if rerr != nil || !found {
			if rerr != nil {
				log.Printf("console: the open pull requests of %s: %v", c.cfg.InfraRepo, rerr)
			}
			c.failFiling(w, r, p, undo{commit: made, row: p.Source != "", none: rerr == nil}, http.StatusBadGateway, err, "Forgejo refused to open the pull request")
			return
		}
		log.Printf("console: %s#%d from %s is open all the same: the filing keeps it", c.cfg.InfraRepo, open.Number, branch)
		pull = open
	}
	if err := c.cfg.ApproveInfra(r.Context(), pull.Number, made, checkedBody(user)); err != nil {
		log.Printf("console: the gate's approval of %s#%d: %v", c.cfg.InfraRepo, pull.Number, err)
		c.failFiling(w, r, p, undo{commit: made, row: p.Source != "", pr: pull.Number}, http.StatusBadGateway, err,
			fmt.Sprintf("The factory's gate could not approve %s#%d", c.cfg.InfraRepo, pull.Number))
		return
	}
	if p.Source != "" {
		if err := c.cfg.Mirrors.SetImportPR(r.Context(), p.Name, pull.Number); err != nil {
			log.Printf("console: the GitHub import of %s: record %s#%d: %v", p.Name, c.cfg.InfraRepo, pull.Number, err)
			c.failFiling(w, r, p, undo{commit: made, row: true, pr: pull.Number}, http.StatusInternalServerError, err,
				fmt.Sprintf("cannot record %s#%d on the GitHub import", c.cfg.InfraRepo, pull.Number))
			return
		}
	}
	detail := map[string]any{"name": p.Name, "pr": pull.Number}
	if p.Source != "" {
		detail["source"] = p.Source
	}
	if _, err := c.cfg.Events.Record(r.Context(), kernel.Event{Repository: p.Name + "/" + p.Name, Kind: kernel.EventProjectFiled,
		Actor: user, Via: kernel.ViaButton, Detail: detail}); err != nil {
		log.Printf("console: event %s of %s: %v", kernel.EventProjectFiled, p.Name, err)
		c.failFiling(w, r, p, undo{commit: made, row: p.Source != "", pr: pull.Number}, http.StatusInternalServerError, err,
			fmt.Sprintf("cannot record the filing of %s#%d", c.cfg.InfraRepo, pull.Number))
		return
	}
	log.Printf("console: %s filed projects/%s.yaml as %s#%d", user, p.Name, c.cfg.InfraRepo, pull.Number)
	http.Redirect(w, r, "/projects/"+p.Name+"/status", http.StatusSeeOther)
}

// filingTime bounds a filing's writes as the human, its undo's included:
// the filing starts on a token that outlasts it, so the session cannot
// end between two of them.
const filingTime = 5 * time.Minute

// undo is how far a failed filing got: commit, the commit it made on its
// branch, "" when its commit errs; row, whether it put its import row;
// pr, its pull request, 0 for none known; none, that no pull request of
// it can exist.
type undo struct {
	commit string
	row    bool
	pr     int64
	none   bool
	// held: the commit was refused, so a branch of the name is another
	// filing's
	held bool
}

// failFiling undoes p's filing, failed for err and answered as why, and
// answers code: it
// closes the filing's pull request and deletes its branch while the
// branch's head is the filing's commit, so the name can be filed again;
// a branch with another head, a racing filing's or one whose commit
// errs, is left. The import row the filing put goes with
// its token once no pull request of the filing can merge: none opened, it
// closed, or its branch is gone. Otherwise the row stays, so a merge still
// imports, and the answer names what is left.
func (c *Console) failFiling(w http.ResponseWriter, r *http.Request, p newProject, u undo, code int, err error, why string) {
	user, branch := current(r).user, "project-"+p.Name
	failure := err // the filing's own error, the one the answer names
	closed := false
	if u.pr > 0 {
		err := c.asUser(r, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", c.infraAPI(), u.pr), map[string]string{"state": "closed"},
			http.StatusCreated, nil)
		if err != nil {
			log.Printf("console: %s could not close %s#%d: %v", user, c.cfg.InfraRepo, u.pr, err)
		}
		closed = err == nil
	}
	head, exists, err := c.branchHead(r.Context(), branch)
	mine := exists && u.commit != "" && head == u.commit
	if mine {
		err = c.asUser(r, http.MethodDelete, c.infraAPI()+"/branches/"+url.PathEscape(branch), nil, http.StatusNoContent, nil)
	}
	if err != nil {
		log.Printf("console: %s could not delete branch %s: %v", user, branch, err)
	}
	deleted := err == nil && (!exists || mine)
	gone := u.none || closed || deleted
	if gone && u.row {
		if err := c.cfg.Mirrors.DeleteMirror(r.Context(), p.Name, factoryd.MirrorImport); err != nil {
			log.Printf("console: the GitHub import of %s: delete: %v", p.Name, err)
		}
	}
	msg := why + ": " + forgejoCause(failure) + "."
	switch {
	case gone:
	case u.pr > 0:
		msg += fmt.Sprintf(" %s#%d may stay open: close it.", c.cfg.InfraRepo, u.pr)
	default:
		msg += " A pull request from " + branch + " may be open: close it."
	}
	switch {
	case deleted:
		msg += " The filing was undone. Try again in a moment."
	case err == nil && u.held:
		msg += " Another filing of " + p.Name + " holds the name. Choose another name, or open that filing's project when it lands."
	case err == nil || u.commit == "":
		msg += " Branch " + branch + " may be left. If no other filing of " + p.Name + " is in progress, delete it on Forgejo, then file the project again."
	default:
		msg += " Delete branch " + branch + " to file the name again."
	}
	http.Error(w, msg, code)
}

// branchHead reads infra's branch, with factoryd's config token: its head
// commit, and whether it exists.
func (c *Console) branchHead(ctx context.Context, branch string) (string, bool, error) {
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	err := c.api(ctx, c.cfg.InfraToken, http.MethodGet, c.infraAPI()+"/branches/"+url.PathEscape(branch), nil, http.StatusOK, &b)
	if ae := (*apiError)(nil); errors.As(err, &ae) && ae.status == http.StatusNotFound {
		return "", false, nil
	}
	return b.Commit.ID, err == nil, err
}

// infraAPI is the infra repository's API path.
func (c *Console) infraAPI() string {
	return "/api/v1/repos/" + url.PathEscape(c.cfg.InfraRepo.Owner) + "/" + url.PathEscape(c.cfg.InfraRepo.Name)
}

type infraPull struct {
	Number  int64  `json:"number"`
	State   string `json:"state"`
	Merged  bool   `json:"merged"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// openPullFrom reads infra's open pull requests, newest first as Forgejo
// lists them, for the one from branch into main, with factoryd's config
// token; ok false when there is none.
func (c *Console) openPullFrom(ctx context.Context, branch string) (pr infraPull, ok bool, err error) {
	var open []infraPull
	if err := c.api(ctx, c.cfg.InfraToken, http.MethodGet, c.infraAPI()+"/pulls?state=open&limit=50", nil, http.StatusOK, &open); err != nil {
		return pr, false, err
	}
	i := slices.IndexFunc(open, func(o infraPull) bool {
		return o.Head.Ref == branch && o.Head.Repo.FullName == c.cfg.InfraRepo.String() && o.Base.Ref == "main"
	})
	if i < 0 {
		return pr, false, nil
	}
	return open[i], true, nil
}

// pullOf reads, with factoryd's config token, the infra pull request of
// name's last filing: the number its project_filed event records, never
// Forgejo's answer for branch project-<name>, which may be an earlier
// filing's. ok false when there is none.
func (c *Console) pullOf(ctx context.Context, name string) (pr infraPull, ok bool, err error) {
	number, filed, err := c.cfg.Events.FiledPR(ctx, name)
	if err != nil || !filed {
		return pr, false, err
	}
	path := fmt.Sprintf("%s/pulls/%d", c.infraAPI(), number)
	err = c.api(ctx, c.cfg.InfraToken, http.MethodGet, path, nil, http.StatusOK, &pr)
	if ae := (*apiError)(nil); errors.As(err, &ae) && ae.status == http.StatusNotFound {
		return pr, false, nil
	}
	return pr, err == nil, err
}

const (
	stepWaiting = "waiting"
	stepRunning = "running"
	stepDone    = "done"
	stepFailed  = "failed"
)

type step struct {
	Name, Tip, State, Detail, Link string
	Since                          template.HTML  // the board ready step's moment, before its Detail
	Moments                        kernel.Moments // the instants Detail names
}

type statusPanel struct {
	Name, User, CSRF string
	Page             string // the layout marks the bar's current destination: Projects
	Project          string // the layout's Metrics word: the project the panel shows
	Factory          bool   // the layout's factory-level links: the panel is a factory-level page
	Messengers       bool   // the layout's notifications link
	Steps            []step
	Final            bool
	CanMerge         bool
	// Error is why the button just pressed did nothing.
	Error string
}

// panel reads each step's state from the sources section 5's table names.
func (c *Console) panel(r *http.Request, name string) (statusPanel, error) {
	ctx := r.Context()
	s := current(r)
	out := statusPanel{Name: name, Project: name, User: s.user, CSRF: s.csrf, Page: "board", Factory: true, Messengers: c.cfg.Messengers != nil}
	pulled := step{Name: "Pull request opened", State: stepWaiting,
		Tip:    "The project's file as a pull request on the infra repository, filed as you; the factory checked it as its loader will.",
		Detail: "No pull request from branch project-" + name + " into main yet."}
	merged := step{Name: "Approved and merged", State: stepWaiting,
		Tip: "An approver merges the file into infra's main; the factory loads it within 30 seconds."}
	created := step{Name: "Repository created", State: stepWaiting,
		Tip:    "The factory registers the project with the Forgejo site admin's login from OpenBao: organisation, repository from the template, CI user, tokens. No one types a password.",
		Detail: "After the merge."}
	ready := step{Name: "Board ready", State: stepWaiting,
		Tip:    "Webhook, labels, bot fork, deploy branch, namespaces, network policy and the Flux Kustomization are in place.",
		Detail: "After the repository."}

	v, ok, err := c.cfg.Policies.CurrentPolicy(ctx)
	if err != nil || !ok {
		return out, errors.Join(errors.New("no version in force"), err)
	}
	c.mu.Lock()
	run := projectRun{}
	if p := c.runs[name]; p != nil {
		run = *p
	}
	c.mu.Unlock()
	approver := c.approver(r)

	if _, loaded := v.Tree.Projects[name]; loaded {
		pulled.State, pulled.Detail = stepDone, fmt.Sprintf("%s is in the configuration version %d.", policy.ProjectFile(name), v.ID)
		merged.State, merged.Detail = stepDone, fmt.Sprintf("Loaded in version %d (commit %s).", v.ID, v.Commit)
	} else {
		pr, found, err := c.pullOf(ctx, name)
		switch {
		case err != nil:
			log.Printf("console: pull request of project-%s: %v", name, err)
			pulled.State, pulled.Detail = stepFailed, "The pull request could not be read: "+forgejoCause(err)+". Load the page again, or read the pull request on Forgejo."
		case !found:
		case pr.Merged:
			pulled.State, pulled.Detail, pulled.Link = stepDone, fmt.Sprintf("#%d, filed by %s", pr.Number, pr.User.Login), pr.HTMLURL
			merged.State, merged.Detail = stepRunning, "Merged; the factory loads it within 30 seconds."
		case pr.State != "open":
			pulled.State, pulled.Detail, pulled.Link = stepFailed, fmt.Sprintf("#%d was closed without merging.", pr.Number), pr.HTMLURL
		default:
			pulled.State, pulled.Detail, pulled.Link = stepDone, fmt.Sprintf("#%d, filed by %s", pr.Number, pr.User.Login), pr.HTMLURL
			merged.Detail = fmt.Sprintf("Waiting for an approver to merge #%d.", pr.Number)
			if run.merge != "" {
				merged.State, merged.Detail = stepFailed, "Forgejo refused the merge: "+run.merge
			}
			out.CanMerge = approver
		}
	}

	if merged.State == stepDone {
		ps, err := c.cfg.Projects.Projects(ctx)
		if err != nil {
			return out, err
		}
		var row kernel.Project
		if i := slices.IndexFunc(ps, func(p kernel.Project) bool { return p.Name == name }); i >= 0 {
			row = ps[i]
		}
		hasMain, mainErr := false, error(nil)
		if row.Minted() {
			hasMain, mainErr = c.cfg.MainExists(ctx, row.Repo())
		}
		reconcileErr := ""
		if row.ReadyAt.IsZero() {
			reconcileErr = c.cfg.ReconcileError(name)
		}
		failed := "The reconcile failed: " + scrubText(reconcileErr) + ". It tries again at least hourly."
		switch {
		case mainErr != nil:
			log.Printf("console: main of %s: %v", row.Repository, mainErr)
			created.State, created.Detail = stepFailed, "The repository's main could not be read: "+errText(mainErr)+". Load the page again, or read the repository on Forgejo."
		case row.Minted() && hasMain:
			created.State, created.Detail = stepDone, row.Repository+" with main."
		case reconcileErr != "":
			created.State, created.Detail = stepFailed, failed
		case row.Minted():
			created.State, created.Detail = stepRunning, "Organisation, repository, CI user and tokens made; waiting for main's first commit."
		default:
			created.State, created.Detail = stepRunning, "The reconcile registers it within a minute of the load."
		}
		switch {
		case !row.ReadyAt.IsZero():
			ready.State, ready.Since, ready.Detail, ready.Link = stepDone, moment(row.ReadyAt, momentStamp), "open the board", "/board?project="+url.QueryEscape(name)
		case created.State != stepDone:
		case reconcileErr != "":
			ready.State, ready.Detail = stepFailed, failed
		default:
			ready.State, ready.Detail = stepRunning, "Waiting for a reconcile that finds every object in place; one runs at least hourly."
		}
	}
	out.Steps = []step{pulled, merged, created, ready}
	if c.cfg.Mirrors != nil {
		m, ok, err := c.cfg.Mirrors.Mirror(ctx, name, factoryd.MirrorImport)
		if err != nil {
			return out, err
		}
		if ok {
			imported := step{Name: "Imported from GitHub", State: stepWaiting, Detail: "After the merge.",
				Tip: "Registration copies the GitHub repository into the new one with the token given at filing, then forgets the token; the template adds only its .forgejo/ files and AGENTS.md where the copy lacks them."}
			from := "github.com/" + m.Remote
			switch {
			case strings.HasPrefix(m.State, "imported"):
				imported.State, imported.Detail, imported.Moments = stepDone, from+", "+m.State+".", kernel.Moments{{At: m.LastUpdate, Layout: kernel.LayoutStamp}}
			case strings.HasPrefix(m.State, "failed"):
				imported.State, imported.Detail = stepFailed, "The copy of "+from+" "+m.State+". The reconcile tries again at least hourly."
			case strings.HasPrefix(m.State, "copying"):
				imported.State, imported.Detail, imported.Moments = stepRunning, from+", "+m.State+".", kernel.Moments{{At: m.LastUpdate, Layout: kernel.LayoutStamp}}
			case merged.State == stepDone:
				imported.State, imported.Detail = stepRunning, "Registration copies "+from+" into the repository within a minute of the load."
			}
			out.Steps = slices.Insert(out.Steps, 3, imported)
		}
	}
	out.Final = !slices.ContainsFunc(out.Steps, func(s step) bool { return s.State != stepDone })
	return out, nil
}

// projectStatus is the new project's panel: the whole page, or the panel
// alone for htmx's poll.
func (c *Console) projectStatus(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !newProjectName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	c.showPanel(w, r, name)
}

func (c *Console) showPanel(w http.ResponseWriter, r *http.Request, name string) {
	c.showPanelWith(w, r, name, "")
}

// refuse answers a refused panel button: htmx swaps only a 2xx answer, so
// its request gets the panel with the reason; a plain POST gets the code.
func (c *Console) refuse(w http.ResponseWriter, r *http.Request, name, reason string, code int) {
	if r.Header.Get("HX-Request") == "" {
		http.Error(w, reason, code)
		return
	}
	c.showPanelWith(w, r, name, reason)
}

func (c *Console) showPanelWith(w http.ResponseWriter, r *http.Request, name, refusal string) {
	p, err := c.panel(r, name)
	p.Error = refusal
	if err != nil {
		log.Printf("console: status of project %s: %v", name, err)
		http.Error(w, "cannot read the project's state", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Request") != "" {
		c.render(w, "status-panel", p)
		return
	}
	c.render(w, "project_status.html", p)
}

// acted answers a panel button: the panel for htmx, else the page.
func (c *Console) acted(w http.ResponseWriter, r *http.Request, name string) {
	if r.Header.Get("HX-Request") != "" {
		c.showPanel(w, r, name)
		return
	}
	http.Redirect(w, r, "/projects/"+name+"/status", http.StatusSeeOther)
}

func (c *Console) run(name string) *projectRun {
	p := c.runs[name]
	if p == nil {
		p = &projectRun{}
		c.runs[name] = p
	}
	return p
}

// mergeProject merges the project's pull request on infra as the human; a
// refusal is kept for the panel in Forgejo's words and answered as a
// refusal, so a plain POST gets a non-2xx status instead of a 303 that
// shows nothing. A 405 (Forgejo re-checking mergeability right after
// another merge moved infra's main) is retried a few times first.
func (c *Console) mergeProject(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !newProjectName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	pr, ok, err := c.pullOf(r.Context(), name)
	if err != nil {
		log.Printf("console: pull request of project-%s: %v", name, err)
		c.refuse(w, r, name, "The pull request could not be read: "+forgejoCause(err)+
			". Load the project's page again, or merge the pull request on Forgejo.", http.StatusBadGateway)
		return
	}
	if !ok || pr.State != "open" || pr.Merged {
		c.refuse(w, r, name, "No open pull request from project-"+name+".", http.StatusConflict)
		return
	}
	err = c.mergePull(r.Context(), current(r), c.cfg.InfraRepo, pr.Number, pr.Head.SHA)
	refusal := ""
	if ae := (*apiError)(nil); errors.As(err, &ae) {
		refusal = ae.reason()
	} else if err != nil {
		s, sErr := c.session(r)
		if sErr != nil {
			log.Printf("console: the session read: %v", sErr)
			http.Error(w, "cannot read the session", http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("HX-Request") == "" || s == nil {
			c.forgejoFailed(w, r, "merge the pull request", err)
			return
		}
		log.Printf("console: %s could not merge the pull request: %v", current(r).user, err)
		c.refuse(w, r, name, "Forgejo could not be reached for the merge: "+errText(err)+". Try again in a moment.", http.StatusBadGateway)
		return
	}
	c.mu.Lock()
	c.run(name).merge = refusal
	c.mu.Unlock()
	if refusal != "" {
		log.Printf("console: Forgejo refused %s's merge of %s#%d: %s", current(r).user, c.cfg.InfraRepo, pr.Number, refusal)
		c.refuse(w, r, name, "Forgejo refused the merge: "+refusal, http.StatusConflict)
		return
	}
	log.Printf("console: %s merged %s#%d", current(r).user, c.cfg.InfraRepo, pr.Number)
	c.act(r, c.projectRepository(r, name), "", 0, kernel.EventProjectMerged, map[string]any{"name": name, "pr": pr.Number})
	c.acted(w, r, name)
}

// pullHead is the head commit of pull request number of repo, read as s.
func (c *Console) pullHead(ctx context.Context, s *session, repo kernel.Repo, number int64) (string, error) {
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number)
	if err := c.as(ctx, s, http.MethodGet, path, nil, http.StatusOK, &pr); err != nil {
		return "", err
	}
	if pr.Head.SHA == "" {
		return "", fmt.Errorf("pull request #%d names no head", number)
	}
	return pr.Head.SHA, nil
}

// carryCheck refuses a card that carries pull request number of repo, read
// as s, unless the pull request is open: its head is what the card's clone
// starts from. Forgejo answers a number that is an issue with the 404 of a
// number that is nothing, as it finds no pull request row for either, so
// the refusal reads the issue's path to tell the two apart.
func (c *Console) carryCheck(ctx context.Context, s *session, repo kernel.Repo, number int64) error {
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number)
	err := c.as(ctx, s, http.MethodGet, path, nil, http.StatusOK, &pr)
	var no *apiError
	switch {
	case errors.As(err, &no) && no.status == http.StatusNotFound:
		issue := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number)
		if c.as(ctx, s, http.MethodGet, issue, nil, http.StatusOK, &struct{}{}) == nil {
			return refuseAgent(http.StatusConflict, fmt.Sprintf("#%d of %s is an issue, not a pull request. Name an open pull request of %s in `carry_pr`, or leave `carry_pr` out.", number, repo, repo))
		}
		return refuseAgent(http.StatusConflict, fmt.Sprintf("%s has no pull request #%d. Name an open pull request of %s in `carry_pr`, or leave `carry_pr` out.", repo, number, repo))
	case err != nil:
		return &forgejoRefusal{what: fmt.Sprintf("read pull request #%d", number), err: err}
	case pr.Merged:
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Pull request #%d of %s is merged, so its commits are on main already. Leave `carry_pr` out.", number, repo))
	case pr.State != "open":
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Pull request #%d of %s is %s. Ask the human to reopen it, or file the card without `carry_pr`.", number, repo, pr.State))
	}
	return nil
}

// mergePull merges pull request number of repo as human s, its branch
// deleted, at head: Forgejo refuses the merge of a head that moved. Forgejo's
// 405 while it still checks the pull request's mergeability is retried. A 405
// may also mean a missing approval, so the merge of a pull request that another
// account opened approves head as s first: the press is that approval.
// Forgejo deletes the branch after the merge and answers 403 when the human
// may not, as on the bot's fork, whose card branches the bot deletes itself: a
// pull request that reads merged after a failed answer is a merge that worked.
func (c *Console) mergePull(ctx context.Context, s *session, repo kernel.Repo, number int64, head string) error {
	if head == "" { // Forgejo would merge whatever head it has
		return fmt.Errorf("pull request #%d names no head", number)
	}
	pull := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number)
	body := map[string]any{"Do": "merge", "delete_branch_after_merge": true, "head_commit_id": head}
	err := c.as(ctx, s, http.MethodPost, pull+"/merge", body, http.StatusOK, nil)
	for attempts := 0; apiStatus(err) == http.StatusMethodNotAllowed && attempts < mergeRetryTries && ctx.Err() == nil; attempts++ {
		log.Printf("console: Forgejo refused %s's merge of %s#%d with 405; retry %d/%d", s.user, repo, number, attempts+1, mergeRetryTries)
		if attempts == 0 {
			if aerr := c.approvePull(ctx, s, pull, head); aerr != nil {
				log.Printf("console: the approval of %s#%d as %s: %v", repo, number, s.user, aerr)
			}
		}
		time.Sleep(time.Second)
		err = c.as(ctx, s, http.MethodPost, pull+"/merge", body, http.StatusOK, nil)
	}
	if err == nil {
		return nil
	}
	var pr struct {
		Merged bool `json:"merged"`
	}
	if c.as(ctx, s, http.MethodGet, pull, nil, http.StatusOK, &pr) == nil && pr.Merged {
		log.Printf("console: %s merged %s#%d; its head branch stays: %v", s.user, repo, number, err)
		return nil
	}
	return err
}

// approvePull approves the pull request at API path pull at head as s, unless
// s opened it: Forgejo refuses an approval by its author. A head that moved
// gets none: Forgejo would take it for a commit that s never read.
func (c *Console) approvePull(ctx context.Context, s *session, pull, head string) error {
	var pr infraPull
	if err := c.as(ctx, s, http.MethodGet, pull, nil, http.StatusOK, &pr); err != nil || pr.User.Login == s.user {
		return err
	}
	if pr.Head.SHA != head {
		return fmt.Errorf("its head is %s, and the press was for %s", pr.Head.SHA, head)
	}
	return c.as(ctx, s, http.MethodPost, pull+"/reviews", map[string]string{"event": "APPROVED", "commit_id": head, "body": "Approved in the factory console."}, http.StatusOK, nil)
}

// mergeRetryTries are the retries of a merge Forgejo refused with 405.
const mergeRetryTries = 3

func apiStatus(err error) int {
	if ae := (*apiError)(nil); errors.As(err, &ae) {
		return ae.status
	}
	return 0
}

var (
	githubRepo  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	githubLogin = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	githubToken = regexp.MustCompile(`^[A-Za-z0-9_-]{8,255}$`)
)

// exportCheck is the check of a's export of project p to GitHub
// repository remote as username with token in mode: a project the
// console exports (exportable), and a remote, a login, a token and a mode
// of GitHub's form. GitHub judges the token and the repository only at the
// export.
func (c *Console) exportCheck(ctx context.Context, a actor, p kernel.Project, remote, username, token, mode string) error {
	if err := c.exportable(ctx, a, p); err != nil {
		return err
	}
	switch {
	case !githubRepo.MatchString(remote):
		return refuse(http.StatusBadRequest, "remote must be a GitHub repository, owner/name")
	case !githubLogin.MatchString(username):
		return refuse(http.StatusBadRequest, "username must be a GitHub login")
	case !githubToken.MatchString(token):
		return refuse(http.StatusBadRequest, "token must be a GitHub token: 8 to 255 letters, digits, _ or -")
	case mode != factoryd.ModeMirror && mode != factoryd.ModePullRequests:
		return refuse(http.StatusBadRequest, "Pick a mode: mirror, or pull requests (`mirror` or `pull_requests`).")
	}
	return nil
}

// doGithubExport exports project p's repository to GitHub repository
// remote (owner/name) as username with token, in place of a push mirror p
// had to it or to its last export's remote: in mode mirror (the default)
// Forgejo pushes it on every commit and every 8 h, in mode pull_requests
// factoryd takes each merged card there as a pull request. An approver's
// action, as a token leaves the factory.
func (c *Console) doGithubExport(ctx context.Context, a actor, p kernel.Project, remote, username, token, mode string) (string, error) {
	mode = cmp.Or(mode, factoryd.ModeMirror)
	if err := c.exportCheck(ctx, a, p, remote, username, token, mode); err != nil {
		return "", err
	}
	old, _, err := c.cfg.Mirrors.Mirror(ctx, p.Name, factoryd.MirrorExport)
	if err != nil {
		log.Printf("console: the export of %s: %v", p.Name, err)
		return "", refuse(http.StatusInternalServerError, "cannot read the project's export")
	}
	repo, address := p.Repo(), factoryd.GitHubAddress(remote)
	if err := c.dropPushMirrors(ctx, repo, address, factoryd.GitHubAddress(old.Remote)); err != nil {
		return "", err
	}
	if mode == factoryd.ModeMirror {
		if err := c.cfg.Mirrors.AddPushMirror(ctx, repo, address, username, token); err != nil {
			return "", &forgejoRefusal{what: "add the push mirror", err: errors.New(strings.ReplaceAll(err.Error(), token, tokenMask))}
		}
	}
	if err := c.cfg.Mirrors.PutMirror(ctx, factoryd.Mirror{Project: p.Name, Direction: factoryd.MirrorExport, Remote: remote,
		Username: username, Token: token, State: "created", Mode: mode}); err != nil {
		log.Printf("console: the export of %s: %v", p.Name, err)
		return "", refuse(http.StatusInternalServerError, "cannot store the project's export")
	}
	if err := c.cfg.Mirrors.ClearGitHubFailures(ctx, p.Repository); err != nil {
		log.Printf("console: the GitHub failures of %s: %v", p.Name, err)
	}
	note := "GitHub export of " + p.Name + " to " + remote + " is set: Forgejo pushes main on each commit and every 8 h."
	if mode == factoryd.ModePullRequests {
		note = "GitHub export of " + p.Name + " to " + remote + " is set: each card that merges from now on is pushed there as its branch and opened as a pull request."
	} else if err := c.cfg.Mirrors.SyncPushMirrors(ctx, repo); err != nil {
		log.Printf("console: the first push of %s to GitHub: %v", repo, err)
		note += " The first push waits for the next commit."
	}
	c.record(ctx, a, p.Repository, "", 0, kernel.EventGithubExportSet, map[string]any{"remote": remote})
	return note, nil
}

// exportable refuses a GitHub export of a seed project; the access
// table has judged the approver.
func (c *Console) exportable(ctx context.Context, a actor, p kernel.Project) error {
	if p.Objects != policy.ObjectsFactory {
		return refuse(http.StatusBadRequest, p.Name+" is the factory's own: infra's push-mirrors CronJob mirrors it")
	}
	return nil
}

// exportForm is the sentence sending a human to the projects page's
// export form of project, where an approver sets the export's token.
func (c *Console) exportForm(project string) string {
	return "Set the export's token on the settings page: " + strings.TrimSuffix(c.cfg.PublicURL, "/") + "/settings?project=" + project + "#export-" + project
}

// syncCheck is the check of a sync of project p from GitHub: an export
// to sync from. GitHub answers the sync only after it starts.
func (c *Console) syncCheck(ctx context.Context, p kernel.Project) error {
	_, ok, err := c.cfg.Mirrors.Mirror(ctx, p.Name, factoryd.MirrorExport)
	switch {
	case err != nil:
		log.Printf("console: the export of %s: %v", p.Name, err)
		return refuse(http.StatusInternalServerError, "cannot read the project's export")
	case !ok:
		return refuse(http.StatusNotFound, p.Name+" has no GitHub export")
	}
	return nil
}

// doGithubSync starts bringing project p's GitHub default branch back as
// a pull request to main, which outlasts the request: its result, or why
// it failed, is one github_synced event and the export row's last sync.
// An approver's action, as it reads with the export's token.
func (c *Console) doGithubSync(ctx context.Context, a actor, p kernel.Project) (string, error) {
	if err := c.syncCheck(ctx, p); err != nil {
		return "", err
	}
	ctx = metrics.Detached(ctx)
	go func() {
		result, err := c.cfg.GitHubSync(ctx, p.Name, a.approver())
		if err != nil {
			log.Printf("console: the sync of %s from GitHub: %v", p.Name, err)
			result = "failed: " + errText(err)
		}
		c.record(ctx, a, p.Repository, "", 0, kernel.EventGithubSynced, map[string]any{"result": result})
	}()
	return "Sync from GitHub of " + p.Name + " started: its result arrives as an event and on the projects page's export row.", nil
}

// githubSync answers POST /projects/{name}/export/sync, the export row's
// Sync latest.
func (c *Console) githubSync(w http.ResponseWriter, r *http.Request) {
	c.projectAction(w, r, func(p kernel.Project) (string, error) { return c.doGithubSync(r.Context(), button(r), p) })
}

// doRemoveGithubExport deletes project p's push mirror to GitHub and its
// row: an approver's action.
func (c *Console) doRemoveGithubExport(ctx context.Context, a actor, p kernel.Project) (string, error) {
	m, ok, err := c.cfg.Mirrors.Mirror(ctx, p.Name, factoryd.MirrorExport)
	switch {
	case err != nil:
		log.Printf("console: the export of %s: %v", p.Name, err)
		return "", refuse(http.StatusInternalServerError, "cannot read the project's export")
	case !ok:
		return "", refuse(http.StatusNotFound, p.Name+" has no GitHub export")
	}
	if err := c.dropPushMirrors(ctx, p.Repo(), factoryd.GitHubAddress(m.Remote)); err != nil {
		return "", err
	}
	if err := c.cfg.Mirrors.DeleteMirror(ctx, p.Name, factoryd.MirrorExport); err != nil {
		log.Printf("console: the export of %s: %v", p.Name, err)
		return "", refuse(http.StatusInternalServerError, "cannot delete the project's export")
	}
	c.record(ctx, a, p.Repository, "", 0, kernel.EventGithubExportRemoved, map[string]any{"remote": m.Remote})
	return "GitHub export of " + p.Name + " to " + m.Remote + " is removed.", nil
}

// dropPushMirrors deletes repo's push mirrors to any of addresses.
func (c *Console) dropPushMirrors(ctx context.Context, repo kernel.Repo, addresses ...string) error {
	ms, err := c.cfg.Mirrors.PushMirrors(ctx, repo)
	if err != nil {
		return &forgejoRefusal{what: "list the push mirrors", err: err}
	}
	for _, m := range ms {
		if slices.ContainsFunc(addresses, func(a string) bool { return strings.EqualFold(a, m.RemoteAddress) }) {
			if err := c.cfg.Mirrors.DeletePushMirror(ctx, repo, m.RemoteName); err != nil {
				return &forgejoRefusal{what: "delete push mirror " + m.RemoteName, err: err}
			}
		}
	}
	return nil
}

// githubExport answers POST /projects/{name}/export, the projects page's
// export form.
func (c *Console) githubExport(w http.ResponseWriter, r *http.Request) {
	c.projectAction(w, r, func(p kernel.Project) (string, error) {
		return c.doGithubExport(r.Context(), button(r), p, r.PostFormValue("remote"), r.PostFormValue("username"), r.PostFormValue("token"),
			r.PostFormValue("mode"))
	})
}

// removeGithubExport answers POST /projects/{name}/export/remove.
func (c *Console) removeGithubExport(w http.ResponseWriter, r *http.Request) {
	c.projectAction(w, r, func(p kernel.Project) (string, error) { return c.doRemoveGithubExport(r.Context(), button(r), p) })
}

// projectAction runs do on the project the path names, which the human
// writes, and sends them back to the projects page.
func (c *Console) projectAction(w http.ResponseWriter, r *http.Request, do func(kernel.Project) (string, error)) {
	p, ok := c.pathProject(w, r)
	if !ok {
		return
	}
	if _, err := do(p); err != nil {
		c.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/settings?project="+p.Name, http.StatusSeeOther)
}
