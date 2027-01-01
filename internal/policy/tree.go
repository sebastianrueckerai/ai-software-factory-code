package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/inroot"
	"gopkg.in/yaml.v3"
)

// Tree is the factory's configuration: the directory factory/
// of the infra repository at one commit of main. policy_versions stores it
// as one JSON document per commit.
type Tree struct {
	// Document is policy.yaml.
	Document Document `json:"policy"`
	// Projects are projects/<name>.yaml by name.
	Projects map[string]ProjectConfig `json:"projects"`
	// Processes are processes/<name>.yaml by name.
	Processes map[string]Process `json:"processes"`
	// Templates are templates/<name>/ by name: each file's text by its
	// slash path inside the template's directory.
	Templates map[string]map[string]string `json:"templates,omitempty"`
	// Commands is commands.yaml, the chat's commands.
	Commands Commands `json:"commands,omitempty"`
	// Briefs are routines/<name>.md by their slash path: the bodies of
	// the cards routines file.
	Briefs map[string]string `json:"briefs,omitempty"`
}

// The tree's files, relative to its directory.
const (
	FilePolicy   = "policy.yaml"
	DirProjects  = "projects"
	DirProcesses = "processes"
	// DirRoutines holds the routines' briefs, routines/<name>.md.
	DirRoutines = "routines"
	// DirSchema holds the generated JSON Schemas; the loader reads none.
	DirSchema = "schema"
)

// ProcessFile is the file of process name.
func ProcessFile(name string) string { return DirProcesses + "/" + name + ".yaml" }

// ProjectFile is the file of project name.
func ProjectFile(name string) string { return DirProjects + "/" + name + ".yaml" }

// Validate checks every file of a tree, as ParseTree does after decoding;
// for a tree read back from Postgres.
func (t Tree) Validate() error {
	errs := []error{InFile(FilePolicy, errors.Join(t.Document.Validate(), checkSessions(t.Document), checkOutputLimits(t.Document))), InFile(FileCommands, t.Commands.Validate())}
	for _, name := range slices.Sorted(maps.Keys(t.Processes)) {
		errs = append(errs, InFile(ProcessFile(name), t.Processes[name].Validate()))
	}
	for _, name := range slices.Sorted(maps.Keys(t.Templates)) {
		errs = append(errs, checkTemplate(name, t.Templates[name]))
	}
	for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
		p := t.Projects[name]
		errs = append(errs, InFile(ProjectFile(name), errors.Join(p.Validate(name), t.Document.checkBounds(name, p))))
	}
	return errors.Join(append(errs, checkProjects(t.Projects), t.checkLinks())...)
}

// ParseTree decodes and validates a tree's files, keyed by their slash
// path relative to the tree's directory: policy.yaml,
// processes/<name>.yaml and projects/<name>.yaml, each a single YAML
// document whose first line references its schema, without unknown keys,
// with every required key, valid by its schema and by the Go rules, and
// what each file names in another valid; and templates/<name>/, text
// files that render with sample data. Files under schema/ are skipped;
// any other file is an error. Every file's errors are reported, one line
// each, "<file>: <block>: <reason>".
func ParseTree(files map[string][]byte) (Tree, error) {
	t := Tree{Projects: map[string]ProjectConfig{}, Processes: map[string]Process{}, Templates: map[string]map[string]string{}, Briefs: map[string]string{}}
	var errs []error
	if _, ok := files[FilePolicy]; !ok {
		errs = append(errs, fmt.Errorf("%s is missing", FilePolicy))
	}
	policyOK, broken := false, false
	for _, name := range slices.Sorted(maps.Keys(files)) {
		b := files[name]
		var err error
		stem := strings.TrimSuffix(path.Base(name), ".yaml")
		switch {
		case strings.HasPrefix(name, DirSchema+"/"):
			continue
		case name == FilePolicy:
			t.Document, err = parseFile(b, FilePolicy, kindPolicy, func(d Document) error { return errors.Join(d.Validate(), checkSessions(d), checkOutputLimits(d)) })
			policyOK = err == nil
		case name == FileCommands:
			t.Commands, err = parseFile(b, FileCommands, kindCommands, Commands.Validate)
		case path.Dir(name) == DirProcesses && path.Ext(name) == ".yaml":
			if !projectFileName.MatchString(stem) {
				err = errors.New("the file name: lowercase letters, digits and dashes, at most 37")
				break
			}
			if err = removedLanes(b); err == nil {
				t.Processes[stem], err = parseFile(b, name, kindProcess, Process.Validate)
			}
		case path.Dir(name) == DirProjects && path.Ext(name) == ".yaml":
			t.Projects[stem], err = parseFile(b, name, kindProject, func(p ProjectConfig) error { return p.Validate(stem) })
		case strings.HasPrefix(name, DirTemplates+"/") && strings.Count(name, "/") >= 2:
			dir, file, _ := strings.Cut(strings.TrimPrefix(name, DirTemplates+"/"), "/")
			switch {
			case !projectFileName.MatchString(dir):
				err = errors.New("the template's directory name: lowercase letters, digits and dashes, at most 37")
			case !utf8.Valid(b):
				err = errors.New("not UTF-8 text: a template holds text files")
			default:
				if t.Templates[dir] == nil {
					t.Templates[dir] = map[string]string{}
				}
				t.Templates[dir][file] = string(b)
			}
		case path.Dir(name) == DirRoutines && path.Ext(name) == ".md":
			if !utf8.Valid(b) {
				err = errors.New("not UTF-8 text: a brief is a card's body")
				break
			}
			t.Briefs[name] = string(b)
		default:
			err = fmt.Errorf("unknown file %q: the tree holds %s, %s, %s/<name>.yaml, %s/<name>.yaml, templates/<name>/, %s/<name>.md and %s/", name, FilePolicy, FileCommands, DirProcesses, DirProjects, DirRoutines, DirSchema)
		}
		if err != nil {
			broken = true
			errs = append(errs, InFile(name, err))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(t.Templates)) {
		if err := checkTemplate(name, t.Templates[name]); err != nil {
			broken = true
			errs = append(errs, err)
		}
	}
	if policyOK {
		for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
			errs = append(errs, InFile(ProjectFile(name), t.Document.checkBounds(name, t.Projects[name])))
		}
	}
	errs = append(errs, checkProjects(t.Projects))
	// what one file names in another is judged only between valid files:
	// a broken file's refusal says it all
	if !broken {
		errs = append(errs, t.checkLinks(), t.checkUnreadBriefs())
	}
	if err := errors.Join(errs...); err != nil {
		return Tree{}, err
	}
	return t, nil
}

// InFile prefixes every line of err with file.
func InFile(file string, err error) error {
	if err == nil {
		return nil
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		var errs []error
		for _, e := range j.Unwrap() {
			errs = append(errs, InFile(file, e))
		}
		return errors.Join(errs...)
	}
	return fmt.Errorf("%s: %w", file, err)
}

// checkSessions requires every class's session, which Document.Validate
// leaves out for the gateway (stage11-design.md 1.3), and holds a
// session_model to a plan or report class that may call it: a code
// session's model is the ladder's.
func checkSessions(d Document) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(d.Classes)) {
		c := d.Classes[name]
		switch s := c.Session; {
		case s == "":
			errs = append(errs, fmt.Errorf("classes.%s: session is required, one of %v", name, Sessions))
		case !slices.Contains(Sessions, s):
			errs = append(errs, fmt.Errorf("classes.%s: session %q, want one of %v", name, s, Sessions))
		}
		switch m := c.SessionModel; {
		case m == "":
		case c.Session == SessionCode:
			errs = append(errs, fmt.Errorf("classes.%s: session_model %q: a code session runs on factoryd's ladder, only a plan or report class names its model", name, m))
		case !slices.Contains(c.Models, m):
			errs = append(errs, fmt.Errorf("classes.%s: session_model %q is not one of its models %v", name, m, c.Models))
		}
	}
	return errors.Join(errs...)
}

// checkOutputLimits requires prices.max_output_tokens for every alias a
// class or the chat calls, and for Big beside Premium (its fallback),
// which Document.Validate leaves out for the gateway: a version stored
// before the key stays readable, and the gateway refuses its calls
// (Document.Limited).
func checkOutputLimits(d Document) error {
	aliases := []string{Small}
	for _, m := range d.ChatOf(ProjectConfig{}).Models() {
		if slices.Contains(ChatModels, m) {
			aliases = append(aliases, m)
		}
	}
	for _, c := range d.Classes {
		aliases = append(aliases, c.ReviewModel, c.SupervisorModel, c.AuditModel, c.CheckinModel, c.VisionModel, c.SessionModel)
		aliases = append(aliases, c.Models...)
	}
	var errs []error
	for _, a := range withFallback(aliases) {
		if _, ok := d.Prices.MaxOutputTokens[a]; a != "" && !ok {
			errs = append(errs, fmt.Errorf("prices.max_output_tokens: %s has no output limit; every alias a class or the chat calls needs one", a))
		}
	}
	return errors.Join(errs...)
}

// checkLinks judges what the files name in each other: a track's class
// of the right session, naming the models the stages call; a project's
// process; the audit a project switches on. It also judges a routine's
// brief, and that a project's routine is named apart from policy.yaml's
// routines that run for it.
func (t Tree) checkLinks() error {
	var errs []error
	if o := t.Document.Risk.Objects; o != nil && !slices.ContainsFunc(slices.Collect(maps.Values(t.Projects)), func(p ProjectConfig) bool { return p.Repository == o.Repository }) {
		errs = append(errs, fmt.Errorf("%s: risk.objects.repository %s is the repository of no file in %s/", FilePolicy, o.Repository, DirProjects))
	}
	classes := slices.Sorted(maps.Keys(t.Document.Classes))
	for _, pname := range slices.Sorted(maps.Keys(t.Processes)) {
		p := t.Processes[pname]
		bad := func(block, format string, a ...any) {
			errs = append(errs, fmt.Errorf("%s: %s: "+format, append([]any{ProcessFile(pname), block}, a...)...))
		}
		review, reviewOK := p.Stage(StageReview)
		_, audit := p.Stage(StageAudit)
		tracks := []struct {
			name, want string
			track      *Track
		}{{TrackDirect, SessionCode, &p.Tracks.Direct}, {TrackPlan, SessionPlan, p.Tracks.Plan}}
		for _, tr := range tracks {
			if tr.track == nil || tr.track.Class == "" {
				continue
			}
			block, class := "tracks."+tr.name, tr.track.Class
			c, ok := t.Document.Classes[class]
			switch {
			case !ok:
				bad(block, "class %q is not a class of policy.yaml (classes: %s)", class, strings.Join(classes, ", "))
				continue
			case c.Session == "":
				// checkSessions refuses it once, in policy.yaml
				continue
			case c.Session != tr.want:
				bad(block, "class %s has session %s; track %s needs a class with session %s", class, c.Session, tr.name, tr.want)
				continue
			}
			if c.SupervisorModel == "" {
				bad(block, "class %s names no supervisor_model, which the session supervisor calls", class)
			}
			if tr.name != TrackDirect {
				continue
			}
			if reviewOK && review.Enabled && c.ReviewModel == "" {
				bad(block, "class %s names no review_model, which the review stage calls", class)
			}
			for _, proj := range slices.Sorted(maps.Keys(t.Projects)) {
				if pc := t.Projects[proj]; audit && pc.Process == pname && pc.Audit && c.AuditModel == "" {
					bad(block, "class %s names no audit_model, which the audit stage calls for project %s (audit: true)", class, proj)
				}
			}
		}
	}
	processes := slices.Sorted(maps.Keys(t.Processes))
	for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
		pc := t.Projects[name]
		file := ProjectFile(name)
		p, ok := t.Processes[pc.Process]
		switch {
		case pc.Agents == AgentsNone && pc.Process != "":
			errs = append(errs, fmt.Errorf("%s: agents none: process is not allowed, no card starts there", file))
		case pc.Agents == AgentsCoder && pc.Process == "":
			errs = append(errs, fmt.Errorf("%s: agents coder needs process, the name of a file under %s/", file, DirProcesses))
		case pc.Process != "" && !ok:
			errs = append(errs, fmt.Errorf("%s: process %q: no file %s (processes: %s)", file, pc.Process, ProcessFile(pc.Process), strings.Join(processes, ", ")))
		case pc.Audit && ok:
			if _, listed := p.Stage(StageAudit); !listed {
				errs = append(errs, fmt.Errorf("%s: audit: process %s lists no audit stage", file, pc.Process))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
		errs = append(errs, t.checkProjectTemplate(name, t.Projects[name]))
	}
	for _, name := range processes {
		errs = append(errs, BuildGraph(name, t.Processes[name], t.Document).Check())
	}
	briefs := ""
	if len(t.Briefs) > 0 {
		briefs = " (briefs: " + strings.Join(slices.Sorted(maps.Keys(t.Briefs)), ", ") + ")"
	}
	brief := func(file string, r Routine) {
		if _, ok := t.Briefs[r.Brief]; r.Brief != "" && !ok {
			errs = append(errs, fmt.Errorf("%s: routine %q: brief %s: no such file%s", file, r.Name, r.Brief, briefs))
		}
	}
	for _, r := range t.Document.Routines {
		brief(FilePolicy, r)
	}
	for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
		own := t.Projects[name].Routines
		for _, r := range own {
			brief(ProjectFile(name), r)
			if r.Pass == PassAgentdoc && t.Document.ChatOf(t.Projects[name]).DocRepo == "" {
				errs = append(errs, fmt.Errorf("%s: routine %q: pass agentdoc commits into the project's document repository, and it names none: set chat.doc_repo", ProjectFile(name), r.Name))
			}
		}
		for _, f := range t.ProjectRoutines(name)[len(own):] {
			if slices.ContainsFunc(own, func(r Routine) bool { return r.Name == f.Name }) {
				errs = append(errs, fmt.Errorf("%s: routine %q: policy.yaml's routine of that name runs for this project too: rename this one", ProjectFile(name), f.Name))
			}
		}
	}
	return errors.Join(errs...)
}

// Header is the first line of the tree's file name (policy.yaml,
// commands.yaml, processes/<name>.yaml, projects/<name>.yaml): the
// reference to its schema yaml-language-server reads, relative to the
// file.
func Header(name string) string {
	kind := kindPolicy
	switch {
	case name == FileCommands:
		kind = kindCommands
	case path.Dir(name) == DirProcesses:
		kind = kindProcess
	case path.Dir(name) == DirProjects:
		kind = kindProject
	}
	rel := strings.Repeat("../", strings.Count(name, "/")) + DirSchema + "/" + kind.schemaFile()
	return "# yaml-language-server: $schema=" + rel
}

// parseFile decodes one file strictly, runs check, then checks the file
// against its kind's schema: the Go decoder refuses unknown keys and wrong
// types, check the Go rules, the schema adds the required keys.
func parseFile[T any](b []byte, name string, kind fileKind, check func(T) error) (T, error) {
	var out T
	first, _, _ := strings.Cut(string(b), "\n")
	if want := Header(name); strings.TrimRight(first, "\r") != want {
		return out, fmt.Errorf("the first line must be %s", want)
	}
	return parseBody(b, kind, check)
}

func parseBody[T any](b []byte, kind fileKind, check func(T) error) (T, error) {
	var out T
	if err := decodeOne(b, &out, true); err != nil {
		return out, err
	}
	if c, ok := any(&out).(interface{ canonicalTools() }); ok {
		c.canonicalTools()
	}
	if err := check(out); err != nil {
		return out, err
	}
	var doc any
	if err := decodeOne(b, &doc, false); err != nil {
		return out, err
	}
	if err := kind.validate(doc); err != nil {
		return out, fmt.Errorf("schema: %w", err)
	}
	return out, nil
}

// retiredKeys are the strict decoder's refusals of a key a policy once
// held, each with the key that took its place.
var retiredKeys = map[string]string{
	"field large_lines not found in type policy.Risk":  "risk.large_lines is gone: no pull request needs a human because of its size. Leave it out",
	"field window not found in type policy.ChatConfig": "chat.window is gone: chat.compact_at is the context in tokens past which a thread compacts before its turn",
	"field lane not found in type policy.Part":         "lane is gone: the factory merges and judges every part's move. by_hand: true names a part that a human moves",
	"field after not found in type policy.Part":        "after is gone: the factory does the part's move and its judgment, so no human reads it. Leave it out",
}

// decodeOne decodes the single YAML document of b into out.
func decodeOne(b []byte, out any, strict bool) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(strict)
	if err := dec.Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("empty document")
		}
		var te *yaml.TypeError
		if errors.As(err, &te) {
			for i, e := range te.Errors {
				if _, what, _ := strings.Cut(e, ": "); retiredKeys[what] != "" {
					te.Errors[i] += "; " + retiredKeys[what]
				}
			}
		}
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("more than one YAML document")
	}
	return nil
}

// DecodeProject decodes a project file strictly, as ParseTree does, without
// its checks.
func DecodeProject(b []byte) (ProjectConfig, error) {
	var p ProjectConfig
	err := decodeOne(b, &p, true)
	p.canonicalTools()
	return p, err
}

// ReadDir reads every regular file under dir, keyed by its slash path
// relative to dir, as ParseTree and CheckSchemas take them. Any other
// entry, a symbolic link included, is an error, as it is in the loader.
func ReadDir(dir string) (map[string][]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fsys := inroot.FS(root)
	files := map[string][]byte{}
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil || d.IsDir():
			return err
		case !d.Type().IsRegular():
			return fmt.Errorf("%s: the tree holds regular files only", p)
		}
		files[p], err = fs.ReadFile(fsys, p)
		return err
	})
	return files, err
}

// jsonValue turns a decoded YAML value into what encoding/json would
// decode, the form the schema validator checks.
func jsonValue(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(b, &out)
}
