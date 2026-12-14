package worker

import (
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// SandboxTools are the tools of the sandbox base as the brief names them,
// each with the apt packages of Dockerfile.sandbox behind it. A test holds
// this table to the Dockerfile.
var SandboxTools = []struct {
	Text string
	apt  []string
}{
	{"git", []string{"git"}},
	{"curl", []string{"curl"}},
	{"ripgrep (rg)", []string{"ripgrep"}},
	{"ssh", []string{"openssh-client"}},
	{"gcc and make", []string{"gcc", "make"}},
	{"python3", []string{"python3"}},
	{"PostgreSQL 17 (server and client, for tests)", []string{"postgresql-17", "postgresql-client-17"}},
}

// FactoryTools are what the factory's image adds to the base, from stages
// of the image.
var FactoryTools = []string{"Go 1.26", "Node 24 with npm"}

// FactoryStack is what the factory's image adds to the sandbox base as an
// image of factory/images.yaml: Go and Node at upstream-files.txt's golang
// and node lines, the Go env and PATH of the image's final stage, and its
// registries. A test holds it to Dockerfile.sandbox.
func FactoryStack() policy.ImageSpec {
	golang, node := pins.FileOf("golang"), pins.FileOf("node")
	return policy.ImageSpec{
		Upstream: []policy.UpstreamLine{
			{Name: "go", URL: golang.URL, SHA256: golang.SHA256, To: "/usr/local/go", Strip: 1},
			{Name: "node", URL: node.URL, SHA256: node.SHA256, To: "/usr/local", Strip: 1},
		},
		Env: map[string]string{
			"GOTOOLCHAIN": "local",
			"GOPROXY":     "http://" + AthensHost + ":3000",
			"GOSUMDB":     "sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8 http://" + AthensHost + ":3000/sumdb/sum.golang.org",
		},
		Path:   []string{"/usr/local/go/bin", "/home/worker/go/bin"},
		Egress: slices.Clone(SandboxRegistries),
	}
}

// sandboxIncidental are the image's packages that are no tool the agent
// is told about.
var sandboxIncidental = []string{"ca-certificates", "tzdata", "xz-utils", "libc6-dev", "libpq5", "postgresql-common", "postgresql-client-common"}

// SandboxFacts is the brief's statement of what the sandbox has and
// reaches: the factory's image for a nil m, else the base's tools, m's and
// m's registries. The names are those the sandbox's egress policy and DNS
// allowlist are built from (SandboxRegistries and the module proxy for
// the factory's image).
func SandboxFacts(m *imagegen.Manifest) string {
	const noInstall = "A tool those hosts do not serve cannot be installed at runtime."
	has := make([]string, len(SandboxTools))
	for i, t := range SandboxTools {
		has[i] = t.Text
	}
	if m == nil {
		return "The sandbox has " + strings.Join(append(has, FactoryTools...), ", ") + ". It reaches the factory's gateway and Git server and " +
			AthensHost + ", " + strings.Join(SandboxRegistries, ", ") + " (the Go module proxy and the npm registry); every other name fails to resolve. " + noInstall
	}
	reach := "no package registries"
	if len(m.Egress) > 0 {
		reach = strings.Join(m.Egress, ", ")
	}
	return "The sandbox has " + strings.Join(append(has, m.Tools...), ", ") + ". It reaches the factory's gateway and Git server and its Go module proxy " +
		AthensHost + ", and " + reach + "; every other name fails to resolve. " + noInstall
}

// WipOnCommit is the query of the /wip ask an agent's commit starts.
const WipOnCommit = "on=commit"

// StepEgressProbe is the worker's start step that holds the sandbox to its
// egress policy (roadmap 42).
const StepEgressProbe = "egress probe"

// SandboxUID is the sandbox's uid and gid: its pods' runAsUser and
// runAsGroup, Dockerfile.sandbox's USER, and what the worker's egress
// probe holds itself to.
const SandboxUID = 1000

// CheckEgressTargets checks the egress probe's targets: the canary is a
// name and a port, as its name is the DNS probe's too, and the direct IP
// an IP and a port.
func CheckEgressTargets(canary, directIP string) error {
	if host, ok := hostPort(canary); !ok || host == "" || net.ParseIP(host) != nil {
		return fmt.Errorf("the egress canary must be a name and a port, is %q", canary)
	}
	if host, ok := hostPort(directIP); !ok || net.ParseIP(host) == nil {
		return fmt.Errorf("the egress direct IP must be an IP and a port, is %q", directIP)
	}
	return nil
}

// WorkflowDirMessage is what the worker tells a session at its first
// change of file under the workflow directory dir: the push's refusal
// before the push, so the agent reverts it while its work is in hand.
func WorkflowDirMessage(dir, file string) string {
	return fmt.Sprintf("you changed %s under %s/: the push will refuse it — refusing to push: %s/ differs from the base. Revert that file and do the work without touching it.", file, dir, dir)
}

// hostPort splits s into its host and a port from 1 to 65535.
func hostPort(s string) (string, bool) {
	host, port, err := net.SplitHostPort(s)
	n, perr := strconv.Atoi(port)
	return host, err == nil && perr == nil && n > 0 && n < 1<<16
}

// AthensHost is the factory's Go module proxy (infra k8s/platform/athens):
// every sandbox and the CI runner fetch Go modules from it.
const AthensHost = "athens.platform.svc.cluster.local"

// SandboxRegistries are the public names a sandbox on the factory's image
// reaches on 443: the npm registry alone, for the image carries Node. Its
// Go modules come from the factory's own proxy, athensEgress. A project
// image's sandbox reaches its own egress instead.
var SandboxRegistries = []string{"registry.npmjs.org"}
