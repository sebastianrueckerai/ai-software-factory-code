package factoryd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
)

// forgejoImage is the Forgejo image the chart pins, by the same digest:
// upstream-images.txt's line.
func forgejoImage(t *testing.T) string {
	t.Helper()
	for _, l := range pins.Images() {
		if strings.HasPrefix(l.Ref, "code.forgejo.org/forgejo/forgejo:") {
			return l.Ref
		}
	}
	t.Fatal("upstream-images.txt names no code.forgejo.org/forgejo/forgejo image")
	return ""
}

// containerRuntime is docker or podman, whichever answers; it skips the
// test when neither does (main CI's dind cannot pull and port-map images).
func containerRuntime(t *testing.T) string {
	t.Helper()
	if os.Getenv("FACTORYD_FORGEJO_TEST") == "" {
		t.Skip("set FACTORYD_FORGEJO_TEST=1 to run the Forgejo container tests (main CI's dind cannot pull and port-map the image)")
	}
	for _, rt := range []string{"docker", "podman"} {
		if _, err := exec.LookPath(rt); err == nil && exec.Command(rt, "info").Run() == nil {
			return rt
		}
	}
	t.Skip("no container runtime answers (docker or podman): the Forgejo container cannot start")
	return ""
}

// startForgejo runs a disposable Forgejo container with a site
// admin and returns its base URL and the admin's login; it skips when no
// container runtime answers.
func startForgejo(t *testing.T) (string, AdminAuth) {
	t.Helper()
	runtime, image := containerRuntime(t), forgejoImage(t)
	out, err := exec.Command(runtime, "run", "-d", "--rm", "-p", "127.0.0.1::3000",
		"-e", "FORGEJO__security__INSTALL_LOCK=true", "-e", "FORGEJO__database__DB_TYPE=sqlite3",
		"-e", "FORGEJO__actions__ENABLED=true",
		// Production's ROOT_URL is https (k8s/platform/forgejo/helmrelease.yaml),
		// which makes Forgejo mark its session cookie Secure by default; an http
		// ROOT_URL here would hide that and let JobLog's httpsJar go untested.
		"-e", "FORGEJO__server__ROOT_URL=https://git.example.org/", image).CombinedOutput()
	if err != nil {
		t.Fatalf("%s run %s: %v\n%s", runtime, image, err, out)
	}
	// the id is the last line: a first run prints the image's pull before it
	id := strings.TrimSpace(string(out))
	id = id[strings.LastIndex(id, "\n")+1:]
	t.Cleanup(func() { exec.Command(runtime, "stop", id).Run() }) // #nosec G104 -- --rm removes it; a failed stop leaves a container, not a wrong result
	deadline := time.Now().Add(60 * time.Second)
	var base, version string
	for {
		var err error
		if base == "" {
			var out []byte
			if out, err = exec.Command(runtime, "port", id, "3000").CombinedOutput(); err == nil {
				base = "http://" + strings.TrimSpace(strings.Split(string(out), "\n")[0])
			}
		}
		if base != "" {
			var resp *http.Response
			if resp, err = http.Get(base + "/api/v1/version"); err == nil {
				var v struct{ Version string }
				err = json.NewDecoder(resp.Body).Decode(&v)
				resp.Body.Close()
				if err == nil && resp.StatusCode == http.StatusOK {
					version = v.Version
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Forgejo (%s) did not answer within a minute: %v", base, err)
		}
		time.Sleep(time.Second)
	}
	name, _, _ := strings.Cut(image, "@")
	if want, _, _ := strings.Cut(name[strings.LastIndex(name, ":")+1:], "-"); version != want && !strings.HasPrefix(version, want+"+") {
		t.Fatalf("the harness Forgejo reports version %q, its image %s names %s", version, image, want)
	}
	a := AdminAuth{User: "t99admin", Password: "t99-admin-" + fmt.Sprint(time.Now().UnixNano())}
	out, err = exec.Command(runtime, "exec", "-u", "git", id, "forgejo", "admin", "user", "create", "--admin",
		"--username", a.User, "--password", a.Password, "--email", "t99admin@example.org", "--must-change-password=false").CombinedOutput()
	if err != nil {
		t.Fatalf("create the site admin: %v\n%s", err, out)
	}
	return base, a
}
