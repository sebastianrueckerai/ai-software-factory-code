package kube_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const cnp = "/apis/cilium.io/v2/namespaces/factory-agents-t1/ciliumnetworkpolicies/worker-egress"

// A network policy is created once; the apply creates or replaces it by
// one server-side apply with factoryd as the field manager; the spec reads
// back, and a missing policy is ErrNotFound.
func TestANetworkPolicyIsCreatedAppliedAndRead(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	ctx := context.Background()
	spec := map[string]any{"endpointSelector": map[string]any{}}
	if err := k.CreateCiliumNetworkPolicy(ctx, "factory-agents-t1", "worker-egress", spec); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Object(cnp)
	if p["apiVersion"] != "cilium.io/v2" || p["kind"] != "CiliumNetworkPolicy" || p["spec"] == nil {
		t.Fatalf("created policy = %v", p)
	}
	if err := k.CreateCiliumNetworkPolicy(ctx, "factory-agents-t1", "worker-egress", spec); err != factoryd.ErrAlreadyExists {
		t.Fatalf("a second create: %v, want ErrAlreadyExists", err)
	}
	egress := map[string]any{"egress": []any{map[string]any{"toCIDR": []any{"203.0.113.7/32"}}}}
	if err := k.ApplyCiliumNetworkPolicy(ctx, "factory-agents-t1", "worker-egress", egress); err != nil {
		t.Fatal(err)
	}
	apply := s.Requests()[len(s.Requests())-1]
	if apply.Method != "PATCH" || apply.ContentType != "application/apply-patch+yaml" || apply.Query.Get("fieldManager") != "factoryd" || apply.Query.Get("force") != "true" {
		t.Fatalf("apply = %s %s ?%v", apply.Method, apply.ContentType, apply.Query)
	}
	got, err := k.CiliumNetworkPolicySpec(ctx, "factory-agents-t1", "worker-egress")
	if err != nil || fmt.Sprint(got["egress"]) != "[map[toCIDR:[203.0.113.7/32]]]" {
		t.Fatalf("CiliumNetworkPolicySpec = %v, %v", got, err)
	}
	if err := k.ApplyCiliumNetworkPolicy(ctx, "factory-agents-t2", "worker-egress", egress); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Object("/apis/cilium.io/v2/namespaces/factory-agents-t2/ciliumnetworkpolicies/worker-egress"); !ok {
		t.Fatal("the apply made no policy where none was")
	}
	if _, err := k.CiliumNetworkPolicySpec(ctx, "factory-agents-t1", "missing"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a missing policy: %v, want ErrNotFound", err)
	}
}

func TestCreatePostsTheObjectToItsCollection(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	quota := map[string]any{"apiVersion": "v1", "kind": "ResourceQuota", "metadata": map[string]any{"name": "project"}}
	if err := k.Create(context.Background(), "/api/v1/namespaces/factory-agents-t1/resourcequotas", quota); err != nil {
		t.Fatal(err)
	}
	if q, ok := s.Object("/api/v1/namespaces/factory-agents-t1/resourcequotas/project"); !ok || q["kind"] != "ResourceQuota" {
		t.Fatalf("quota = %v", q)
	}
	if err := k.Create(context.Background(), "/api/v1/namespaces/factory-agents-t1/resourcequotas", quota); err != factoryd.ErrAlreadyExists {
		t.Fatalf("a second create: %v, want ErrAlreadyExists", err)
	}
}
