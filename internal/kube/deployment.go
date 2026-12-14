package kube

import "time"

// Deployment is the slice of apps/v1 Deployment the roll record reads.
type Deployment struct {
	Metadata struct {
		ManagedFields []struct {
			Manager string    `json:"manager"`
			Time    time.Time `json:"time"`
		} `json:"managedFields"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Image string `json:"image"`
					Env   []struct {
						Value string `json:"value"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Type           string    `json:"type"`
			Status         string    `json:"status"`
			Reason         string    `json:"reason"`
			LastUpdateTime time.Time `json:"lastUpdateTime"`
		} `json:"conditions"`
	} `json:"status"`
}

// Carries reports whether the pod template holds ref as an image or an
// env value.
func (d Deployment) Carries(ref string) bool {
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Image == ref {
			return true
		}
		for _, e := range c.Env {
			if e.Value == ref {
				return true
			}
		}
	}
	return false
}

// Applied is when Flux last wrote the spec: its kustomize-controller
// managedFields entry.
func (d Deployment) Applied() (time.Time, bool) {
	var at time.Time
	for _, f := range d.Metadata.ManagedFields {
		if f.Manager == "kustomize-controller" && f.Time.After(at) {
			at = f.Time
		}
	}
	return at, !at.IsZero()
}

// Live is when the Deployment's newest ReplicaSet became available.
func (d Deployment) Live() (time.Time, bool) {
	for _, c := range d.Status.Conditions {
		if c.Type == "Progressing" && c.Status == "True" && c.Reason == "NewReplicaSetAvailable" {
			return c.LastUpdateTime, true
		}
	}
	return time.Time{}, false
}
