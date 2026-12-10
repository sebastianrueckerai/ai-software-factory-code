package kube_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

func TestANamespaceIsCreatedWithItsLabels(t *testing.T) {
	s := kubetest.New(t)
	if err := client(t, s).CreateNamespace(context.Background(), "factory-agents-t1", map[string]string{"factory.ai/task": "t1"}); err != nil {
		t.Fatal(err)
	}
	ns, ok := s.Object("/api/v1/namespaces/factory-agents-t1")
	if !ok || ns["kind"] != "Namespace" || ns["apiVersion"] != "v1" ||
		!reflect.DeepEqual(ns["metadata"].(map[string]any)["labels"], map[string]any{"factory.ai/task": "t1"}) {
		t.Fatalf("namespace = %v", ns)
	}
}

// A Terminating namespace still answers the listing by label; the listing
// with deletion state says it is Terminating and carries the labels. A bare
// key selects every value of the key, as "key=" would select only the empty.
func TestNamespacesByLabelHoldATerminatingOne(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/factory-agents-t1", `{"metadata":{"labels":{"factory.ai/task":"t1"}}}`)
	s.Put("/api/v1/namespaces/factory-agents-t2", `{"metadata":{"labels":{"factory.ai/task":"t1"},"deletionTimestamp":"2026-09-28T10:00:00Z"}}`)
	s.Put("/api/v1/namespaces/factory-agents-t3", `{"metadata":{"labels":{"factory.ai/task":"t3"}}}`)
	s.Put("/api/v1/namespaces/other", `{}`)
	k := client(t, s)
	ctx := context.Background()
	names, err := k.NamespacesByLabel(ctx, "factory.ai/task", "t1")
	if err != nil || !slices.Equal(names, []string{"factory-agents-t1", "factory-agents-t2"}) {
		t.Fatalf("NamespacesByLabel = %v, %v", names, err)
	}
	listed, err := k.ListNamespacesByLabel(ctx, "factory.ai/task", "t1")
	want := []factoryd.NamespaceInfo{
		{Name: "factory-agents-t1", Labels: map[string]string{"factory.ai/task": "t1"}},
		{Name: "factory-agents-t2", Terminating: true, Labels: map[string]string{"factory.ai/task": "t1"}},
	}
	if err != nil || !reflect.DeepEqual(listed, want) {
		t.Fatalf("ListNamespacesByLabel = %+v, %v\nwant %+v", listed, err, want)
	}
	if names, err := k.NamespacesByLabel(ctx, "factory.ai/task", ""); err != nil || len(names) != 3 {
		t.Fatalf("by the key alone = %v, %v; want the three task namespaces", names, err)
	}
	var sel []string
	for _, r := range s.Requests() {
		sel = append(sel, r.Query.Get("labelSelector"))
	}
	if !slices.Equal(sel, []string{"factory.ai/task=t1", "factory.ai/task=t1", "factory.ai/task"}) {
		t.Fatalf("selectors = %q", sel)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.NamespacesByLabel(ctx, "factory.ai/task", "t1"); err == nil {
		t.Fatal("a failed list answered names")
	}
}

func TestANamespacesLabelIsReadAndAMissingOneIsEmpty(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/demo-staging", `{"metadata":{"labels":{"factory/project":"demo"}}}`)
	k := client(t, s)
	ctx := context.Background()
	if v, err := k.NamespaceLabel(ctx, "demo-staging", "factory/project"); err != nil || v != "demo" {
		t.Errorf("project label = %q, %v", v, err)
	}
	if v, err := k.NamespaceLabel(ctx, "demo-staging", "factory/objects"); err != nil || v != "" {
		t.Errorf("an absent label = %q, %v; want empty and no error", v, err)
	}
	if _, err := k.NamespaceLabel(ctx, "gone", "factory/project"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing namespace: %v, want ErrNotFound", err)
	}
}

func TestANamespaceIsDeleted(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/a", `{}`)
	if err := client(t, s).DeleteNamespace(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Object("/api/v1/namespaces/a"); ok {
		t.Fatal("the namespace is still there")
	}
}

// Delete says whether the object was there: an object already gone, or
// gone between the read and the delete, is no error.
func TestDeleteSaysWhetherTheObjectWasThere(t *testing.T) {
	const path = "/api/v1/namespaces/x/secrets/y"
	s := kubetest.New(t)
	s.Put(path, `{}`)
	k := client(t, s)
	ctx := context.Background()
	if was, err := k.Delete(ctx, path); err != nil || !was {
		t.Fatalf("Delete = %v, %v; want true", was, err)
	}
	if _, ok := s.Object(path); ok {
		t.Fatal("the object is still there")
	}
	if was, err := k.Delete(ctx, path); err != nil || was {
		t.Fatalf("Delete of a gone object = %v, %v; want false, nil", was, err)
	}
	s.Put(path, `{}`)
	s.Fail(nil, kubetest.Status(404, `{"kind":"Status","reason":"NotFound"}`))
	if was, err := k.Delete(ctx, path); err != nil || was {
		t.Fatalf("Delete of an object gone after the read = %v, %v; want false, nil", was, err)
	}
	s.Fail(kubetest.Status(403, "no"))
	if _, err := k.Delete(ctx, path); !errors.Is(err, factoryd.ErrForbidden) {
		t.Fatalf("a refused read: %v", err)
	}
	s.Fail(nil, kubetest.Status(403, "no"))
	if _, err := k.Delete(ctx, path); !errors.Is(err, factoryd.ErrForbidden) {
		t.Fatalf("a refused delete: %v", err)
	}
}
