package forge_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// The projects user owns every project organisation, and its token is
// the factory's projects token.
const (
	projectsUser  = "factory-projects"
	projectsToken = "projects-tok"
)

// newForge starts a fake Forgejo with the projects user and its token,
// and answers it with a client of it as the bot.
func newForge(t *testing.T) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f := forgetest.New(t)
	f.AddUser(projectsUser, "projects-pw")
	f.AddToken(projectsToken, projectsUser)
	return f, &factoryd.Forgejo{BaseURL: f.URL, PublicURL: "https://git.example", BotUser: f.BotUser, BotPassword: f.BotPassword, ProjectsToken: projectsToken}
}

// newRepo makes full with main holding files, the bot a writer on it.
func newRepo(t *testing.T, f *forgetest.Forgejo, full string, files map[string]string) {
	t.Helper()
	f.AddRepo(full, files)
	f.Grant(full, f.BotUser, "write")
}
