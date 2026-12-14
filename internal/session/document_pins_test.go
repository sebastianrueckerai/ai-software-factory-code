package session_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A project's session reads its document repository and the companions that
// declare a sandbox pin: the read token covers them, the clone container gets
// their URLs and the worker is told where each lands. A project with none, and
// a companion without a sandbox pin, get none of the three.
func TestASessionReadsTheProjectsDocumentsAndSandboxCompanions(t *testing.T) {
	const forgejo = "http://forgejo-http.forgejo.svc.cluster.local:3000/"
	for _, tc := range []struct {
		name, docRepo                                  string
		companions                                     []policy.Companion
		docsURL, docsDir, companionURLs, companionDirs string
	}{
		{name: "both", docRepo: "sf/ai-software-factory", companions: []policy.Companion{{Repository: "sf/infra", Sandbox: true}},
			docsURL: forgejo + "sf/ai-software-factory.git", docsDir: "/workspace/docs", companionURLs: forgejo + "sf/infra.git",
			companionDirs: "/workspace/companions/infra"},
		{name: "a pin-only companion", companions: []policy.Companion{{Repository: "sf/infra"}}},
		{name: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			editPolicy = func(tree *policy.Tree) {
				p := tree.Projects["repo"]
				p.Chat = &policy.ChatConfig{DocRepo: tc.docRepo}
				tree.Projects["repo"] = p
			}
			projectCompanions = tc.companions
			t.Cleanup(func() { editPolicy, projectCompanions = nil, nil })
			w := newWorld(t)
			for _, r := range []string{tc.docRepo, "sf/infra"} {
				if r != "" {
					w.fj.AddRepo(r, map[string]string{"README.md": "# " + r + "\n"}).Private = false
				}
			}
			w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
			if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
				resultLine(true, "pushed branch factory/t1 at c0ffee")); err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			cloneEnv, workerEnv := cloneEnvOf(t, workerPodOf(t, w)), w.podEnvs[0]
			if cloneEnv["DOCS_URL"] != tc.docsURL || workerEnv["DOCS_DIR"] != tc.docsDir ||
				cloneEnv["COMPANIONS"] != tc.companionURLs || workerEnv["COMPANION_DIRS"] != tc.companionDirs {
				t.Fatalf("clone env DOCS_URL %q, COMPANIONS %q; worker env DOCS_DIR %q, COMPANION_DIRS %q; want %q, %q, %q, %q",
					cloneEnv["DOCS_URL"], cloneEnv["COMPANIONS"], workerEnv["DOCS_DIR"], workerEnv["COMPANION_DIRS"],
					tc.docsURL, tc.companionURLs, tc.docsDir, tc.companionDirs)
			}
			if _, ok := workerEnv["DOCS_URL"]; ok {
				t.Fatalf("the worker container holds the documents' URL: %v", workerEnv)
			}
		})
	}
}

// cloneEnvOf is the clone init container's environment in a pod spec.
func cloneEnvOf(t *testing.T, spec map[string]any) map[string]string {
	t.Helper()
	for _, c := range spec["initContainers"].([]any) {
		container := c.(map[string]any)
		if container["name"] != "clone" {
			continue
		}
		env := map[string]string{}
		for _, e := range container["env"].([]any) {
			entry := e.(map[string]any)
			if v, ok := entry["value"].(string); ok {
				env[entry["name"].(string)] = v
			}
		}
		return env
	}
	t.Fatal("the pod has no clone container")
	return nil
}
