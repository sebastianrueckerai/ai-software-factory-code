package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// configErrorGrace is how long a container may wait with a configuration
// error before the start fails.
const configErrorGrace = 30 * time.Second

// sessionStartWait is how long a session's pod may stay Pending: a first
// image pull can take minutes.
const sessionStartWait = 10 * time.Minute

// WaitsOn says what a pending pod waits on: the scheduler's refusal, or
// its first container not done, init containers first.
func WaitsOn(d kube.PodDiagnosis) string {
	for _, c := range d.Conditions {
		if c.Type == "PodScheduled" && c.Status == "False" {
			return c.Reason + ": " + c.Message
		}
	}
	for _, c := range d.Containers {
		switch c.State {
		case "waiting":
			return c.Waiting()
		case "running":
			return "container " + c.Name + " runs"
		}
	}
	return ""
}

// RoomRefused says whether the scheduler has refused pending pod d, pinned
// to the node the placer chose, for want of room there since
// configErrorGrace before now, the bound a pod's start gives the views of
// the cluster to agree. The placer's answer was wrong, and the scheduler
// takes no other node: the pod's owner deletes it and takes room again.
func RoomRefused(d kube.PodDiagnosis, now time.Time) bool {
	return slices.ContainsFunc(d.Conditions, func(c kube.PodCondition) bool {
		return c.Type == "PodScheduled" && c.Status == "False" && c.Reason == "Unschedulable" &&
			strings.Contains(c.Message, "Insufficient ") && now.Sub(c.Since) >= configErrorGrace
	})
}

// exitedHow says how a pod ended without a result, plain the generic
// words: its eviction, or plain and the first container that ended in
// failure, init containers first; "" when its diagnosis says no more.
// No message is quoted: a container's is the tail of its log, and the
// death record's class line names an eviction's resource and limit.
func exitedHow(plain string, d kube.PodDiagnosis) string {
	if d.Reason == "Evicted" {
		return "evicted"
	}
	for _, c := range d.Containers {
		if c.Failed() {
			return fmt.Sprintf("%s: container %s terminated with %s (exit code %d)", plain, c.Name, c.Reason, c.ExitCode)
		}
	}
	return ""
}

// startStep is the step container c waits at when no wait gets it past:
// an image reference that does not parse, an image or manifest the
// registry does not hold, or a configuration the kubelet will not create
// the container with; "" while a wait may (a registry that does not
// answer, a pull still running). ImagePullBackOff's message carries the
// last pull's error.
func startStep(c kube.ContainerState) string {
	if c.State != "waiting" {
		return ""
	}
	switch c.Reason {
	case "InvalidImageName":
		return sessionfacts.StepImagePull
	case "ErrImagePull", "ImagePullBackOff":
		if strings.Contains(c.Message, "code = NotFound") || strings.Contains(c.Message, "manifest unknown") {
			return sessionfacts.StepImagePull
		}
	case "CreateContainerConfigError":
		return sessionfacts.StepContainerConfig
	}
	return ""
}

// workerStartFailure is the start failure a worker's result reports: a
// *sessionfacts.StartFailure, or, for a fault a later start may not meet (Transient),
// a passingError the activity's retry answers; nil when its start did not
// fail.
func workerStartFailure(res harness.Result) error {
	switch {
	case res.Success || res.Step == "":
		return nil
	case res.Transient:
		return passingError{errors.New(res.Summary)}
	}
	return &sessionfacts.StartFailure{Step: res.Step, Text: res.Summary}
}

// AgentCacheName is the claim of project name's agent cache.
func AgentCacheName(name string) string { return "cache-agent-" + name }

// setupNamespace builds the session's sandbox on t's image (taskImage),
// which it records on t and its row with the registries the sandbox
// reaches: base is the read token of the pod's clone or fetch init
// container. It returns the project's cache claim and what the image
// holds, nil for the factory's.
func (r *session) setupNamespace(ctx context.Context, t *kernel.Task, base forge.ForgejoToken) (string, *imagegen.Manifest, error) {
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, activityio.TerminalError("task %s: repository %s is no project's", t.ID, t.Repository)
	}
	image, m, err := r.TaskImage(ctx, *t)
	if err != nil {
		return "", nil, err
	}
	egress := worker.SandboxRegistries
	if m != nil {
		egress = m.Egress
	}
	if canary, ok := reachesCanary(r.cfg, egress); ok {
		return "", nil, activityio.TerminalError("image %s (%s) reaches %s, the egress canary, so every sandbox on it fails its egress probe: "+
			"drop the name from the image's egress in %s, or move EGRESS_CANARY", cmp.Or(t.Image, "default"), image, canary, sessionfacts.ImagesPath)
	}
	if err := r.store.SetTaskImage(ctx, t.ID, image, egress); err != nil {
		return "", nil, fmt.Errorf("record the image: %w", err)
	}
	t.ImageDigest, t.ImageEgress = image, egress
	cache := AgentCacheName(p.Name)
	ns := r.agentNamespace(t.ID)
	if err := r.freshNamespace(ctx, ns, map[string]string{
		"factory.ai/task":                    t.ID,
		"pod-security.kubernetes.io/enforce": "restricted",
	}); err != nil {
		return "", nil, fmt.Errorf("setup namespace: %w", err)
	}
	core := "/api/v1/namespaces/" + ns
	steps := []struct {
		name string
		do   func() error
	}{
		// factoryd holds no cluster-wide pod or secret rights; this binding
		// grants them inside the task namespace only (k8s/factoryd.yaml)
		{"role binding", func() error {
			return r.kube.Create(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings", map[string]any{
				"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
				"metadata": map[string]any{"name": "factoryd"},
				"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "factoryd-task"},
				"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": r.cfg.FactoryNamespace}},
			})
		}},
		{"resource quota", func() error {
			return r.kube.Create(ctx, core+"/resourcequotas", map[string]any{
				"apiVersion": "v1", "kind": "ResourceQuota",
				"metadata": map[string]any{"name": "sandbox"},
				"spec":     map[string]any{"hard": sandboxQuota},
			})
		}},
		{"limit range", func() error {
			return r.kube.Create(ctx, core+"/limitranges", map[string]any{
				"apiVersion": "v1", "kind": "LimitRange",
				"metadata": map[string]any{"name": "sandbox"},
				"spec": map[string]any{"limits": []any{map[string]any{
					"type":           "Container",
					"default":        sandboxLimits,
					"defaultRequest": sandboxRequests,
					"max":            sandboxLimits,
				}}},
			})
		}},
		{"service account", func() error {
			return r.kube.CreateServiceAccount(ctx, ns, "task-"+t.ID)
		}},
		{"egress policy", func() error {
			leased, err := r.cfg.Leases.LiveAddresses(ctx)
			if err != nil {
				return fmt.Errorf("read leases: %w", err)
			}
			gate, _ := r.taskGate(t.Repository)
			return r.kube.ApplyCiliumNetworkPolicy(ctx, ns, sessionfacts.WorkerEgress, r.workerEgressSpec(egress, leased[t.ID], gate))
		}},
		{"git token secret", func() error {
			return r.kube.CreateSecret(ctx, ns, "task-git", "", map[string]string{"REPO_TOKEN": base.Secret})
		}},
		{"pull secret", func() error {
			return CopyPullSecret(ctx, r.kube, r.cfg.FactoryNamespace, r.cfg.PullSecret, ns)
		}},
		{"cache claim", func() error {
			return r.kube.Create(ctx, core+"/persistentvolumeclaims", kube.CacheClaim(cache, p.CacheGiB))
		}},
	}
	for _, step := range steps {
		if err := kube.RetryForbidden(ctx, step.do); err != nil && !errors.Is(err, kube.ErrAlreadyExists) {
			return "", nil, fmt.Errorf("setup %s: %w", step.name, err)
		}
	}
	return cache, m, nil
}

// ErrImageNotPinned refuses a card whose image has no pin in force: not
// built yet, unpinned or no longer declared.
type ErrImageNotPinned struct{ Project, Image string }

func (e ErrImageNotPinned) Error() string {
	return fmt.Sprintf("image %s of project %s has no pin in force: no sandbox runs on it until the factory pins it", e.Image, e.Project)
}

// TaskImage is the image t's sandbox runs on, ref@sha256:..., and what it
// holds: t's image, else default, as the policy version in force pins it
// for t's project and the images key signed it. An unpinned default is
// the factory's image with a nil manifest; any other unpinned name is
// ErrImageNotPinned, as a non-retryable activity error. A pin the images
// key did not sign is refused for good and raises one alert per digest.
func (r *session) TaskImage(ctx context.Context, t kernel.Task) (string, *imagegen.Manifest, error) {
	name := cmp.Or(t.Image, "default")
	project, c, _ := r.cfg.Policy().ProjectOf(t.Repository)
	pin, ok := c.Images[name]
	switch {
	case ok:
		err := errors.New("no imager is wired: no project image verifies")
		if r.VerifyImage != nil {
			err = r.VerifyImage(ctx, project, name, pin.Digest)
		}
		var unsigned registry.ErrUnsigned
		if errors.As(err, &unsigned) {
			return "", nil, activityio.TerminalError("image %s of project %s is pinned at %s, which carries no signature by the images key: "+
				"no sandbox runs it until a human puts the pin or the store right (%s)", name, project, pin.Digest, err)
		} else if err != nil {
			return "", nil, err
		}
		return r.cfg.RegistryHost + "/" + ImageRepository(project, name) + "@" + pin.Digest, &imagegen.Manifest{Tools: pin.Tools, Egress: pin.Egress}, nil
	case name == "default":
		return r.cfg.WorkerImage, nil, nil
	}
	e := ErrImageNotPinned{Project: project, Image: name}
	return "", nil, temporal.NewNonRetryableApplicationError(e.Error(), sessionfacts.ErrImageNotPinned, e)
}

// freshNamespace creates the task namespace, deleting a leftover one first:
// a requeued task's old namespace may still be terminating.
func (r *session) freshNamespace(ctx context.Context, ns string, labels map[string]string) error {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err := r.kube.CreateNamespace(ctx, ns, labels)
		if !errors.Is(err, kube.ErrAlreadyExists) {
			return err
		}
		if err := r.kube.DeleteNamespace(ctx, ns); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("namespace %s still terminating", ns)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Sandbox resources: the worker container's requests and limits, and the
// namespace ceiling (two pods: a finished session pod can still be
// terminating when the resumed one starts). 8Gi: a test build of
// internal/factoryd peaks at 3.7 GB in one process even under a 1500MiB
// GOMEMLIMIT (5.9 GB without one), the harness runs beside it, and a
// cgroup OOM kills the whole container with the session's unpushed work.
// A sandbox pod requests what its step's size (prompts.SmallSession) was
// measured to use, so the scheduler sees it: over the 30 days to
// 2026-12-03 (846 session pods) the planner steps and the repo map peaked
// at 0.83 GiB of memory and 0.44 GiB of disk and used 0.2 to 0.3 core on
// average; a coding session peaked at about 4 GiB of memory (p99 4088
// MiB), at most 6.84 GiB of disk, and used 0.4 to 0.8 core. The limits and
// the emptyDirs' sizeLimits stay the hard stop. sandboxRequests is the
// LimitRange's default for a container that names none.
var (
	sessionSmall    = map[string]any{"cpu": "250m", "memory": "1Gi", "ephemeral-storage": "2Gi"}
	sessionDefault  = map[string]any{"cpu": "500m", "memory": "4Gi", "ephemeral-storage": "7Gi"}
	sandboxRequests = map[string]any{"cpu": "250m", "memory": "4Gi"}
	sandboxLimits   = map[string]any{"cpu": "2", "memory": "8Gi"}

	// sandboxGoMemLimit is each go process's GOMEMLIMIT in a sandbox pod:
	// under half the pod's memory limit, so two -p 2 test binaries racing
	// cannot together reach it.
	sandboxGoMemLimit = "3500MiB"
	sandboxQuota      = map[string]any{
		"pods":            "2",
		"requests.cpu":    "1",
		"requests.memory": "8Gi",
		"limits.cpu":      "4",
		"limits.memory":   "16Gi",
	}
)

// CopyPullSecret copies the factory namespace's registry pull secret into a
// task or CI namespace. Shared by the agent Runner and the CI spawner: both
// hand ephemeral pods a way to pull their own image, and nothing else.
func CopyPullSecret(ctx context.Context, kube kube.Kube, factoryNamespace, pullSecret, ns string) error {
	if pullSecret == "" {
		return nil
	}
	data, err := kube.GetSecretData(ctx, factoryNamespace, pullSecret)
	if err != nil {
		return err
	}
	// kubelet only honors a pull secret of the dockerconfigjson type
	return kube.CreateSecret(ctx, ns, pullSecret, "kubernetes.io/dockerconfigjson", data)
}

// forgetNamespaceBound bounds forgetNamespace: the kube client has no
// timeout of its own, and a sandbox's teardown runs on a context detached
// from its work's. A namespace left behind is the next start's or the boot
// sweep's to delete. A test shortens it.
var forgetNamespaceBound = 30 * time.Second

func (r *session) forgetNamespace(ctx context.Context, taskID string) {
	ctx, cancel := context.WithTimeout(ctx, forgetNamespaceBound)
	defer cancel()
	if err := r.kube.DeleteNamespace(ctx, r.agentNamespace(taskID)); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		log.Printf("task %s: delete namespace: %v", taskID, err)
	}
	kube.DeleteReleasedCaches(ctx, r.kube)
}

func (r *session) agentNamespace(taskID string) string {
	return r.cfg.AgentNamespacePrefix + taskID
}

func (r *session) repoURL(repo kernel.Repo) string { return CloneURL(r.cfg.GitBaseURL, repo) }

// CloneURL is repo's clone URL under gitBase, the in-cluster git base
// (RunnerConfig.GitBaseURL).
func CloneURL(gitBase string, repo kernel.Repo) string {
	return strings.TrimSuffix(gitBase, "/") + "/" + repo.String() + ".git"
}

// supervisionTick is the session loop's period: a third of the session's
// stall time c, between a second and 15.
func (r *session) supervisionTick(c SupervisorConfig) time.Duration {
	t := c.NoProgressAfter / 3
	if t < time.Second {
		t = time.Second
	}
	if t > 15*time.Second {
		t = 15 * time.Second
	}
	return t
}

// maxEnvString is Linux's bound on one "NAME=value" string of a
// process's environment, its NUL included (MAX_ARG_STRLEN): exec refuses
// a longer one, and the session's container never starts.
const maxEnvString = 128 << 10

// envRoom is how many bytes env var name's value may take.
func envRoom(name string) int { return maxEnvString - len(name) - len("=") - len("\x00") }

// The carried caps (roadmap 201): the most of each list a card's sessions
// build up that a session's models read, the oldest left out first, as a
// session keeps its own last 20 findings (noteFinding): room for the
// findings from outside the sessions and the one session's own lines the
// workflow carries, and for 20 answers of each kind. They bound the
// context, EnvFit the bytes exec carries: it trims a capped list only
// when its entries are long (20 answers of MaxAnswer take about 90 KiB, a
// finding has no bound of its own), and one note counts what both left
// out.
const (
	maxCarriedFindings = 60
	MaxCarriedAnswers  = 20
)

// EnvFit fits the worker env's values that grow with their input within
// envRoom, and keeps factoryd's note on each it shortened: the worker gets
// them as LEFT_OUT and the brief says them in factoryd's own words,
// outside every quoted block.
type EnvFit struct{ Notes []string }

// List is items' JSON for env var name, at most most of them: its whole
// items left out from the front (dropFront) or the back until it fits;
// which names the end they leave from in the note, what the items.
func (f *EnvFit) List(name string, items []string, most int, dropFront bool, which, what string) string {
	for n := max(len(items)-most, 0); ; n++ {
		keep := items[:len(items)-n]
		if dropFront {
			keep = items[n:]
		}
		b, _ := json.Marshal(keep)
		if len(b) <= envRoom(name) || n == len(items) {
			if n > 0 {
				f.Notes = append(f.Notes, fmt.Sprintf("%d of the %d %s, the %s", n, len(items), what, which))
			}
			return string(b)
		}
	}
}

// text is s for env var name, cut to fit; what names it in the note.
func (f *EnvFit) text(name, s, what string) string {
	if len(s) <= envRoom(name) {
		return s
	}
	cut := textutil.Truncate(s, envRoom(name)-len("…"))
	f.Notes = append(f.Notes, fmt.Sprintf("%s past its first %d of %d bytes", what, len(cut)-len("…"), len(s)))
	return cut
}

// workerContainer names the sandbox pod's worker container, whose env a
// reattach reads back.
const workerContainer = "worker"

// taskGate is the gate of the project whose file names repository, the
// factory's for a seed project and the project's own otherwise, and the
// project's name, which a sandbox of the project carries as its label and
// the gate's policy admits it by. "", "" when no project's file names the
// repository.
func (r *session) taskGate(repository string) (gate, project string) {
	project, c, ok := r.cfg.Policy().ProjectOf(repository)
	if !ok {
		return "", ""
	}
	return kernel.Project{Name: project, Objects: c.Objects}.GateName(), project
}

// compactionModel is the model a session of task t on model, at step
// with the project's change, compacts its context on: the class its
// profile names (prompts.Profile.Compaction) on model's provider when
// t's classes in d list it, which the gateway then admits and books to
// t; "" keeps the session's own model.
func compactionModel(d policy.Document, t kernel.Task, step string, change policy.StepChange, model string) string {
	p, _ := prompts.ProfileOf(step, change)
	if p.Compaction == "" || !d.AllowsModel(t.RequiredCapabilities, p.Compaction) {
		return ""
	}
	return policy.OnAlias(model, p.Compaction)
}

func (r *session) workerPodSpec(t kernel.Task, s sessionSpec) map[string]any {
	tools := prompts.Offered(s.step, s.policy.Tools(t.RequiredCapabilities, t.Source, t.ToolImage), s.change)
	if s.report {
		// a report session's card restarts on no image
		tools = slices.DeleteFunc(tools, func(tool string) bool { return tool == policy.ToolRequestTool })
	}
	if !cuttable(t, s) {
		tools = slices.DeleteFunc(tools, func(tool string) bool { return tool == policy.ToolRequestCut })
	}
	toolsJSON, _ := json.Marshal(tools)
	var fit EnvFit
	env := []map[string]any{
		{"name": "TASK_ID", "value": t.ID},
		{"name": "SESSION_ID", "value": s.id},
		{"name": "REPOSITORY", "value": t.Repository},
		{"name": "REPO_SHA", "value": s.startRef},
		{"name": "BRANCH", "value": sessionfacts.TaskBranch(t)},
		{"name": "TOKEN_FILE", "value": "/var/run/secrets/tokens/gateway"},
		{"name": "MODEL", "value": s.model},
		{"name": "STRONGER_MODEL", "value": r.cfg.Models.Stronger},
		{"name": "COMPACTION_MODEL", "value": compactionModel(s.policy, t, s.step, s.change, s.model)},
		{"name": "ANSWER_TOKENS", "value": strconv.Itoa(r.cfg.AnswerTokens)},
		{"name": "HEADROOM_TOKENS", "value": strconv.Itoa(r.cfg.HeadroomTokens)},
		{"name": "STEPS", "value": strconv.Itoa(s.policy.Limits.StepCap())},
		{"name": "MESSAGE_TOKEN_SHA256", "value": messageTokenHash(s.messageToken)},
		{"name": "FINDINGS", "value": fit.List("FINDINGS", labelledFindings(s.findings, s.reviewFindings), maxCarriedFindings, true, "oldest", "findings")},
		{"name": "ANSWERS", "value": fit.List("ANSWERS", s.answers, MaxCarriedAnswers, false, "oldest", "answers to the escalations")},
		{"name": "POSTER_INFO", "value": fit.List("POSTER_INFO", s.posterInfo, MaxCarriedAnswers, true, "oldest", "answers of the issue's author")},
		{"name": "TOOLS", "value": string(toolsJSON)},
		{"name": "AUTHOR", "value": t.Author},
		{"name": "AUTHOR_STANDING", "value": cmp.Or(s.standing, AuthorStanding(t))},
		// each of these opencode fetches phones home past the egress
		// allowlist and stalls on the drop, whatever image the pod runs
		{"name": "OPENCODE_DISABLE_AUTOUPDATE", "value": "1"},
		{"name": "OPENCODE_DISABLE_MODELS_FETCH", "value": "1"},
		{"name": "OPENCODE_DISABLE_LSP_DOWNLOAD", "value": "1"},
	}
	if s.startWip {
		env = append(env, map[string]any{"name": "START_WIP", "value": "1"})
	}
	cloneEnv := []map[string]any{
		{"name": "MODE", "value": "clone"},
		{"name": "REPO_URL", "value": r.repoURL(s.repo)},
		{"name": "REPO_SHA", "value": s.startRef},
		{"name": "BRANCH", "value": sessionfacts.TaskBranch(t)},
		{"name": "REPO_TOKEN", "valueFrom": map[string]any{
			"secretKeyRef": map[string]any{"name": "task-git", "key": "REPO_TOKEN"}}},
	}
	if into := t.MergesInto(); into != kernel.MainBranch {
		env = append(env, map[string]any{"name": "MERGES_INTO", "value": into})
		cloneEnv = append(cloneEnv, map[string]any{"name": "MERGES_INTO", "value": into})
	}
	if also := mergesAlso(t); also != "" {
		env = append(env, map[string]any{"name": "MERGES_ALSO", "value": also})
	}
	if s.docs != (kernel.Repo{}) {
		cloneEnv = append(cloneEnv, map[string]any{"name": "DOCS_URL", "value": r.repoURL(s.docs)})
		env = append(env, map[string]any{"name": "DOCS_DIR", "value": "/workspace/docs"})
	}
	// a sandbox companion is cloned read-only like the documents, every
	// file of it (a companion is code and config, not documents); the URL
	// list goes to the clone container alone, the worker reads the clones
	var companionURLs, companionDirs []string
	for _, c := range s.companions {
		if !c.Sandbox {
			continue
		}
		owner, name, _ := strings.Cut(c.Repository, "/")
		companionURLs, companionDirs = append(companionURLs, r.repoURL(kernel.Repo{Owner: owner, Name: name})), append(companionDirs, "/workspace/companions/"+name)
	}
	if len(companionURLs) > 0 {
		cloneEnv = append(cloneEnv, map[string]any{"name": "COMPANIONS", "value": strings.Join(companionURLs, " ")})
		env = append(env, map[string]any{"name": "COMPANION_DIRS", "value": strings.Join(companionDirs, " ")})
	}
	if s.pull != 0 {
		cloneEnv = append(cloneEnv, map[string]any{"name": "PULL", "value": strconv.FormatInt(s.pull, 10)})
	}
	if t.PRNumber != 0 {
		cloneEnv = append(cloneEnv, map[string]any{"name": "TASK_PR", "value": strconv.FormatInt(t.PRNumber, 10)})
	}
	env = append(env, map[string]any{"name": "STEP", "value": s.step})
	if c := s.change; len(c.RemoveTools)+len(c.AddSkills)+len(c.RemoveSkills) > 0 {
		change, _ := json.Marshal(c)
		env = append(env, map[string]any{"name": "STEP_CHANGE", "value": string(change)})
	}
	if s.report {
		env = append(env, map[string]any{"name": "MODE", "value": "report"})
		if s.guide != "" {
			env = append(env, map[string]any{"name": "REPORT_GUIDE", "value": fit.text("REPORT_GUIDE", s.guide, "the report's guide")})
		}
		if len(s.branches) > 0 {
			cloneEnv = append(cloneEnv, map[string]any{"name": "PUSH_URL", "value": r.repoURL(r.forgejo.Fork(s.repo))})
		}
	} else {
		fork := r.repoURL(r.forgejo.Fork(s.repo))
		cloneEnv = append(cloneEnv, map[string]any{"name": "PUSH_URL", "value": fork})
		env = append(env, map[string]any{"name": "PUSH_URL", "value": fork})
	}
	if len(s.branches) > 0 {
		cloneEnv = append(cloneEnv, map[string]any{"name": "BRANCHES", "value": strings.Join(s.branches, " ")})
	}
	if s.parent != "" {
		env = append(env, map[string]any{"name": "PARENT_SESSION_ID", "value": s.parent})
	}
	if s.facts != "" {
		env = append(env, map[string]any{"name": "FACTS", "value": s.facts})
	}
	if s.cardRole != "" {
		env = append(env, map[string]any{"name": "CARD_ROLE", "value": s.cardRole})
	}
	if len(s.directories) > 0 {
		env = append(env, map[string]any{"name": "DIRECTORIES", "value": fit.List("DIRECTORIES", s.directories, len(s.directories), false, "last", "directories")})
	}
	// the worker's migration-name guard reads these (roadmap 186), where
	// the guide's naming sentence used to be
	if globs := s.policy.Risk.MigrationGlobs(); len(globs) > 0 {
		globsJSON, _ := json.Marshal(globs)
		env = append(env, map[string]any{"name": "MIGRATION_GLOBS", "value": string(globsJSON)})
	}
	if len(s.pins) > 0 {
		pinsJSON, _ := json.Marshal(s.pins)
		env = append(env, map[string]any{"name": "PIN_FILES", "value": string(pinsJSON)})
	}
	if r.cfg.OTLPEndpoint != "" {
		env = append(env, map[string]any{"name": "OTEL_EXPORTER_OTLP_ENDPOINT", "value": r.cfg.OTLPEndpoint})
	}
	if len(fit.Notes) > 0 {
		notes, _ := json.Marshal(fit.Notes)
		env = append(env, map[string]any{"name": "LEFT_OUT", "value": string(notes)})
	}
	if s.image != nil {
		manifest, _ := json.Marshal(s.image)
		env = append(env, map[string]any{"name": "IMAGE_MANIFEST", "value": string(manifest)})
	}
	// the project's gate, which the agent's kubectl and git read through
	gate, project := r.taskGate(t.Repository)
	service := kernel.GateService(gate)
	env = append(env,
		map[string]any{"name": "GATE_KUBE", "value": "http://" + net.JoinHostPort(service, strconv.Itoa(kernel.GateKubePort))},
		map[string]any{"name": "GATE_GIT", "value": "git://" + net.JoinHostPort(service, strconv.Itoa(kernel.GateGitPort))},
		map[string]any{"name": "GATE_NAMESPACES", "value": strings.Join(kernel.GateNamespaces(r.cfg.Policy().Tree, gate), " ")})
	// where `bash check test` writes its report and a test its artifacts,
	// so an agent runs a test by the gate's command with no set-up
	env = append(env,
		map[string]any{"name": "CHECK_REPORT", "value": "/tmp/check/report.xml"},
		map[string]any{"name": "CHECK_ARTIFACTS", "value": "/tmp/check/artifacts"})
	pod := r.sandboxPodSpec(t, s.step, r.sandboxImage(t), s.cache, env, true)
	// the gate's policy admits the pod by the project's label
	pod["metadata"].(map[string]any)["labels"].(map[string]string)[kube.ProjectLabel] = project
	// the clone init container alone holds the read token: the agent's
	// container gets the clone in the workspace and no token (the push
	// token reaches the worker on POST /push once the agent is dead). It
	// runs the factory's image, as a project image's content is agents'.
	spec := pod["spec"].(map[string]any)
	clone := maps.Clone(spec["containers"].([]any)[0].(map[string]any))
	clone["name"] = "clone"
	clone["image"] = r.cfg.WorkerImage
	clone["env"] = cloneEnv
	clone["volumeMounts"] = []any{map[string]any{"name": "workspace", "mountPath": "/workspace"}, harnessMount()}
	spec["initContainers"] = append(spec["initContainers"].([]any), clone)
	if s.node != "" {
		spec["affinity"] = kube.PinnedTo(s.node)
		if s.cordoned {
			spec["tolerations"] = []any{map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"}}
		}
	}
	return pod
}

// TrackNeed is what the session pods of a card on track request of a node:
// the largest request of any step the track can run, field by field. A
// track that names no steps needs what an unmeasured step does.
func (r *session) TrackNeed(track string) kube.PodNeed {
	need := r.sessionNeed("")
	if steps := trackSteps(track); len(steps) > 0 {
		need = kube.PodNeed{}
		for _, step := range steps {
			n := r.sessionNeed(step)
			need = kube.PodNeed{Storage: max(need.Storage, n.Storage), CPU: max(need.CPU, n.CPU), Memory: max(need.Memory, n.Memory)}
		}
	}
	return need
}

func (r *session) sessionNeed(step string) kube.PodNeed {
	return PodNeedOf(r.sandboxPodSpec(kernel.Task{}, step, "", "cache", nil, true))
}

// SessionNamespace is the namespace of the pods of task id's sessions.
func (r *session) SessionNamespace(taskID string) string { return r.agentNamespace(taskID) }

// sandboxImage is the image t's sandbox pods run: the one its latest
// sandbox resolved, the factory's before any did.
func (r *session) sandboxImage(t kernel.Task) string {
	return cmp.Or(t.ImageDigest, r.cfg.WorkerImage)
}

// harnessCopy fills the pod's harness volume from the factory's image
// (WORKER_IMAGE): agent-worker, opencode, codemap and the opencode bake,
// which the worker runs from /factory whatever image it runs on.
const harnessCopy = "mkdir -p /factory/bin && cp /usr/local/bin/agent-worker /usr/local/bin/opencode /usr/local/bin/codemap /factory/bin/ && cp -a /opt/opencode-home /factory/"

// harnessMount is the harness volume in every container but the one that
// fills it: read-only, as the agent runs as the worker's uid.
func harnessMount() map[string]any {
	return map[string]any{"name": "harness", "mountPath": "/factory", "readOnly": true}
}

// sandboxSecurityContext confines each container of a sandbox pod.
func sandboxSecurityContext() map[string]any {
	return map[string]any{
		"runAsNonRoot":             true,
		"runAsUser":                worker.SandboxUID,
		"runAsGroup":               worker.SandboxUID,
		"allowPrivilegeEscalation": false,
		"capabilities":             map[string]any{"drop": []any{"ALL"}},
		"readOnlyRootFilesystem":   true,
	}
}

// sandboxPodSpec is a gVisor worker pod in the task namespace running
// image, its harness copied in first from the factory's image; only an
// agent session gets the gateway token, and cache names the project's
// shared cache claim ("" none). Every sandbox pod carries the
// worker label the egress policy selects: without it no policy would
// confine its egress.
func (r *session) sandboxPodSpec(t kernel.Task, step, image, cache string, env []map[string]any, gatewayToken bool) map[string]any {
	pullSecrets := []any{}
	if r.cfg.PullSecret != "" {
		pullSecrets = append(pullSecrets, map[string]any{"name": r.cfg.PullSecret})
	}
	mounts := []any{
		map[string]any{"name": "workspace", "mountPath": "/workspace"},
		map[string]any{"name": "home", "mountPath": "/home/worker"},
		map[string]any{"name": "tmp", "mountPath": "/tmp"},
		harnessMount(),
	}
	volumes := []any{
		map[string]any{"name": "workspace", "emptyDir": map[string]any{"sizeLimit": "4Gi"}},
		map[string]any{"name": "home", "emptyDir": map[string]any{"sizeLimit": "1Gi"}},
		// the agent runs the checks CI runs, and runs them several at
		// once: each pg-test.sh server takes over a GiB, and 4 GiB
		// evicted sessions with their unpushed work
		map[string]any{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "8Gi"}},
		map[string]any{"name": "harness", "emptyDir": map[string]any{"sizeLimit": "1Gi"}},
	}
	if gatewayToken {
		mounts = append(mounts, map[string]any{"name": "gateway-token", "mountPath": "/var/run/secrets/tokens", "readOnly": true})
		volumes = append(volumes, map[string]any{"name": "gateway-token", "projected": map[string]any{
			"sources": []any{map[string]any{
				"serviceAccountToken": map[string]any{
					"path":              "gateway",
					"audience":          "factory-gateway",
					"expirationSeconds": 3600,
				},
			}},
		}})
	}
	if cache != "" {
		mounts, volumes = append(mounts, kube.CacheMounts...), append(volumes, kube.CacheVolumes(cache)...)
		env = append(env, kube.CacheEnv...)
	}
	// the worker probes the sandbox's egress before the repository's code
	// runs, in a session and in a reproduction alike (roadmap 42)
	env = append(env,
		map[string]any{"name": "GATEWAY_URL", "value": r.cfg.GatewayURL},
		map[string]any{"name": "EGRESS_CANARY", "value": r.cfg.EgressCanary},
		map[string]any{"name": "EGRESS_DIRECT_IP", "value": r.cfg.EgressDirectIP},
		// every go test in the session is bounded the way bash check is (#1542,
		// #1543): two test binaries at once and a heap soft limit under half
		// the pod's memory limit, so the command the agent types cannot exceed
		// the pod's memory. GOFLAGS must keep -mod=mod, the image's value a
		// pod env would otherwise override.
		map[string]any{"name": "GOFLAGS", "value": "-mod=mod -p=2"},
		map[string]any{"name": "GOMEMLIMIT", "value": sandboxGoMemLimit})
	labels := map[string]string{"app.kubernetes.io/name": "opencode-worker", "factory.ai/task": t.ID}
	requests := sessionDefault
	if step != "" {
		labels["factory.ai/step"] = step
	}
	if prompts.SmallSession(step) {
		requests = sessionSmall
	}
	pod := map[string]any{
		"metadata": map[string]any{"labels": labels},
		"spec": map[string]any{
			"restartPolicy":                "Never",
			"runtimeClassName":             "gvisor",
			"serviceAccountName":           "task-" + t.ID,
			"automountServiceAccountToken": false,
			"securityContext": map[string]any{
				"seccompProfile": map[string]any{"type": "RuntimeDefault"},
			},
			"imagePullSecrets":              pullSecrets,
			"terminationGracePeriodSeconds": int(workerTerminationGrace / time.Second),
			// FQDN service names resolve on the first query; search-path
			// expansions would be refused by the DNS allowlist
			"dnsConfig": map[string]any{"options": []any{map[string]any{"name": "ndots", "value": "1"}}},
			"initContainers": []any{map[string]any{
				"name":    "harness",
				"image":   r.cfg.WorkerImage,
				"command": []any{"/bin/sh", "-c", harnessCopy},
				"resources": map[string]any{
					"requests": requests,
					"limits":   sandboxLimits,
				},
				"volumeMounts":             []any{map[string]any{"name": "harness", "mountPath": "/factory"}},
				"securityContext":          sandboxSecurityContext(),
				"terminationMessagePolicy": "FallbackToLogsOnError",
			}},
			"containers": []any{map[string]any{
				"name":    workerContainer,
				"image":   image,
				"command": []any{"/bin/sh", "-c", kube.CacheUmaskSh, "/factory/bin/agent-worker"},
				"env":     env,
				"resources": map[string]any{
					"requests": requests,
					"limits":   sandboxLimits,
				},
				"volumeMounts":    mounts,
				"securityContext": sandboxSecurityContext(),
			}},
			"volumes": volumes,
		},
	}
	if r.cfg.PriorityClass != "" {
		pod["spec"].(map[string]any)["priorityClassName"] = r.cfg.PriorityClass
	}
	return pod
}

// ForgejoHTTPEgress admits the in-cluster Forgejo's HTTP port: an egress
// rule of a CI-style namespace's Cilium policy, as are FQDNEgress, hosts by
// name on 443, and DNSEgress, kube-dns for exactly the names in dns.
func ForgejoHTTPEgress() map[string]any {
	return map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "forgejo",
				"k8s:app.kubernetes.io/name":      "forgejo",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "3000", "protocol": "TCP"}},
		}},
	}
}

// AthensEgress admits the factory's Go module proxy (infra
// k8s/platform/athens) on its HTTP port: every sandbox and the CI runner
// fetch Go modules from it, never from the public proxy, whose downloads
// storage.googleapis.com serves.
func AthensEgress() map[string]any {
	return map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "platform",
				"k8s:app.kubernetes.io/name":      "athens",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "3000", "protocol": "TCP"}},
		}},
	}
}

// gateEgress admits a project's gate to a sandbox of the project: the
// Service gate of the gate's namespace, on the kubectl proxy and the git
// daemon ports.
func gateEgress(gate string) map[string]any {
	return map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": kernel.GateNamespace(gate),
				"k8s:app.kubernetes.io/name":      "gate",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{
				map[string]any{"port": strconv.Itoa(kernel.GateKubePort), "protocol": "TCP"},
				map[string]any{"port": strconv.Itoa(kernel.GateGitPort), "protocol": "TCP"},
			},
		}},
	}
}

// workerEgressSpec is the sandbox network policy (architecture 6.4, research
// Q4) of a task of the project whose gate is gate: default-deny egress for
// workers, a hard deny to the cloud metadata address, and exactly six
// allows: the model gateway's port, the project's own gate (the read gate,
// gate/gate.sh) on its kubectl proxy and git daemon ports, Forgejo's
// HTTP port, the factory's Go module proxy (infra k8s/platform/athens) on
// its HTTP port, the image's registries by name on 443 (the factory
// image's is the npm registry: the image carries the Go toolchain and
// Node, and a registry joins by name with the toolchain that needs it; a
// project image's are its egress), and kube-dns for exactly those
// names. No sandbox reaches another project's gate. DNS is allowlisted by
// name because an open resolver is itself an exfiltration channel. No other
// registry is reachable. opencode's first-run npm install (its
// @opencode-ai/plugin dependency) is baked into the image at build time
// from opencode-plugin/'s checked-in lockfile, so opencode itself never
// installs at runtime. Workers reach Forgejo through its in-cluster
// service, not the public host: in-cluster DNS answers that host with the
// gateway ClusterIP, which Cilium's toFQDNs cannot authorize (the envoy
// fronting it answers 403), while the service path is identity-scoped.
// The live gateway pods carry the plain `app` label, not
// app.kubernetes.io/name. Its one ingress admits factoryd on the worker's
// message port; every other ingress is denied.
func (r *session) workerEgressSpec(registries, leased []string, gate string) map[string]any {
	dnsNames := []any{}
	for _, name := range sandboxNames(r.cfg, registries) {
		dnsNames = append(dnsNames, map[string]any{"matchName": name})
	}
	egress := []any{
		map[string]any{
			"toEndpoints": []any{map[string]any{
				"matchLabels": map[string]string{
					"k8s:io.kubernetes.pod.namespace": "factory",
					"app":                             "factory-gateway",
				},
			}},
			"toPorts": []any{map[string]any{
				"ports": []any{map[string]any{"port": "8081", "protocol": "TCP"}},
			}},
		},
		ForgejoHTTPEgress(),
		AthensEgress(),
	}
	if gate != "" {
		dnsNames = append(dnsNames, map[string]any{"matchName": kernel.GateService(gate)})
		egress = append(egress, gateEgress(gate))
	}
	// an empty toFQDNs would admit 443 to every destination
	if len(registries) > 0 {
		toFQDNs := []any{}
		for _, host := range registries {
			toFQDNs = append(toFQDNs, map[string]any{"matchName": host})
		}
		egress = append(egress, map[string]any{
			"toFQDNs": toFQDNs,
			"toPorts": []any{map[string]any{
				"ports": []any{map[string]any{"port": "443", "protocol": "TCP"}},
			}},
		})
	}
	egress = append(egress, map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "kube-system",
				"k8s:k8s-app":                     "kube-dns",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "53", "protocol": "ANY"}},
			"rules": map[string]any{"dns": dnsNames},
		}},
	})
	spec := map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": "opencode-worker"},
		},
		// the one ingress: factoryd's messages into the running session
		"ingress": []any{map[string]any{
			"fromEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": r.cfg.FactoryNamespace,
				"app":                             "factoryd",
			}}},
			"toPorts": []any{map[string]any{
				"ports": []any{map[string]any{"port": strconv.Itoa(harness.MessagePort), "protocol": "TCP"}},
			}},
		}},
		"egressDeny": []any{
			map[string]any{"toCIDR": []string{"169.254.169.254/32"}},
		},
		"egress": egress,
	}
	if r.cfg.OTLPEndpoint != "" {
		spec["egress"] = append(spec["egress"].([]any), map[string]any{
			"toEndpoints": []any{map[string]any{
				"matchLabels": map[string]string{
					"k8s:io.kubernetes.pod.namespace": "platform",
					"app.kubernetes.io/instance":      "signoz",
					"app.kubernetes.io/component":     "otel-collector",
				},
			}},
			"toPorts": []any{map[string]any{
				"ports": []any{map[string]any{"port": "4318", "protocol": "TCP"}},
			}},
		})
	}
	for _, ip := range leased {
		spec["egress"] = append(spec["egress"].([]any), leasedServerRule(ip))
	}
	return spec
}

// leasedServerRule admits SSH to one commissioned server: toCIDR and
// toPorts in one rule item, so the port applies to that address only.
func leasedServerRule(ipv4 string) map[string]any {
	return map[string]any{
		"toCIDR": []string{ipv4 + "/32"},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "22", "protocol": "TCP"}},
		}},
	}
}
