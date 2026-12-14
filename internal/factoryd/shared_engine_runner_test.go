package factoryd

import (
	"fmt"
)

// containerEnv flattens a container's env into name → value, a secret
// reference into secret:<name>/<key>.
func containerEnv(container map[string]any) map[string]string {
	env := map[string]string{}
	for _, e := range container["env"].([]map[string]any) {
		if v, ok := e["value"].(string); ok {
			env[e["name"].(string)] = v
		} else if ref, ok := e["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any); ok {
			env[e["name"].(string)] = fmt.Sprintf("secret:%s/%s", ref["name"], ref["key"])
		}
	}
	return env
}
