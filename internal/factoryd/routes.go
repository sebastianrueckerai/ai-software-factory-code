package factoryd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	all = append(all, r.session.routes(store, op)...)
	all = append(all, r.digest.routes(op)...)
	all = append(all, r.proofs.routes()...)
	all = append(all, r.roll.routes(store, kube)...)
	all = append(all, policyRoutes(store)...)
	all = append(all, intakeRoutes(store, kube)...)
	return all
}

// PolicyHandler serves GET /policy: the version in force, its whole tree.
func PolicyHandler(store *PGStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, ok, err := store.CurrentPolicy(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no policy version loaded", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, v)
	}
}

// maxCostDays bounds one GET /costs range.
const maxCostDays = 366

// CostsHandler serves GET /costs?from=YYYY-MM-DD&to=YYYY-MM-DD (UTC days,
// both included, each defaulting to today): per-day totals by kind and
// per-task totals with their lines (kind and ref) from the ledger.
func CostsHandler(store *PGStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		today := time.Now().UTC().Format(policy.DateLayout)
		day := func(name string) (time.Time, error) {
			v := r.URL.Query().Get(name)
			if v == "" {
				v = today
			}
			t, err := time.Parse(policy.DateLayout, v)
			if err != nil {
				return t, fmt.Errorf("%s: want YYYY-MM-DD", name)
			}
			return t, nil
		}
		from, err := day("from")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		to, err := day("to")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if to.Before(from) || to.Sub(from) > maxCostDays*24*time.Hour {
			http.Error(w, fmt.Sprintf("want from <= to, at most %d days apart", maxCostDays), http.StatusBadRequest)
			return
		}
		c, err := store.Costs(r.Context(), from, to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, c)
	}
}

// writeJSON answers one API request with v as JSON, best effort.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) // #nosec G104 -- best-effort response write
}

// policyRoutes are the intake API's reads of the policy and the costs.
func policyRoutes(store *PGStore) []Route {
	return []Route{
		{"GET /policy", BearerIntake, PolicyHandler(store)},
		{"GET /costs", BearerIntake, CostsHandler(store)},
	}
}

// intakeRoutes are a project's read of what fires in its namespaces, which
// carries its own read token.
func intakeRoutes(store *PGStore, kube *kube.InClusterKube) []Route {
	return []Route{{"GET /projects/{name}/alerts", BearerNone, ProjectAlertsHandler(store, store, kube, store)}}
}
