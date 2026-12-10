package kube_test

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestAServiceAccountIsCreatedInItsNamespace(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	if err := k.CreateServiceAccount(context.Background(), "factory-agents-t1", "task-t1"); err != nil {
		t.Fatal(err)
	}
	sa, ok := s.Object("/api/v1/namespaces/factory-agents-t1/serviceaccounts/task-t1")
	if !ok || sa["kind"] != "ServiceAccount" {
		t.Fatalf("service account = %v", sa)
	}
	if err := k.CreateServiceAccount(context.Background(), "factory-agents-t1", "task-t1"); err != factoryd.ErrAlreadyExists {
		t.Fatalf("a second create: %v, want ErrAlreadyExists", err)
	}
}

// A secret's type defaults to Opaque, its values go as stringData.
func TestASecretIsCreatedOpaqueUnlessTyped(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	ctx := context.Background()
	if err := k.CreateSecret(ctx, "ns", "task-git", "", map[string]string{"PUSH_TOKEN": "s3cret"}); err != nil {
		t.Fatal(err)
	}
	if err := k.CreateSecret(ctx, "ns", "pull", "kubernetes.io/dockerconfigjson", map[string]string{".dockerconfigjson": "{}"}); err != nil {
		t.Fatal(err)
	}
	git, _ := s.Object("/api/v1/namespaces/ns/secrets/task-git")
	pull, _ := s.Object("/api/v1/namespaces/ns/secrets/pull")
	if git["type"] != "Opaque" || !reflect.DeepEqual(git["stringData"], map[string]any{"PUSH_TOKEN": "s3cret"}) || git["kind"] != "Secret" {
		t.Errorf("git secret = %v", git)
	}
	if pull["type"] != "kubernetes.io/dockerconfigjson" {
		t.Errorf("pull secret = %v", pull)
	}
}

func TestASecretsDataIsReadDecoded(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/factory/secrets/forgejo-registry", `{"data":{".dockerconfigjson":"`+b64("{}")+`"}}`)
	s.Put("/api/v1/namespaces/factory/secrets/broken", `{"data":{"k":"not base64!"}}`)
	k := client(t, s)
	ctx := context.Background()
	if data, err := k.GetSecretData(ctx, "factory", "forgejo-registry"); err != nil || !reflect.DeepEqual(data, map[string]string{".dockerconfigjson": "{}"}) {
		t.Errorf("GetSecretData = %v, %v", data, err)
	}
	if _, err := k.GetSecretData(ctx, "factory", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing secret: %v, want ErrNotFound", err)
	}
	if _, err := k.GetSecretData(ctx, "factory", "broken"); err == nil || !strings.HasPrefix(err.Error(), "kube secret factory/broken: ") {
		t.Errorf("an undecodable value: %v, want the secret named", err)
	}
}

// SecretsByLabels selects by every label, keys sorted, and decodes each
// secret; one undecodable value fails the whole list.
func TestSecretsByLabelsSelectByEveryLabel(t *testing.T) {
	s := kubetest.New(t)
	both := `"labels":{"kustomize.toolkit.fluxcd.io/name":"demo-app","kustomize.toolkit.fluxcd.io/namespace":"demo-staging"}`
	s.Put("/api/v1/namespaces/demo-staging/secrets/admin-token", `{"metadata":{`+both+`},"type":"Opaque","data":{"ADMIN_TOKEN":"`+b64("x")+`"}}`)
	s.Put("/api/v1/namespaces/demo-staging/secrets/registry", `{"metadata":{`+both+`},"type":"kubernetes.io/dockerconfigjson","data":{".dockerconfigjson":"`+b64("{}")+`"}}`)
	s.Put("/api/v1/namespaces/demo-staging/secrets/other", `{"metadata":{"labels":{"kustomize.toolkit.fluxcd.io/name":"demo-app"}},"type":"Opaque"}`)
	s.Put("/api/v1/namespaces/demo-prod/secrets/admin-token", `{"metadata":{`+both+`},"type":"Opaque"}`)
	k := client(t, s)
	labels := map[string]string{"kustomize.toolkit.fluxcd.io/namespace": "demo-staging", "kustomize.toolkit.fluxcd.io/name": "demo-app"}
	got, err := k.SecretsByLabels(context.Background(), "demo-staging", labels)
	want := []factoryd.KubeSecret{{Name: "admin-token", Type: "Opaque", Data: map[string]string{"ADMIN_TOKEN": "x"}},
		{Name: "registry", Type: "kubernetes.io/dockerconfigjson", Data: map[string]string{".dockerconfigjson": "{}"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("SecretsByLabels = %+v, %v\nwant %+v", got, err, want)
	}
	if sel := s.Requests()[0].Query.Get("labelSelector"); sel != "kustomize.toolkit.fluxcd.io/name=demo-app,kustomize.toolkit.fluxcd.io/namespace=demo-staging" {
		t.Errorf("labelSelector = %q, want the keys sorted", sel)
	}
	s.Put("/api/v1/namespaces/demo-staging/secrets/broken", `{"metadata":{`+both+`},"data":{"k":"!"}}`)
	if got, err := k.SecretsByLabels(context.Background(), "demo-staging", labels); err == nil || got != nil {
		t.Fatalf("with an undecodable secret = %+v, %v; want the error alone", got, err)
	}
	s.Fail(kubetest.Status(403, "no"))
	if _, err := k.SecretsByLabels(context.Background(), "demo-staging", labels); !errors.Is(err, factoryd.ErrForbidden) {
		t.Fatalf("a refused list: %v", err)
	}
}
