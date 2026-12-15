package kube_test

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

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
	want := []kube.KubeSecret{{Name: "admin-token", Type: "Opaque", Data: map[string]string{"ADMIN_TOKEN": "x"}},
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
	if _, err := k.SecretsByLabels(context.Background(), "demo-staging", labels); !errors.Is(err, kube.ErrForbidden) {
		t.Fatalf("a refused list: %v", err)
	}
}
