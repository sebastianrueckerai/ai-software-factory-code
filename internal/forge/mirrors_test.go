package forge_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// pushMirrors replaces the push mirrors of demo-app on the fake Forgejo.
func (r *exportRig) pushMirrors(ms ...forgetest.PushMirror) {
	repo := r.fj.Repo(exportRepo)
	r.fj.Edit(func() { repo.Mirrors = ms })
}

func TestMirrorStatesReadEachExportFromItsPushMirror(t *testing.T) {
	last := time.Now().Add(-5*time.Minute - 10*time.Second).UTC().Truncate(time.Second)
	long := "fatal: Authentication failed for 'https://u:" + exportToken + "@github.com/acme/app.git/' " + strings.Repeat("x", 120) + "\nhint: more"
	redacted := strings.ReplaceAll(long, exportToken, "[token]")
	first, _, _ := strings.Cut(redacted, "\n")
	for name, c := range map[string]struct {
		mirrors []forgetest.PushMirror
		state   string
		err     string
		updated time.Time
	}{
		"synced": {
			[]forgetest.PushMirror{
				{RemoteName: "old", RemoteAddress: "https://github.com/acme/old.git", LastUpdate: "2026-10-01T09:00:00Z", LastError: "x"},
				{RemoteName: "a", RemoteAddress: "https://github.com/acme/app.git", LastUpdate: last.Format(time.RFC3339)},
			}, "synced 5 min ago", "", last,
		},
		"hours": {
			[]forgetest.PushMirror{{RemoteName: "a", RemoteAddress: "https://github.com/acme/app.git", LastUpdate: time.Now().Add(-3*time.Hour - time.Minute).UTC().Format(time.RFC3339)}},
			"synced 3 h ago", "", time.Time{},
		},
		"address in another case": {
			[]forgetest.PushMirror{{RemoteName: "a", RemoteAddress: "https://github.com/Acme/App.git", LastUpdate: last.Format(time.RFC3339)}},
			"synced 5 min ago", "", last,
		},
		"failed": {
			[]forgetest.PushMirror{{RemoteName: "a", RemoteAddress: "https://github.com/acme/app.git", LastUpdate: last.Format(time.RFC3339), LastError: long}},
			"failed: " + textutil.Truncate(first, 120), redacted, last,
		},
		"never synced": {
			[]forgetest.PushMirror{{RemoteName: "a", RemoteAddress: "https://github.com/acme/app.git", LastUpdate: "1970-01-01T00:00:00Z"}},
			"created", "", time.Time{},
		},
		"gone": {nil, "failed: Forgejo holds no push mirror to acme/app", "", time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			r := newExportRig(t)
			r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
			r.pushMirrors(c.mirrors...)
			r.start()
			eventually(t, "the state is recorded", func() bool { return r.mirror().State == c.state })
			m := r.mirror()
			if c.updated.IsZero() && name == "hours" {
				c.updated = m.LastUpdate
			}
			if m.LastError != c.err || !m.LastUpdate.Equal(c.updated) {
				t.Errorf("last error %q at %v, want %q at %v", m.LastError, m.LastUpdate, c.err, c.updated)
			}
			// the loop logs while it runs: read the log once it stopped
			r.stop()
			if strings.Contains(logged.String(), exportToken) {
				t.Error("the log holds the token")
			}
		})
	}
}

// countedProjects counts the reads of the project list.
type countedProjects struct {
	*fixedProjects
	reads atomic.Int32
}

func (c *countedProjects) Projects(ctx context.Context) ([]kernel.Project, error) {
	c.reads.Add(1)
	return c.fixedProjects.Projects(ctx)
}
