package console

import (
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tokenSessionOf opens login's chat token on repository, named laptop.
func tokenSessionOf(t *testing.T, r *rig, login, repository string) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(r.c)
	t.Cleanup(srv.Close)
	return opened(t, srv, &door{auth: "Bearer " + r.chatTokenOf(t, login, repository, nil)})
}
