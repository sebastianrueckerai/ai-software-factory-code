package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// upstreamSeen is a pod the run created, with the tokens the copy's user held
// when it did.
type upstreamSeen struct {
	upstreamPod
	Tokens []string
	// Held are the tokens of the bot while the pod ran.
	Held []forgetest.Token
}

// copyWith runs Copy over the files with every pod answering by fn.
func (r *upstreamRig) copyWith(files map[string][]byte, fn func(upstreamPod) (string, int32)) ([]string, error, []upstreamSeen) {
	var seen []upstreamSeen
	r.answer(func(p upstreamPod) (string, int32) {
		seen = append(seen, upstreamSeen{upstreamPod: p, Tokens: r.tokenNames(factoryd.UpstreamUser)})
		return fn(p)
	})
	findings, err := r.pod.Copy(context.Background(), files)
	return findings, err, seen
}

func upstreamClean(upstreamPod) (string, int32) { return "", 0 }

func TestTheCopyPodRunsMainsScriptsOverTheHeadsFilesInTheRunnerImage(t *testing.T) {
	r := newUpstreamRig(t)
	findings, err, seen := r.copyWith(upstreamCopyFiles(), upstreamClean)
	if err != nil || len(findings) != 0 || len(seen) != 1 {
		t.Fatalf("findings %q, err %v, %d pods", findings, err, len(seen))
	}
	p := seen[0]
	if !strings.HasPrefix(p.Namespace, "factory-agents-upstream-") || p.Name != "upstream-copy" {
		t.Errorf("pod %s/%s", p.Namespace, p.Name)
	}
	labels := p.Labels
	if labels["pod-security.kubernetes.io/enforce"] != "restricted" || labels["factory.ai/upstream-copy"] != "true" ||
		!strings.HasPrefix(fmt.Sprint(labels["factory.ai/task"]), "upstream-") {
		t.Errorf("namespace labels %v", labels)
	}
	token := r.forge.Tokens(factoryd.UpstreamUser)
	if len(token) != 0 {
		t.Fatalf("tokens left after the run: %v", token)
	}
	wantSecret := map[string]string{
		"user": factoryd.UpstreamUser, "password": p.Secret["password"],
		"upstream-images.txt": upstreamGoLine + "\n", "upstream-files.txt": upstreamNodeLine + "\n",
		"go.mod": "module example.com/m\n", "go.sum": "example.com/x v1.0.0 h1:x=\n",
		"package.json": `{"dependencies":{}}` + "\n", "package-lock.json": `{"lockfileVersion":3}` + "\n",
		"upstream-copy": "# main's upstream-copy\n", "upstream-files": "# main's upstream-files\n",
	}
	if p.Secret["password"] == "" || p.Secret["password"] == r.forge.AdminPassword {
		t.Errorf("the Secret's password %q is empty or the site admin's", p.Secret["password"])
	}
	if !maps.Equal(p.Secret, wantSecret) {
		t.Errorf("the pod's Secret = %v, want %v", p.Secret, wantSecret)
	}
	raw, _ := json.Marshal(p.Spec)
	if strings.Contains(string(raw), p.Secret["password"]) || strings.Contains(string(raw), r.forge.AdminPassword) {
		t.Error("the stored pod spec carries a password")
	}
	spec := p.Spec["spec"].(map[string]any)
	if spec["runtimeClassName"] != "gvisor" || spec["automountServiceAccountToken"] != false {
		t.Errorf("runtimeClassName %v, automount %v", spec["runtimeClassName"], spec["automountServiceAccountToken"])
	}
	// 25 minutes: the wait's bound is the deadline and the 2 minutes of start grace
	if got := spec["activeDeadlineSeconds"]; got != float64(25*60) {
		t.Errorf("activeDeadlineSeconds = %v, want 1500", got)
	}
	c := spec["containers"].([]any)[0].(map[string]any)
	if c["image"] != upstreamRunnerImage {
		t.Errorf("image = %v, want the CI runner's %s", c["image"], upstreamRunnerImage)
	}
	cmd := c["command"].([]any)
	if len(cmd) != 3 || cmd[0] != "bash" || cmd[1] != "-c" || c["args"] != nil {
		t.Fatalf("command %v, args %v, want bash running the program", c["command"], c["args"])
	}
	program := cmd[2].(string)
	for _, want := range []string{
		`cp "$in/upstream-images.txt" upstream-images.txt`, `cp "$in/upstream-files.txt" upstream-files.txt`,
		`cp "$in/go.mod" go.mod`, `cp "$in/go.sum" go.sum`,
		`cp "$in/package.json" opencode-plugin/package.json`, `cp "$in/package-lock.json" opencode-plugin/package-lock.json`,
		`cp "$in/upstream-copy" scripts/upstream-copy`, `cp "$in/upstream-files" scripts/upstream-files`,
		"bash scripts/upstream-copy ", "bash scripts/upstream-files ",
	} {
		if !strings.Contains(program, want) {
			t.Errorf("the program lacks %q:\n%s", want, program)
		}
	}
	// the program runs main's two scripts and nothing else the Secret holds
	if runs := regexp.MustCompile(`(?m)^(bash|sh|make|\./)\S*\s+\S+`).FindAllString(program, -1); !slices.Equal(runs, []string{"bash scripts/upstream-copy", "bash scripts/upstream-files"}) {
		t.Errorf("the program runs %q, want main's two scripts alone", runs)
	}
	if want := `[{"name":"UPSTREAM_STORE","value":"store.example/upstream"}]`; upstreamJSON(c["env"]) != want {
		t.Errorf("env = %s, want %s alone: the token is a file", upstreamJSON(c["env"]), want)
	}
	res := c["resources"].(map[string]any)["limits"].(map[string]any)
	if res["cpu"] == nil || res["memory"] == nil {
		t.Errorf("limits = %v, want cpu and memory", res)
	}
	sc := c["securityContext"].(map[string]any)
	if sc["runAsNonRoot"] != true || sc["runAsUser"] == float64(0) || sc["readOnlyRootFilesystem"] != true || sc["allowPrivilegeEscalation"] != false {
		t.Errorf("securityContext = %v", sc)
	}
	volumes := map[string]map[string]any{}
	for _, v := range spec["volumes"].([]any) {
		volumes[v.(map[string]any)["name"].(string)] = v.(map[string]any)
	}
	mounts := map[string]map[string]any{}
	for _, m := range c["volumeMounts"].([]any) {
		mounts[m.(map[string]any)["mountPath"].(string)] = m.(map[string]any)
	}
	secretDir, _ := upstreamSecretMount(p.upstreamPod)
	login := mounts[secretDir]
	if login == nil || login["readOnly"] != true || volumes[login["name"].(string)]["secret"].(map[string]any)["secretName"] != "upstream-copy-login" {
		t.Errorf("the Secret's mount %v of volumes %v, want upstream-copy-login read-only", login, volumes)
	}
	// the root is read-only: the work directory, crane's login, go's module cache and npm's logs live on these
	for _, dir := range []string{"/tmp", "/home/runner"} {
		if m := mounts[dir]; m == nil || volumes[m["name"].(string)]["emptyDir"] == nil {
			t.Errorf("no emptyDir at %s in %v", dir, mounts)
		}
	}
	if len(seen[0].Tokens) != 1 {
		t.Errorf("tokens while the pod ran: %v, want one", seen[0].Tokens)
	}
}

func TestTheCopyProgramRunsBothScriptsAndRepeatsWhatTheyCouldNotCopy(t *testing.T) {
	const copyFailed = "upstream-copy: docker.io/x:1@sha256:ab: the copy failed"
	const filesFailed = "upstream-files: tool.tgz: its URL does not serve the pinned sha256 abc"
	for name, c := range map[string]struct {
		copyExit, filesExit string
		findings            []string
		exit                int
	}{
		"both copy":     {"exit 0", "exit 0", nil, 0},
		"copy refused":  {"exit 1", "exit 0", []string{"finding: " + copyFailed}, 1},
		"files refused": {"exit 0", "exit 1", []string{"finding: " + filesFailed}, 1},
		"both refused":  {"exit 1", "exit 1", []string{"finding: " + copyFailed, "finding: " + filesFailed}, 1},
		"a crash":       {"exit 0", "exit 7", nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUpstreamRig(t)
			var pod upstreamPod
			r.answer(func(p upstreamPod) (string, int32) { pod = p; return "", 0 })
			if _, err := r.pod.Copy(context.Background(), upstreamCopyFiles()); err != nil {
				t.Fatal(err)
			}
			files := upstreamCopyFiles()
			copyErr, filesErr := "", ""
			if c.copyExit == "exit 1" {
				copyErr = `echo "` + copyFailed + `" >&2` + "\n"
			}
			if c.filesExit == "exit 1" {
				filesErr = `echo "` + filesFailed + `" >&2` + "\n"
			}
			files["scripts/upstream-copy"] = []byte(`echo "copy ran in $PWD as $REGISTRY_USER"` + "\n" + copyErr + c.copyExit + "\n")
			files["scripts/upstream-files"] = []byte(`for f in upstream-images.txt upstream-files.txt go.mod go.sum opencode-plugin/package.json opencode-plugin/package-lock.json; do test -f "$f" || { echo "no $f"; exit 3; }; done` + "\n" +
				`echo "files ran with $REGISTRY_USER:$REGISTRY_PASSWORD"` + "\n" + filesErr + c.filesExit + "\n")
			in, bin := t.TempDir(), t.TempDir()
			for p, b := range files {
				upstreamWrite(t, in, filepath.Base(p), string(b), 0o644)
			}
			upstreamWrite(t, in, "user", factoryd.UpstreamUser, 0o644)
			upstreamWrite(t, in, "password", "tok-123", 0o644)
			upstreamWrite(t, bin, "crane", "#!/bin/sh\necho \"crane $* $(cat)\" >> "+bin+"/calls\n", 0o755)
			dir, program := upstreamSecretMount(pod)
			cmd := exec.Command("bash", "-c", strings.ReplaceAll(program, dir, in))
			cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "UPSTREAM_STORE=store.example/upstream"}
			out, err := cmd.CombinedOutput()
			exit := 0
			if err != nil {
				exit = cmd.ProcessState.ExitCode()
			}
			if exit != c.exit {
				t.Fatalf("exit %d, want %d: %s", exit, c.exit, out)
			}
			for _, want := range []string{"copy ran in ", "as " + factoryd.UpstreamUser, "files ran with " + factoryd.UpstreamUser + ":tok-123"} {
				if !strings.Contains(string(out), want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			var marked []string
			for _, l := range lines {
				if strings.HasPrefix(l, "finding: ") {
					marked = append(marked, l)
				}
			}
			if !slices.Equal(marked, c.findings) || len(c.findings) > 0 && !slices.Equal(lines[len(lines)-len(c.findings):], c.findings) {
				t.Errorf("marked lines %q, want %q at the end:\n%s", marked, c.findings, out)
			}
			calls, err := os.ReadFile(filepath.Join(bin, "calls"))
			if want := "crane auth login store.example -u " + factoryd.UpstreamUser + " --password-stdin tok-123\n"; err != nil || string(calls) != want {
				t.Errorf("crane calls %q (%v), want %q", calls, err, want)
			}
		})
	}
}

func TestTheCopyRunsAsADedicatedUserOfAPackageWriteTeamOfOrgUpstream(t *testing.T) {
	r := newUpstreamRig(t)
	_, err, _ := r.copyWith(upstreamCopyFiles(), upstreamClean)
	if err != nil {
		t.Fatal(err)
	}
	var minted []string
	for _, q := range r.forge.Requests() {
		if q.Method == "POST" && strings.HasSuffix(q.Path, "/tokens") {
			minted = append(minted, q.Path+" "+q.Auth)
			var body struct {
				Name   string
				Scopes []string
			}
			if json.Unmarshal(q.Body, &body) != nil || !strings.HasPrefix(body.Name, "upstream-copy-") || !slices.Equal(body.Scopes, []string{"write:package"}) {
				t.Errorf("token request %s: %+v, want one write:package token named upstream-copy-...", q.Body, body)
			}
		}
	}
	if want := []string{"/api/v1/users/" + factoryd.UpstreamUser + "/tokens basic " + r.forge.AdminUser}; !slices.Equal(minted, want) {
		t.Fatalf("token mints %v, want %v: the dedicated user's, by the site admin's login", minted, want)
	}
	u := r.forge.User(factoryd.UpstreamUser)
	if u == nil || u.Email != factoryd.UpstreamUser+"@factory.local" || u.Admin {
		t.Errorf("user %+v, want %s made by registration's rule, no admin", u, factoryd.UpstreamUser)
	}
	teams := r.forge.Teams("upstream")
	if len(teams) != 1 {
		t.Fatalf("teams = %v, want one in org upstream", teams)
	}
	team := teams[0]
	if team.IncludesAllRepositories || len(team.UnitsMap) != 1 || team.UnitsMap["repo.packages"] != "write" || team.Permission != "write" || team.CanCreateOrgRepo {
		t.Errorf("team %+v, want package write on no repository and nothing else", team)
	}
	if !slices.Equal(team.Members, []string{factoryd.UpstreamUser}) {
		t.Errorf("members = %v, want %s alone", team.Members, factoryd.UpstreamUser)
	}
}

func TestTheCopysTokenIsRevokedAtEachEnd(t *testing.T) {
	for name, exit := range map[string]int32{"success": 0, "failure": 1} {
		t.Run(name, func(t *testing.T) {
			r := newUpstreamRig(t)
			_, err, seen := r.copyWith(upstreamCopyFiles(), func(upstreamPod) (string, int32) { return "", exit })
			if (err != nil) != (exit != 0) {
				t.Fatalf("err = %v", err)
			}
			if len(seen) != 1 || len(seen[0].Tokens) != 1 || !strings.HasPrefix(seen[0].Tokens[0], "upstream-copy-") {
				t.Fatalf("tokens while the pod ran: %+v, want one named upstream-copy-...", seen)
			}
			if live := r.tokenNames(factoryd.UpstreamUser); len(live) != 0 {
				t.Errorf("live tokens %v, want the minted one revoked", live)
			}
			upstreamRequireAdminLogin(t, r)
		})
	}
}

func TestACopyRevokesATokenWhoseRunIsGoneAtOnce(t *testing.T) {
	r := newUpstreamRig(t)
	upstreamEnsureUsers(t, r)
	now := time.Now().Unix()
	orphan := fmt.Sprintf("upstream-copy-%d-aaaa", now)
	running := fmt.Sprintf("upstream-copy-%d-bbbb", now)
	upstreamMint(t, r, factoryd.UpstreamUser, orphan)
	upstreamMint(t, r, factoryd.UpstreamUser, running)
	upstreamMint(t, r, factoryd.UpstreamUser, "registry")
	upstreamNamespace(r, fmt.Sprintf("factory-agents-upstream-%d-bbbb", now), false)
	_, err, seen := r.copyWith(upstreamCopyFiles(), upstreamClean)
	if err != nil || len(seen) != 1 {
		t.Fatal(err, len(seen))
	}
	if live := r.tokenNames(factoryd.UpstreamUser); !slices.Equal(live, []string{running, "registry"}) {
		t.Errorf("live tokens %v, want the orphan revoked and the live run's and the other kept", live)
	}
}

func TestTheCopysFindingsComeBackFromThePodsLog(t *testing.T) {
	r := newUpstreamRig(t)
	findings, err, _ := r.copyWith(upstreamCopyFiles(), func(upstreamPod) (string, int32) {
		return "copied docker.io/library/golang:1.26.11\n" +
			"upstream-files: tool.tgz: its URL does not serve the pinned sha256 0a54\n" +
			"uploaded node v24.22.3 node-v24.22.3-linux-x64.tar.xz\n" +
			"finding: upstream-files: tool.tgz: its URL does not serve the pinned sha256 0a54\n" +
			"finding: upstream-copy: https://github.com/x/y.tgz@sha256:ab helm: the upload failed\n", 1
	})
	want := []string{"upstream-files: tool.tgz: its URL does not serve the pinned sha256 0a54", "upstream-copy: https://github.com/x/y.tgz@sha256:ab helm: the upload failed"}
	if err != nil || !slices.Equal(findings, want) {
		t.Fatalf("findings %q, err %v; want %q", findings, err, want)
	}
}

func TestTheCopyScrubsTheFindingsItReadsBack(t *testing.T) {
	r := newUpstreamRig(t)
	var token string
	findings, err, _ := r.copyWith(upstreamCopyFiles(), func(p upstreamPod) (string, int32) {
		token = p.Secret["password"]
		return "finding: upstream-files: get https://root:hunter2hunter2@store/v2 Authorization: Bearer abcdefgh12345678 " + token + "\n", 1
	})
	if err != nil || len(findings) != 1 {
		t.Fatalf("findings %q, err %v", findings, err)
	}
	for _, leak := range []string{"hunter2hunter2", "abcdefgh12345678", token} {
		if token == "" || strings.Contains(findings[0], leak) {
			t.Errorf("finding %q carries %q", findings[0], leak)
		}
	}
}

// A pod that fails with no line marked as a finding failed itself, not a
// line: the caller gets its exit and its last log lines, scrubbed.
func TestAFailedCopyReachesTheCallerWithItsScrubbedReason(t *testing.T) {
	r := newUpstreamRig(t)
	var token string
	r.onPod(func(p upstreamPod) {
		token = p.Secret["password"]
		r.kube.Put("/api/v1/namespaces/"+p.Namespace+"/events/e1", `{"involvedObject":{"kind":"Pod","name":"upstream-copy"},"reason":"Killing","message":"Stopping container copy","lastTimestamp":"2026-12-01T10:00:00Z"}`)
		r.endWith(p, "copying\nError: put https://root:hunter2hunter2@store/v2 Authorization: Bearer abcdefgh12345678 "+token+"\n", 3, map[string]any{"reason": "DeadlineExceeded"})
	})
	_, err := r.pod.Copy(context.Background(), upstreamCopyFiles())
	if err == nil {
		t.Fatal("a failed copy returned no error")
	}
	for _, want := range []string{"exit 3", "failed", "Error: put", "phase Failed", "DeadlineExceeded", "newest event Killing: Stopping container copy"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q lacks %q", err, want)
		}
	}
	for _, leak := range []string{"hunter2hunter2", "abcdefgh12345678", token} {
		if token == "" || strings.Contains(err.Error(), leak) {
			t.Errorf("err %q carries %q", err, leak)
		}
	}
}

func TestACopyRemovesItsNamespaceAfterSuccessAndAfterFailure(t *testing.T) {
	for name, exit := range map[string]int32{"success": 0, "failure": 1} {
		t.Run(name, func(t *testing.T) {
			r := newUpstreamRig(t)
			_, _, seen := r.copyWith(upstreamCopyFiles(), func(upstreamPod) (string, int32) { return "", exit })
			if len(seen) != 1 {
				t.Fatalf("%d pods", len(seen))
			}
			if !strings.HasPrefix(seen[0].Namespace, "factory-agents-upstream-") || r.live(seen[0].Namespace) {
				t.Errorf("namespace %s live = %v after the run", seen[0].Namespace, r.live(seen[0].Namespace))
			}
		})
	}
}

// The run's context ends, as an activity's deadline or a worker's stop ends
// it: the error carries the pod's state, scrubbed, and the token and the
// namespace go on contexts of their own.
func TestACopyWhoseContextEndsRevokesItsTokenDeletesItsNamespaceAndNamesThePodsState(t *testing.T) {
	r := newUpstreamRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ns string
	r.onPod(func(p upstreamPod) {
		ns = p.Namespace
		r.kube.Put("/api/v1/namespaces/"+p.Namespace+"/pods/"+p.Name, `{"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes are available"}]}}`)
		r.kube.Put("/api/v1/namespaces/"+p.Namespace+"/events/e1", `{"involvedObject":{"kind":"Pod","name":"upstream-copy"},"reason":"FailedCreatePodSandBox","message":"gvisor: bearer abcdefgh12345678abcdefgh12345678abcd","lastTimestamp":"2026-12-01T10:00:00Z"}`)
		cancel()
	})
	_, err := r.pod.Copy(ctx, upstreamCopyFiles())
	if err == nil {
		t.Fatal("a cancelled run ended without an error")
	}
	if strings.Contains(err.Error(), "abcdefgh12345678abcdefgh12345678abcd") {
		t.Errorf("error %q carries the event's secret", err)
	}
	if m := upstreamContains(err.Error(), "waiting for the copy pod", "phase Pending", "Unschedulable: 0/3 nodes are available", "newest event FailedCreatePodSandBox: gvisor"); len(m) != 0 {
		t.Errorf("error %q lacks %q", err, m)
	}
	if live := r.tokenNames(factoryd.UpstreamUser); len(live) != 0 {
		t.Errorf("live tokens %v, want the run's token revoked", live)
	}
	if ns == "" || r.live(ns) {
		t.Errorf("namespace %q live = %v", ns, r.live(ns))
	}
}

func TestACopyRefusesARunnerImageWithoutADigest(t *testing.T) {
	r := newUpstreamRig(t)
	r.pod.RunnerImage = "git.example/sf/ci-runner:main"
	_, err := r.pod.Copy(context.Background(), upstreamCopyFiles())
	if err == nil || !strings.Contains(err.Error(), "git.example/sf/ci-runner:main") || !strings.Contains(err.Error(), "@sha256:") || !strings.Contains(err.Error(), "CI_RUNNER_IMAGE") {
		t.Fatalf("err = %v, want a refusal naming the image, CI_RUNNER_IMAGE and the digest pin", err)
	}
	if ns := r.namespaces(); len(ns) != 0 || len(r.forge.Tokens(factoryd.UpstreamUser)) != 0 {
		t.Errorf("a run began: namespaces %v", ns)
	}
}

func TestACopyNamesAHostOutsideItsEgressAndCopiesTheOtherLines(t *testing.T) {
	r := newUpstreamRig(t)
	files := upstreamCopyFiles()
	mcr := "mcr.microsoft.com/dotnet/runtime:9.0@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	chart := "https://charts.example.org/x-1.0.0.tgz@sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	// one label under a pattern of the policy is admitted, two are not
	admitted := "europe-west3-docker.pkg.dev/p/r/i:1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	deeper := "x.europe-west3-docker.pkg.dev/p/r/i:1@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	files["upstream-images.txt"] = []byte("# images\n" + upstreamGoLine + "\n" + mcr + "\n" + admitted + "\n" + deeper + "\n" + chart + " helm\n" +
		"https://github.com/SigNoz/charts/releases/download/signoz-0.151.0/signoz-0.151.0.tgz@sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff helm\n" +
		"# https://comment.example.org/x.tgz@sha256:ab helm\n\n")
	files["upstream-files.txt"] = []byte(upstreamNodeLine + "\n" +
		"tool v1 tool.tar.gz https://downloads.example.net/tool.tar.gz 1111111111111111111111111111111111111111111111111111111111111111\n")
	findings, err, seen := r.copyWith(files, upstreamClean)
	if err != nil {
		t.Fatal(err)
	}
	const fix = ", outside the copy's egress: a commit adds the host to upstreamFQDNs in internal/factoryd/upkeep_upstream_pod.go"
	want := []string{
		"upstream-images.txt: " + mcr + " names mcr.microsoft.com" + fix,
		"upstream-images.txt: " + deeper + " names x.europe-west3-docker.pkg.dev" + fix,
		"upstream-images.txt: " + chart + " names charts.example.org" + fix,
		"upstream-files.txt: https://downloads.example.net/tool.tar.gz names downloads.example.net" + fix,
	}
	if !slices.Equal(findings, want) {
		t.Errorf("findings\n%q\nwant\n%q", findings, want)
	}
	if len(seen) != 1 {
		t.Errorf("%d pods, want the copy of the other lines", len(seen))
	}
}

// A copy whose site admin's login cannot be read, or whose user cannot be
// made, ends with the scrubbed reason and the lines the egress refused.
