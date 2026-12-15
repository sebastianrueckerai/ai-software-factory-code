package upkeep_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

var updateTemplate = policy.UpdateFile{List: []string{"node", "scripts/update.mjs", "list"}, Apply: []string{"node", "scripts/update.mjs", "apply"},
	Egress: []string{"registry.npmjs.org", "*-docker.pkg.dev"}}

func updateRunOf(file policy.UpdateFile) factoryd.UpdateRun {
	return factoryd.UpdateRun{Repo: scanRepo, URL: scanRepoURL, Commit: "m1", Image: scanWorkerImage, File: file}
}

// updateLog is what an update pod prints when its commands finished: a
// command's stderr, then the result.
func updateLog(t *testing.T, files map[string]string) string {
	t.Helper()
	return scanTarLog(t, "go: downloading example.com/m v1.2.3\n", "update: result", "update: end", files, nil)
}

// The update pod runs the project's commands in the project's image over
// main, with the commands, the names and the refused pins in its Secret, a
// read token of the bot on the repository alone, and hands back the units,
// the text, the files changed and the paths deleted. Its token is revoked
// and its namespace gone when it ends.
func TestUpdateRunsTheProjectsCommandsInItsImageWithAReadTokenOnTheRepositoryAlone(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(p scanPod) (string, int32) {
		toks := r.Forge.Tokens(r.Forge.BotUser)
		if len(toks) != 1 || !slices.Equal(toks[0].Scopes, []string{"read:repository"}) || !slices.Equal(toks[0].Repositories, []string{"shop/shop"}) ||
			!strings.HasPrefix(toks[0].Name, "upstream-update-") || toks[0].Secret != p.secret["password"] {
			t.Errorf("tokens while the pod runs: %+v", toks)
		}
		return updateLog(t, map[string]string{
			"units":                  `{"name":"npm","from":"1","to":"2"}` + "\n" + `{"name":"react","from":"19.1.0","to":"19.2.0"}` + "\n",
			"text":                   "Moved npm and react.",
			"changed":                "web/package.json\x00web/package-lock.json\x00",
			"gone":                   "web/old.lock\x00",
			"files/web/package.json": "{}\n", "files/web/package-lock.json": "{}\n",
		}), 0
	})
	run := updateRunOf(updateTemplate)
	run.Names = []string{"npm react"}
	run.Refused = map[string]string{"web/x": "the copy did not make it"}
	got, err := r.Pod.Update(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.UpdateResult{Units: []factoryd.Move{{Group: "npm", From: "1", To: "2"}, {Group: "react", From: "19.1.0", To: "19.2.0"}}, Text: "Moved npm and react.",
		Files: map[string][]byte{"web/package.json": []byte("{}\n"), "web/package-lock.json": []byte("{}\n")}, Gone: []string{"web/old.lock"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Update = %+v, want %+v", got, want)
	}
	p := r.Pods()[0]
	if p.name != "upstream-update" || !strings.HasPrefix(p.ns, "factory-agents-upstream-") {
		t.Errorf("pod %s in %s", p.name, p.ns)
	}
	wantSecret := map[string]string{"list": "node\nscripts/update.mjs\nlist\n", "apply": "node\nscripts/update.mjs\napply\n", "names": "npm react\n",
		"refused": `{"web/x":"the copy did not make it"}`, "user": "factory-agent", "password": p.secret["password"]}
	if !reflect.DeepEqual(p.secret, wantSecret) || p.secret["password"] == "" {
		t.Errorf("the pod's Secret = %v, want %v", p.secret, wantSecret)
	}
	c := p.container()
	if c["image"] != scanWorkerImage || c["name"] != "update" {
		t.Errorf("container %v %v", c["name"], c["image"])
	}
	if cmd := c["command"].([]any); len(cmd) != 3 || cmd[0] != "bash" || cmd[1] != "-c" || !strings.Contains(cmd[2].(string), `mapfile -t list < "$in/list"`) {
		t.Errorf("command %v", cmd)
	}
	env, _ := json.Marshal(c["env"])
	if want := `[{"name":"HOME","value":"/home/worker"},{"name":"REPO_URL","value":"` + scanRepoURL + `"},{"name":"REPO_COMMIT","value":"m1"},` +
		`{"name":"UPDATE_REFUSED","value":"` + scanSecretDir + `/refused"}]`; string(env) != want {
		t.Errorf("env %s, want %s", env, want)
	}
	if left := r.Forge.Tokens(r.Forge.BotUser); len(left) != 0 {
		t.Errorf("tokens left after the run: %+v", left)
	}
	if _, ok := r.Kube.Object("/api/v1/namespaces/" + p.ns); ok {
		t.Errorf("namespace %s still exists", p.ns)
	}
}

// The pod reaches the forge's HTTP port, the module proxy and the update
// file's hosts on 443, a pattern as a pattern, and DNS for those, the forge
// host and the proxy: no store, no edge gateway, no model gateway.
func TestUpdatePodReachesTheForgeTheProxyAndTheFilesHostsAlone(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) { return updateLog(t, nil), 0 })
	if _, err := r.Pod.Update(t.Context(), updateRunOf(updateTemplate)); err != nil {
		t.Fatal(err)
	}
	egress := r.Egress(r.Pods()[0])
	names := `{"matchName":"registry.npmjs.org"},{"matchPattern":"*-docker.pkg.dev"}`
	scanSameJSON(t, "the update pod's policy", egress, scanPolicy("upstream-update", scanForgeRule, scanAthenRule,
		scanFQDNRule(names), scanDNSRule(names+`,{"matchName":"`+scanForgeHost+`"},{"matchName":"`+scanAthens+`"}`)))
	raw, _ := json.Marshal(egress)
	for _, no := range []string{"ingress", scanStoreHost, "factory-gateway"} {
		if strings.Contains(string(raw), no) {
			t.Errorf("the update pod reaches %s: %s", no, raw)
		}
	}
}

// A run with no commands to apply and no names runs the list alone, and no
// refused pins give an empty object in the Secret.

// A pod that fails says how, with its last lines; one whose log holds no
// result says so.

// updateAdmits says whether an entry of fqdns admits host: a matchPattern's
// `*` stands inside one DNS label, as Cilium's does.
func updateAdmits(fqdns []map[string]any, host string) bool {
	for _, m := range fqdns {
		if m["matchName"] == host {
			return true
		}
		if p, ok := m["matchPattern"].(string); ok && strings.Count(p, ".") == strings.Count(host, ".") && updateGlob(p, host) {
			return true
		}
	}
	return false
}

// updateGlob matches pattern against s, a `*` standing for any run of
// characters.
func updateGlob(pattern, s string) bool {
	head, rest, found := strings.Cut(pattern, "*")
	if !found {
		return pattern == s
	}
	if !strings.HasPrefix(s, head) {
		return false
	}
	s = s[len(head):]
	for i := 0; i <= len(s); i++ {
		if updateGlob(rest, s[i:]) {
			return true
		}
	}
	return false
}
