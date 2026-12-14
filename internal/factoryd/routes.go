package factoryd

import (
	"net/http"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// Bearer names the token a route demands before its handler runs.
type Bearer int

const (
	// BearerNone is a route whose handler reads its own token.
	BearerNone Bearer = iota
	// BearerIntake is the intake API's token.
	BearerIntake
	// BearerGateway is the token the gateway and factoryd share.
	BearerGateway
)

// Route is one HTTP route of a part.
type Route struct {
	Pattern string
	Bearer  Bearer
	Handler http.Handler
}

// Routes are every part's routes: each part lists its own, and this only
// joins the lists. store holds the reads the routes serve, kube reads the
// cluster's deployments, and op answers the sessions' looks and digests.
func Routes(r *Runner, store *PGStore, kube *kube.InClusterKube, op *OperatorModel) []Route {
	var all []Route
	all = append(all, r.flow.routes()...)
	all = append(all, r.session.routes(store)...)
	all = append(all, r.digest.routes(op)...)
	all = append(all, r.upkeep.routes(op)...)
	all = append(all, r.proofs.routes()...)
	all = append(all, r.roll.routes(store, kube)...)
	all = append(all, projectsRoutes(store)...)
	all = append(all, intakeRoutes(store, kube)...)
	return all
}
