package projects_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// removalKV is OpenBao's KV: the Forgejo admin's login at factoryd.AdminSecret.
type removalKV struct {
	mu    sync.Mutex
	reads int
}

func (k *removalKV) KV(_ context.Context, path string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	if path != factoryd.AdminSecret {
		return nil, fmt.Errorf("no secret at %s", path)
	}
	return map[string]string{"username": "sebastian", "password": "admin-pw"}, nil
}

func (k *removalKV) read() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.reads
}

// removalLiteLLM is LiteLLM's key store as removal reaches it: virtual keys
// by the task they were minted for, deleted by task.
type removalLiteLLM struct {
	mu      sync.Mutex
	keys    map[string]string // key -> task id
	deleted []string
}

func (l *removalLiteLLM) DeleteTaskKeys(_ context.Context, taskIDs []string) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, key := range slices.Sorted(maps.Keys(l.keys)) {
		if slices.Contains(taskIDs, l.keys[key]) {
			l.deleted = append(l.deleted, key)
			delete(l.keys, key)
			n++
		}
	}
	return n, nil
}

func (l *removalLiteLLM) holds(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.keys[key]
	return ok
}

func (l *removalLiteLLM) deletedKeys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.deleted)
}

// removalRig is demo-app registered by the Registrar, its file gone from
// the configuration, with what its life left: the GitHub export, packages,
// sandbox images, image and release rows, cards and their LiteLLM keys.
type removalRig struct {
	forge   *forgetest.Forgejo
	kube    *kubetest.Server
	files   map[string][]byte // the configuration with demo-app's file
	store   *factoryd.PGStore
	kv      *removalKV
	litellm *removalLiteLLM
	rem     *factoryd.Remover
	chat    string // the id of demo-app's chat card
}

func newRemovalRig(t *testing.T) *removalRig {
	t.Helper()
	ctx := context.Background()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	store := pgStore(t, "removal", "TRUNCATE projects, policy_activations, policy_versions, tasks, events, project_mirrors, image_pins, image_builds, releases CASCADE")
	if _, _, err := store.RecordPolicy(ctx, "c1", tree); err != nil {
		t.Fatal(err)
	}
	forge, fj := newForge(t)
	forge.AddOrg("demo-app", projectsUser)
	forge.AddRepo("demo-app/demo-app", map[string]string{"README.md": "demo\n"})
	forge.AddOrg("sf", projectsUser)
	forge.AddUser("sebastian", "admin-pw").Admin = true
	for _, bot := range []string{"factory-merge", "factory-gate", "factory-chat"} {
		forge.AddUser(bot, bot+"-pw")
	}
	kube, k := newKube(t)
	kv := &removalKV{}
	reg := &factoryd.Registrar{Forgejo: fj, Kube: k, Store: store, Policy: func() policy.Tree { return tree }, OpenBao: kv,
		WebhookURL: "http://factoryd.factory.svc.cluster.local:8080/webhooks/forgejo", WebhookSecret: "hook-secret",
		FactoryNamespace: "factory", PullSecret: "forgejo-registry", GitURL: "https://git.example", RegistryHost: "git.example",
		ProjectsUser: projectsUser}
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, err := reg.Register(ctx, "demo-app", false); err != nil {
		t.Fatalf("register: %v", err)
	}

	with := maps.Clone(files)

	// the file leaves the configuration and factoryd loads that version:
	// the row keeps its tokens, its file flag is gone
	delete(files, "projects/demo-app.yaml")
	gone, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RecordPolicy(ctx, "c2", gone); err != nil {
		t.Fatal(err)
	}

	litellm := &removalLiteLLM{keys: map[string]string{"sk-done-1": "t-done-1", "sk-done-2": "t-done-2", "sk-other": "t-of-another-project"}}
	r := &removalRig{files: with, forge: forge, kube: kube, store: store, kv: kv, litellm: litellm}
	r.seed(t)
	r.rem = &factoryd.Remover{Forgejo: fj, Kube: k, Store: store, OpenBao: kv, LiteLLM: litellm, ProjectsUser: projectsUser}
	return r
}

// seed is what demo-app's life left beside what register made: the GitHub
// export, packages, sandbox images, rows, and cards with their keys.
func (r *removalRig) seed(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	repo := r.forge.Repo("demo-app/demo-app")
	r.forge.Edit(func() {
		repo.Mirrors = append(repo.Mirrors, forgetest.PushMirror{RemoteName: "github", RemoteAddress: "https://github.com/example/demo-app.git", LastUpdate: "1970-01-01T00:00:00Z"})
	})
	// an earlier registration's fork on the projects user, beside the bot's
	r.forge.AddRepo("factory-projects/demo-app", map[string]string{"README.md": "demo\n"})
	for _, v := range []string{"1.0.0", "1.0.1"} {
		r.forge.AddPackage("demo-app", "container", "demo-app", v)
	}
	for _, p := range [][2]string{{"sandbox-demo-app.x", "k-1"}, {"sandbox-demo-app.x", "sha256-1"}, {"sandbox-demo-app-b.y", "k-2"},
		{"sandbox-demo-app.y", "k-3"}, {"sandbox-my-sandbox-demo-app.z", "k-4"}} {
		r.forge.AddPackage("sf", "container", p[0], p[1])
	}
	db := r.store.DB()
	for _, q := range []string{
		`INSERT INTO project_mirrors (project, direction, remote, username, token) VALUES ('demo-app', 'export', 'https://github.com/example/demo-app.git', 'u', 'sealed')`,
		`INSERT INTO image_pins (project, image, key, digest, since) VALUES ('demo-app', 'default', 'k', 'sha256:a', now()), ('other-app', 'default', 'k', 'sha256:b', now()), ('other-app', 'go', 'k', 'sha256:c', now())`,
		`INSERT INTO image_builds (project, image, key) VALUES ('demo-app', 'default', 'k1'), ('demo-app', 'default', 'k2'), ('other-app', 'default', 'k1')`,
		`INSERT INTO releases (repository) VALUES ('demo-app/demo-app'), ('other-app/other-app')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, tk := range []kernel.Task{
		{ID: "t-done-1", Repository: "demo-app/demo-app", Kind: "agent", Status: "done", Objective: "o", Track: "direct"},
		{ID: "t-done-2", Repository: "demo-app/demo-app", Kind: "agent", Status: "closed", Objective: "o", Track: "direct"},
	} {
		if err := r.store.InsertTask(ctx, tk, ""); err != nil {
			t.Fatal(err)
		}
	}
	chat, err := r.store.EnsureChatTask(ctx, "demo-app", "demo-app/demo-app", 1, time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	r.chat = chat.ID
}
