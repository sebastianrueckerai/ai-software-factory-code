package forgetest

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Issue is an issue or, with Pull set, a pull request.
type Issue struct {
	Number      int64
	Title, Body string
	State       string // open or closed
	User        string
	Labels      []string
	Comments    []Comment
	Events      []Event
	Assets      []Asset
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ClosedAt    time.Time
	Pull        *Pull
	// DependsOn are the issues this one waits for, as Forgejo's blocking
	// dependencies.
	DependsOn []IssueRef
}

// IssueRef names an issue by its repository and number.
type IssueRef struct {
	Repo   string
	Number int64
}

// Comment is an issue comment.
type Comment struct {
	ID        int64
	Body      string
	User      string
	CreatedAt time.Time
	Assets    []Asset
}

// Event is one entry of an issue's timeline: close, reopen, label or
// comment. A label event's Body is "1" for an added label, "" for a
// removed one.
type Event struct {
	Type      string
	User      string
	Label     string
	Body      string
	CreatedAt time.Time
}

// Asset is a file attached to an issue or comment.
type Asset struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	UUID string `json:"uuid"`
}

// AddIssue files an issue on full as user.
func (f *Forgejo) AddIssue(full, user, title, body string, labels ...string) *Issue {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addIssueLocked(f.repos[full], user, title, body, labels)
}

func (f *Forgejo) addIssueLocked(r *Repo, user, title, body string, labels []string) *Issue {
	now := f.now()
	is := &Issue{Number: int64(len(r.Issues) + 1), Title: title, Body: body, State: "open", User: user,
		Labels: slices.Clone(labels), CreatedAt: now, UpdatedAt: now}
	for _, l := range labels {
		f.ensureLabel(r, l)
	}
	r.Issues = append(r.Issues, is)
	return is
}

// Issue is issue or pull request number of full.
func (f *Forgejo) Issue(full string, number int64) *Issue {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issue(f.repos[full], number)
}

func (f *Forgejo) issue(r *Repo, number int64) *Issue {
	if r == nil || number < 1 || number > int64(len(r.Issues)) {
		return nil
	}
	return r.Issues[number-1]
}

// Close closes issue or pull request number of full as user.
func (f *Forgejo) Close(full string, number int64, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setState(f.issue(f.repos[full], number), "closed", user)
}

// Label adds or removes label on issue number of full as user, with the
// timeline event Forgejo records.
func (f *Forgejo) Label(full string, number int64, user, label string, add bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.repos[full]
	is := f.issue(r, number)
	f.ensureLabel(r, label)
	if add {
		is.Labels = append(is.Labels, label)
	} else {
		is.Labels = slices.DeleteFunc(is.Labels, func(l string) bool { return l == label })
	}
	is.Events = append(is.Events, Event{Type: "label", User: user, Label: label, Body: map[bool]string{true: "1"}[add], CreatedAt: f.now()})
}

func (f *Forgejo) setState(is *Issue, state, user string) {
	if is.State == state {
		return
	}
	is.State, is.UpdatedAt = state, f.now()
	if state == "closed" {
		is.ClosedAt = is.UpdatedAt
		is.Events = append(is.Events, Event{Type: "close", User: user, CreatedAt: is.UpdatedAt})
	} else {
		is.Events = append(is.Events, Event{Type: "reopen", User: user, CreatedAt: is.UpdatedAt})
	}
}

func (f *Forgejo) ensureLabel(r *Repo, name string) Label {
	for _, l := range r.Labels {
		if l.Name == name {
			return l
		}
	}
	l := Label{ID: f.id(), Name: name, Color: "#ededed"}
	r.Labels = append(r.Labels, l)
	return l
}

func (f *Forgejo) issueJSON(r *Repo, is *Issue) map[string]any {
	labels := []map[string]any{}
	for _, name := range is.Labels {
		l := f.ensureLabel(r, name)
		labels = append(labels, map[string]any{"id": l.ID, "name": l.Name, "color": l.Color})
	}
	out := map[string]any{"id": is.Number, "number": is.Number, "title": is.Title, "body": is.Body, "state": is.State,
		"user": userJSON(is.User), "labels": labels, "assets": nonNilAssets(is.Assets), "created_at": is.CreatedAt, "updated_at": is.UpdatedAt,
		"html_url": f.URL + "/" + r.Full() + "/issues/" + itoa(is.Number), "repository": map[string]string{"full_name": r.Full()}}
	if !is.ClosedAt.IsZero() {
		out["closed_at"] = is.ClosedAt
	}
	if is.Pull != nil {
		out["pull_request"] = map[string]any{"merged": is.Pull.Merged}
		out["html_url"] = f.URL + "/" + r.Full() + "/pulls/" + itoa(is.Number)
	}
	return out
}

func nonNilAssets(a []Asset) []Asset {
	if a == nil {
		return []Asset{}
	}
	return a
}

func (f *Forgejo) issueOf(w http.ResponseWriter, r *http.Request, need string) (*Repo, *Issue) {
	repo := f.repo(w, r, need)
	if repo == nil {
		return nil, nil
	}
	is := f.issue(repo, pathInt(r, "n"))
	if is == nil {
		apiError(w, http.StatusNotFound, "issue does not exist")
		return nil, nil
	}
	return repo, is
}

func (f *Forgejo) routeIssues() {
	m := f.routes
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		q := r.URL.Query()
		var out []map[string]any
		for i := len(repo.Issues) - 1; i >= 0; i-- {
			is := repo.Issues[i]
			switch {
			case q.Get("type") == "issues" && is.Pull != nil, q.Get("type") == "pulls" && is.Pull == nil:
			case q.Get("state") != "all" && is.State != cmpOr(q.Get("state"), "open"):
			case q.Get("created_by") != "" && is.User != q.Get("created_by"):
			case q.Get("q") != "" && !strings.Contains(strings.ToLower(is.Title+" "+is.Body), strings.ToLower(q.Get("q"))):
			default:
				out = append(out, f.issueJSON(repo, is))
			}
		}
		page(f, w, r, out)
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		var opt struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if decode(r, &opt) != nil || strings.TrimSpace(opt.Title) == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Title]: Required")
			return
		}
		writeJSON(w, http.StatusCreated, f.issueJSON(repo, f.addIssueLocked(repo, f.caller(r), opt.Title, opt.Body, nil)))
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{n}", func(w http.ResponseWriter, r *http.Request) {
		if repo, is := f.issueOf(w, r, "read"); is != nil {
			writeJSON(w, http.StatusOK, f.issueJSON(repo, is))
		}
	})
	// An edit answers 201, of a closed issue too, as Forgejo 17 does.
	m.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/issues/{n}", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.issueOf(w, r, "write")
		if is == nil {
			return
		}
		var opt struct {
			Title *string `json:"title"`
			Body  *string `json:"body"`
			State *string `json:"state"`
		}
		if decode(r, &opt) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		if opt.Title != nil {
			is.Title = *opt.Title
		}
		if opt.Body != nil {
			is.Body = *opt.Body
		}
		if opt.State != nil {
			f.setState(is, *opt.State, f.caller(r))
		}
		writeJSON(w, http.StatusCreated, f.issueJSON(repo, is))
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		if _, is := f.issueOf(w, r, "read"); is != nil {
			out := []map[string]any{}
			for _, c := range is.Comments {
				out = append(out, commentJSON(c))
			}
			writeJSON(w, http.StatusOK, out)
		}
	})
	// An empty body is refused with 422 "[Body]: Required"; a blank one
	// is taken, as Forgejo 17 does.
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		_, is := f.issueOf(w, r, "read")
		if is == nil {
			return
		}
		var opt struct {
			Body string `json:"body"`
		}
		if decode(r, &opt) != nil || opt.Body == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Body]: Required")
			return
		}
		c := Comment{ID: f.id(), Body: opt.Body, User: f.caller(r), CreatedAt: f.now()}
		is.Comments = append(is.Comments, c)
		is.Events = append(is.Events, Event{Type: "comment", User: c.User, Body: c.Body, CreatedAt: c.CreatedAt})
		writeJSON(w, http.StatusCreated, commentJSON(c))
	})
	m.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/issues/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		var opt struct {
			Body string `json:"body"`
		}
		_ = decode(r, &opt) // an absent body empties the comment
		for _, is := range repo.Issues {
			for i := range is.Comments {
				if is.Comments[i].ID == pathInt(r, "id") {
					is.Comments[i].Body = opt.Body
					writeJSON(w, http.StatusOK, commentJSON(is.Comments[i]))
					return
				}
			}
		}
		apiError(w, http.StatusNotFound, "comment does not exist")
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{n}/labels", func(w http.ResponseWriter, r *http.Request) {
		if repo, is := f.issueOf(w, r, "read"); is != nil {
			writeJSON(w, http.StatusOK, f.issueJSON(repo, is)["labels"])
		}
	})
	m.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/issues/{n}/labels", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.issueOf(w, r, "write")
		if is == nil {
			return
		}
		var opt struct {
			Labels []any `json:"labels"`
		}
		if decode(r, &opt) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		var names []string
		for _, l := range opt.Labels {
			switch v := l.(type) {
			case string:
				names = append(names, v)
			case float64:
				for _, have := range repo.Labels {
					if float64(have.ID) == v {
						names = append(names, have.Name)
					}
				}
			}
		}
		for _, n := range names {
			if !slices.ContainsFunc(repo.Labels, func(l Label) bool { return l.Name == n }) {
				apiError(w, http.StatusUnprocessableEntity, "label does not exist ["+n+"]")
				return
			}
		}
		for _, old := range is.Labels {
			if !slices.Contains(names, old) {
				is.Events = append(is.Events, Event{Type: "label", User: f.caller(r), Label: old, CreatedAt: f.now()})
			}
		}
		for _, n := range names {
			if !slices.Contains(is.Labels, n) {
				is.Events = append(is.Events, Event{Type: "label", User: f.caller(r), Label: n, Body: "1", CreatedAt: f.now()})
			}
		}
		is.Labels = names
		writeJSON(w, http.StatusOK, f.issueJSON(repo, is)["labels"])
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{n}/timeline", func(w http.ResponseWriter, r *http.Request) {
		_, is := f.issueOf(w, r, "read")
		if is == nil {
			return
		}
		var out []map[string]any
		for _, e := range is.Events {
			ev := map[string]any{"type": e.Type, "user": userJSON(e.User), "body": e.Body, "created_at": e.CreatedAt, "label": nil}
			if e.Label != "" {
				ev["label"] = map[string]string{"name": e.Label}
			}
			out = append(out, ev)
		}
		page(f, w, r, out)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/issues/{n}/dependencies", func(w http.ResponseWriter, r *http.Request) {
		_, is := f.issueOf(w, r, "read")
		if is == nil {
			return
		}
		out := []map[string]any{}
		for _, d := range is.DependsOn {
			owner, name, _ := strings.Cut(d.Repo, "/")
			state := "open"
			if repo := f.repos[d.Repo]; repo != nil {
				if dep := f.issue(repo, d.Number); dep != nil {
					state = dep.State
				}
			}
			out = append(out, map[string]any{"number": d.Number, "state": state, "repository": map[string]string{"owner": owner, "name": name, "full_name": d.Repo}})
		}
		page(f, w, r, out)
	})
	// A dependency is added with 201 and removed with 200, as Forgejo
	// answers; a dependency already held is a 409.
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/issues/{n}/dependencies", func(w http.ResponseWriter, r *http.Request) {
		_, is := f.issueOf(w, r, "write")
		ref, ok := f.dependencyRef(w, r, is)
		if !ok {
			return
		}
		if slices.Contains(is.DependsOn, ref) {
			apiError(w, http.StatusConflict, "the dependency already exists")
			return
		}
		is.DependsOn = append(is.DependsOn, ref)
		writeJSON(w, http.StatusCreated, f.issueJSON(f.repos[ref.Repo], f.issue(f.repos[ref.Repo], ref.Number)))
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/issues/{n}/dependencies", func(w http.ResponseWriter, r *http.Request) {
		_, is := f.issueOf(w, r, "write")
		ref, ok := f.dependencyRef(w, r, is)
		if !ok {
			return
		}
		is.DependsOn = slices.DeleteFunc(is.DependsOn, func(d IssueRef) bool { return d == ref })
		writeJSON(w, http.StatusOK, f.issueJSON(f.repos[ref.Repo], f.issue(f.repos[ref.Repo], ref.Number)))
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/labels", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "read"); repo != nil {
			page(f, w, r, repo.Labels)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/labels", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		var l Label
		if decode(r, &l) != nil || l.Name == "" || !strings.HasPrefix(l.Color, "#") && len(l.Color) != 6 {
			apiError(w, http.StatusUnprocessableEntity, "[Name]: Required")
			return
		}
		if slices.ContainsFunc(repo.Labels, func(have Label) bool { return have.Name == l.Name }) {
			apiError(w, http.StatusConflict, "label already exists")
			return
		}
		l.ID = f.id()
		repo.Labels = append(repo.Labels, l)
		writeJSON(w, http.StatusCreated, l)
	})
}

func commentJSON(c Comment) map[string]any {
	return map[string]any{"id": c.ID, "body": c.Body, "user": userJSON(c.User), "created_at": c.CreatedAt, "assets": nonNilAssets(c.Assets)}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// dependencyRef reads the issue a dependency request names, with an answer
// of its own when is is nil or the issue does not exist.
func (f *Forgejo) dependencyRef(w http.ResponseWriter, r *http.Request, is *Issue) (IssueRef, bool) {
	if is == nil {
		return IssueRef{}, false
	}
	var opt struct {
		Owner string `json:"owner"`
		Repo  string `json:"repo"`
		Index int64  `json:"index"`
	}
	if decode(r, &opt) != nil {
		apiError(w, http.StatusUnprocessableEntity, "bad dependency")
		return IssueRef{}, false
	}
	repo := f.repos[opt.Owner+"/"+opt.Repo]
	if repo == nil || f.issue(repo, opt.Index) == nil {
		apiError(w, http.StatusNotFound, "issue does not exist")
		return IssueRef{}, false
	}
	return IssueRef{Repo: repo.Full(), Number: opt.Index}, true
}
