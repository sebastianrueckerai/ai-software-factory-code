package projects_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// rowsTestTree is the sample configuration with extra lines appended to
// demo-app's file.
func rowsTestTree(t *testing.T, extra string) policy.Tree {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], extra...)
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// rowsRecorded is a store whose current configuration is tree.
func rowsRecorded(t *testing.T, tree policy.Tree) *factoryd.PGStore {
	t.Helper()
	s := pgStore(t, "removal", "TRUNCATE projects, policy_activations, policy_versions CASCADE")
	if _, _, err := s.RecordPolicy(context.Background(), "rows", tree); err != nil {
		t.Fatal(err)
	}
	return s
}

func rowsProject(t *testing.T, s *factoryd.PGStore, name string) factoryd.Project {
	t.Helper()
	all, err := s.Projects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no project %s in %v", name, all)
	return factoryd.Project{}
}

// A project is its file's settings over its row's tokens: a file without a
// row has no tokens yet, a row without a file is marked so and holds only
// its tokens.
func TestAProjectIsItsFilesSettingsOverItsRowsTokens(t *testing.T) {
	ctx := context.Background()
	s := rowsRecorded(t, rowsTestTree(t, ""))
	created, err := s.EnsureProjectRows(ctx, []string{"demo-app", "gone"})
	if err != nil || !slices.Equal(created, []string{"demo-app", "gone"}) {
		t.Fatalf("rows created = %v, %v", created, err)
	}
	if err := s.SetProjectTokens(ctx, "demo-app", factoryd.ProjectTokens{GitToken: "g", MergeToken: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectTokens(ctx, "gone", factoryd.ProjectTokens{PullToken: "p"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range all {
		names = append(names, p.Name)
	}
	if want := []string{"ai-software-factory-code", "ai-software-factory-infra", "demo-app", "gone", "linkshort"}; !slices.Equal(names, want) {
		t.Fatalf("projects = %v, want %v", names, want)
	}

	demo := all[2]
	if demo.Repository != "demo-app/demo-app" || demo.MergeRule != "human" || demo.Objects != "factory" || demo.Agents != "coder" || !demo.File ||
		demo.Process != "maintenance" || demo.Tracks.Direct.Class != "coder" || demo.Tracks.Plan != nil ||
		!slices.Equal(demo.Namespaces, []string{"demo-staging", "demo-prod"}) || !slices.Equal(demo.Secrets, []string{"demo-write-token/token"}) ||
		demo.GitToken != "g" || demo.MergeToken != "m" || demo.PullToken != "" || demo.CacheGiB != policy.DefaultCacheGiB {
		t.Fatalf("demo-app = %+v", demo)
	}
	if want := []factoryd.Environment{
		{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.example.org"},
		{Namespace: "demo-prod", Path: "deploy/prod"}}; !slices.Equal(demo.Environments, want) {
		t.Fatalf("environments = %+v, want %+v", demo.Environments, want)
	}
	if demo.Quota != (policy.Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"}) {
		t.Fatalf("quota = %+v", demo.Quota)
	}
	env := demo.Envelope
	if env.MonthlyEUR != 5 || !slices.Equal(env.ServerTypes, []string{"cx23"}) || env.MaxCount != 1 || env.MaxLeaseHours != 2 || env.VolumeMaxGB != 0 ||
		env.Standing.MonthlyEUR != 3 || !slices.Equal(env.Standing.ServerTypes, []string{"cx33"}) || env.Standing.MaxCount != 1 {
		t.Fatalf("envelope = %+v; want the file's, its standing block over project_default's", env)
	}

	code := all[0]
	if code.MergeRule != "human" || code.Objects != "seed" || !code.File || !slices.Equal(code.Namespaces, []string{"factory"}) ||
		code.Tokens.Read != "forgejo-ci-registrar" || code.Tokens.Merge != "forgejo-merge" ||
		code.Quota != (policy.Quota{CPU: "4", Memory: "8Gi", Storage: "20Gi"}) || code.Envelope.MonthlyEUR != 10 || code.Envelope.MaxCount != 2 {
		t.Fatalf("code = %+v; want the file's seed settings over the policy's defaults", code)
	}
	if infra := all[1]; !infra.File || infra.Agents != "none" || infra.Tokens.Read != "forgejo-config" || infra.Process != "" {
		t.Fatalf("infra = %+v", infra)
	}
	if gone := all[3]; gone.File || gone.Repository != "" || gone.PullToken != "p" || gone.Active() {
		t.Fatalf("a row without a file = %+v", gone)
	}
	if !code.Coder() || all[1].Coder() || !all[1].Active() || !demo.Coder() {
		t.Fatal("Coder: the code and demo-app; Active: infra too")
	}
	unminted := all[4]
	if unminted.Name != "linkshort" || unminted.Minted() || unminted.Active() {
		t.Fatalf("a factory project before registration = %+v; want a file, no tokens, inactive", unminted)
	}
}

// The file's images, companions and cache cap reach the project; without
// them it holds none and the default cap.
func TestAProjectCarriesItsFilesImagesCompanionsAndCacheCap(t *testing.T) {
	const pin = "digest: sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n    key: k-0123456789abcdef01234567\n    tools: [go]\n"
	s := rowsRecorded(t, rowsTestTree(t, "images:\n  default:\n    "+pin+
		"companions:\n  - repository: sf/ai-software-factory-infra\n    sandbox: true\n  - repository: sf/other\ncache_gib: 2\n"))
	demo := rowsProject(t, s, "demo-app")
	if im := demo.Images["default"]; im.Key != "k-0123456789abcdef01234567" || !slices.Equal(im.Tools, []string{"go"}) {
		t.Fatalf("images = %+v", demo.Images)
	}
	if want := []policy.Companion{{Repository: "sf/ai-software-factory-infra", Sandbox: true}, {Repository: "sf/other"}}; !slices.Equal(demo.Companions, want) {
		t.Fatalf("companions = %+v, want %+v", demo.Companions, want)
	}
	if demo.CacheGiB != 2 {
		t.Fatalf("cache cap = %d, want the file's 2", demo.CacheGiB)
	}
	other := rowsProject(t, s, "linkshort")
	if other.Images != nil || other.Companions != nil || other.CacheGiB != 10 {
		t.Fatalf("linkshort = images %v, companions %v, cap %d; want none, none, the default 10", other.Images, other.Companions, other.CacheGiB)
	}
}

// A row's tokens are set one at a time without clearing the others, the
// read token is claimed once, forgotten only by its own hash, and an
// unknown project is no row.
func TestAProjectRowsTokensAreSetClaimedAndForgotten(t *testing.T) {
	ctx := context.Background()
	s := rowsRecorded(t, rowsTestTree(t, ""))
	if created, err := s.EnsureProjectRows(ctx, []string{"demo-app"}); err != nil || !slices.Equal(created, []string{"demo-app"}) {
		t.Fatalf("rows created = %v, %v", created, err)
	}
	if created, err := s.EnsureProjectRows(ctx, []string{"demo-app"}); err != nil || len(created) != 0 {
		t.Fatalf("second EnsureProjectRows = %v, %v; want none", created, err)
	}
	if err := s.SetProjectTokens(ctx, "demo-app", factoryd.ProjectTokens{HookSecretHash: "k1", GitToken: "g1", MergeToken: "m1", GateToken: "a1", ChatToken: "c1", HostKeyHash: "s1", StagingHash: "t1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectTokens(ctx, "demo-app", factoryd.ProjectTokens{PullToken: "p1"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimReadToken(ctx, "demo-app", "h1"); !ok || err != nil {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	if ok, err := s.ClaimReadToken(ctx, "demo-app", "h2"); ok || err != nil {
		t.Fatalf("second claim = %v, %v; want refused", ok, err)
	}
	if err := s.ForgetReadToken(ctx, "demo-app", "h2"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Project(ctx, "demo-app")
	if err != nil || !ok {
		t.Fatalf("project = %v, %v", ok, err)
	}
	if got.ReadTokenHash != "h1" || got.HookSecretHash != "k1" || got.PullToken != "p1" || got.GitToken != "g1" || got.MergeToken != "m1" ||
		got.GateToken != "a1" || got.ChatToken != "c1" || got.HostKeyHash != "s1" || got.StagingHash != "t1" || !got.ReadyAt.IsZero() {
		t.Fatalf("tokens = %+v; want every one set, the read token h1 kept against another hash's forget", got)
	}
	if err := s.ForgetReadToken(ctx, "demo-app", "h1"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Project(ctx, "demo-app"); got.ReadTokenHash != "" || got.GitToken != "g1" {
		t.Fatalf("after forgetting h1: read token %q, git token %q; want none and g1", got.ReadTokenHash, got.GitToken)
	}
	if err := s.SetProjectReady(ctx, "demo-app"); err != nil {
		t.Fatal(err)
	}
	ready, _, _ := s.Project(ctx, "demo-app")
	if ready.ReadyAt.IsZero() {
		t.Fatal("ready_at unset after SetProjectReady")
	}
	if err := s.SetProjectReady(ctx, "demo-app"); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := s.Project(ctx, "demo-app"); !again.ReadyAt.Equal(ready.ReadyAt) {
		t.Fatalf("ready_at moved from %v to %v; the first reconcile's time stays", ready.ReadyAt, again.ReadyAt)
	}
	if err := s.SetProjectTokens(ctx, "nope", factoryd.ProjectTokens{GitToken: "x"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("tokens of an unknown project = %v, want ErrNotFound", err)
	}
}

// A project is found by the repository its file names, and the factory's
// own by its namespace; neither finds a row without a file.
func TestAProjectIsFoundByItsRepositoryOrItsNamespace(t *testing.T) {
	ctx := context.Background()
	s := rowsRecorded(t, rowsTestTree(t, ""))
	if _, err := s.EnsureProjectRows(ctx, []string{"gone"}); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := s.ProjectByRepository(ctx, "sf/ai-software-factory-infra"); err != nil || !ok || p.Name != "ai-software-factory-infra" || p.Agents != "none" {
		t.Fatalf("by repository = %+v, %v, %v", p, ok, err)
	}
	if _, ok, err := s.ProjectByRepository(ctx, "someone/else"); err != nil || ok {
		t.Fatalf("an unknown repository = %v, %v", ok, err)
	}
	if p, ok, err := factoryd.OwnProject(ctx, s, "factory"); err != nil || !ok || p.Name != "ai-software-factory-code" {
		t.Fatalf("own project of factory = %+v, %v, %v", p, ok, err)
	}
	if _, ok, err := factoryd.OwnProject(ctx, s, "demo-prod"); err != nil || !ok {
		t.Fatalf("own project of demo-prod: %v, %v; a project's namespace names it", ok, err)
	}
	if _, ok, err := factoryd.OwnProject(ctx, s, "nowhere"); err != nil || ok {
		t.Fatalf("own project of an unknown namespace = %v, %v", ok, err)
	}
	if _, ok, err := s.Project(ctx, "gone"); err != nil || !ok {
		t.Fatalf("project gone = %v, %v; a row without a file is still a project", ok, err)
	}
}

// The columns of projects are the tokens and times a registration keeps,
// and the envelopes table is gone: the file holds the settings.
func TestTheProjectsTableHoldsOnlyTheTokensAndTimes(t *testing.T) {
	ctx := context.Background()
	s := rowsRecorded(t, rowsTestTree(t, ""))
	var cols []string
	rows, err := s.DB().QueryContext(ctx, `SELECT column_name FROM information_schema.columns WHERE table_name = 'projects' ORDER BY column_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	want := []string{"chat_token", "created_at", "gate_token", "git_token", "hook_secret_hash", "host_key_hash", "merge_token", "name", "pull_token", "read_token_hash", "ready_at", "staging_hash", "updated_at"}
	if !slices.Equal(cols, want) {
		t.Fatalf("projects columns = %v, want %v", cols, want)
	}
	var envelopes bool
	if err := s.DB().QueryRowContext(ctx, `SELECT to_regclass('envelopes') IS NOT NULL`).Scan(&envelopes); err != nil || envelopes {
		t.Fatalf("the envelopes table is still there: %v, %v", envelopes, err)
	}
}

// A read token is 64 hex characters whose stored hash is the sha256 of it;
// only the right token matches, and an unset hash matches nothing.
func TestAReadTokenMatchesOnlyItsOwnHash(t *testing.T) {
	token, hash := factoryd.NewReadToken()
	if len(token) != 64 || hash == token || len(hash) != 64 {
		t.Fatalf("token %d chars, hash %q", len(token), hash)
	}
	// sha256("abc"), hand-checked against sha256sum
	if got := factoryd.HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("HashToken(abc) = %s", got)
	}
	if factoryd.HashToken(token) != hash {
		t.Fatal("NewReadToken's hash is not HashToken of its token")
	}
	p := factoryd.Project{ReadTokenHash: hash}
	if !p.ReadTokenMatches(token) || p.ReadTokenMatches(token+"x") || p.ReadTokenMatches("") || p.ReadTokenMatches(hash) {
		t.Fatal("ReadTokenMatches accepts the wrong token or refuses the right one")
	}
	if (factoryd.Project{}).ReadTokenMatches("") {
		t.Fatal("an unset hash matches the empty token")
	}
}

// The quota's ResourceQuota bounds CPU and memory as requests and limits
// alike, and storage as the claims' requests.
func TestAQuotaBoundsRequestsAndLimitsAlike(t *testing.T) {
	got := factoryd.ResourceQuotaHard(policy.Quota{CPU: "1500m", Memory: "3Gi", Storage: "20Gi"})
	want := map[string]any{"requests.cpu": "1500m", "limits.cpu": "1500m", "requests.memory": "3Gi", "limits.memory": "3Gi", "requests.storage": "20Gi"}
	if len(got) != len(want) {
		t.Fatalf("ResourceQuotaHard = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

// A hostname gets a listener admitting only its namespace and a
// certificate, and the redirect route's hostnames; no hostname, no YAML.
func TestAProjectsHostnamesGetListenersCertificatesAndARedirect(t *testing.T) {
	got := factoryd.ListenerYAML(factoryd.Project{Name: "demo-app", Environments: []factoryd.Environment{
		{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.aisoftwarefactory.world"},
		{Namespace: "demo-prod", Path: "deploy/prod", Hostname: "demo.aisoftwarefactory.world"}}})
	for _, want := range []string{
		"    - name: https-demo-staging\n      protocol: HTTPS\n      port: 443\n      hostname: demo-staging.aisoftwarefactory.world\n",
		"            name: demo-staging-aisoftwarefactory-world-tls\n",
		"            matchLabels: {kubernetes.io/metadata.name: demo-staging}\n",
		"    - name: https-demo\n", "      hostname: demo.aisoftwarefactory.world\n",
		"            matchLabels: {kubernetes.io/metadata.name: demo-prod}\n",
		"# add to the git-redirect route's hostnames: demo-staging.aisoftwarefactory.world, demo.aisoftwarefactory.world\n",
		"  name: demo-aisoftwarefactory-world\n  namespace: forgejo\nspec:\n  secretName: demo-aisoftwarefactory-world-tls\n  dnsNames: [demo.aisoftwarefactory.world]\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("listener YAML lacks %q:\n%s", want, got)
		}
	}
	if factoryd.ListenerYAML(factoryd.Project{Environments: []factoryd.Environment{{Namespace: "a", Path: "deploy"}}}) != "" {
		t.Fatal("no hostnames, yet YAML")
	}
}

// A project's staging is its environment at deploy/staging, and its pings
// go to its notify list, else to the approvers.
func TestAProjectKnowsItsStagingAndWhoItsPingsGoTo(t *testing.T) {
	p := factoryd.Project{Environments: []factoryd.Environment{{Namespace: "p-prod", Path: "deploy/prod"}, {Namespace: "p-staging", Path: factoryd.StagingPath}}}
	if e, ok := p.Staging(); !ok || e.Namespace != "p-staging" {
		t.Fatalf("staging = %+v, %v", e, ok)
	}
	if e, ok := (factoryd.Project{Environments: p.Environments[:1]}).Staging(); ok || e != (factoryd.Environment{}) {
		t.Fatalf("staging of a project with only prod = %+v, %v; want none", e, ok)
	}
	approvers := []string{"sebastian"}
	if got := p.NotifyOrApprovers(approvers); !slices.Equal(got, approvers) {
		t.Fatalf("without a notify list: %v, want the approvers", got)
	}
	p.Notify = []string{"anna", "ben"}
	if got := p.NotifyOrApprovers(approvers); !slices.Equal(got, []string{"anna", "ben"}) {
		t.Fatalf("with a notify list: %v, want it", got)
	}
}
