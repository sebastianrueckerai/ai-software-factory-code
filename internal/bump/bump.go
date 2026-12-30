package bump

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
)

// Files are the repository's files a bump reads and writes: the two lists,
// the Dockerfiles, go.mod and go.sum, the layers module's go.mod and the
// plugin's package files. go.sum and the lockfile move by go mod tidy and
// npm (cmd/upstream-bump), the rest by Bump.
var Files = slices.Concat(PinFiles, []string{"go.mod", "go.sum", ".forgejo/layers/go.mod", "opencode-plugin/package.json", "opencode-plugin/package-lock.json"})

// PinFiles are the files whose lines are pins: the two lists and the
// Dockerfiles. The session of an update card may change no one of them (the
// push rule RefusePinChange), so it cannot move a pin back to pass.
var PinFiles = slices.Concat([]string{"upstream-images.txt", "upstream-files.txt"}, Dockerfiles)

// Dockerfiles are every Dockerfile of the repository: each FROM, ADD and
// version ARG of a pin moves with its line.
var Dockerfiles = []string{"Dockerfile", "Dockerfile.runner", "Dockerfile.sandbox", "cmd/fake-provider/Dockerfile", "Dockerfile.gate"}

const (
	imagesList  = "upstream-images.txt"
	filesList   = "upstream-files.txt"
	debianImage = "docker.io/library/debian"
)

// Report is what a bump did, in lines for the pull request's text.
type Report struct {
	// Moved names each pin that moved: its line, from and to.
	Moved []string `json:"moved,omitempty"`
	// Held names each line hold keeps that has news: a newer version or a
	// lookup that failed.
	Held []string `json:"held,omitempty"`
	// HeldKept counts the held lines with none.
	HeldKept int `json:"held_kept,omitempty"`
	// Behind names each held line a human moves by the update round whose
	// maker has a newer version: its name, the version it holds and the
	// newest. The round moves the nodes' and the local base's images, the
	// held lines of kind bootstrap, and the held lines of
	// upstream-files.txt, the tools of the machine that runs the round.
	Behind []Move `json:"behind,omitempty"`
	// Waiting names each group whose members do not all have the newest
	// version that one member has: the group, that version and the members
	// that lack it.
	Waiting []string `json:"waiting,omitempty"`
	// Newer names the newer lines a rule left: a newer major, or a newer
	// minor of a patch line.
	Newer []string `json:"newer,omitempty"`
	// Failed names each group the bump could not move whole, which it kept,
	// and why: the group, the member, then ": " and the error. A line of no
	// group is named by its pin alone.
	Failed []string `json:"failed,omitempty"`
	// Groups names each group that moved, with the version it stood at and
	// the version it moved to.
	Groups []Move `json:"groups,omitempty"`
	// Exact are the pins of each group that moved, when the finder gave what
	// it saw (Known.Seen).
	Exact map[string]Exact `json:"exact,omitempty"`
	// Kept names each unit the bump could not move, or could not look up,
	// which stays at From, with the error.
	Kept []Kept `json:"kept,omitempty"`
}

// Kept is a move the bump could not make, and why. To is "" when the
// lookup gave no version.
type Kept struct {
	Move
	Why string `json:"why"`
}

// Move is one group's move: the group's key (group.key, PostgreSQL or a
// family of go.mod's libraries), and the version its first line stood at
// and moved to; a family's is its shortest moved path's. A group that kept
// its version and took a new digest moved to the version, "@" and the first
// 12 hex digits of the first line's new digest, so each digest is a version
// of its own.
// Modules are the paths of the modules whose version in go.mod a family's
// move replaces, the indirect ones too. A family that stays names its own
// modules.
type Move struct {
	Group   string   `json:"group"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Modules []string `json:"modules,omitempty"`
}

// PostgreSQL is the key of the move outside the lists: the PostgreSQL
// packages of the Dockerfiles.
const PostgreSQL = "postgresql"

// Text is the report as the pull request's description.
func (r Report) Text() string {
	var b strings.Builder
	b.WriteString("The factory's lookup moved the pins below to the newest release of their lines: upstream-bump, run in the update pod.\n")
	for _, part := range []struct {
		head  string
		lines []string
	}{
		{"Moved", r.Moved},
		{"Held by rule (hold in the lists), not moved", r.held()},
		{"A group moves only to a version that each of its lines has. These groups wait for a line", r.Waiting},
		{"Newer lines exist, which the rules of upstream-images.txt or a pin's major leave", r.Newer},
		{"Not resolved, kept as they were", r.Failed},
	} {
		if len(part.lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n", part.head)
		for _, l := range part.lines {
			b.WriteString("- " + l + "\n")
		}
	}
	return b.String()
}

func (r Report) held() []string {
	if r.HeldKept == 0 {
		return r.Held
	}
	return append(slices.Clone(r.Held), fmt.Sprintf("held lines with nothing newer: %d", r.HeldKept))
}

// pass is one bump over the files.
type pass struct {
	ctx     context.Context
	w       *Web
	files   map[string]string
	refused map[string]string
	known   Known
	// targets are the held lines a held move names, by their label: the
	// tag each moves to, "" for the newest of its major. A bump has none.
	targets map[string]string
	report  Report
	// downloads: each file line that moved
	downloads []download
}

type download struct {
	pkg, oldVersion, newVersion, oldURL, newURL, oldSum, newSum string
	// from and to are the release's tags
	from, to string
}

// Bump moves the pins in files, each of Files by its path, to the newest
// release of their lines, and keeps every place that names a pin in step.
// The lines of a group move together, to the newest version that every
// member has, or not at all. refused names each pin the bump may not move
// to, with why, by its key: an image line's reference, a file line's
// store path (pins.File.StorePath). only, when it names any, names the
// groups that may move, by their keys (Move.Group): every other group
// stays and is not looked up. known names the versions the finder saw, and the
// units that move to one of them. Bump returns the files it changed. A group
// it cannot move whole stays as it is and stands in the report with why.
func Bump(ctx context.Context, w *Web, files, refused map[string]string, only []string, known Known) (map[string]string, Report) {
	p := &pass{ctx: ctx, w: w, files: maps.Clone(files), refused: refused, known: known}
	moves := func(key string) bool { return len(only) == 0 || slices.Contains(only, key) }
	for _, g := range p.groups() {
		if moves(g.key()) {
			p.group(g)
		}
	}
	if moves(PostgreSQL) {
		p.postgresql()
	}
	if moves(GoGroup) {
		p.goMod()
	}
	p.goLibraries(moves)
	p.plugin()
	if moves(PluginNPMGroup) {
		p.pluginNPM()
	}
	return p.changed(files), p.report
}

// MoveHeld moves the held lines that names name, which Bump never moves:
// the update round's move, from the command line alone. A name is such a
// line's as list prints it, an image's without its tag or a file's
// package, and moves the line to the newest version of its major; name:tag
// moves it to tag, a version of its major no older than its own, such as
// the etcd a Talos release names. The line moves its group as Bump moves
// a group, and nothing else moves. A name of no such line fails the move
// before any lookup, and so does the name of a line that follows another: its
// version comes with that one's.
func MoveHeld(ctx context.Context, w *Web, files, refused map[string]string, names []string) (map[string]string, Report) {
	p := &pass{ctx: ctx, w: w, files: maps.Clone(files), refused: refused, targets: map[string]string{}}
	groups := p.groups()
	named := func(m member) bool { _, ok := p.targets[m.label()]; return ok && m.holds() }
	for _, n := range names {
		found := false
		for _, g := range groups {
			for _, m := range g.members {
				tag, ok := strings.CutPrefix(n, m.label()+":")
				if !m.holds() || n != m.label() && !ok {
					continue
				}
				if of := m.follows(); of != "" {
					p.failed("%s: this line takes the version that the release of %s names: name that line, and this one moves with it", n, of)
					found = true
					continue
				}
				if !ok {
					tag = ""
				}
				p.targets[m.label()], found = tag, true
			}
		}
		if !found {
			p.failed("%s: no held line has this name: name a line as list prints it with held true", n)
		}
	}
	if len(p.report.Failed) > 0 {
		return nil, p.report
	}
	for _, g := range groups {
		if slices.ContainsFunc(g.members, named) {
			p.group(g)
		}
	}
	return p.changed(files), p.report
}

// changed are the files p changed, of files as they were.
func (p *pass) changed(files map[string]string) map[string]string {
	changed := map[string]string{}
	for path, s := range p.files {
		if s != files[path] {
			changed[path] = s
		}
	}
	return changed
}

func (p *pass) failed(format string, a ...any) {
	p.report.Failed = append(p.report.Failed, fmt.Sprintf(format, a...))
}

// group is the lines of both lists that move together: the lines that
// name one group, or one line that names none (name ""), and after them the lines
// that follow one of them (member.follows).
type group struct {
	name    string
	members []member
}

// leads are g's members that have a version of their own.
func (g *group) leads() []member {
	if i := slices.IndexFunc(g.members, func(m member) bool { return m.follows() != "" }); i >= 0 {
		return g.members[:i]
	}
	return g.members
}

// key names g in a bump: its name, or for a line of no group its pin
// without the digest.
func (g *group) key() string {
	if g.name != "" {
		return g.name
	}
	pin, _, _ := strings.Cut(g.members[0].pin(), "@")
	return pin
}

// prefix starts a line of the report on g's member.
func (g *group) prefix() string {
	if g.name == "" {
		return ""
	}
	return "group " + g.name + ": "
}

// member is one line of a group: an image line or a file line.
type member struct {
	img  *pins.Image
	file *pins.File
}

func (m member) rule() string {
	if m.file != nil {
		return m.file.Rule
	}
	return m.img.Rule
}

// reach is how far one move of m goes, as its line words it.
func (m member) reach() string {
	if m.file != nil {
		return m.file.Reach
	}
	return m.img.Reach
}

// follows is the image or package whose release names m's version, "" for a line that has a
// version of its own.
func (m member) follows() string {
	of, ok := strings.CutPrefix(m.reach(), pins.ReachNamedBy)
	if !ok {
		return ""
	}
	return of
}

// holds reports whether m's line carries hold.
func (m member) holds() bool { return m.rule() == pins.RuleHold }

// pin is m as the report names it: an image line's reference, a file
// line's package and version.
func (m member) pin() string {
	if m.file != nil {
		return m.file.Package + " " + m.file.Version
	}
	return m.img.Ref
}

// version is m's version as the report names it: an image's tag, the
// release of a file in the images' list, a file line's version.
func (m member) version() string {
	switch {
	case m.file != nil:
		return m.file.Version
	case strings.HasPrefix(m.img.Ref, "https://"):
		u, _, _ := strings.Cut(m.img.Ref, "@")
		_, tag, _ := fileSource(u)
		return tag
	}
	_, tag, _, _ := splitImage(m.img.Ref)
	return tag
}

// digest is the digest an image's line pins, "" for any other line.
func (m member) digest() string {
	if m.img == nil {
		return ""
	}
	_, _, digest, _ := splitImage(m.img.Ref)
	return digest
}

// label is m's name without its version: an image's name, a file's URL
// in the images' list, a file line's package.
func (m member) label() string {
	if m.file != nil {
		return m.file.Package
	}
	if name, _, _, ok := splitImage(m.img.Ref); ok {
		return name
	}
	u, _, _ := strings.Cut(m.img.Ref, "@")
	return u
}

// key is the version m stands at: the numbers of an image's tag, of a
// file's release, or of a file's version, else the tag or the version
// itself.
func (m member) key() string {
	cur := m.version()
	if m.file != nil {
		if _, tag, ok := fileSource(m.file.URL); ok {
			cur = tag
		}
	}
	return m.keyOf(cur)
}

// keyOf is the key of m's version tag, as key reads it.
func (m member) keyOf(tag string) string {
	if v, ok := parseVersion(tag, m.file != nil || strings.HasPrefix(m.img.Ref, "https://")); ok {
		return joinNums(v.nums)
	}
	return tag
}

// builtAt is the time of a build that stands behind the version in a tag, as in
// v1.39.6-1797429936-be3ad306.
var builtAt = regexp.MustCompile(`^-(\d+)-`)

// newerThan reports whether m stands past tag, by the version and then by the time
// of the build where both tags have one.
func (m member) newerThan(tag string) bool {
	if c := compareKeys(m.key(), m.keyOf(tag)); c != 0 {
		return c > 0
	}
	at := func(tag string) string {
		v, _ := parseVersion(tag, false)
		if b := builtAt.FindStringSubmatch(v.suffix); b != nil {
			return b[1]
		}
		return ""
	}
	mine, its := at(m.version()), at(tag)
	return mine != "" && its != "" && compareKeys(mine, its) > 0
}

// uniform is an error when g's members stand at different versions or bound
// a move differently, or when its members without hold carry different
// rules: a group moves whole from one version, by one rule, and a held
// member holds it. A member that follows has none of these, and only a release of
// a line of naming is read for what it names.
func (g *group) uniform() error {
	for _, m := range g.members[len(g.leads()):] {
		if _, ok := naming[m.follows()]; !ok {
			return fmt.Errorf("%s carries named-by %s, and only a release of %s is read for the versions it names", m.label(), m.follows(), strings.Join(slices.Sorted(maps.Keys(naming)), " or "))
		}
	}
	first := g.members[0]
	var ruled *member
	for i, m := range g.leads() {
		if m.key() != first.key() {
			return fmt.Errorf("%s stands at %s and %s at %s: the lines of a group stand at one version", first.label(), first.key(), m.label(), m.key())
		}
		if m.reach() != first.reach() {
			return fmt.Errorf("%s carries the bound %q and %s the bound %q: the lines of a group carry one bound", first.label(), first.reach(), m.label(), m.reach())
		}
		switch {
		case m.holds():
		case ruled == nil:
			ruled = &g.members[i]
		case m.rule() != ruled.rule():
			return fmt.Errorf("%s carries the rule %q and %s the rule %q: the lines of a group carry one rule", ruled.label(), ruled.rule(), m.label(), m.rule())
		}
	}
	return nil
}

// holders are the labels of g's members that carry hold.
func (g *group) holders() []string {
	var out []string
	for _, m := range g.members {
		if m.holds() {
			out = append(out, m.label())
		}
	}
	return out
}

// groups reads the two lists into their groups, in the order of each
// group's first line, the images' list first.
func (p *pass) groups() []*group {
	images, err := pins.ParseImages(p.files[imagesList])
	p.listFailed(imagesList, err)
	files, err := pins.ParseFiles(p.files[filesList])
	p.listFailed(filesList, err)
	var out []*group
	named := map[string]*group{}
	add := func(name string, m member) {
		if g := named[name]; g != nil {
			g.members = append(g.members, m)
			return
		}
		g := &group{name: name, members: []member{m}}
		if name != "" {
			named[name] = g
		}
		out = append(out, g)
	}
	for i := range images {
		if m := (member{img: &images[i]}); m.follows() == "" {
			add(images[i].Group, m)
		}
	}
	for i := range files {
		add(files[i].Group, member{file: &files[i]})
	}
	for i := range images {
		m := member{img: &images[i]}
		if of := m.follows(); of != "" { // ParseImages holds that one image is of
			i := slices.IndexFunc(out, func(g *group) bool {
				return slices.ContainsFunc(g.leads(), func(o member) bool { return o.label() == of })
			})
			if i < 0 {
				p.failed("%s: %q: named-by names %s, and no line of %s is that package", imagesList, m.pin(), of, filesList)
				continue
			}
			out[i].members = append(out[i].members, m)
		}
	}
	return out
}

func (p *pass) listFailed(list string, err error) {
	if err == nil {
		return
	}
	for _, e := range strings.Split(err.Error(), "\n") {
		p.failed("%s: %s", list, e)
	}
}

// group moves g whole: every member to the newest version that the line
// of each member has, or to the one its pins name (Known), or no member when
// one cannot move. The members that follow go to the versions that the release of
// that version names, and stay while the group stands at its version. A group with a
// held member holds whole: each member is looked up only, and the text
// names once the members that hold a group of more lines.
func (p *pass) group(g *group) {
	from := g.members[0].version()
	stays := func(format string, a ...any) {
		p.failed(format, a...)
		p.report.Kept = append(p.report.Kept, Kept{Move: Move{Group: g.key(), From: from}, Why: fmt.Sprintf(format, a...)})
	}
	if err := g.uniform(); err != nil {
		stays("group %s: %v", g.name, err)
		return
	}
	if held := g.holders(); len(held) > 0 && p.targets == nil {
		if len(held) < len(g.members) {
			p.report.Held = append(p.report.Held, fmt.Sprintf("group %s holds every line, since hold is on %s", g.name, strings.Join(held, ", ")))
		}
		lines := make([]line, len(g.members))
		for i, m := range g.leads() {
			lines[i] = p.held(m)
		}
		p.heldFollowers(g, lines)
		return
	}
	lines := make([]line, len(g.members))
	for i, m := range g.leads() {
		var err error
		if lines[i], err = p.look(m); err != nil {
			stays("%s%s: %v", g.prefix(), m.pin(), err)
			return
		}
	}
	key := ""
	want, err := p.pinned(g.key(), len(g.members))
	if err == nil && want == nil {
		if key, err = p.target(g, lines); err == nil {
			err = p.follow(g, lines, key)
		}
	} else if err == nil {
		key, err = p.keyAt(g, lines, want)
	}
	if err != nil {
		stays("%s%v", g.prefix(), err)
		return
	}
	c := &change{files: maps.Clone(p.files)}
	after := make([]member, len(g.members))
	var to, digest string
	for i, m := range g.members {
		pin := ""
		if want != nil {
			pin = want[i]
		}
		now := m
		if m.follows() == "" || key != g.members[0].key() {
			now, err = p.move(c, m, lines[i], key, pin)
		}
		if err == nil && pin != "" && now.exact() != pin {
			err = fmt.Errorf("its maker replaced the files of this version since the finder saw it: %s. Nothing moved. The new files wait 3 days, like a new version", now.exact())
		}
		if err != nil {
			stays("%s%s: %v", g.prefix(), m.pin(), err)
			return
		}
		after[i] = now
		if i == 0 {
			to = now.version()
		}
		if d := now.digest(); digest == "" && d != m.digest() {
			digest = d
		}
	}
	if to == from && digest != "" {
		to += "@" + strings.TrimPrefix(digest, "sha256:")[:12]
	}
	p.files = c.files
	p.report.Moved = append(p.report.Moved, c.moved...)
	p.downloads = append(p.downloads, c.downloads...)
	if len(c.moved) > 0 {
		p.report.Groups = append(p.report.Groups, Move{Group: g.key(), From: from, To: to})
		p.exact(g.key(), exacts(g.members), exacts(after), func(want []string) error { _, err := p.keyAt(g, lines, want); return err })
	}
}

// top is the newest major and minor that one move of m, at tag cur, may
// reach, nil without a bound: for step the next minor, for minor-of the
// minor that the images' list holds that image at.
func (p *pass) top(m member, cur string, release bool) ([]int, error) {
	of, minorOf := strings.CutPrefix(m.reach(), pins.ReachMinorOf)
	if minorOf {
		images, _ := pins.ParseImages(p.files[imagesList])
		i := slices.IndexFunc(images, func(o pins.Image) bool { return member{img: &o}.label() == of })
		if i < 0 {
			return nil, fmt.Errorf("minor-of names %s, and no line of %s is that image", of, imagesList)
		}
		cur, release = member{img: &images[i]}.version(), false
	}
	if m.reach() == "" {
		return nil, nil
	}
	v, ok := parseVersion(cur, release)
	if !ok {
		return nil, fmt.Errorf("%s: %s is no version, so it has no minor", m.reach(), cur)
	}
	if minorOf {
		return v.nums[:2], nil
	}
	return []int{v.nums[0], v.nums[1] + 1}, nil
}

// look is member m's line, and names the newer line its rule leaves.
func (p *pass) look(m member) (line, error) {
	var (
		src           source
		cur, name     string
		release, find = true, false
	)
	switch {
	case m.file != nil:
		src, cur, find = fileSource(m.file.URL)
		name = m.file.Package
	case strings.HasPrefix(m.img.Ref, "https://"):
		u, _, _ := strings.Cut(m.img.Ref, "@")
		src, cur, find = fileSource(u)
	default:
		n, tag, _, ok := splitImage(m.img.Ref)
		if !ok {
			return line{}, errors.New("not name:tag@sha256:<digest>")
		}
		src, cur, name, release, find = imageSource(n), tag, n, false, true
	}
	if !find {
		return line{}, nil
	}
	tags, err := src.tags(p.ctx, p.w)
	if err != nil {
		return line{}, err
	}
	top, err := p.top(m, cur, release)
	if err != nil {
		return line{}, err
	}
	l, newer := lineOf(cur, tags, release, m.rule(), top)
	if newer != "" {
		p.report.Newer = append(p.report.Newer, strings.TrimSpace(name+" "+newer))
	}
	return l, nil
}

// follow gives each member of g that follows its line at key: the version that the
// release of the followed line at key names, never an older one than its own. At
// the version g stands at each keeps its own.
func (p *pass) follow(g *group, lines []line, key string) error {
	leads := g.leads()
	if len(leads) == len(g.members) {
		return nil
	}
	moves := key != g.members[0].key()
	named := map[string]map[string]string{} // by the followed line
	for i, m := range g.members[len(leads):] {
		to := m.version()
		if of := m.follows(); moves {
			tag := lines[slices.IndexFunc(leads, func(l member) bool { return l.label() == of })].at[key]
			release := naming[of].product + " " + tag
			if named[of] == nil {
				names, err := naming[of].names(p.ctx, p.w, tag)
				if err != nil {
					err = fmt.Errorf("the versions that %s names: %w", release, err)
					if s := new(statusError); errors.As(err, &s) && s.code == http.StatusNotFound {
						return err
					}
					return unread{err}
				}
				named[of] = names
			}
			var ok bool
			if to, ok = named[of][m.label()]; !ok {
				return fmt.Errorf("%s names no version of %s", release, m.label())
			}
			if m.newerThan(to) {
				return fmt.Errorf("%s names %s of %s, which is older than %s on the list", release, to, m.label(), m.version())
			}
		}
		lines[len(leads)+i] = line{at: map[string]string{key: to}}
	}
	return nil
}

// heldFollowers names each member of held group g that follows with the version it
// takes at g's next move, or with why nobody knows it. lines are those of g's other
// members.
func (p *pass) heldFollowers(g *group, lines []line) {
	leads := g.leads()
	followers := g.members[len(leads):]
	if len(followers) == 0 {
		return
	}
	what := "what follows " + followers[0].follows() + ": not looked up"
	if slices.ContainsFunc(lines[:len(leads)], func(l line) bool { return l.at == nil }) {
		p.report.Held = append(p.report.Held, what+", since the lookup of its group failed")
		return
	}
	key, _ := commonKey(lines)
	if err := p.follow(g, lines, key); err != nil {
		p.report.Held = append(p.report.Held, what+": "+err.Error())
		return
	}
	for i, m := range followers {
		if to := lines[len(leads)+i].at[key]; to != m.version() {
			p.behind(m, m.label(), m.version(), to)
			continue
		}
		p.report.HeldKept++
	}
}

// common is the newest key that the line of every member has, "" when no
// member lists its versions. A newer key of one member that another
// lacks is named. The members stand at one key (uniform), which each line
// holds, so a common key exists.
func (p *pass) common(g *group, lines []line) string {
	key, newest := commonKey(lines)
	if key != newest {
		var lack []string
		for i, l := range lines {
			if _, in := l.at[newest]; l.at != nil && !in {
				lack = append(lack, g.members[i].label())
			}
		}
		p.report.Waiting = append(p.report.Waiting, fmt.Sprintf("group %s: %s is missing from %s", g.name, newest, strings.Join(lack, ", ")))
	}
	return key
}

// commonKey is common's key, and the newest that any member has.
func commonKey(lines []line) (key, newest string) {
	var keys []string
	listed := false
	for _, l := range lines {
		if l.at == nil {
			continue
		}
		if top := l.newest(); !listed || compareKeys(top, newest) > 0 {
			newest = top
		}
		if !listed {
			keys, listed = slices.Collect(maps.Keys(l.at)), true
			continue
		}
		keys = slices.DeleteFunc(keys, func(k string) bool { _, in := l.at[k]; return !in })
	}
	if !listed {
		return "", ""
	}
	return slices.MaxFunc(keys, compareKeys), newest
}

// target is the key g moves to: common's, or in a held move the key of
// the tag a name gives one of its lines, which every line must have.
func (p *pass) target(g *group, lines []line) (string, error) {
	key := ""
	for i, m := range g.members {
		tag := p.targets[m.label()]
		if tag == "" {
			continue
		}
		k, cur := m.keyOf(tag), m.key()
		if n, c := keyNums(k), keyNums(cur); k != cur && (n == nil || c == nil || n[0] != c[0] || compareKeys(k, cur) < 0) {
			return "", fmt.Errorf("%s: %s is no version of the major of %s, or older: name a tag of its major no older than %s", m.label(), tag, cur, cur)
		}
		if lines[i].beyond(keyNums(k)) {
			return "", fmt.Errorf("%s: %s is past %s, the newest minor one move of its line may reach: name a tag of that minor first", m.label(), tag, joinNums(lines[i].top))
		}
		if key != "" && k != key {
			return "", fmt.Errorf("the names give the group %s and %s: name one version", key, k)
		}
		key = k
		if lines[i].at == nil {
			lines[i].at = map[string]string{}
		}
		lines[i].at[k] = tag
	}
	if key == "" {
		return p.common(g, lines), nil
	}
	for i, l := range lines {
		if _, ok := l.at[key]; l.at != nil && !ok {
			return "", fmt.Errorf("%s has no version %s: name a version every line of the group has", g.members[i].label(), key)
		}
	}
	return key, nil
}

// change is one group's move: the files as it leaves them, and the lines
// and downloads it adds to the pass.
type change struct {
	files     map[string]string
	moved     []string
	downloads []download
}

// move moves member m of line l to key in c, each place that names it
// with it, and returns m as it stands after. key "" keeps a member's
// version. pin, when it is not "", names the bytes of an image, and else its
// tag does.
func (p *pass) move(c *change, m member, l line, key, pin string) (member, error) {
	if m.file != nil {
		now, err := p.moveFile(c, *m.file, l, key)
		return member{file: &now}, err
	}
	ref, now := m.img.Ref, ""
	name, tag, digest, ok := splitImage(ref)
	if strings.HasPrefix(ref, "https://") {
		u, sum, _ := strings.Cut(ref, "@sha256:")
		d, err := p.download(u, sum, "", l, key)
		if err != nil {
			return m, err
		}
		if d.from != d.to {
			c.moved = append(c.moved, fmt.Sprintf("%s → %s", d.from, d.to))
		}
		now = d.newURL + "@sha256:" + d.newSum
	} else if ok {
		pick := l.at[key]
		_, _, at, pinned := splitImage(pin)
		if !pinned {
			var err error
			if at, err = amd64Digest(p.ctx, p.w, name, pick); err != nil {
				return m, err
			}
		}
		now = name + ":" + pick + "@" + at
		switch {
		case pick != tag:
			c.moved = append(c.moved, fmt.Sprintf("%s %s → %s", name, tag, pick))
		case at != digest:
			c.moved = append(c.moved, fmt.Sprintf("%s %s: a new digest", name, tag))
		}
	}
	if now == ref {
		return m, nil
	}
	if why, ok := p.refused[now]; ok {
		return m, fmt.Errorf("the store holds no copy of %s: %s", now, why)
	}
	img := *m.img
	img.Ref = now
	c.files[imagesList] = rewriteImages(c.files[imagesList], map[string]string{ref: now})
	if strings.HasPrefix(ref, "https://") {
		return member{img: &img}, nil
	}
	built := false
	for _, df := range Dockerfiles {
		built = built || strings.Contains(c.files[df], ref)
		c.files[df] = strings.ReplaceAll(c.files[df], ref, now)
	}
	if name == debianImage && built {
		return member{img: &img}, p.moveSnapshot(c, now)
	}
	return member{img: &img}, nil
}

// moveFile moves file line l as move does, and returns the line after.
func (p *pass) moveFile(c *change, l pins.File, ln line, key string) (pins.File, error) {
	d, err := p.download(l.URL, l.SHA256, l.Version, ln, key)
	if err != nil {
		return l, err
	}
	now := l
	if d.oldVersion != d.newVersion {
		now.Version = strings.ReplaceAll(l.Version, d.oldVersion, d.newVersion)
		now.Name = strings.ReplaceAll(l.Name, d.oldVersion, d.newVersion)
	}
	now.URL, now.SHA256 = d.newURL, d.newSum
	if now == l {
		return l, nil
	}
	if now.Version == l.Version {
		// the store keeps a version's first upload for good
		return l, fmt.Errorf("%s is other bytes under the same version, which the store never serves", now.URL)
	}
	if why, ok := p.refused[now.StorePath()]; ok {
		return l, fmt.Errorf("the store holds no copy of %s: %s", now.StorePath(), why)
	}
	d.pkg, d.oldVersion, d.newVersion = l.Package, l.Version, now.Version
	for _, df := range Dockerfiles {
		if c.files[df], err = moveDownload(c.files[df], d); err != nil {
			return l, fmt.Errorf("%s: %w", df, err)
		}
	}
	c.files[filesList] = rewriteLines(c.files[filesList], map[string]string{l.String(): now.String()})
	c.downloads = append(c.downloads, d)
	c.moved = append(c.moved, fmt.Sprintf("%s %s → %s", l.Package, l.Version, now.Version))
	return now, nil
}

// download is the file at u moved to key: its URL at key's version, with
// the sha256 of the program's own download. A URL that names a release
// takes the tag of key in its line l, any other URL key in place of the
// numbers of its version own. A file at its version, or at key "", keeps
// its URL and its sum.
func (p *pass) download(u, sum, own string, l line, key string) (download, error) {
	d := download{oldURL: u, newURL: u, oldSum: sum, newSum: sum}
	_, tag, release := fileSource(u)
	switch {
	case key == "":
		return d, nil
	case release:
		d.from, d.to = tag, l.at[key]
		if d.to == tag {
			return d, nil
		}
		o, _ := parseVersion(tag, true)
		n, _ := parseVersion(d.to, true)
		d.oldVersion, d.newVersion = joinNums(o.nums), joinNums(n.nums)
	default:
		v, ok := parseVersion(own, true)
		if !ok || len(v.nums) != len(keyNums(key)) {
			return d, fmt.Errorf("its URL names no release, and its version %q and the group's %s are not versions of the same parts", own, key)
		}
		d.oldVersion, d.newVersion = joinNums(v.nums), key
		if d.oldVersion == d.newVersion {
			return d, nil
		}
	}
	d.newURL = strings.ReplaceAll(d.oldURL, d.oldVersion, d.newVersion)
	var err error
	d.newSum, err = p.w.sum(p.ctx, d.newURL)
	return d, err
}

// held looks held member m up, as the bump looks up any line, and leaves
// it as it is. The text names it when its maker has a newer version, or
// for an image whose tag is no version (trixie-slim) a newer digest, or
// when the lookup fails, and only counts it otherwise. It answers m's line, the
// zero line for a lookup that failed.
func (p *pass) held(m member) (l line) {
	var (
		src               source
		name, tag, digest string
		release           = true
		find              bool
	)
	switch {
	case m.file != nil:
		name, tag = m.file.Package, m.file.Version
		if s, t, ok := fileSource(m.file.URL); ok {
			src, tag, find = s, t, true
		}
	case strings.HasPrefix(m.img.Ref, "https://"):
		name, _, _ = strings.Cut(m.img.Ref, "@")
		src, tag, find = fileSource(name)
	default:
		n, t, d, ok := splitImage(m.img.Ref)
		name = m.img.Ref
		if ok {
			src, name, tag, digest, release, find = imageSource(n), n, t, d, false, true
		}
	}
	said := strings.TrimSpace(name + " " + tag)
	if find {
		tags, err := src.tags(p.ctx, p.w)
		var top []int
		if err == nil {
			top, err = p.top(m, tag, release)
		}
		var newest string
		l, newest = lineOf(tag, tags, release, "", top)
		if pick := l.at[l.newest()]; newest == "" || top != nil && pick != tag {
			newest = pick // the version the next move goes to
		}
		switch {
		case err != nil:
			p.report.Held = append(p.report.Held, said+": not looked up: "+err.Error())
			return line{}
		case newest != tag:
			p.behind(m, name, tag, newest)
			return l
		}
		if _, ok := parseVersion(tag, release); !ok && digest != "" {
			now, err := amd64Digest(p.ctx, p.w, name, tag)
			switch {
			case err != nil:
				p.report.Held = append(p.report.Held, said+": not looked up: "+err.Error())
				return line{}
			case now != digest:
				p.behind(m, name+":"+tag, digest, now)
				return l
			}
		}
	}
	p.report.HeldKept++
	return l
}

// behind names held member m, name in the text, as held at from while
// newest is its maker's newest, or the version named for a member that follows,
// and adds it to Behind when the update round moves it.
func (p *pass) behind(m member, name, from, newest string) {
	p.report.Held = append(p.report.Held, fmt.Sprintf("%s held at %s, newest %s", name, from, newest))
	if (m.holds() || m.follows() != "") && (m.file != nil || m.img.Kind == "bootstrap") {
		p.report.Behind = append(p.report.Behind, Move{Group: name, From: from, To: newest})
	}
}

var (
	addChecksum   = regexp.MustCompile(`(?m)^ADD --checksum=sha256:([0-9a-f]{64}) .*$`)
	debianSnapArg = regexp.MustCompile(`(?m)^ARG DEBIAN_SNAPSHOT=\S+$`)
	pgdgDist      = regexp.MustCompile(`apt-archive\.postgresql\.org/pub/repos/apt (\S+)-archive`)
	pgdgArgs      = regexp.MustCompile(`(?m)^ARG (POSTGRESQL_VERSION|LIBPQ_VERSION|POSTGRESQL_COMMON_VERSION)=(\S+)$`)
)

// moveDownload moves d in Dockerfile s: each ADD of its old sum takes the
// new one, and the ARG the ADD's store path names
// (generic/<package>/v${ARG}/) its new version. A Dockerfile with no such
// ARG line is an error, and the caller keeps s.
func moveDownload(s string, d download) (string, error) {
	arg := regexp.MustCompile(`/generic/` + regexp.QuoteMeta(d.pkg) + `/([^/$]*)\$\{(\w+)\}([^/]*)/`)
	for _, add := range addChecksum.FindAllStringSubmatch(s, -1) {
		if add[1] != d.oldSum {
			continue
		}
		if m := arg.FindStringSubmatch(add[0]); m != nil && d.oldVersion != d.newVersion {
			value := func(v string) string { return strings.TrimSuffix(strings.TrimPrefix(v, m[1]), m[3]) }
			old := "ARG " + m[2] + "=" + value(d.oldVersion)
			line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(old) + `$`)
			if !line.MatchString(s) {
				return s, fmt.Errorf("no line %q to move", old)
			}
			s = line.ReplaceAllLiteralString(s, "ARG "+m[2]+"="+value(d.newVersion))
		}
		s = strings.Replace(s, add[0], strings.Replace(add[0], d.oldSum, d.newSum, 1), 1)
	}
	return s, nil
}

// moveSnapshot moves DEBIAN_SNAPSHOT in c to the time the Debian image ref
// was made from: the packages move with the image the Dockerfiles build on.
func (p *pass) moveSnapshot(c *change, ref string) error {
	name, tag, digest, _ := splitImage(ref)
	snap, err := debianSnapshot(p.ctx, p.w, name, tag, digest)
	if err != nil {
		return fmt.Errorf("DEBIAN_SNAPSHOT: %w", err)
	}
	for _, df := range Dockerfiles {
		if m := debianSnapArg.FindString(c.files[df]); m != "" && m != "ARG DEBIAN_SNAPSHOT="+snap {
			c.files[df] = strings.Replace(c.files[df], m, "ARG DEBIAN_SNAPSHOT="+snap, 1)
			if line := fmt.Sprintf("DEBIAN_SNAPSHOT %s → %s", strings.TrimPrefix(m, "ARG DEBIAN_SNAPSHOT="), snap); !slices.Contains(c.moved, line) {
				c.moved = append(c.moved, line)
			}
		}
	}
	return nil
}

// postgresql moves the PostgreSQL ARGs to the newest version their PGDG
// dist serves: the server within its major, as its package's name holds,
// and libpq within its major too, a newer one named.
func (p *pass) postgresql() {
	var move *Move
	// main and after are the ARGs of each Dockerfile, "<Dockerfile>
	// <ARG>=<version>", before and after the move
	var main, after []string
	defer func() {
		if move != nil {
			p.report.Groups = append(p.report.Groups, *move)
			p.exact(PostgreSQL, main, after, func(want []string) error {
				for i := range want {
					if name, _, _ := strings.Cut(main[i], "="); !strings.HasPrefix(want[i], name+"=") {
						return fmt.Errorf("%s is no pin of %s", want[i], name)
					}
				}
				return nil // the archive the builds install from keeps every version
			})
		}
	}()
	served := map[string]map[string][]string{}
	pinned := func(df string) (dist []string, args [][]string, ok bool) {
		s := p.files[df]
		dist, args = pgdgDist.FindStringSubmatch(s), pgdgArgs.FindAllStringSubmatch(s, -1)
		return dist, args, dist != nil && args != nil
	}
	// every dist is read first, so a failed read moves no Dockerfile
	for _, df := range Dockerfiles {
		dist, args, ok := pinned(df)
		if !ok || served[dist[1]] != nil {
			continue
		}
		versions, err := pgdgVersions(p.ctx, p.w, dist[1])
		if err != nil {
			p.failed("%s: PostgreSQL: %v", df, err)
			p.report.Kept = append(p.report.Kept, Kept{Move: Move{Group: PostgreSQL, From: args[0][2]}, Why: err.Error()})
			return
		}
		served[dist[1]] = versions
	}
	places := 0
	for _, df := range Dockerfiles {
		if _, args, ok := pinned(df); ok {
			places += len(args)
		}
	}
	want, err := p.pinned(PostgreSQL, places)
	if err != nil {
		p.failed("PostgreSQL: %v", err)
		p.report.Kept = append(p.report.Kept, Kept{Move: Move{Group: PostgreSQL}, Why: err.Error()})
		return
	}
	for _, df := range Dockerfiles {
		dist, args, ok := pinned(df)
		if !ok {
			continue
		}
		s, versions := p.files[df], served[dist[1]]
		for _, a := range args {
			major, _, _ := strings.Cut(a[2], ".")
			pkg := map[string]string{"POSTGRESQL_VERSION": "postgresql-" + major, "LIBPQ_VERSION": "libpq5", "POSTGRESQL_COMMON_VERSION": "postgresql-common"}[a[1]]
			now, newer := a[2], ""
			for _, v := range versions[pkg] {
				switch {
				case a[1] == "LIBPQ_VERSION" && !strings.HasPrefix(v, major+"."):
					if debianLess(now, v) {
						newer = v
					}
				case debianLess(now, v):
					now = v
				}
			}
			if newer != "" {
				p.newerOnce(pkg + " " + newer)
			}
			if want != nil {
				v, ok := strings.CutPrefix(want[len(main)], df+" "+a[1]+"=")
				if now = a[2]; ok && debianLess(now, v) {
					now = v
				}
			}
			main, after = append(main, df+" "+a[1]+"="+a[2]), append(after, df+" "+a[1]+"="+now)
			if now == a[2] {
				continue
			}
			s = strings.Replace(s, a[0], "ARG "+a[1]+"="+now, 1)
			p.movedOnce("%s %s → %s", pkg, a[2], now)
			if move == nil {
				move = &Move{Group: PostgreSQL, From: pkg + " " + a[2], To: pkg + " " + now}
			}
		}
		p.files[df] = s
	}
}

func (p *pass) newerOnce(line string) {
	if !slices.Contains(p.report.Newer, line) {
		p.report.Newer = append(p.report.Newer, line)
	}
}

func (p *pass) movedOnce(format string, a ...any) {
	if line := fmt.Sprintf(format, a...); !slices.Contains(p.report.Moved, line) {
		p.report.Moved = append(p.report.Moved, line)
	}
}

var (
	toolchain   = regexp.MustCompile(`(?m)^toolchain go\S+$`)
	pluginEntry = regexp.MustCompile(`"@opencode-ai/plugin": "([^"]+)"`)
)

// GoGroup is the group of the one Go of the builds, whose version go.mod's
// toolchain takes.
const GoGroup = "go"

// theGo is the one Go of the builds: the version of group go's first line.
func (p *pass) theGo() string {
	images, _ := pins.ParseImages(p.files[imagesList])
	for i := range images {
		if images[i].Group == GoGroup {
			return member{img: &images[i]}.key()
		}
	}
	return ""
}

// goMod moves the toolchain lines of both Go modules to the one Go:
// go.mod's, which the builds run, and .forgejo/layers/go.mod's, which CI's
// layers job runs and the vulnerability scan reads as the stdlib's version.
func (p *pass) goMod() {
	if v := p.theGo(); v != "" {
		for _, f := range []string{"go.mod", ".forgejo/layers/go.mod"} {
			if mod, ok := p.files[f]; ok {
				p.files[f] = toolchain.ReplaceAllLiteralString(mod, "toolchain go"+v)
			}
		}
	}
}

// pluginPath is the opencode plugin's package.json.
const pluginPath = "opencode-plugin/package.json"

// plugin keeps the opencode plugin's version with the opencode line's.
func (p *pass) plugin() {
	for _, d := range p.downloads {
		if d.pkg == "opencode" {
			v := strings.TrimPrefix(d.newVersion, "v")
			p.files[pluginPath] = pluginEntry.ReplaceAllLiteralString(p.files[pluginPath], `"@opencode-ai/plugin": "`+v+`"`)
		}
	}
}

// PluginNPMGroup is the group of opencode-plugin's npm packages under
// @opencode-ai/plugin: they move by overrides in package.json.
const PluginNPMGroup = "plugin-npm"

// PluginNpmPkgs are the packages the group moves, as OSV names them.
var PluginNpmPkgs = []string{"cross-spawn", "effect", "toml", "zod"}

// pluginNPM moves each of PluginNpmPkgs the lockfile pins to the newest
// release of its line at the npm registry, by an override of its exact
// version; cmd/upstream-bump has npm install regenerate the lockfile. The
// override stands at the newest too, or the plugin's own pin, a version
// OSV names vulnerable, comes back with the next npm install. A package
// loses its override when the lockfile does not pin it, or when every
// package that depends on it declares at least the newest (declaredFloor).
func (p *pass) pluginNPM() {
	stays := func(err error) {
		p.failed("plugin-npm: %v", err)
		p.report.Kept = append(p.report.Kept, Kept{Move: Move{Group: PluginNPMGroup}, Why: err.Error()})
	}
	var lock struct {
		Packages map[string]struct {
			Version      string            `json:"version"`
			Dependencies map[string]string `json:"dependencies"`
		} `json:"packages"`
	}
	s := p.files["opencode-plugin/package-lock.json"]
	if strings.TrimSpace(s) == "" {
		return
	}
	if err := json.Unmarshal([]byte(s), &lock); err != nil {
		stays(err)
		return
	}
	var pkg map[string]any
	d := json.NewDecoder(strings.NewReader(p.files[pluginPath]))
	d.UseNumber()
	if err := d.Decode(&pkg); err != nil {
		stays(err)
		return
	}
	over, _ := pkg["overrides"].(map[string]any)
	if over == nil {
		over = map[string]any{}
	}
	was := maps.Clone(over)
	var from, to, main, after []string
	lists := map[string][]string{}
	places := 0
	for _, name := range PluginNpmPkgs {
		if _, ok := lock.Packages["node_modules/"+name]; ok {
			places++
		}
	}
	want, err := p.pinned(PluginNPMGroup, places)
	if err != nil {
		stays(err)
		return
	}
	for _, name := range PluginNpmPkgs {
		pinned, ok := lock.Packages["node_modules/"+name]
		if !ok {
			delete(over, name)
			continue
		}
		versions, err := p.w.npmVersions(p.ctx, name)
		if err != nil {
			stays(fmt.Errorf("%s: %w", name, err))
			return
		}
		newest := npmNewest(pinned.Version, versions)
		lists[name] = versions
		if want != nil {
			pin := want[len(main)]
			if err := listed([]string{pin}, map[string][]string{name: versions}); err != nil {
				stays(err)
				return
			}
			_, v, _ := strings.Cut(pin, " ")
			if newest = pinned.Version; npmCompare(v, newest) > 0 {
				newest = v
			}
		}
		main, after = append(main, name+" "+pinned.Version), append(after, name+" "+newest)
		var specs []string
		for _, p := range lock.Packages {
			if spec, ok := p.Dependencies[name]; ok {
				specs = append(specs, spec)
			}
		}
		if spec, floor, ok := declaredFloor(specs); ok && npmCompare(floor, newest) >= 0 {
			if _, had := over[name]; had {
				delete(over, name)
				from = append(from, name+" "+pinned.Version)
				to = append(to, name+" "+spec)
			}
			continue
		}
		if cur, _ := over[name].(json.Number); string(cur) != newest {
			over[name] = newest
		}
		if pinned.Version != newest {
			from = append(from, name+" "+pinned.Version)
			to = append(to, name+" "+newest)
		}
	}
	if !maps.Equal(was, over) {
		if len(over) == 0 {
			delete(pkg, "overrides")
		} else {
			pkg["overrides"] = over
		}
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		if err := e.Encode(pkg); err != nil {
			stays(err)
			return
		}
		p.files[pluginPath] = b.String()
	}
	if len(from) > 0 {
		p.report.Moved = append(p.report.Moved, PluginNPMGroup+": "+strings.Join(from, ", ")+" → "+strings.Join(to, ", "))
		p.report.Groups = append(p.report.Groups, Move{Group: PluginNPMGroup, From: strings.Join(from, ", "), To: strings.Join(to, ", ")})
		p.exact(PluginNPMGroup, main, after, func(want []string) error { return listed(want, lists) })
	}
}

// declaredFloor is the lowest of specs, the versions packages declare for
// one package, as the spec and its version: an exact version, or a range's
// lower bound after ^, ~ or >=. ok is false for no spec, or for a spec of
// another form.
func declaredFloor(specs []string) (spec, version string, ok bool) {
	for _, s := range specs {
		v := strings.TrimLeft(s, "^~>=v")
		if _, _, valid := npmVersion(v); !valid {
			return "", "", false
		}
		if version == "" || npmCompare(v, version) < 0 {
			spec, version = s, v
		}
	}
	return spec, version, version != ""
}

// npmNewest is the newest of versions on v's line, never older than v: a
// release's major, a prerelease's series (4.0.0-beta. of 4.0.0-beta.103).
// No line takes a version of another: cross-spawn 8 has no default
// export, the one @opencode-ai/sdk imports, and a prerelease is no
// release. A fix in another line takes an override by hand.
func npmNewest(v string, versions []string) string {
	nums, pre, _ := strings.Cut(v, "-")
	if pre == "" {
		pick, _ := Newest(v, versions, false)
		return pick
	}
	if at := strings.LastIndexByte(pre, '.'); at >= 0 {
		pre = pre[:at+1]
	} else {
		pre += "."
	}
	series := nums + "-" + pre
	best := v
	for _, o := range versions {
		if n := strings.TrimPrefix(o, series); n != o && compareKeys(n, strings.TrimPrefix(best, series)) > 0 {
			best = o
		}
	}
	return best
}
