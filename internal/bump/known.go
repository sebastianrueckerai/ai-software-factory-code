package bump

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
)

// Known is what the factory knows of the units' versions beside the makers'
// lists. A unit's pins name one version exactly, one line for each place of
// the unit: an image's reference with its digest, a file with its URL and
// sha256, a module or a package with its version.
type Known struct {
	// Seen are the versions of each unit that the finder saw, the newest
	// first, main's own among them.
	Seen map[string][]Seen
	// Pins are the units that move to these pins alone, and not to the
	// newest version.
	Pins map[string]string
}

// Seen is one version of a unit that the finder saw. Old says that it knows
// the version long enough to move to it.
type Seen struct {
	To   string `json:"to"`
	Pins string `json:"pins"`
	Old  bool   `json:"old,omitempty"`
}

// Exact are the pins of the version a unit moved to and of main's own. Aged is
// the newest version that the finder knows long enough, that it saw after
// main's own, and that its maker still offers, nil for none.
type Exact struct {
	Pins, Main string
	Aged       *Seen
}

// exact records the pins main and after of unit key, whose version offered
// finds at its maker. The order of the versions is the finder's: two digests of
// one tag have no other. A version that offered cannot read may stand there still,
// so no older one takes its place.
func (p *pass) exact(key string, main, after []string, offered func(want []string) error) {
	if p.known.Seen == nil {
		return
	}
	e := Exact{Pins: strings.Join(after, "\n"), Main: strings.Join(main, "\n")}
	for _, seen := range p.known.Seen {
		// a unit named by its tag has another name after each move, so main's
		// pins find it
		at := slices.IndexFunc(seen, func(s Seen) bool { return s.Pins == e.Main })
		for i := range max(at, 0) {
			want := strings.Split(seen[i].Pins, "\n")
			if !seen[i].Old || len(want) != len(main) {
				continue
			}
			err := offered(want)
			if errors.As(err, new(unread)) {
				p.failed("%s: %v", key, err)
				break
			}
			if err == nil {
				e.Aged = &seen[i]
				break
			}
		}
	}
	if p.report.Exact == nil {
		p.report.Exact = map[string]Exact{}
	}
	p.report.Exact[key] = e
}

// unread is the error of a read that says nothing of a version: its registry is
// away.
type unread struct{ error }

// pinned are the pins that unit key must move to, nil for the newest version.
func (p *pass) pinned(key string, places int) ([]string, error) {
	s, ok := p.known.Pins[key]
	if !ok {
		return nil, nil
	}
	want := strings.Split(s, "\n")
	if len(want) != places {
		return nil, fmt.Errorf("main changed this unit since the card was filed: it now has %d pinned places, and the card names %d. The next run files a new card", places, len(want))
	}
	return want, nil
}

// listed is an error when versions, by its package, lacks a version that want
// names, "<package> <version>" each.
func listed(want []string, versions map[string][]string) error {
	for _, w := range want {
		if name, v, _ := strings.Cut(w, " "); !slices.Contains(versions[name], v) {
			return fmt.Errorf("its maker no longer offers %s", w)
		}
	}
	return nil
}

// exact is the pin that names m's version and its bytes.
func (m member) exact() string {
	if m.file != nil {
		return m.file.Package + " " + m.file.Version + " " + m.file.URL + "@sha256:" + m.file.SHA256
	}
	return m.img.Ref
}

// exacts are the pins of members.
func exacts(members []member) []string {
	out := make([]string, len(members))
	for i, m := range members {
		out[i] = m.exact()
	}
	return out
}

// at is m as its pin want names it.
func (m member) at(want string) (member, error) {
	if m.file == nil {
		img := pins.Image{Ref: want}
		return member{img: &img}, nil
	}
	f := strings.Fields(want)
	if len(f) != 3 || f[0] != m.file.Package {
		return m, fmt.Errorf("%q is no pin of %s", want, m.file.Package)
	}
	u, sum, _ := strings.Cut(f[2], "@sha256:")
	return member{file: &pins.File{Package: f[0], Version: f[1], URL: u, SHA256: sum}}, nil
}

// keyAt is the key of the version that want names for g, whose members have
// lines. The version of each member must be one that its line may take now, so
// one its maker withdrew is an error, and so is a digest its registry no longer
// serves.
func (p *pass) keyAt(g *group, lines []line, want []string) (string, error) {
	key := ""
	for i, m := range g.members {
		to, err := m.at(want[i])
		if err != nil {
			return "", err
		}
		if i == 0 {
			key = to.key()
		}
		if i == len(g.leads()) {
			if err := p.follow(g, lines, key); err != nil {
				return "", err
			}
		}
		tag, listed := lines[i].at[key]
		if m.follows() == "" && to.key() != key || lines[i].at != nil && !listed {
			return "", fmt.Errorf("its maker no longer offers %s", to.pin())
		}
		name, own, digest, ok := splitImage(want[i])
		if m.file != nil || !ok {
			continue
		}
		if name != m.label() || own != tag {
			return "", fmt.Errorf("its maker no longer offers %s", want[i])
		}
		host, repo := registryAPI(name)
		if _, err := p.w.head(p.ctx, "https://"+host+"/v2/"+repo+"/manifests/"+digest, manifestTypes...); err != nil {
			if s := new(statusError); errors.As(err, &s) && (s.code == http.StatusNotFound || s.code == http.StatusGone) {
				return "", fmt.Errorf("its maker no longer offers %s", want[i])
			}
			return "", unread{fmt.Errorf("%s: %w", want[i], err)}
		}
	}
	return key, nil
}
