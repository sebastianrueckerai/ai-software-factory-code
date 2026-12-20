package kube_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// CanI is kubectl auth can-i: one SubjectAccessReview of the account with
// the groups its token carries, the resource in its group, answered by
// status.allowed.
func TestCanIIsOneSubjectAccessReviewOfTheAccountAndItsGroups(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	const user = "system:serviceaccount:factory-agents-gate-acme:gate"
	s.Allow(user, "list", "pods", "acme-staging")
	if yes, err := k.CanI(context.Background(), user, "list", "pods", "acme-staging"); err != nil || !yes {
		t.Errorf("list pods in acme-staging = %v, %v, want yes", yes, err)
	}
	if yes, err := k.CanI(context.Background(), user, "create", "deployments.apps", "acme-staging"); err != nil || yes {
		t.Errorf("create deployments in acme-staging = %v, %v, want no", yes, err)
	}
	var asked []string
	for _, r := range s.Requests() {
		if r.Method != http.MethodPost || r.Path != "/apis/authorization.k8s.io/v1/subjectaccessreviews" {
			continue
		}
		var sar struct {
			Kind string `json:"kind"`
			Spec struct {
				User   string            `json:"user"`
				Groups []string          `json:"groups"`
				Attrs  map[string]string `json:"resourceAttributes"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(r.Body, &sar); err != nil {
			t.Fatal(err)
		}
		asked = append(asked, fmt.Sprintf("%s %s %v %v", sar.Kind, sar.Spec.User, sar.Spec.Groups, sar.Spec.Attrs))
	}
	groups := "system:serviceaccounts system:serviceaccounts:factory-agents-gate-acme system:authenticated"
	want := []string{
		fmt.Sprintf("SubjectAccessReview %s [%s] map[group: namespace:acme-staging resource:pods verb:list]", user, groups),
		fmt.Sprintf("SubjectAccessReview %s [%s] map[group:apps namespace:acme-staging resource:deployments verb:create]", user, groups),
	}
	if !slices.Equal(asked, want) {
		t.Errorf("the reviews sent = %q,\nwant %q", asked, want)
	}
}
