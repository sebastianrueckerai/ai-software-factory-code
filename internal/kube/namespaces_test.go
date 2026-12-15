package kube_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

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
	want := []kube.NamespaceInfo{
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
	if _, err := k.Delete(ctx, path); !errors.Is(err, kube.ErrForbidden) {
		t.Fatalf("a refused read: %v", err)
	}
	s.Fail(nil, kubetest.Status(403, "no"))
	if _, err := k.Delete(ctx, path); !errors.Is(err, kube.ErrForbidden) {
		t.Fatalf("a refused delete: %v", err)
	}
}
