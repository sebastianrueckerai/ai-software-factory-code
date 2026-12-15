package projects_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// The projects user owns every project organisation, and its token is
// the factory's projects token.
const (
	projectsUser  = "factory-projects"
	projectsToken = "projects-tok"
)

// pgStore is a PGStore on this package's one database with every table
// emptied; the migrations stay.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "projects"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	// only a table that holds a row is truncated: truncating all of them is slower
	if _, err := s.DB().ExecContext(context.Background(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`); err != nil {
		t.Fatalf("empty the tables: %v", err)
	}
	return s
}

// newForge starts a fake Forgejo with the projects user and its token,
// and answers it with a client of it as the bot.
func newForge(t *testing.T) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f := forgetest.New(t)
	f.AddUser(projectsUser, "projects-pw")
	f.AddToken(projectsToken, projectsUser)
	return f, &forge.Forgejo{BaseURL: f.URL, PublicURL: "https://git.example", BotUser: f.BotUser, BotPassword: f.BotPassword, ProjectsToken: projectsToken}
}

// newKube starts a fake Kubernetes API and answers it with the pod's client
// as NewInClusterKube builds it.
func newKube(t *testing.T) (*kubetest.Server, *kube.InClusterKube) {
	t.Helper()
	s := kubetest.New(t)
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return s, k
}

// syncLog is factoryd's log while a rig lives.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *syncLog) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// startRecorder records the cards whose workflow starts; the rest of
// Temporal's Workflows is nil.
type startRecorder struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *startRecorder) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *startRecorder) ids() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}
