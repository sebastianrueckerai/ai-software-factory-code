package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing/iotest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// fakeKube scripts the Kubernetes seam: pods are created with a phase and a
// log body; everything else is recorded for assertions.
type fakeKube struct {
	mu           sync.Mutex
	namespaces   map[string]map[string]string // name → labels
	terminating  map[string]bool              // name → metadata.deletionTimestamp is set
	pods         map[string]*fakePod
	podOrder     []*fakePod // creation order; entries survive deletion
	deletedPods  []string
	deletedNs    []string
	secrets      map[string]map[string]string // ns/name → data
	secretTypes  map[string]string            // ns/name → type
	sourceData   map[string]map[string]string // read-only source secrets
	cnps         map[string]map[string]any    // ns/name → spec
	createdNs    map[string]map[string]string // survives deletion
	objects      map[string]map[string]any    // Create path → object
	saErr        error                        // injected CreateServiceAccount failure
	applyErr     error                        // injected ApplyCiliumNetworkPolicy failure
	getErr       map[string]error             // ns/name → injected GetSecretData failure
	statusErr    map[string]error             // ns/name → injected PodStatus failure
	initFinished map[string]time.Time         // ns/name → the first init container's successful finish
	onDeletePod  func()                       // runs on every DeletePod
	nodes        []kube.NodeStorage           // the cluster's nodes; nil is one node nothing fills
	unplaced     []kube.UnplacedPod           // pods no node holds
	nodesErr     error                        // injected NodeStorage failure
	nodeReads    int                          // NodeStorage calls
	ops          []string                     // namespace deletions and pod creations, in order
	applies      []string                     // ns/name of every applied CNP, in order
	onCreatePod  func()                       // runs on every CreatePod, under mu
	createPodErr error                        // injected CreatePod failure
	onDiagnosis  func()                       // runs on every PodDiagnosis, under mu
	// keepDeleted keeps a deleted pod readable after its exit, as one
	// whose deletion the API server has not completed yet
	keepDeleted bool
	nsDelay     time.Duration // every CreateNamespace takes this long
	pvs         []kube.PersistentVolume
	deletedPVs  []string
	claims      map[string][]kube.VolumeClaim  // namespace → its volume claims
	cronJobs    map[string][]kube.CronJobState // namespace → its CronJobs and ScheduledBackups
	deployments map[string]string              // ns/name → Deployment JSON
	events      map[string]string              // ns/pod → its newest event
	podEvents   map[string][]kube.PodEvent     // ns/pod → its events, oldest first
	nodeStates  map[string]kube.NodeState      // node name → its state; a missing one is ErrNotFound
	stateReads  int                            // NodeState calls
	servicePods map[string][]kube.ServicePod   // ns/selector → its pods
	cronJobsErr map[string]error               // "<kind> <namespace>" → injected failure of its read
	tokenTaken  chan struct{}                  // closed when a worker endpoint took a push token
	gate        chan struct{}                  // closed by a test to let a log go on past gateLogs
	gate2       chan struct{}                  // closed by a test to let a log go on past gate2Logs
	takeToken   sync.Once
	nextLogs    []string // the log bodies the next created pods take at their creation, in order
}

// hangLogs in a pod's log body holds the stream there until the reader's
// context ends: a worker that runs on without output.
const hangLogs = "<hang>"

type fakePod struct {
	ns, name string
	phase    string
	wait     kube.PodWait // what its container waits in
	// logEnded is a phase Succeeded set by the scripted log's end: that
	// log ends at once, before the runner has handled its lines, while a
	// live pod's container runs on as they are read, so PodIP still
	// answers for it
	logEnded        bool
	reason, message string // status.reason, status.message (Evicted's)
	logs            string
	logsReady       chan struct{} // closed when the body is assigned
	spec            map[string]any
	opens           int           // log streams opened
	deleted         bool          // deletion requested, grace period running
	term            chan struct{} // closed at the deletion: the worker's SIGTERM
	conditions      []kube.PodCondition
	containers      []kube.ContainerState // init containers first, as PodDiagnosis reads them
	uid, node       string                // metadata.uid, spec.nodeName
	started         time.Time             // status.startTime
}

func newFakeKube() *fakeKube {
	return &fakeKube{
		namespaces:  map[string]map[string]string{},
		terminating: map[string]bool{},
		pods:        map[string]*fakePod{},
		secrets:     map[string]map[string]string{},
		secretTypes: map[string]string{},
		sourceData:  map[string]map[string]string{},
		cnps:        map[string]map[string]any{},
		createdNs:   map[string]map[string]string{},
		objects:     map[string]map[string]any{},
		tokenTaken:  make(chan struct{}),
		gate:        make(chan struct{}),
		gate2:       make(chan struct{}),
	}
}

func (k *fakeKube) CreateNamespace(ctx context.Context, name string, labels map[string]string) error {
	time.Sleep(k.nsDelay)
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.namespaces[name]; ok {
		return kube.ErrAlreadyExists
	}
	delete(k.terminating, name) // a recreated namespace has no deletionTimestamp
	k.namespaces[name] = labels
	k.createdNs[name] = labels
	return nil
}

func (k *fakeKube) DeleteNamespace(ctx context.Context, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.namespaces[name]; !ok {
		return kernel.ErrNotFound
	}
	delete(k.namespaces, name)
	k.deletedNs = append(k.deletedNs, name)
	k.ops = append(k.ops, "delete namespace "+name)
	for key, p := range k.pods {
		if strings.HasPrefix(key, name+"/") {
			delete(k.pods, key)
			if !p.deleted {
				k.deletedPods = append(k.deletedPods, key)
			}
		}
	}
	return nil
}

func (k *fakeKube) NamespacesByLabel(ctx context.Context, key, value string) ([]string, error) {
	nsList, err := k.ListNamespacesByLabel(ctx, key, value)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(nsList))
	for _, ns := range nsList {
		names = append(names, ns.Name)
	}
	return names, nil
}

func (k *fakeKube) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.UnplacedPod, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.nodeReads++
	if k.nodes == nil && k.nodesErr == nil {
		return []kube.NodeStorage{{Name: "n1", Allocatable: 1 << 50, AllocatableCPU: 1 << 40, AllocatableMemory: 1 << 50}}, nil, nil
	}
	nodes, unplaced := slices.Clone(k.nodes), slices.Clone(k.unplaced)
	// the pods it created count as the cluster counts them: on the node a
	// pod is pinned to, else no node holds it yet
	for _, p := range k.podOrder {
		if p.deleted || p.spec == nil || p.phase == "Succeeded" || p.phase == "Failed" {
			continue
		}
		need := podNeedOf(p.spec)
		i := slices.IndexFunc(nodes, func(n kube.NodeStorage) bool { return n.Name == pinnedTo(p.spec) })
		if i < 0 {
			unplaced = append(unplaced, kube.UnplacedPod{Pod: p.ns + "/" + p.name, Need: need})
			continue
		}
		nodes[i].Requested += need.Storage
		nodes[i].RequestedCPU += need.CPU
		nodes[i].RequestedMemory += need.Memory
		nodes[i].Pods = append(nodes[i].Pods, p.ns+"/"+p.name)
	}
	return nodes, unplaced, k.nodesErr
}

// pinnedTo is the node pod's required node affinity pins it to, "" for none.
func pinnedTo(pod map[string]any) string {
	terms, _ := pod["spec"].(map[string]any)["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)
	if len(terms) != 1 {
		return ""
	}
	return terms[0].(map[string]any)["matchFields"].([]any)[0].(map[string]any)["values"].([]any)[0].(string)
}

// ListNamespacesByLabel reports the deletion state fakeKube's namespaces
// carry: InClusterKube decodes metadata.deletionTimestamp, and reconcile is
// the caller that needs it.
func (k *fakeKube) ListNamespacesByLabel(ctx context.Context, key, value string) ([]kube.NamespaceInfo, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []kube.NamespaceInfo
	for name, labels := range k.namespaces {
		v, ok := labels[key]
		if value == "" && ok || v == value {
			out = append(out, kube.NamespaceInfo{Name: name, Terminating: k.terminating[name], Labels: maps.Clone(labels)})
		}
	}
	slices.SortFunc(out, func(a, b kube.NamespaceInfo) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (k *fakeKube) CreateServiceAccount(ctx context.Context, namespace, name string) error {
	return k.saErr
}

func (k *fakeKube) CreateSecret(ctx context.Context, namespace, name, secretType string, stringData map[string]string) error {
	if secretType == "" {
		secretType = "Opaque"
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.secrets[namespace+"/"+name] = stringData
	k.secretTypes[namespace+"/"+name] = secretType
	return nil
}

func (k *fakeKube) GetSecretData(ctx context.Context, namespace, name string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err, ok := k.getErr[namespace+"/"+name]; ok {
		return nil, err
	}
	if data, ok := k.sourceData[namespace+"/"+name]; ok {
		return data, nil
	}
	if data, ok := k.secrets[namespace+"/"+name]; ok {
		return data, nil
	}
	return nil, kernel.ErrNotFound
}

func (k *fakeKube) CreateCiliumNetworkPolicy(ctx context.Context, namespace, name string, spec map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cnps[namespace+"/"+name] = spec
	return nil
}

func (k *fakeKube) ApplyCiliumNetworkPolicy(ctx context.Context, namespace, name string, spec map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.namespaces[namespace]; !ok {
		return kernel.ErrNotFound
	}
	if k.applyErr != nil {
		return k.applyErr
	}
	k.cnps[namespace+"/"+name] = spec
	k.applies = append(k.applies, namespace+"/"+name)
	return nil
}

func (k *fakeKube) CiliumNetworkPolicySpec(ctx context.Context, namespace, name string) (map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	spec, ok := k.cnps[namespace+"/"+name]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return spec, nil
}

func (k *fakeKube) Create(ctx context.Context, path string, obj map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.objects[path] = obj
	return nil
}

// CreatePod refuses a pod in a namespace that does not exist or is being
// deleted, as the API server does.
func (k *fakeKube) CreatePod(ctx context.Context, namespace, name string, pod map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.namespaces[namespace]; !ok {
		return fmt.Errorf("%w: namespace %s", kernel.ErrNotFound, namespace)
	}
	if k.terminating[namespace] {
		return fmt.Errorf("%w: namespace %s is being terminated", kube.ErrForbidden, namespace)
	}
	if _, ok := k.pods[namespace+"/"+name]; ok {
		return kube.ErrAlreadyExists
	}
	if k.createPodErr != nil {
		return k.createPodErr
	}
	p := &fakePod{ns: namespace, name: name, phase: "Running", logsReady: make(chan struct{}), spec: pod, term: make(chan struct{})}
	if len(k.nextLogs) > 0 {
		p.script(k.nextLogs[0])
		k.nextLogs = k.nextLogs[1:]
	}
	k.pods[namespace+"/"+name] = p
	k.podOrder = append(k.podOrder, p)
	k.ops = append(k.ops, "create pod "+namespace+"/"+name)
	if k.onCreatePod != nil {
		k.onCreatePod()
	}
	return nil
}

func (k *fakeKube) DeletePod(ctx context.Context, namespace, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	p, ok := k.pods[namespace+"/"+name]
	if !ok || p.deleted {
		return kernel.ErrNotFound
	}
	k.deletedPods = append(k.deletedPods, namespace+"/"+name)
	if k.onDeletePod != nil {
		k.onDeletePod()
	}
	close(p.term)
	// a worker whose log is cut, goes on after its SIGTERM or is not written
	// yet is still inside its grace period: the pod stays until the rest of
	// its log has been read
	if (!logsWritten(p) || strings.Contains(p.logs, cutLogs) || strings.Contains(p.logs, sigtermLogs)) && p.phase == "Running" {
		p.deleted = true
		return nil
	}
	delete(k.pods, namespace+"/"+name)
	return nil
}

// logsWritten says p's scripted log is written.
func logsWritten(p *fakePod) bool {
	select {
	case <-p.logsReady:
		return true
	default:
		return false
	}
}

func (k *fakeKube) PodInitFinished(ctx context.Context, namespace, name string) (time.Time, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	at, ok := k.initFinished[namespace+"/"+name]
	return at, ok, nil
}

func (k *fakeKube) PodStatus(ctx context.Context, namespace, name string) (string, int32, kube.PodWait, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err, ok := k.statusErr[namespace+"/"+name]; ok {
		return "", -1, kube.PodWait{}, err
	}
	p, ok := k.pods[namespace+"/"+name]
	if !ok {
		return "", -1, kube.PodWait{}, kernel.ErrNotFound
	}
	return p.phase, 0, p.wait, nil
}

// PodIP answers loopback for every existing pod that has not ended (as
// logEnded says): a test's worker endpoint listens there.
func (k *fakeKube) PodIP(ctx context.Context, namespace, name string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p, ok := k.pods[namespace+"/"+name]
	if !ok {
		return "", kernel.ErrNotFound
	}
	if err := kube.PodEnded(namespace, name, p.phase); err != nil && !p.logEnded {
		return "", err
	}
	return "127.0.0.1", nil
}

func (k *fakeKube) PodEnv(ctx context.Context, namespace, name, container string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p, ok := k.pods[namespace+"/"+name]
	if !ok || p.spec == nil {
		return nil, kernel.ErrNotFound
	}
	for _, c := range p.spec["spec"].(map[string]any)["containers"].([]any) {
		if c := c.(map[string]any); c["name"] == container {
			return containerEnv(c), nil
		}
	}
	return nil, kernel.ErrNotFound
}

func (k *fakeKube) PodDiagnosis(ctx context.Context, namespace, name string) (kube.PodDiagnosis, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.onDiagnosis != nil {
		k.onDiagnosis()
	}
	p, ok := k.pods[namespace+"/"+name]
	if !ok {
		return kube.PodDiagnosis{}, kernel.ErrNotFound
	}
	return kube.PodDiagnosis{Phase: p.phase, Reason: p.reason, Message: p.message, Conditions: p.conditions, Containers: p.containers,
		UID: p.uid, Node: p.node, StartedAt: p.started, Deleting: p.deleted}, nil
}

// PodLogTail serves the scripted body's last lines.
func (k *fakeKube) PodLogTail(ctx context.Context, namespace, name string, lines int) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p, ok := k.pods[namespace+"/"+name]
	if !ok {
		return "", kernel.ErrNotFound
	}
	all := strings.SplitAfter(p.logs, "\n")
	if all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	return strings.Join(all[max(0, len(all)-lines):], ""), nil
}

func (k *fakeKube) NewestPodEvent(ctx context.Context, namespace, name string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.events[namespace+"/"+name], nil
}

func (k *fakeKube) PodEvents(ctx context.Context, namespace, pod string) ([]kube.PodEvent, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.podEvents[namespace+"/"+pod]), nil
}

func (k *fakeKube) NodeState(ctx context.Context, name string) (kube.NodeState, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stateReads++
	n, ok := k.nodeStates[name]
	if !ok {
		return kube.NodeState{}, kernel.ErrNotFound
	}
	return n, nil
}

func (k *fakeKube) Nodes(ctx context.Context) ([]kube.NodeState, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.SortedFunc(maps.Values(k.nodeStates), func(a, b kube.NodeState) int { return strings.Compare(a.Name, b.Name) }), nil
}

// ServicePods serves the pods scripted for namespace and selector, or else
// the namespace's pods whose labels hold every k=v of the selector, a
// deleted one among them until it is gone.
func (k *fakeKube) ServicePods(ctx context.Context, namespace, selector string) ([]kube.ServicePod, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if pods, ok := k.servicePods[namespace+"/"+selector]; ok {
		return slices.Clone(pods), nil
	}
	var out []kube.ServicePod
	for _, p := range k.podOrder {
		if p.ns != namespace || k.pods[p.ns+"/"+p.name] != p {
			continue
		}
		meta, _ := p.spec["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]string)
		if !slices.ContainsFunc(strings.Split(selector, ","), func(kv string) bool {
			key, value, _ := strings.Cut(kv, "=")
			return labels[key] != value
		}) {
			out = append(out, kube.ServicePod{Namespace: p.ns, Name: p.name, Phase: p.phase})
		}
	}
	return out, nil
}

// PodLog serves the scripted body; reading it to the end means the
// container exited (phase Succeeded, and a deleted pod goes).
func (k *fakeKube) PodLog(ctx context.Context, namespace, name string) (io.ReadCloser, error) {
	k.mu.Lock()
	p := k.pods[namespace+"/"+name]
	k.mu.Unlock()
	if p == nil {
		return nil, kernel.ErrNotFound
	}
	select {
	case <-p.logsReady:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	body := p.logs
	if before, after, ok := strings.Cut(body, cutLogs); ok {
		k.mu.Lock()
		p.opens++
		first := p.opens == 1
		k.mu.Unlock()
		if first {
			// the stream breaks here while the container runs on
			return io.NopCloser(strings.NewReader(before)), nil
		}
		body = before + after
	}
	r := heldLog(ctx, body, map[string]<-chan struct{}{hangLogs: nil, sigtermLogs: p.term, tokenLogs: k.tokenTaken, gateLogs: k.gate, gate2Logs: k.gate2})
	if rest, ok := strings.CutPrefix(body, trickleLogs); ok {
		r = iotest.HalfReader(strings.NewReader(rest))
	}
	return io.NopCloser(&exitReader{r: r, exited: func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		p.phase, p.logEnded = "Succeeded", true
		if p.deleted && !k.keepDeleted {
			delete(k.pods, namespace+"/"+name)
		}
	}}), nil
}

type exitReader struct {
	r      io.Reader
	exited func()
	done   bool
}

func (e *exitReader) Read(b []byte) (int, error) {
	n, err := e.r.Read(b)
	if err == io.EOF && !e.done {
		e.done = true
		e.exited()
	}
	return n, err
}

// trickleLogs before a log body serves it in small reads, as a live pod log
// arrives: the reader's buffer fills and is reused across lines.
const trickleLogs = "<trickle>"

// cutLogs in a log body breaks the first stream there while the container
// runs on; a reopened stream serves the whole body.
const cutLogs = "<cut>"

// sigtermLogs in a log body holds the stream there until the pod's
// deletion, then serves the rest: what the worker prints after its SIGTERM.
const sigtermLogs = "<sigterm>"

// tokenLogs in a log body holds the stream there until a worker endpoint
// took a push token: the worker waits for it before it pushes.
const tokenLogs = "<token>"

// gateLogs and gate2Logs in a log body hold the stream there until the
// test closes the fake's gate or gate2.
const (
	gateLogs  = "<gate>"
	gate2Logs = "<gate2>"
)

// heldLog serves body, holding the stream at each marker of holds until
// the marker's channel closes, a nil channel's until ctx ends.
func heldLog(ctx context.Context, body string, holds map[string]<-chan struct{}) io.Reader {
	var parts []io.Reader
	for {
		at, marker := len(body), ""
		for m := range holds {
			if i := strings.Index(body, m); i >= 0 && i < at {
				at, marker = i, m
			}
		}
		parts = append(parts, strings.NewReader(body[:at]))
		if marker == "" {
			return io.MultiReader(parts...)
		}
		parts = append(parts, holdReader{ctx, holds[marker]})
		body = body[at+len(marker):]
	}
}

type holdReader struct {
	ctx  context.Context
	open <-chan struct{}
}

func (r holdReader) Read([]byte) (int, error) {
	select {
	case <-r.open:
		return 0, io.EOF
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
}

// scriptPods assigns log bodies to the pods created from index start on,
// in creation order, and unblocks their log streams.
func (k *fakeKube) scriptPods(start int, bodies ...string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, body := range bodies {
		idx := start + i
		if idx >= len(k.podOrder) {
			break
		}
		k.podOrder[idx].script(body)
	}
}

// script assigns p's log body and unblocks its log streams.
func (p *fakePod) script(body string) {
	// the worker ends every line it prints
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	p.logs = body
	select {
	case <-p.logsReady:
	default:
		close(p.logsReady)
	}
}

func (k *fakeKube) podAt(i int) *fakePod {
	return k.podOrder[i]
}

func (k *fakeKube) PersistentVolumes(ctx context.Context) ([]kube.PersistentVolume, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.pvs), nil
}

func (k *fakeKube) DeletePersistentVolume(ctx context.Context, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.deletedPVs = append(k.deletedPVs, name)
	return nil
}

func (k *fakeKube) VolumeClaims(ctx context.Context, namespace string) ([]kube.VolumeClaim, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.claims[namespace]), nil
}

func (k *fakeKube) CronJobs(ctx context.Context, namespace string) ([]kube.CronJobState, error) {
	return k.jobsOf(kube.KindCronJob, namespace)
}

func (k *fakeKube) ScheduledBackups(ctx context.Context, namespace string) ([]kube.CronJobState, error) {
	return k.jobsOf(kube.KindScheduledBackup, namespace)
}

func (k *fakeKube) Deployment(ctx context.Context, namespace, name string) (kube.Deployment, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	body, ok := k.deployments[namespace+"/"+name]
	if !ok {
		return kube.Deployment{}, fmt.Errorf("deployment %s/%s: %w", namespace, name, kernel.ErrNotFound)
	}
	var d kube.Deployment
	return d, json.Unmarshal([]byte(body), &d)
}

func (k *fakeKube) jobsOf(kind, namespace string) ([]kube.CronJobState, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.cronJobsErr[kind+" "+namespace]; err != nil {
		return nil, err
	}
	var out []kube.CronJobState
	for _, j := range k.cronJobs[namespace] {
		if j.Kind == kind {
			out = append(out, j)
		}
	}
	return out, nil
}

var _ kube.Kube = (*fakeKube)(nil)
