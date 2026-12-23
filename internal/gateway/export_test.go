package gateway

import "time"

// ToolWaits are the longest waits of the tools the gateway serves, each
// cut there.
var ToolWaits = map[string]time.Duration{
	"digest": digestTimeout, "analyze_image": imageLookTimeout, "a hand-over to factoryd": escalationTimeout,
	"ci_log": ciLogTimeout, "deployment_health": deploymentHealthTimeout, "a commission": createTimeout,
}
