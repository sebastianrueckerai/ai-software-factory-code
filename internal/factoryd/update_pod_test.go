package factoryd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// newUpdatePod is an upstream pod whose forge knows the bot, whose read
// token an update pod holds.
func newUpdatePod(t *testing.T) *UpstreamPod {
	t.Helper()
	u := newUpstreamPod(t)
	tokens(t, u).users["factory-agent"] = "factory-agent@factory.local"
	return u
}

// updated is what a fake update pod hands back: the units the list
// printed, the apply's text, and the files it changed and deleted.
type updated struct {
	units    []Move
	packages map[string][]ScanPackage
	text     string
	files    map[string]string
	gone     []string
}

// updateLog is what an update pod prints for u: a command's stderr, then
// the result between its markers.
func updateLog(t *testing.T, u updated) string {
	t.Helper()
	var units strings.Builder
	for _, m := range u.units {
		line := map[string]any{"name": m.Group, "from": m.From, "to": m.To}
		if p := u.packages[m.Group]; p != nil {
			line["packages"] = p
		}
		b, _ := json.Marshal(line)
		units.Write(append(b, '\n'))
	}
	entries := map[string]string{"./units": units.String(), "./text": u.text, "./changed": "", "./gone": strings.Join(u.gone, "\x00")}
	for _, p := range slices.Sorted(maps.Keys(u.files)) {
		entries["./changed"] += p + "\x00"
		entries["./files/"+p] = u.files[p]
	}
	return "go: downloading example.com/m v1.2.3\n" + updateResult + "\n" + tarB64(t, entries, nil) + updateEnd + "\n"
}

// tarB64 is files and links as the update program prints its result: a
// gzipped tar in base64 lines of 76.
func tarB64(t *testing.T, files, links map[string]string) string {
	t.Helper()
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	for name, to := range links {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: to, Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	s := base64.StdEncoding.EncodeToString(z.Bytes())
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76] + "\n")
		s = s[76:]
	}
	return b.String() + s + "\n"
}

var templateUpdate = policy.UpdateFile{List: []string{"node", "scripts/update.mjs", "list"}, Apply: []string{"node", "scripts/update.mjs", "apply"},
	Egress: []string{"registry.npmjs.org", "*-docker.pkg.dev"}}

// The update pod runs the project's commands in the project's image over
// main, with a read token of the bot on the repository alone and egress to
// the forge, the module proxy and the update file's hosts: no store, no
// model gateway.
func TestUpdatePodRunsTheProjectsCommandsInItsImage(t *testing.T) {
	u := newUpdatePod(t)
	k := podKube(u)
	repo := Repo{Owner: "shop", Name: "shop"}
	want := updated{units: []Move{{Group: "npm react", From: "19.1.0", To: "19.2.0"}}, text: "Moved npm react 19.1.0 → 19.2.0.\n",
		files: map[string]string{"web/package.json": "{}\n", "web/package-lock.json": "{}\n"}, gone: []string{"web/old.lock"}}
	var spec, egress map[string]any
	k.run = func(secret map[string]string) (string, int32) {
		for ns := range k.namespaces {
			spec, egress = k.pods[ns+"/"+updatePodName].spec, k.cnps[ns+"/upstream-egress"]
		}
		wantFiles := map[string]string{"list": "node\nscripts/update.mjs\nlist\n", "apply": "node\nscripts/update.mjs\napply\n", "names": "npm react\n",
			"refused": `{"web/x":"the copy did not make it"}`, "user": "factory-agent"}
		got := maps.Clone(secret)
		if got["password"] == "" {
			t.Errorf("the pod's Secret holds no token")
		}
		delete(got, "password")
		if !maps.Equal(got, wantFiles) {
			t.Errorf("the pod's Secret = %v, want %v", got, wantFiles)
		}
		return updateLog(t, want), 0
	}
	got, err := u.Update(t.Context(), UpdateRun{Repo: repo, URL: "http://forgejo-http.forgejo.svc:3000/shop/shop.git", Commit: "m1", Image: workerImage,
		File: templateUpdate, Names: []string{"npm react"}, Refused: map[string]string{"web/x": "the copy did not make it"}})
	if err != nil {
		t.Fatal(err)
	}
	if wantRes := (UpdateResult{Units: want.units, Text: want.text, Files: map[string][]byte{"web/package.json": []byte("{}\n"), "web/package-lock.json": []byte("{}\n")}, Gone: want.gone}); !reflect.DeepEqual(got, wantRes) {
		t.Errorf("Update = %+v, want %+v", got, wantRes)
	}
	minted := tokens(t, u).minted
	if len(minted) != 1 || minted[0].User != "factory-agent" || !slices.Equal(minted[0].Scopes, []string{"read:repository"}) || !slices.Equal(minted[0].Repositories, []Repo{repo}) ||
		!strings.HasPrefix(minted[0].Name, updateTokenPrefix) {
		t.Errorf("minted %+v, want one read token of the bot on %s", minted, repo)
	}
	if len(tokens(t, u).revoked) != 1 {
		t.Errorf("revoked %v, want the run's token", tokens(t, u).revoked)
	}
	pod := spec["spec"].(map[string]any)
	c := pod["containers"].([]any)[0].(map[string]any)
	if c["image"] != workerImage || !reflect.DeepEqual(c["command"], []any{"bash", "-c", updateProgram}) || c["name"] != "update" {
		t.Errorf("container %v %v %v", c["name"], c["image"], c["command"])
	}
	if env, _ := json.Marshal(c["env"]); string(env) != `[{"name":"HOME","value":"/home/worker"},{"name":"REPO_URL","value":"http://forgejo-http.forgejo.svc:3000/shop/shop.git"},`+
		`{"name":"REPO_COMMIT","value":"m1"},{"name":"UPDATE_REFUSED","value":"/var/run/secrets/upstream/refused"}]` {
		t.Errorf("env %s", env)
	}
	if pod["runtimeClassName"] != "gvisor" || pod["automountServiceAccountToken"] != false || pod["activeDeadlineSeconds"] != int64(updateDeadline.Seconds()) {
		t.Errorf("pod %v", pod)
	}
	if !reflect.DeepEqual(egress, updateEgressSpec("forgejo-http.forgejo.svc", templateUpdate.Egress)) {
		t.Errorf("the pod's policy %v", egress)
	}
	raw, _ := json.Marshal(egress)
	for _, s := range []string{`"matchName":"registry.npmjs.org"`, `"matchPattern":"*-docker.pkg.dev"`, `"matchName":"forgejo-http.forgejo.svc"`, `"port":"3000"`, athensHost} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("the pod's policy lacks %s: %s", s, raw)
		}
	}
	for _, no := range []string{"ingress", storeHost, "factory-gateway"} {
		if strings.Contains(string(raw), no) {
			t.Errorf("the update pod reaches %s: %s", no, raw)
		}
	}
}

// An update file with no egress admits no host on 443: an empty toFQDNs
// would admit every destination.
func TestUpdateEgressWithNoHostAdmitsNone(t *testing.T) {
	raw, _ := json.Marshal(updateEgressSpec("forgejo-http.forgejo.svc", nil))
	if strings.Contains(string(raw), "toFQDNs") {
		t.Errorf("policy %s", raw)
	}
}

// An update pod that fails says how, with its last lines; one whose log
// holds no result says so.
func TestUpdatePodThatFailsSaysWhy(t *testing.T) {
	u := newUpdatePod(t)
	run := UpdateRun{Repo: Repo{Owner: "shop", Name: "shop"}, URL: "http://forgejo-http.forgejo.svc:3000/shop/shop.git", Commit: "m1", Image: workerImage, File: templateUpdate}
	podKube(u).run = func(map[string]string) (string, int32) { return "node: scripts/update.mjs: no such file\n", 1 }
	if _, err := u.Update(t.Context(), run); err == nil || !strings.HasPrefix(err.Error(), "the update pod failed with exit 1: node: scripts/update.mjs: no such file") {
		t.Errorf("err = %v", err)
	}
	podKube(u).run = func(map[string]string) (string, int32) { return "npm warn\n", 0 }
	if _, err := u.Update(t.Context(), run); err == nil || err.Error() != "the update pod's log holds no result between its marker lines" {
		t.Errorf("a pod that printed no result: %v", err)
	}
}

// A result outside its shape is refused for good, with what the command
// must change.
func TestUpdateRefusesAResultOutsideItsShape(t *testing.T) {
	for name, tc := range map[string]struct {
		files, links map[string]string
		want         string
	}{
		"a workflow file": {map[string]string{"changed": ".forgejo/workflows/pr.yml\x00", "files/.forgejo/workflows/pr.yml": "on: push\n"}, nil,
			"the update changed .forgejo/workflows/pr.yml under .forgejo/, which no update changes: the apply command leaves .forgejo/ as it is"},
		"a path outside": {map[string]string{"gone": "../x\x00"}, nil, `the update changed "../x", which is no path inside the repository`},
		"git's own":      {map[string]string{"changed": ".git/config\x00", "files/.git/config": "x"}, nil, `the update changed ".git/config", which is no path inside the repository`},
		"a symlink":      {map[string]string{"changed": "a\x00"}, map[string]string{"files/a": "/etc/passwd"}, "the update changed a, which is no regular file: an update writes files alone"},
		"a lost copy":    {map[string]string{"changed": "a\x00"}, nil, "the update pod's result names a and holds no copy of it"},
		"no JSON":        {map[string]string{"units": "react 19.1.0 19.2.0\n"}, nil, `the list command printed "react 19.1.0 19.2.0", which is no unit: invalid character 'r' looking for beginning of value. It prints one JSON object per line with the keys name, from and to, and at will packages`},
		"another key":    {map[string]string{"units": `{"name":"a","from":"1","to":"2","why":"x"}` + "\n"}, nil, `the list command printed "{\"name\":\"a\",\"from\":\"1\",\"to\":\"2\",\"why\":\"x\"}", which is no unit: json: unknown field "why". It prints one JSON object per line with the keys name, from and to, and at will packages`},
		"no to":          {map[string]string{"units": `{"name":"a","from":"1"}` + "\n"}, nil, `the list command printed "{\"name\":\"a\",\"from\":\"1\"}", which is no unit: its to is 1 to 200 characters with no control character. It prints one JSON object per line with the keys name, from and to, and at will packages`},
		"a package without its ecosystem": {map[string]string{"units": `{"name":"a","from":"1","to":"2","packages":[{"name":"x"}]}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\",\"from\":\"1\",\"to\":\"2\",\"packages\":[{\"name\":\"x\"}]}", which is no unit: its package 1 is an object with the strings ecosystem and name, each 1 to 200 characters with no control character. It prints one JSON object per line with the keys name, from and to, and at will packages`},
		"a name twice": {map[string]string{"units": `{"name":"a","from":"1","to":"2"}` + "\n" + `{"name":"a","from":"2","to":"3"}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\",\"from\":\"2\",\"to\":\"3\"}", which is no unit: its name is given twice. It prints one JSON object per line with the keys name, from and to, and at will packages`},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(tarB64(t, tc.files, tc.links), "\n", ""))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeUpdate(raw); err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %s", err, tc.want)
			}
		})
	}
}

// A unit names the packages it moves as OSV names them, which the scan
// matches its findings on.
func TestUpdateHandsBackTheUnitsPackages(t *testing.T) {
	units := `{"name":"go","from":"1.26.10","to":"1.26.11","packages":[{"ecosystem":"Go","name":"stdlib"}]}` + "\n" + `{"name":"node","from":"24","to":"25"}` + "\n"
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(tarB64(t, map[string]string{"units": units}, nil), "\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeUpdate(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := UpdateResult{Units: []Move{{Group: "go", From: "1.26.10", To: "1.26.11"}, {Group: "node", From: "24", To: "25"}}, Files: map[string][]byte{},
		Packages: map[string][]ScanPackage{"go": {{Ecosystem: "Go", Name: "stdlib"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result %+v\nwant %+v", got, want)
	}
}

// The program clones main at the commit, runs the list, resets what the
// list wrote, runs the apply over the names, and hands back the units, the
// text and what the apply changed and deleted, and nothing the list wrote.
func TestUpdateProgramListsResetsAppliesAndHandsBackTheChanges(t *testing.T) {
	for _, tool := range []string{"git", "tar", "base64", "xargs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	src, in := t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", src, "-c", "user.name=t", "-c", "user.email=t@example"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for p, s := range map[string]string{"a.txt": "a 1\n", "gone.txt": "old\n", "web/package.json": "{}\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "main")
	commit := git("rev-parse", "HEAD")
	list := `sh
-c
echo listed >> a.txt; echo stray > stray.txt; echo '{"name":"a","from":"1","to":"2"}'; echo '{"name":"web","from":"1","to":"3"}'; echo 'list ran' >&2
`
	apply := `sh
-c
echo "a 2" > a.txt; rm gone.txt; mkdir -p web/new; echo "$*" > web/new/names.txt; cat "$UPDATE_REFUSED" > refused.json; printf 'Moved a.'
sh
`
	for name, s := range map[string]string{"list": list, "apply": apply, "names": "a\nweb\n", "refused": `{"p":"why"}`, "password": "tok"} {
		if err := os.WriteFile(filepath.Join(in, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func() UpdateResult {
		t.Helper()
		cmd := exec.Command("bash", "-c", strings.ReplaceAll(updateProgram, upstreamSecretDir, in))
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + t.TempDir(), "REPO_URL=file://" + src, "REPO_COMMIT=" + commit,
			"UPDATE_REFUSED=" + filepath.Join(in, "refused"), "GIT_CONFIG_NOSYSTEM=1"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the program: %v: %s", err, out)
		}
		_, rest, _ := strings.Cut(string(out), updateResult+"\n")
		body, _, ok := strings.Cut(rest, updateEnd+"\n")
		if !ok {
			t.Fatalf("no result in %q", out)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeUpdate(raw)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	units := []Move{{Group: "a", From: "1", To: "2"}, {Group: "web", From: "1", To: "3"}}
	want := UpdateResult{Units: units, Text: "Moved a.",
		Files: map[string][]byte{"a.txt": []byte("a 2\n"), "web/new/names.txt": []byte("a web\n"), "refused.json": []byte(`{"p":"why"}`)}, Gone: []string{"gone.txt"}}
	if got := run(); !reflect.DeepEqual(got, want) {
		t.Errorf("result %+v\nwant %+v", got, want)
	}
	// with no apply command and no names the run lists alone
	for _, name := range []string{"apply", "names"} {
		if err := os.WriteFile(filepath.Join(in, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := run(), (UpdateResult{Units: units, Files: map[string][]byte{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("a list alone: result %+v\nwant %+v", got, want)
	}
}

// The repository's own factory/update.yaml is valid, and its egress admits
// every host the lookup reached in its dry run against the real hosts on
// 2026-11-24, redirects among them, and those go and npm ask.
func TestTheCodeRepositorysUpdateFileAdmitsTheHostsTheLookupReaches(t *testing.T) {
	raw, err := os.ReadFile("../../" + policy.UpdatePath)
	if err != nil {
		t.Fatal(err)
	}
	f, findings := policy.ParseUpdateFile(raw)
	if len(findings) > 0 {
		t.Fatal(findings)
	}
	var fqdns []any
	for _, h := range updateEgressSpec("forgejo-http.forgejo.svc", f.Egress)["egress"].([]any)[2].(map[string]any)["toFQDNs"].([]any) {
		fqdns = append(fqdns, h)
	}
	for _, host := range []string{
		"registry-1.docker.io", "auth.docker.io", "ghcr.io", "quay.io", "registry.k8s.io", "europe-west3-docker.pkg.dev",
		"code.forgejo.org", "factory.talos.dev", "api.github.com", "github.com", "release-assets.githubusercontent.com",
		"nodejs.org", "go.dev", "dl.google.com", "vuln.go.dev", "apt.postgresql.org",
		"proxy.golang.org", "sum.golang.org", "registry.npmjs.org",
	} {
		if !admits(fqdns, host) {
			t.Errorf("the update pod's egress does not admit %s", host)
		}
	}
	if !slices.Equal(f.Pins, []string{"upstream-images.txt", "upstream-files.txt", "Dockerfile", "Dockerfile.runner", "Dockerfile.sandbox"}) {
		t.Errorf("pins %q", f.Pins)
	}
}
