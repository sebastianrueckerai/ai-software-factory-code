package forge_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var mirrorStores atomic.Int32

func newMirrorStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	pg, err := factoryd.OpenStore(context.Background(), schematest.Scratch(t, fmt.Sprintf("mr%d", mirrorStores.Add(1))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	pg.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	return pg
}

func exportRow(project, remote, token string) factoryd.Mirror {
	return factoryd.Mirror{Project: project, Direction: factoryd.MirrorExport, Remote: remote, Username: "u", Token: token, State: "created"}
}

func TestMirrorTokenIsSealedAtRestAndBoundToItsProject(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	const token = "ghp_s3aledAtRest"
	if err := pg.PutMirror(ctx, exportRow("demo-app", "acme/app", token)); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := pg.DB().QueryRow(`SELECT token FROM project_mirrors WHERE project = 'demo-app'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "" || stored == token || strings.Contains(stored, token) {
		t.Fatalf("stored token = %q, want it sealed", stored)
	}
	if _, err := pg.DB().Exec(`UPDATE project_mirrors SET project = 'linkshort' WHERE project = 'demo-app'`); err != nil {
		t.Fatal(err)
	}
	_, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport)
	if err == nil || !strings.Contains(err.Error(), "linkshort") || !strings.Contains(err.Error(), "does not decrypt") {
		t.Fatalf("a token moved to another project opens: %v", err)
	}
	if err := pg.SetMirrorToken(ctx, "linkshort", factoryd.MirrorExport, "ghp-r3placed"); err != nil {
		t.Fatal(err)
	}
	m, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport)
	if err != nil || m.Token != "ghp-r3placed" {
		t.Fatalf("replaced token = %q, %v", m.Token, err)
	}
	if err := pg.DB().QueryRow(`SELECT token FROM project_mirrors WHERE project = 'linkshort'`).Scan(&stored); err != nil || strings.Contains(stored, "ghp-r3placed") {
		t.Errorf("replaced token stored as %q, %v", stored, err)
	}
	pg.SetSealKey([]byte("another-32-byte-key-another-key!"))
	if _, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport); err == nil || !strings.Contains(err.Error(), "does not decrypt") || !strings.Contains(err.Error(), "linkshort") {
		t.Errorf("a token under another key opens: %v", err)
	}
}
