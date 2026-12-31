package upkeep_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"regexp"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

const (
	agentdocCommit = "c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"
	docsRepo       = "sf/docs"
)

type liveConfig map[string][]byte

func (liveConfig) Head(context.Context) (string, error) { return "cfg", nil }
func (c liveConfig) Files(context.Context, string) (map[string][]byte, error) {
	return c, nil
}

type agentdocBao struct{ kv map[string]string }

func (b agentdocBao) KV(context.Context, string) (map[string]string, error) { return b.kv, nil }

var agentMap = policy.Routine{Name: "agent-map", Title: "Regenerate the agent context map and the card flow",
	Why:   "The map and the card flow are generated from the code, so a design repository that lags them shows a shape the factory lost.",
	Files: policy.FilesReport, Pass: policy.PassAgentdoc}

var agentdocPodPath = regexp.MustCompile(`^/api/v1/namespaces/(factory-agents-upstream-[^/]+)/pods$`)

// agentdocWorld is a routines world whose agent-map routine runs agentdoc in a pod the kube fake
// ends with log and exit, over the document repository sf/docs holding docs, the docs writer
// holding its own token; docsToken "" leaves the factoryd without one.
type agentdocWorld struct {
	*world
	kube *kubetest.Server
	pods int
}

func newAgentdocWorld(t *testing.T, docs map[string]string, docsToken string, log func() (string, int32)) *agentdocWorld {
	t.Helper()
	w := newWorld(t, withRoutines(fixtureTree(t), codeProject, agentMap), func(tr *policy.Tree) {
		p := tr.Projects[codeProject]
		p.Chat = &policy.ChatConfig{}
		if docs != nil {
			p.Chat.DocRepo = docsRepo
		}
		tr.Projects[codeProject] = p
	})
	w.repo()
	w.fj.AddUser("docs-writer", "pw")
	if docs != nil {
		w.fj.AddRepo(docsRepo, docs)
		w.fj.Grant(docsRepo, "docs-writer", "write")
	}
	w.fj.AddToken("docs-tok", "docs-writer")
	w.fj.AddOrg("upstream", w.fj.AdminUser)
	kc := kubetest.New(t)
	kc.Put("/api/v1/namespaces/factory/secrets/forgejo-registry", `{"data":{".dockerconfigjson":"`+base64.StdEncoding.EncodeToString([]byte("{}"))+`"}}`)
	old := kube.SaDirForTest(kc.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", kc.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", kc.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	w.r.Upstream = &upkeep.UpstreamPod{Kube: k, Forgejo: w.f,
		OpenBao:   agentdocBao{kv: map[string]string{"username": w.fj.AdminUser, "password": w.fj.AdminPassword}},
		Namespace: "factory", PullSecret: "forgejo-registry",
		RunnerImage: "git.example/sf/ci-runner@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		WorkerImage: "git.example/sf/opencode-worker@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		Commit:      agentdocCommit, StoreHost: "store.example", Poll: time.Millisecond}
	w.r.Config = liveConfig{"policy.yaml": []byte("time_zone: Europe/Berlin\n")}
	w.r.DocsToken = docsToken
	a := &agentdocWorld{world: w, kube: kc}
	a.kubelet(t, log)
	return a
}

// kubelet ends each pod the run creates with what log answers.
func (a *agentdocWorld) kubelet(t *testing.T, log func() (string, int32)) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := map[string]bool{}
	go func() {
		for ctx.Err() == nil {
			for _, q := range a.kube.Requests() {
				m := agentdocPodPath.FindStringSubmatch(q.Path)
				if q.Method != "POST" || m == nil || done[m[1]] {
					continue
				}
				done[m[1]] = true
				var body struct{ Metadata struct{ Name string } }
				if json.Unmarshal(q.Body, &body) != nil {
					continue
				}
				path := "/api/v1/namespaces/" + m[1] + "/pods/" + body.Metadata.Name
				live, _ := a.kube.Object(path)
				o := maps.Clone(live) // the server encodes the live one meanwhile
				text, exit := log()
				phase := "Succeeded"
				if exit != 0 {
					phase = "Failed"
				}
				o["status"] = map[string]any{"phase": phase, "containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": exit}}}}}
				raw, _ := json.Marshal(o)
				a.kube.SetLog(path, text)
				a.kube.Put(path, string(raw))
				a.pods++
			}
			time.Sleep(time.Millisecond)
		}
	}()
}

func regenerationLog(t *testing.T, res agentdoc.Result) string {
	t.Helper()
	enc, err := res.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return "agentdoc: stale; a regeneration moves:\n" + enc
}
