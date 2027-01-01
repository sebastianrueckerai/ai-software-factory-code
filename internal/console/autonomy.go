package console

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The autonomy level's change (roadmap 239): the selector on the project
// screen and the chat's set_autonomy write the keys into the project's
// file in the configuration repository's main, one commit, and record the
// change as one event. The policy loader activates the commit on its next
// poll. write_doc commits the project's documents the same way, through
// the same per-repository lock.

// docLocks holds one commit lock per repository.
var docLocks = struct {
	sync.Mutex
	m map[string]*sync.Mutex
}{m: map[string]*sync.Mutex{}}

func docLock(repository string) *sync.Mutex {
	docLocks.Lock()
	defer docLocks.Unlock()
	if docLocks.m[repository] == nil {
		docLocks.m[repository] = &sync.Mutex{}
	}
	return docLocks.m[repository]
}

// autonomyRefusal is the change's refusal; "" for a sound one.
func autonomyRefusal(state string, queueCap int) string {
	switch {
	case !slices.Contains(policy.AutonomyStates, state):
		return "autonomy must be manual, assisted, autonomous or full auto"
	case queueCap < 0:
		return "the queue cap must not be negative"
	}
	return ""
}

// autonomyCheck is the check of a change of project name's autonomy to
// state with queueCap, which answers the state, the repository and the
// queue cap in force: a state and a cap the file takes, on a project that
// runs agents.
func (c *Console) autonomyCheck(ctx context.Context, name, state string, queueCap int) (string, string, int, error) {
	if line := autonomyRefusal(state, queueCap); line != "" {
		return "", "", 0, refuse(http.StatusBadRequest, line)
	}
	v, ok := c.inForce(ctx)
	if !ok {
		return policy.AutonomyManual, "", 0, nil
	}
	p, ok := v.Projects[name]
	if !ok {
		return policy.AutonomyManual, "", 0, nil
	}
	if p.Agents == policy.AgentsNone {
		return "", "", 0, refuse(http.StatusConflict, fmt.Sprintf("Project %s runs no agents, so its level is not set here: "+
			"change autonomy in its project file, %s, by a reviewed commit.", name, policy.ProjectFile(name)))
	}
	return p.AutonomyState(), p.Repository, v.Tree.QueueCapOf(p.Repository), nil
}

// doSetAutonomy writes project name's autonomy state and queue cap, 0
// for the file's own, into its project file as the human, an approver,
// through commitProjectFile. Full auto writes autonomous with merge_rule
// auto; every other level writes merge_rule human.
// The change records one event naming the human. A project without
// agents is refused: its level is what its file says.
func (c *Console) doSetAutonomy(ctx context.Context, name, state string, queueCap int, a actor) error {
	start := time.Now()
	from, repo, _, err := c.autonomyCheck(ctx, name, state, queueCap)
	if err != nil {
		return err
	}
	pr, err := c.commitProjectFile(ctx, a, name, fmt.Sprintf("Project %s: autonomy %s", name, state), autonomyEdit(state, queueCap), nil)
	if err != nil {
		return err
	}
	detail := map[string]any{"from": from, "to": state, "pr": pr}
	if queueCap > 0 && queueCap != policy.DefaultQueueCap {
		detail["queue_cap"] = queueCap
	}
	c.event(metrics.Detached(ctx), kernel.Event{Repository: repo, Kind: kernel.EventAutonomyChanged,
		Actor: a.approver(), Via: cmp.Or(a.via, kernel.ViaChat), Detail: detail})
	log.Printf("console: %s set %s to %s via %s (%s#%d) in %.1fs", a.who(), name, state, a.via, c.cfg.InfraRepo, pr, time.Since(start).Seconds())
	return nil
}

// commitProjectFile changes project name's file on the configuration
// repository's main as human a, through the path a project's filing
// takes, and answers the pull request's number. Under the repository's
// commit lock it reads the file with the config token, applies edit to
// its YAML with every other line and comment kept, and judges the tree
// with the change and extra's files the loader's way. extra maps a path
// under the configuration directory to its text, "" deleting the file. A
// change that leaves every file as it is refuses.
// One commit with message lands on a new branch, its pull request opens
// with message as its title, the gate approves that commit, and the human
// merges it.
func (c *Console) commitProjectFile(ctx context.Context, a actor, name, message string, edit func(doc *yaml.Node) error, extra map[string]string) (int64, error) {
	return c.commitProjectFileGuarded(ctx, a, name, message, "", edit, extra)
}

// commitProjectFileGuarded is commitProjectFile for a change a proposal
// captured: source is the blob sha of the project file the proposal read,
// and a file whose blob is another refuses with 409 before any edit is
// judged, so a change is never applied to a file the proposal never saw.
// "" guards nothing.
func (c *Console) commitProjectFileGuarded(ctx context.Context, a actor, name, message, source string, edit func(doc *yaml.Node) error, extra map[string]string) (int64, error) {
	l := docLock(c.cfg.InfraRepo.String())
	l.Lock()
	defer l.Unlock()
	path := policy.ProjectFile(name)
	raw, blob, present, err := c.infraFile(ctx, path)
	switch {
	case err != nil:
		return 0, err
	case !present:
		return 0, refuse(http.StatusNotFound, "There is no file "+path+" on infra's main.")
	case source != "" && blob != source:
		return 0, refuse(http.StatusConflict, fmt.Sprintf("%s changed since the change was proposed (its blob is now %s): read it again and propose the change anew", path, blob))
	}
	out, err := editProjectFile(raw, edit)
	if err != nil {
		return 0, refuse(http.StatusConflict, err.Error())
	}
	changes := map[string][]byte{path: out}
	files := []map[string]string{{"operation": "update", "path": c.cfg.ConfigDir + "/" + path, "content": base64.StdEncoding.EncodeToString(out), "sha": blob}}
	for _, p := range slices.Sorted(maps.Keys(extra)) {
		old, blob, present, err := c.infraFile(ctx, p)
		if err != nil {
			return 0, err
		}
		text := extra[p]
		change := map[string]string{"path": c.cfg.ConfigDir + "/" + p}
		switch {
		case text == "" && !present, text != "" && present && string(old) == text:
			continue
		case text == "":
			change["operation"], change["sha"], changes[p] = "delete", blob, nil
		case present:
			change["operation"], change["sha"], change["content"], changes[p] = "update", blob, base64.StdEncoding.EncodeToString([]byte(text)), []byte(text)
		default:
			change["operation"], change["content"], changes[p] = "create", base64.StdEncoding.EncodeToString([]byte(text)), []byte(text)
		}
		files = append(files, change)
	}
	if len(files) == 1 && bytes.Equal(out, raw) {
		return 0, refuse(http.StatusConflict, "Nothing changes: "+path+" already holds this.")
	}
	if c.cfg.CheckChange != nil {
		refused, err := c.cfg.CheckChange(ctx, changes)
		switch {
		case err != nil:
			log.Printf("console: check %s against infra's head: %v", path, err)
			return 0, refuse(http.StatusBadGateway, "The configuration at infra's head could not be read: "+errText(err)+
				". Try the switch again, or edit the project file on Forgejo.")
		case len(refused) > 0:
			return 0, refuse(http.StatusUnprocessableEntity, "The project file would not load: "+strings.Join(refused, "; "))
		}
	}
	infra := c.infraAPI()
	branch := fmt.Sprintf("config-%s-%d", name, time.Now().UnixNano())
	var committed struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := c.as(ctx, a.s, http.MethodPost, infra+"/contents", map[string]any{
		"branch": "main", "new_branch": branch, "message": a.attribution().Message(message), "files": files},
		http.StatusCreated, &committed); err != nil {
		return 0, &forgejoRefusal{what: "commit the project file", err: err}
	}
	var pull struct {
		Number int64 `json:"number"`
	}
	if err := c.as(ctx, a.s, http.MethodPost, infra+"/pulls", map[string]string{"head": branch, "base": "main", "title": message},
		http.StatusCreated, &pull); err != nil {
		return 0, &forgejoRefusal{what: "open the pull request", err: err}
	}
	made := committed.Commit.SHA
	if err := c.cfg.ApproveInfra(ctx, pull.Number, made, checkedBody(a.s.user)); err != nil {
		c.dropChange(context.WithoutCancel(ctx), a.s, pull.Number, branch)
		return 0, &forgejoRefusal{what: fmt.Sprintf("approve the pull request #%d", pull.Number), err: err}
	}
	if err := c.mergePull(ctx, a.s, c.cfg.InfraRepo, pull.Number, made); err != nil {
		return 0, &forgejoRefusal{what: fmt.Sprintf("merge the pull request #%d", pull.Number), err: err}
	}
	if c.cfg.PolicyReload != nil {
		if err := c.cfg.PolicyReload(ctx); err != nil {
			log.Printf("console: the policy after %s#%d: %v", c.cfg.InfraRepo, pull.Number, err)
		}
	}
	return pull.Number, nil
}

// dropChange closes infra's pull request number, which the gate did not
// approve, and deletes its branch as human s, so the next press starts anew.
func (c *Console) dropChange(ctx context.Context, s *session, number int64, branch string) {
	err := c.as(ctx, s, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", c.infraAPI(), number), map[string]string{"state": "closed"}, http.StatusCreated, nil)
	if err == nil {
		err = c.as(ctx, s, http.MethodDelete, c.infraAPI()+"/branches/"+url.PathEscape(branch), nil, http.StatusNoContent, nil)
	}
	if err != nil {
		log.Printf("console: %s#%d and its branch %s stay: %v", c.cfg.InfraRepo, number, branch, err)
	}
}

// checkedBody is the text of the gate's approval of human user's change.
func checkedBody(user string) string {
	return "The console checked this change of " + user + "."
}

// infraFile is path, under the configuration directory, on infra's main
// with its blob sha, read with the config token; present false when there
// is no such file.
func (c *Console) infraFile(ctx context.Context, path string) (content []byte, blob string, present bool, err error) {
	var file struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	if err := c.api(ctx, c.cfg.InfraToken, http.MethodGet, c.infraAPI()+"/contents/"+c.cfg.ConfigDir+"/"+path+"?ref=main", nil, http.StatusOK, &file); err != nil {
		if apiStatus(err) == http.StatusNotFound {
			return nil, "", false, nil
		}
		return nil, "", false, &forgejoRefusal{what: "read " + path, err: err}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(file.Content))
	if err != nil {
		return nil, "", false, refuse(http.StatusInternalServerError, "cannot decode "+path)
	}
	return raw, file.SHA, true, nil
}

// autonomyButton answers POST /projects/{name}/autonomy, the chat's level
// control (C14): the state and the queue cap into the project file, then
// 204.
func (c *Console) autonomyButton(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	level := r.PostFormValue("autonomy")
	cap := 0
	if s := r.PostFormValue("queue_cap"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			http.Error(w, "The queue cap must be a whole number above zero.", http.StatusBadRequest)
			return
		}
		cap = n
	}
	if err := c.doSetAutonomy(r.Context(), name, level, cap, button(r)); err != nil {
		c.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// intakeButton answers POST /projects/{name}/intake, the chat header's
// intake switch: closed stops exactly the roadmap pull — the Waker's
// queue_refill wake and the filings that carry a roadmap item — and open
// returns it; every other filing, the human's ask first, always files
// and starts. It answers 204.
func (c *Console) intakeButton(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	closed := r.PostFormValue("intake") == "closed"
	p, ok, err := c.projectOf(r.Context(), name)
	if err != nil || !ok {
		http.Error(w, "there is no project "+name, http.StatusNotFound)
		return
	}
	b := button(r)
	if err := c.cfg.Chat.SetChatIntake(r.Context(), p.Repository, closed, b.s.user, time.Now()); err != nil {
		log.Printf("console: the intake of %s: %v", name, err)
		http.Error(w, "cannot set the intake of "+name, http.StatusInternalServerError)
		return
	}
	from, to := "open", "closed"
	if !closed {
		from, to = "closed", "open"
	}
	c.event(metrics.Detached(r.Context()), kernel.Event{Repository: p.Repository, Kind: kernel.EventIntakeChanged,
		Actor: b.s.user, Via: b.via, Detail: map[string]any{"from": from, "to": to}})
	log.Printf("console: %s set the intake of %s %s: the roadmap pull %s", b.s.user, name, to, map[bool]string{true: "stops", false: "returns"}[closed])
	w.WriteHeader(http.StatusNoContent)
}

// editProjectFile is the project file raw with edit applied to its
// YAML, written back with two-space indents, so every line edit leaves
// alone keeps its comments, order and style.
func editProjectFile(raw []byte, edit func(doc *yaml.Node) error) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("the project file is no YAML: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the project file is no YAML map")
	}
	if err := edit(&doc); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(&doc); err != nil {
		return nil, err
	}
	if err := e.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// keyIndex is the index of key in mapping m's content, -1 for none.
func keyIndex(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// autonomyKeys are the autonomy and merge_rule values the project file
// holds for state: only full auto is autonomous with merge_rule auto.
func autonomyKeys(state string) (autonomy, mergeRule string) {
	if state == policy.AutonomyFullAuto {
		return policy.AutonomyAutonomous, policy.MergeAuto
	}
	return state, policy.MergeHuman
}

// autonomyEdit sets the project file to autonomy state with queue_cap:
// full auto is autonomous with merge_rule auto, every other level takes
// merge_rule human; a cap of 0 keeps
// the file's, another lands only away from the default, and an existing
// key set to the default comes off.
func autonomyEdit(state string, queueCap int) func(doc *yaml.Node) error {
	return func(doc *yaml.Node) error {
		m := doc.Content[0]
		scalar := func(v, tag string) *yaml.Node {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: v}
		}
		set := func(key, v string) {
			if i := keyIndex(m, key); i >= 0 {
				m.Content[i+1].SetString(v)
			} else {
				m.Content = append(m.Content, scalar(key, "!!str"), scalar(v, "!!str"))
			}
		}
		level, rule := autonomyKeys(state)
		set("autonomy", level)
		set("merge_rule", rule)
		switch i := keyIndex(m, "queue_cap"); {
		case queueCap == 0:
		case queueCap != policy.DefaultQueueCap && i >= 0:
			m.Content[i+1].Value, m.Content[i+1].Tag, m.Content[i+1].Style = strconv.Itoa(queueCap), "!!int", 0
		case queueCap != policy.DefaultQueueCap:
			m.Content = append(m.Content, scalar("queue_cap", "!!str"), scalar(strconv.Itoa(queueCap), "!!int"))
		case i >= 0:
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
		}
		return nil
	}
}

// docMax bounds one document's content.
const docMax = 512 << 10

// docShown bounds the current content a stale compare-and-swap returns.
const docShown = 20 << 10

// docRootOK is the write door's allow-list, factoryd's own DocRootOK: the door
// and the webhook's rows share it.
func docRootOK(path string) bool { return intake.DocRootOK(path) }

// roadmapItemRef matches a roadmap item's opening marker.
var roadmapItemRef = regexp.MustCompile(`^-\s+\*\*(\d+)\.`)

// roadmapFindings are the structure check's findings on a roadmap edit:
// item numbers unique, every item keeping its Sources and its
// Where-it-stands line.
func roadmapFindings(content string) []string {
	var out []string
	seen := map[int]bool{}
	number, sources, stands := -1, false, false
	check := func() {
		if number >= 0 {
			if !sources {
				out = append(out, fmt.Sprintf("item %d lost its Sources line", number))
			}
			if !stands {
				out = append(out, fmt.Sprintf("item %d lost its Where-it-stands line", number))
			}
		}
	}
	for l := range strings.Lines(content) {
		if m := roadmapItemRef.FindStringSubmatch(l); m != nil {
			check()
			n, _ := strconv.Atoi(m[1])
			if seen[n] {
				out = append(out, fmt.Sprintf("item %d appears twice", n))
			}
			seen[n] = true
			number = n
			sources = strings.Contains(l, "Sources:")
			stands = strings.Contains(l, "Where it stands:")
			continue
		}
		if number >= 0 {
			sources = sources || strings.Contains(l, "Sources:")
			stands = stands || strings.Contains(l, "Where it stands:")
		}
	}
	check()
	if len(seen) == 0 {
		out = append(out, "the roadmap holds no numbered items")
	}
	return out
}

// docFinds bounds the lines a find answers.
const docFinds = 12

// docRepoOf checks a document door's repository, token and path, and
// answers the repository: a read opens any file of the repository.
func (c *Console) docRepoOf(docRepo, path string) (kernel.Repo, error) {
	switch {
	case docRepo == "":
		return kernel.Repo{}, refuse(http.StatusConflict, "The project names no document repository, so there are no documents (`chat.doc_repo`).")
	case c.cfg.DocsToken == "":
		return kernel.Repo{}, refuse(http.StatusConflict, "No docs writer token is set, so the documents cannot be reached (`FORGEJO_DOCS_TOKEN`).")
	case !docPathOK(path):
		return kernel.Repo{}, refuse(http.StatusBadRequest, path+" is no file path: name a path from the repository's root, with no . or .. segments")
	}
	repo, err := kernel.SplitRepo(docRepo)
	if err != nil {
		return kernel.Repo{}, refuse(http.StatusConflict, "the document repository is no owner/name")
	}
	return repo, nil
}

// docWriteRepoOf is docRepoOf for the write doors, which keep to the
// document roots.
func (c *Console) docWriteRepoOf(docRepo, path string) (kernel.Repo, error) {
	if !docRootOK(path) {
		return kernel.Repo{}, refuse(http.StatusBadRequest, path+" is outside the document roots: docs/roadmap.md, docs/plans/, docs/board/ or docs/<name>.md")
	}
	return c.docRepoOf(docRepo, path)
}

// docAPI is repo's API path.
func docAPI(repo kernel.Repo) string {
	return "/api/v1/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name)
}

// docFile is path's content and blob sha on repo's master; present false
// when there is no such file.
func (c *Console) docFile(ctx context.Context, repo kernel.Repo, path string) (content, blob string, present bool, err error) {
	return c.docFileAt(ctx, repo, path, "master")
}

// docFileAt is path's content and blob sha at ref — master, or a commit
// the door merges a stale save over; present false when there is no such
// file at it.
func (c *Console) docFileAt(ctx context.Context, repo kernel.Repo, path, ref string) (content, blob string, present bool, err error) {
	var file struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	if err := c.api(ctx, c.cfg.DocsToken, http.MethodGet, docAPI(repo)+"/contents/"+path+"?ref="+url.QueryEscape(ref), nil, http.StatusOK, &file); err != nil {
		var api *apiError
		if errors.As(err, &api) && api.status == http.StatusNotFound {
			return "", "", false, nil
		}
		return "", "", false, &forgejoRefusal{what: "read the document", err: err,
			say: "The document could not be read: %s. Open the document again and save your change once more."}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(file.Content))
	if err != nil {
		return "", "", false, refuse(http.StatusInternalServerError, "cannot decode the document")
	}
	return string(raw), file.SHA, true, nil
}

// docTree is every path of repo's tree at HEAD, files and directories.
// The listing is paged by total_count, as Forgejo.WorkflowTreeEntries
// reads it, and pages after the first ask for the commit the first
// answered, so a commit between pages cannot drop or repeat a path.
func (c *Console) docTree(ctx context.Context, repo kernel.Repo) ([]string, error) {
	var paths []string
	ref := "HEAD"
	for page := 1; ; page++ {
		var res struct {
			SHA        string `json:"sha"`
			TotalCount int    `json:"total_count"`
			Tree       []struct {
				Path string `json:"path"`
			} `json:"tree"`
		}
		if err := c.api(ctx, c.cfg.DocsToken, http.MethodGet, fmt.Sprintf("%s/git/trees/%s?recursive=true&per_page=1000&page=%d", docAPI(repo), url.PathEscape(ref), page), nil, http.StatusOK, &res); err != nil {
			return nil, err
		}
		for _, e := range res.Tree {
			paths = append(paths, e.Path)
		}
		if page == 1 {
			ref = res.SHA
		}
		if len(paths) >= res.TotalCount {
			return paths, nil
		}
		if len(res.Tree) == 0 || ref == "" {
			return nil, fmt.Errorf("the tree %q ended at %d of %d entries", ref, len(paths), res.TotalCount)
		}
	}
}

// nearestDocs is up to three files of tree under the document roots,
// nearest to miss first: the longest shared directory prefix with the
// missing path, ties alphabetical.
func nearestDocs(tree []string, miss string) []string {
	dirs := func(p string) []string {
		p = path.Dir(p)
		if p == "." || p == "/" {
			return nil
		}
		return strings.Split(strings.Trim(p, "/"), "/")
	}
	missDirs := dirs(miss)
	shared := func(p string) int {
		n := 0
		for i, a := range dirs(p) {
			if i >= len(missDirs) || a != missDirs[i] {
				break
			}
			n++
		}
		return n
	}
	var docs []string
	for _, p := range tree {
		if docRootOK(p) {
			docs = append(docs, p)
		}
	}
	slices.SortFunc(docs, func(a, b string) int {
		if c := cmp.Compare(shared(b), shared(a)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return docs[:min(3, len(docs))]
}

// readDoc is read_doc: path at master with its base_sha256 and line count,
// its first docShown bytes, its lines from..to, or the lines holding find,
// by literal text or a regular expression.
func (c *Console) readDoc(ctx context.Context, docRepo, path, find string, from, to int, regex bool) (string, error) {
	repo, err := c.docRepoOf(docRepo, path)
	if err != nil {
		return "", err
	}
	content, _, present, err := c.docFile(ctx, repo, path)
	switch {
	case err != nil:
		return "", err
	case !present:
		return path + " does not exist on master: write_doc with content makes it.", nil
	}
	return readTextDocument(fmt.Sprintf("%s on %s@master", path, docRepo), []byte(content), from, to, find, regex)
}

// readTextDocument is the reading engine read_doc and the chat's
// attachment reader share: label's head with its bytes, its lines and
// base_sha256, then the first docShown bytes, the lines from..to, or the
// lines holding find, by literal text or a regular expression.
func readTextDocument(label string, data []byte, from, to int, find string, regex bool) (string, error) {
	content := string(data)
	lines := strings.Split(content, "\n")
	if strings.HasSuffix(content, "\n") {
		lines = lines[:len(lines)-1]
	}
	if content == "" {
		lines = nil
	}
	head := fmt.Sprintf("%s: %d bytes, %d lines, base_sha256 %s.", label, len(content), len(lines), factoryd.ContentHash(content))
	if find != "" && (from > 0 || to > 0) {
		return head + " find and a line range do not combine: find searches every line, from and to read one.", nil
	}
	if from != 0 || to != 0 {
		if from < 0 || to < 0 || from > len(lines) || (from > 0 && to > 0 && from > to) {
			return head + fmt.Sprintf(" from %d and to %d name no line range of its %d lines: name from at or before to, inside lines 1 to %d.", from, to, len(lines), len(lines)), nil
		}
		var b strings.Builder
		size := 0
		for i := max(from, 1); i <= min(cmp.Or(to, len(lines)), len(lines)); i++ {
			if l := lines[i-1]; size+len(l) > docShown {
				fmt.Fprint(&b, "… a narrower range fits: raise from or lower to.\n")
				break
			} else {
				size += len(l)
				fmt.Fprintf(&b, "line %d: %s\n", i, l)
			}
		}
		return head + "\n\n" + b.String(), nil
	}
	if find == "" {
		if len(content) > docShown {
			return head + " Its first 20 KiB; read lines with from and to, find the ones holding a word, a pattern with regex.\n\n" + textutil.Truncate(content, docShown), nil
		}
		return head + "\n\n" + content, nil
	}
	var match func(string) bool
	if regex {
		expr, err := regexp.Compile(find)
		if err != nil {
			return head + fmt.Sprintf(" find %q is no regular expression: %v.", find, err), nil
		}
		match = expr.MatchString
	} else {
		needle := strings.ToLower(find)
		match = func(l string) bool { return strings.Contains(strings.ToLower(l), needle) }
	}
	var b strings.Builder
	n, size := 0, 0
	for i, l := range lines {
		if !match(l) {
			continue
		}
		if n == docFinds || size+len(l) > docShown {
			fmt.Fprintf(&b, "… more lines hold it: narrow find.\n")
			break
		}
		n, size = n+1, size+len(l)
		fmt.Fprintf(&b, "line %d: %s\n", i+1, l)
	}
	if n == 0 {
		if regex {
			return head + fmt.Sprintf(" No line matches the pattern %q: widen it, or read a line range with from and to.", find), nil
		}
		return head + fmt.Sprintf(" No line holds %q. find matches literal text, case-insensitively: try a word of the document, a pattern with regex, or a line range with from and to.", find), nil
	}
	return head + "\n\n" + b.String(), nil
}

// docWritten is the write door's one event per commit it lands, whatever
// wrote through it: the chat's write_doc or the human's save in the
// console (roadmap 277, the 2026-10-15 plan, item 4). project is the
// repository of the project the write belongs to.
func (c *Console) docWritten(ctx context.Context, a actor, project, path, hash, commit string) {
	c.event(metrics.Detached(ctx), kernel.Event{Repository: project, Kind: kernel.EventDocWritten,
		Actor: a.approver(), Via: a.via, Detail: map[string]any{"path": path, "hash": hash, "commit": commit}})
}

// docEdit is write_doc's change: Old replaced by New in an existing file,
// or Content for a new one, against the file read with hash Base.
type docEdit struct{ Old, New, Content, Base string }

// doWriteDoc commits edit to path under docs/ of the project's document
// repository, straight to master, as the docs writer (the 2026-10-13
// plan's one door, roadmap 239's additions): the allow-list, the size cap,
// the roadmap's structure check, the repository's one commit at a time,
// and the passage as the edit's anchor: it must be in the file once. A
// stale base_sha256 is named in the answer while the passage is there
// once, and refused with the file's current text when it is not.
// project is the repository of the project the write belongs to, which
// the door's one doc_written event names.
func (c *Console) doWriteDoc(ctx context.Context, a actor, docRepo, project, path string, edit docEdit) (string, error) {
	repo, err := c.docWriteRepoOf(docRepo, path)
	if err != nil {
		return "", err
	}
	l := docLock(docRepo)
	l.Lock()
	defer l.Unlock()
	current, blob, present, err := c.docFile(ctx, repo, path)
	if err != nil {
		return "", err
	}
	next, changed, err := docEditNext(path, current, present, edit)
	if err != nil {
		return "", err
	}
	change := map[string]string{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString([]byte(next))}
	if present {
		change["operation"], change["sha"] = "update", blob
	}
	var committed struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := c.api(ctx, c.cfg.DocsToken, http.MethodPost, docAPI(repo)+"/contents", map[string]any{
		"branch": "master", "message": a.attribution().Message("docs: " + path), "files": []map[string]string{change}},
		http.StatusCreated, &committed); err != nil {
		return "", &forgejoRefusal{what: "commit the document", err: err}
	}
	c.docWritten(ctx, a, project, path, factoryd.ContentHash(next), committed.Commit.SHA)
	log.Printf("console: %s wrote %s on %s via %s", a.who(), path, docRepo, a.via)
	note := ""
	if changed {
		note = " The file had changed since it was read, and the passage old was still there once."
	}
	return fmt.Sprintf("Committed %s to %s@master: %s, now base_sha256 %s.%s", cmp.Or(committed.Commit.SHA, "the change"), docRepo, path,
		factoryd.ContentHash(next), note), nil
}

// docWriteCheck is the check of a write of edit to path under docs/ of
// docRepo: a path the docs writer may write, and the edit on the file as
// it is now (docEditNext). The write applies it again on the file as it is
// then, under the repository's lock.
func (c *Console) docWriteCheck(ctx context.Context, docRepo, path string, edit docEdit) error {
	repo, err := c.docWriteRepoOf(docRepo, path)
	if err != nil {
		return err
	}
	current, _, present, err := c.docFile(ctx, repo, path)
	if err != nil {
		return err
	}
	_, _, err = docEditNext(path, current, present, edit)
	return err
}

// docEditNext is document path, current when present, with edit applied:
// its passage old replaced by new, or a new file's content, not empty,
// within docMax, and a roadmap that keeps its structure. changed says the
// file moved since the edit's base and the passage is still there once.
func docEditNext(path, current string, present bool, edit docEdit) (string, bool, error) {
	switch {
	case edit.Content != "" && edit.Old != "":
		return "", false, refuse(http.StatusBadRequest, "content writes a new file and old and new edit an existing one: send one of the two")
	case edit.Content == "" && edit.Old == "":
		return "", false, refuseAgent(http.StatusBadRequest, "For an edit, pass the passage as `old` and its replacement as `new`. For a new file, pass `content`.")
	}
	next := edit.Content
	hash := factoryd.ContentHash(current)
	changed := present && edit.Base != "" && edit.Base != hash
	switch {
	case present && edit.Content != "":
		return "", false, refuse(http.StatusConflict, fmt.Sprintf("%s exists: edit a passage of it with old and new, base_sha256 %s", path, hash))
	case changed && strings.Count(current, edit.Old) != 1:
		return "", false, refuse(http.StatusConflict, docCurrent(path, current, "it changed since it was read and the passage old is no longer there once"))
	case present && strings.Count(current, edit.Old) == 0:
		return "", false, refuseAgent(http.StatusUnprocessableEntity, "the passage `old` is not in "+path+": read it with `read_doc` and `find`, and copy the passage exactly")
	case present && strings.Count(current, edit.Old) > 1:
		return "", false, refuse(http.StatusUnprocessableEntity, fmt.Sprintf("the passage old is in %s %d times: widen it until it is there once", path, strings.Count(current, edit.Old)))
	case present:
		next = strings.Replace(current, edit.Old, edit.New, 1)
	case edit.Old != "":
		return "", false, refuse(http.StatusNotFound, path+" does not exist on master: pass content to make a new file")
	case edit.Base != "":
		return "", false, refuse(http.StatusConflict, path+" does not exist on master: write it without base_sha256")
	}
	switch {
	case strings.TrimSpace(next) == "":
		return "", false, refuse(http.StatusBadRequest, "The document would be empty, and a chat deletes no document.")
	case len(next) > docMax:
		return "", false, refuse(http.StatusBadRequest, fmt.Sprintf("the document would be %d bytes, over the cap of %d", len(next), docMax))
	}
	if path == "docs/roadmap.md" {
		if f := roadmapFindings(next); len(f) > 0 {
			return "", false, refuse(http.StatusUnprocessableEntity, "The roadmap edit breaks the file's structure: "+strings.Join(f, "; ")+".")
		}
	}
	return next, changed, nil
}

// docCurrent is the refusal a stale compare-and-swap answers when the
// edit's passage is gone: the state, the file's current hash and content,
// which the writer re-applies its edit on top of.
func docCurrent(path, current, why string) string {
	return fmt.Sprintf("%s: %s. Its base_sha256 is now %s. Its current content:\n\n%s", path, why,
		factoryd.ContentHash(current), textutil.Truncate(current, docShown))
}

// capNote is the queue cap's note in a level change's answer.
func capNote(cap int) string {
	if cap > 0 && cap != policy.DefaultQueueCap {
		return fmt.Sprintf(" with a queue cap of %d", cap)
	}
	return ""
}
