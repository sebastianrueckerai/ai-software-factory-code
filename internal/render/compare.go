package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"sigs.k8s.io/yaml"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

// maxValue bounds a value that a fact quotes, in characters, and maxAlike the
// facts of one plain type that one object gives.
const (
	maxValue = 300
	maxAlike = 12
)

// leaf is one difference of two objects. A nil side is absent. An entry of a
// list that has a name stands under [name] in the path.
type leaf struct {
	path          []string
	before, after any
}

func (l leaf) field() string { return strings.Join(l.path, "/") }

// differ gives each difference between a and b below at to emit.
func differ(at []string, a, b any, emit func(leaf)) {
	if reflect.DeepEqual(a, b) {
		return
	}
	x, xm := a.(map[string]any)
	y, ym := b.(map[string]any)
	if (xm || a == nil) && (ym || b == nil) && len(x)+len(y) > 0 {
		keys := maps.Clone(x)
		if keys == nil {
			keys = map[string]any{}
		}
		maps.Copy(keys, y)
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			differ(under(at, k), x[k], y[k], emit)
		}
		return
	}
	p, pl := a.([]any)
	q, ql := b.([]any)
	if (pl || a == nil) && (ql || b == nil) && len(p)+len(q) > 0 {
		differLists(at, p, q, emit)
		return
	}
	emit(leaf{at, a, b})
}

func under(at []string, k string) []string { return append(slices.Clip(at), k) }

// differLists compares lists by the names of their entries where every entry
// has one of its own, and as sets of entries otherwise. An order that changed
// is a difference too.
func differLists(at []string, a, b []any, emit func(leaf)) {
	p, pn := byName(a)
	q, qn := byName(b)
	if pn && qn {
		m := maps.Clone(p)
		maps.Copy(m, q)
		for _, name := range slices.Sorted(maps.Keys(m)) {
			differ(under(at, "["+name+"]"), p[name], q[name], emit)
		}
		names := func(l []any, other map[string]any) (out []any) {
			for _, e := range l {
				if name := e.(map[string]any)["name"].(string); other[name] != nil {
					out = append(out, name)
				}
			}
			return out
		}
		if x, y := names(a, q), names(b, p); !reflect.DeepEqual(x, y) {
			emit(leaf{under(at, "(order)"), x, y})
		}
		return
	}
	rest := slices.Clone(b)
	same := true
	for _, e := range a {
		if i := slices.IndexFunc(rest, func(r any) bool { return reflect.DeepEqual(r, e) }); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
			continue
		}
		same = false
		emit(leaf{under(at, "[]"), e, nil})
	}
	for _, e := range rest {
		same = false
		emit(leaf{under(at, "[]"), nil, e})
	}
	if same {
		emit(leaf{under(at, "(order)"), a, b})
	}
}

// byName are the entries of l by their names, false unless every entry is a map
// with a name that no other entry has.
func byName(l []any) (map[string]any, bool) {
	out := map[string]any{}
	for _, e := range l {
		m, _ := e.(map[string]any)
		name, ok := m["name"].(string)
		if !ok || name == "" || out[name] != nil {
			return nil, false
		}
		out[name] = m
	}
	return out, true
}

// sorter compares two builds by the policy's lists.
type sorter struct{ lists policy.RiskObjects }

func (s sorter) in(list []string, id string) bool {
	return slices.ContainsFunc(list, func(g string) bool { return policy.GlobMatch(g, id) })
}

func (s sorter) isBase(o object) bool {
	return s.in(s.lists.Base, o.id) || o.from != "" && s.in(s.lists.Base, o.from)
}

// compare gives the facts of the change from a to b.
func (s sorter) compare(a, b *build) []facts.Fact {
	keys := maps.Clone(a.objects)
	maps.Copy(keys, b.objects)
	var out []facts.Fact
	shown := map[string]map[[2]string]bool{} // by release, the two values of each change in the objects of its chart
	moved := map[string]bool{}               // the releases whose objects differ in more than a checksum
	for key, is := range b.objects {
		if is.from != "" && !moved[is.from] {
			moved[is.from] = slices.ContainsFunc(differences(a.objects[key], is), func(l leaf) bool { return !isChecksum(l) })
		}
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		was, had := a.objects[key]
		is, has := b.objects[key]
		if had && has {
			if by, now := was.part+was.from, is.part+is.from; by != now {
				// the old part deletes what it no longer holds
				t := facts.ChangesDelivery
				if holdsData(was) {
					t = facts.RemovesData
				}
				out = append(out, s.fact(was, is, leaf{[]string{"(applied by)"}, by, now}, t))
			}
			if reflect.DeepEqual(was.body, is.body) {
				continue
			}
		}
		out = append(out, s.object(was, is, had, has, moved[is.from])...)
		if has && is.from != "" {
			if shown[is.from] == nil {
				shown[is.from] = map[[2]string]bool{}
			}
			for _, l := range differences(was, is) {
				shown[is.from][[2]string{plainText(l.before), plainText(l.after)}] = true
			}
		}
	}
	// what a chart does with a value shows in its objects, as the same two
	// values. Any other changed value may still do something in the cluster
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		was, is := a.objects[key], b.objects[key]
		if !was.charted || !is.charted {
			continue
		}
		var found []facts.Fact
		before, after := child(was.body, "spec"), child(is.body, "spec")
		for _, field := range chartFields {
			differ([]string{"spec", field}, before[field], after[field], func(l leaf) {
				if !shown[is.id][[2]string{plainText(l.before), plainText(l.after)}] {
					found = append(found, s.fact(was, is, l, facts.ChangesDelivery))
				}
			})
		}
		out = append(out, s.fold(found)...)
	}
	return out
}

// plainText is v as a chart writes it into an object, whole: a text without
// quotes, and anything else as JSON.
func plainText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return "(absent)"
	}
	j, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(j)
}

// chartFields are the fields of a Helm release whose effect the objects of its
// chart show.
var chartFields = []string{"values", "postRenderers"}

// isChecksum tells whether l is a checksum/ annotation that had a SHA-256 and has
// another one. A chart computes it from the values or from another object, so it
// follows from a change that shows on its own.
func isChecksum(l leaf) bool {
	n := len(l.path)
	return n > 2 && l.path[n-2] == "annotations" && strings.HasPrefix(l.path[n-1], "checksum/") && isSHA256(l.before) && isSHA256(l.after)
}

func isSHA256(v any) bool {
	s, _ := v.(string)
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size
}

// object gives the facts of one object. moved: its release differs in more than
// a checksum.
func (s sorter) object(was, is object, had, has, moved bool) []facts.Fact {
	switch {
	case !has:
		t := facts.RemovesObject
		if holdsData(was) {
			t = facts.RemovesData
		}
		return []facts.Fact{s.fact(was, was, leaf{}, t)}
	case !had:
		out := []facts.Fact{s.fact(is, is, leaf{}, facts.AddsObject)}
		for _, l := range differences(object{}, is) {
			if t := s.typeOf(is, l); !plain[t] {
				out = append(out, s.fact(is, is, l, t))
			}
		}
		return s.fold(out)
	}
	var out []facts.Fact
	for _, l := range differences(was, is) {
		if s.harmless(was, is, l) || moved && isChecksum(l) && !s.isBase(was) && !s.isBase(is) {
			continue
		}
		out = append(out, s.fact(was, is, l, s.typeOf(is, l)))
	}
	return s.fold(out)
}

// plain are the types that say nothing about an object that is new as a whole.
var plain = map[facts.Type]bool{facts.ChangesField: true, facts.ChangesSetting: true, facts.ChangesConfig: true, facts.ChangesLabel: true,
	facts.ChangesResources: true, facts.ChangesCopies: true, facts.ChangesHealthCheck: true, facts.ChangesRun: true,
	facts.ChangesStorage: true, facts.ChangesDelivery: true}

// differences are those of two versions of one object.
func differences(was, is object) []leaf {
	var out []leaf
	a, b := was.body, is.body
	if was.charted && is.charted {
		a, b = withoutChartFields(a), withoutChartFields(b)
	}
	emit := func(l leaf) { out = append(out, l) }
	kind := is.kind()
	for _, k := range slices.Sorted(maps.Keys(merged(a, b))) {
		switch {
		case kind == "ConfigMap" && k == "data" && a[k] != nil && b[k] != nil:
			differData(child(a, k), child(b, k), emit)
		case kind == "CustomResourceDefinition" && k == "spec":
			x, y := child(a, k), child(b, k)
			for _, f := range slices.Sorted(maps.Keys(merged(x, y))) {
				if !reflect.DeepEqual(x[f], y[f]) {
					emit(leaf{[]string{k, f}, x[f], y[f]})
				}
			}
		default:
			differ([]string{k}, a[k], b[k], emit)
		}
	}
	return out
}

func merged(a, b map[string]any) map[string]any {
	m := map[string]any{}
	maps.Copy(m, a)
	maps.Copy(m, b)
	return m
}

func withoutChartFields(body map[string]any) map[string]any {
	spec := maps.Clone(child(body, "spec"))
	for _, f := range chartFields {
		delete(spec, f)
	}
	body = maps.Clone(body)
	body["spec"] = spec
	return body
}

// differData compares the files of a ConfigMap. Two versions of a YAML or JSON
// file are compared by their fields, and a file whose fields are all the same
// is one difference.
func differData(a, b map[string]any, emit func(leaf)) {
	for _, k := range slices.Sorted(maps.Keys(merged(a, b))) {
		if a[k] == b[k] {
			continue
		}
		at := []string{"data", k}
		x, y := fieldsOf(k, a[k]), fieldsOf(k, b[k])
		if x == nil || y == nil || reflect.DeepEqual(x, y) {
			emit(leaf{at, a[k], b[k]})
			continue
		}
		differ(at, x, y, emit)
	}
}

// fieldsOf reads the file name of a ConfigMap, nil when it is no YAML or JSON
// map.
func fieldsOf(name string, content any) any {
	s, ok := content.(string)
	if !ok || !slices.Contains([]string{".yaml", ".yml", ".json"}, path.Ext(name)) {
		return nil
	}
	j, err := yaml.YAMLToJSONStrict([]byte(s))
	if err != nil {
		return nil
	}
	m, err := decode(j)
	if err != nil || len(m) == 0 {
		return nil
	}
	return m
}

// fact is the fact of type t on l. It concerns the base layer when either
// version of the object does.
func (s sorter) fact(was, is object, l leaf, t facts.Type) facts.Fact {
	f := facts.Fact{Type: t, Object: is.id, Field: l.field(), Base: s.isBase(was) || s.isBase(is), Human: s.in(s.lists.Human, is.id)}
	if l.path == nil {
		return f
	}
	f.Before, f.After = show(l.before), show(l.after)
	if is.kind() == "Secret" && (l.path[0] == "data" || l.path[0] == "stringData") {
		for _, v := range []*string{&f.Before, &f.After} {
			if *v != "" {
				*v = "(secret)"
			}
		}
	}
	return f
}

// show is v as a fact quotes it, "" for an absent one.
func show(v any) string {
	var s string
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		if s = v; s == "" {
			return `""`
		}
	case json.Number:
		s = v.String()
	default:
		j, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		s = string(j)
	}
	if n := utf8.RuneCountInString(s); n > maxValue {
		return string([]rune(s)[:maxValue]) + fmt.Sprintf(" … (%d characters)", n)
	}
	return s
}

// fold joins the facts of one plain type past maxAlike into one that counts
// them: a new version of a chart changes a label on every object.
func (s sorter) fold(in []facts.Fact) []facts.Fact {
	count := map[facts.Type]int{}
	for _, f := range in {
		count[f.Type]++
	}
	var out []facts.Fact
	fields := map[facts.Type][]string{}
	for _, f := range in {
		if !plain[f.Type] || count[f.Type] <= maxAlike {
			out = append(out, f)
			continue
		}
		if fields[f.Type] = append(fields[f.Type], f.Field); len(fields[f.Type]) == count[f.Type] {
			f.Before, f.After = "", show(strings.Join(fields[f.Type], ", "))
			f.Field = strconv.Itoa(count[f.Type]) + " fields"
			out = append(out, f)
		}
	}
	return out
}

// holdsData tells whether o holds data, or whether its removal takes objects
// with data along.
func holdsData(o object) bool {
	switch o.kind() {
	case "PersistentVolumeClaim", "PersistentVolume", "Namespace", "CustomResourceDefinition", "ClickHouseInstallation", "Secret":
		return true
	case "StatefulSet":
		return child(o.body, "spec")["volumeClaimTemplates"] != nil
	}
	return slices.Contains([]string{fluxKustomize, fluxHelm, "postgresql.cnpg.io", "barmancloud.cnpg.io"}, o.group)
}

// kindTypes are the types of the kinds whose every field but the metadata means
// one thing.
var kindTypes = map[string]facts.Type{
	"Role": facts.ChangesRight, "ClusterRole": facts.ChangesRight,
	"RoleBinding": facts.ChangesBinding, "ClusterRoleBinding": facts.ChangesBinding,
	"ServiceAccount": facts.ChangesAccount,
	"NetworkPolicy":  facts.ChangesNetworkRule, "CiliumNetworkPolicy": facts.ChangesNetworkRule, "CiliumClusterwideNetworkPolicy": facts.ChangesNetworkRule,
	"Gateway": facts.ChangesOpening, "GatewayClass": facts.ChangesOpening, "ListenerSet": facts.ChangesOpening, "ReferenceGrant": facts.ChangesOpening,
	"HTTPRoute": facts.ChangesOpening, "GRPCRoute": facts.ChangesOpening, "TLSRoute": facts.ChangesOpening, "TCPRoute": facts.ChangesOpening,
	"UDPRoute": facts.ChangesOpening, "Ingress": facts.ChangesOpening, "IngressClass": facts.ChangesOpening, "Service": facts.ChangesOpening,
	"BackendTLSPolicy": facts.ChangesOpening, "Certificate": facts.ChangesOpening, "Issuer": facts.ChangesOpening, "ClusterIssuer": facts.ChangesOpening,
	"ValidatingAdmissionPolicy": facts.ChangesGuard, "ValidatingAdmissionPolicyBinding": facts.ChangesGuard,
	"MutatingAdmissionPolicy": facts.ChangesGuard, "MutatingAdmissionPolicyBinding": facts.ChangesGuard,
	"ValidatingWebhookConfiguration": facts.ChangesGuard, "MutatingWebhookConfiguration": facts.ChangesGuard,
	"RuntimeClass": facts.ChangesGuard, "PriorityClass": facts.ChangesGuard, "ResourceQuota": facts.ChangesGuard, "LimitRange": facts.ChangesGuard,
	"PersistentVolumeClaim": facts.ChangesStorage, "PersistentVolume": facts.ChangesStorage, "StorageClass": facts.ChangesStorage,
	"Secret": facts.ChangesSecret,
}

// partTypes are the types that a part of a field's path gives, the first match
// first. The keys of a value that changed as a whole count as parts.
var partTypes = []struct {
	t     facts.Type
	parts []string
}{
	{facts.ChangesUnseen, []string{"postBuild"}},
	{facts.ChangesAccount, []string{"serviceAccountName", "serviceAccount", "automountServiceAccountToken", "serviceAccountToken"}},
	{facts.ChangesHostAccess, []string{"hostNetwork", "hostPID", "hostIPC", "hostPath", "hostPort", "hostUsers", "hostAliases", "privileged", "capabilities", "allowPrivilegeEscalation"}},
	{facts.ChangesSecret, []string{"secret", "secretName", "secretRef", "secretKeyRef", "imagePullSecrets"}},
	{facts.ChangesConfinement, []string{"securityContext", "podSecurityContext", "runtimeClassName", "seccompProfile", "appArmorProfile"}},
	{facts.ChangesStorage, []string{"volumes", "volumeMounts", "volumeDevices", "volumeClaimTemplates", "storage"}},
	{facts.ChangesCommand, []string{"command", "args", "lifecycle", "exec"}},
	{facts.ChangesImage, []string{"image", "imagePullPolicy"}},
	{facts.ChangesHealthCheck, []string{"livenessProbe", "readinessProbe", "startupProbe", "terminationGracePeriodSeconds", "minReadySeconds", "progressDeadlineSeconds"}},
	{facts.ChangesSetting, []string{"env", "envFrom"}},
	{facts.ChangesResources, []string{"resources"}},
	{facts.ChangesCopies, []string{"replicas"}},
	{facts.ChangesRun, []string{"schedule", "suspend", "timeZone", "concurrencyPolicy", "backoffLimit", "successfulJobsHistoryLimit", "failedJobsHistoryLimit",
		"activeDeadlineSeconds", "ttlSecondsAfterFinished", "startingDeadlineSeconds", "completions", "parallelism"}},
	{facts.ChangesLabel, []string{"labels", "annotations", "selector", "matchLabels", "matchExpressions"}},
}

// typeOf is the type of difference l of object o.
func (s sorter) typeOf(o object, l leaf) facts.Type {
	switch {
	case o.kind() == "ConfigMap" && s.in(s.lists.Alerts, o.id) && l.path[0] == "data":
		switch {
		case len(l.path) == 2 && l.before == nil:
			return facts.AddsAlert
		case len(l.path) == 2 && l.after == nil:
			return facts.RemovesAlert
		}
		return facts.ChangesAlert
	case o.kind() == "Namespace" && l.path[0] == "metadata":
		return facts.ChangesGuard
	case l.path[0] == "metadata":
		return facts.ChangesLabel
	}
	if t, ok := kindTypes[o.kind()]; ok {
		return t
	}
	t := facts.ChangesField
	parts := slices.Concat(l.path, keysOf(l.before), keysOf(l.after))
	if o.group == fluxHelm && slices.Contains(l.path, "valuesFrom") {
		return facts.ChangesUnseen
	}
	if o.kind() != "ConfigMap" && o.kind() != "CustomResourceDefinition" {
		for _, p := range partTypes {
			if slices.ContainsFunc(p.parts, func(k string) bool { return slices.Contains(parts, k) }) {
				t = p.t
				break
			}
		}
	}
	switch {
	case slices.Contains([]facts.Type{facts.ChangesSetting, facts.ChangesCommand, facts.ChangesField}, t) && (isAddress(l.before) || isAddress(l.after)):
		return facts.ChangesAddress
	case t == facts.ChangesField && o.kind() == "ConfigMap":
		return facts.ChangesConfig
	case (t == facts.ChangesField || t == facts.ChangesRun) && strings.HasSuffix(o.group, ".toolkit.fluxcd.io"):
		return facts.ChangesDelivery
	}
	return t
}

// keysOf are the keys of v at every depth.
func keysOf(v any) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			out = append(append(out, k), keysOf(e)...)
		}
	case []any:
		for _, e := range v {
			out = append(out, keysOf(e)...)
		}
	}
	return out
}

// isAddress tells whether v is a URL with a host or a host with a port, alone
// or behind the = of an argument.
func isAddress(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	if _, value, ok := strings.Cut(s, "="); ok && strings.HasPrefix(s, "-") {
		s = value
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		return true
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || strings.ContainsAny(host, " \t\n/") {
		return false
	}
	_, err = strconv.ParseUint(port, 10, 16)
	return err == nil
}
