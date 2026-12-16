package factoryd

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// NewReadToken is a fresh FACTORY_READ_TOKEN and the hash the row keeps.
func NewReadToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on Linux
	}
	token = hex.EncodeToString(b)
	return token, kernel.HashToken(token)
}

// ListenerYAML is what the infra commit for the project's hostnames adds
// to the edge gateway: one HTTPS listener per hostname
// admitting only its namespace, its Certificate, and the hostnames for
// the HTTP to HTTPS redirect route.
func ListenerYAML(p kernel.Project) string {
	var listeners, certs, hosts strings.Builder
	for _, e := range p.Environments {
		if e.Hostname == "" {
			continue
		}
		label, _, _ := strings.Cut(e.Hostname, ".")
		secret := strings.ReplaceAll(e.Hostname, ".", "-")
		fmt.Fprintf(&listeners, `    - name: https-%s
      protocol: HTTPS
      port: 443
      hostname: %s
      tls:
        mode: Terminate
        certificateRefs:
          - kind: Secret
            name: %s-tls
      allowedRoutes:
        namespaces:
          from: Selector
          selector:
            matchLabels: {kubernetes.io/metadata.name: %s}
`, label, e.Hostname, secret, e.Namespace)
		fmt.Fprintf(&certs, `---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: %s
  namespace: forgejo
spec:
  secretName: %s-tls
  dnsNames: [%s]
  issuerRef:
    name: letsencrypt-production
    kind: ClusterIssuer
`, secret, secret, e.Hostname)
		fmt.Fprintf(&hosts, ", %s", e.Hostname)
	}
	if listeners.Len() == 0 {
		return ""
	}
	return "# k8s/platform/gateway-api/edge.yaml: append to edge-gateway's listeners\n" + listeners.String() +
		"# add to the git-redirect route's hostnames: " + strings.TrimPrefix(hosts.String(), ", ") + "\n" + certs.String()
}
