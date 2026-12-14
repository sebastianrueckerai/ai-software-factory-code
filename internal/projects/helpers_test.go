package projects_test

import (
	"context"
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

// pgStore is a PGStore on this package's database db, after reset ran on
// it. Each behaviour file has its own db.
func pgStore(t *testing.T, db, reset string) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "projects_"+db))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	if reset != "" {
		if _, err := s.DB().ExecContext(context.Background(), reset); err != nil {
			t.Fatalf("reset %q: %v", reset, err)
		}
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
