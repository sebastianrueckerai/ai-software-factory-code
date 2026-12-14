package roll_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

const (
	grProjectsUser  = "factory-projects"
	grProjectsToken = "projects-tok"
	grRepo          = "sf/repo"
)

var grDatabases atomic.Int32

// grStore is a PGStore on a database of its own that knows the projects
// given, each by name and repository, and the policy tree it holds.
func grStore(t *testing.T, projects map[string]string) (*factoryd.PGStore, policy.Tree) {
	t.Helper()
	ctx := context.Background()
	s, err := factoryd.OpenStore(ctx, schematest.Scratch(t, fmt.Sprintf("gr%d", grDatabases.Add(1))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	base := tree.Projects["demo-app"]
	tree.Projects = map[string]policy.ProjectConfig{}
	var names []string
	for name, repository := range projects {
		cfg := base
		cfg.Repository = repository
		tree.Projects[name] = cfg
		names = append(names, name)
	}
	if _, _, err := s.RecordPolicy(ctx, "gr", tree); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsureProjectRows(ctx, names); err != nil {
		t.Fatal(err)
	}
	return s, tree
}

// grForge is a fake Forgejo holding sf/repo, the bot a writer on it, and
// the client of it as the bot.
func grForge(t *testing.T, repos ...string) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f := forgetest.New(t)
	f.AddUser(grProjectsUser, "projects-pw")
	f.AddToken(grProjectsToken, grProjectsUser)
	for _, full := range repos {
		f.AddRepo(full, map[string]string{"README.md": "# demo\n"})
		f.Grant(full, f.BotUser, "write")
	}
	return f, &forge.Forgejo{BaseURL: f.URL, PublicURL: "https://git.example", BotUser: f.BotUser, BotPassword: f.BotPassword, ProjectsToken: grProjectsToken}
}

// grMerge lands files on main of full as a merged pull request from a branch of
// its own, and answers the pull request's number.
func grMerge(t *testing.T, f *forgetest.Forgejo, c *forge.Forgejo, full, title string, files map[string]string) int64 {
	t.Helper()
	branch := "b-" + strings.ReplaceAll(strings.ToLower(title), " ", "-")
	f.Commit(full, branch, title, files)
	is := f.AddPull(full, "", branch, "main", f.BotUser, title)
	owner, name, _ := strings.Cut(full, "/")
	if err := c.MergePullRequestAsBot(context.Background(), owner, name, is.Number, f.Branch(full, branch), forge.Attribution{}, title); err != nil {
		t.Fatal(err)
	}
	return is.Number
}

func grMetrics(t *testing.T) (*telemetry.Metrics, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	m, err := telemetry.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	return m, reader
}

// grSums maps each attribute set of the counter name ("k=v,k=v", sorted)
// to its sum.
func grSums(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s: unexpected %T", name, m.Data)
			}
			for _, dp := range sum.DataPoints {
				out[dp.Attributes.Encoded(attribute.DefaultEncoder())] = float64(dp.Value)
			}
		}
	}
	return out
}
