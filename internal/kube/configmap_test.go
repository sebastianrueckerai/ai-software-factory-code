package kube_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// A write replaces the data and keeps the labels Flux owns the object by; a
// ConfigMap that no manifest made is not created.
func TestSetConfigMapDataReplacesTheDataAlone(t *testing.T) {
	ctx := context.Background()
	s := kubetest.New(t)
	k := client(t, s)
	const path = "/api/v1/namespaces/factory/configmaps/part-move"
	s.Put(path, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"part-move","namespace":"factory","labels":{"owner":"flux"}},"data":{"id":"t-1","phase":"ended"}}`)
	want := map[string]string{"id": "t-2"}
	if err := k.SetConfigMapData(ctx, "factory", "part-move", want); err != nil {
		t.Fatal(err)
	}
	if got, err := k.ConfigMapData(ctx, "factory", "part-move"); err != nil || !maps.Equal(got, want) {
		t.Errorf("data %v, %v; want %v", got, err, want)
	}
	obj, _ := s.Object(path)
	if l, _ := obj["metadata"].(map[string]any)["labels"].(map[string]any); l["owner"] != "flux" {
		t.Errorf("labels %v, want them kept", l)
	}
	if err := k.SetConfigMapData(ctx, "factory", "gone", want); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a write to a missing ConfigMap: %v, want not found", err)
	}
}
