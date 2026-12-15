package intake_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A rule that fires when its condition held at every step of the window must see the whole
// window. A series born inside it, such as a roll's new ReplicaSet, holds for its few steps
// and must not fire the rule early.
func TestAllTheTimesRulesRequireAFullWindow(t *testing.T) {
	var files []string
	for _, dir := range []string{"../../k8s/alerts", "../../k8s/platform/signoz/project-rules"} {
		more, err := filepath.Glob(dir + "/*.json")
		if err != nil {
			t.Fatalf("rules in %s: %v", dir, err)
		}
		files = append(files, more...)
	}
	if len(files) == 0 {
		t.Fatalf("no rules found")
	}
	seen := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			Condition struct {
				RequireMinPoints  bool `json:"requireMinPoints"`
				RequiredNumPoints int  `json:"requiredNumPoints"`
				CompositeQuery    struct {
					Queries []struct {
						Spec struct {
							StepInterval int `json:"stepInterval"`
						} `json:"spec"`
					} `json:"queries"`
				} `json:"compositeQuery"`
				Thresholds struct {
					Spec []struct {
						MatchType string `json:"matchType"`
					} `json:"spec"`
				} `json:"thresholds"`
			} `json:"condition"`
			Evaluation struct {
				Spec struct {
					EvalWindow string `json:"evalWindow"`
				} `json:"spec"`
			} `json:"evaluation"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if len(r.Condition.Thresholds.Spec) == 0 || r.Condition.Thresholds.Spec[0].MatchType != "2" {
			continue
		}
		seen++
		window, err := time.ParseDuration(r.Evaluation.Spec.EvalWindow)
		if err != nil {
			t.Fatalf("%s: evalWindow: %v", f, err)
		}
		step := r.Condition.CompositeQuery.Queries[0].Spec.StepInterval
		if want := int(window.Seconds()) / step; !r.Condition.RequireMinPoints || r.Condition.RequiredNumPoints != want {
			t.Errorf("%s: requireMinPoints %v, requiredNumPoints %d, want true and %d (%s in steps of %d s)",
				filepath.Base(f), r.Condition.RequireMinPoints, r.Condition.RequiredNumPoints, want, window, step)
		}
	}
	if seen != 3 {
		t.Fatalf("%d all-the-times rules, want the two roll rules and ci-queue-p95", seen)
	}
}

// A restart rule counts each container start once. SigNoz may store one start several times,
// the copies differing only in their arrival. A copy keeps the event's own time, and a crash
// restart in the same pod moves it. Both Deployments run one replica.
func TestRestartRulesCountEachStartOnce(t *testing.T) {
	for _, f := range []string{"../../k8s/alerts/restarts-factoryd.json", "../../k8s/alerts/restarts-gateway.json"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			Condition struct {
				CompositeQuery struct {
					Queries []struct {
						Spec struct {
							Aggregations []struct {
								Expression string `json:"expression"`
							} `json:"aggregations"`
						} `json:"spec"`
					} `json:"queries"`
				} `json:"compositeQuery"`
			} `json:"condition"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		q := r.Condition.CompositeQuery.Queries
		if len(q) != 1 || len(q[0].Spec.Aggregations) != 1 || q[0].Spec.Aggregations[0].Expression != "count_distinct(timestamp)" {
			t.Errorf("%s aggregates %+v, want count_distinct(timestamp): one count per start, not per stored copy", f, q)
		}
	}
}
