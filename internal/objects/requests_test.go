package objects_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

func objectsClient(s *objectstest.Store) *objects.S3 {
	return &objects.S3{Endpoint: s.URL, Region: s.Region, Bucket: s.Bucket, AccessKey: s.AccessKey, SecretKey: s.SecretKey}
}

// A put stores the body under its key, a get reads it back, a delete
// removes it; a missing object reads as nil and deletes with no error.
func TestAnObjectIsPutReadAndDeleted(t *testing.T) {
	ctx := context.Background()
	store := objectstest.New(t)
	s := objectsClient(store)
	body := []byte(`{"kind":"tool_call"}` + "\n")
	if err := s.Put(ctx, "sessions/t1/s1.jsonl", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got, err := s.Get(ctx, "sessions/t1/s1.jsonl"); err != nil || string(got) != string(body) {
		t.Fatalf("Get = (%q, %v), want (%q, nil)", got, err, body)
	}
	if err := s.Delete(ctx, "sessions/t1/s1.jsonl"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := store.Object("sessions/t1/s1.jsonl"); ok {
		t.Fatal("the object is still there")
	}
	if got, err := s.Get(ctx, "sessions/t1/s1.jsonl"); err != nil || got != nil {
		t.Fatalf("Get of a missing object = (%q, %v), want (nil, nil)", got, err)
	}
	if err := s.Delete(ctx, "sessions/t1/s1.jsonl"); err != nil {
		t.Fatalf("Delete of a missing object: %v", err)
	}
	for i, r := range store.Requests() {
		if r.SignatureErr != nil {
			t.Errorf("request %d (%s %s): signature %v", i, r.Method, r.Path, r.SignatureErr)
		}
	}
}

// The store accepts the signature of any key, whose bytes beside the kept
// ranges are encoded and whose slashes are not, and of an endpoint without
// a port, whose request carries the bare host.
func TestTheSignatureHoldsForAnyKeyAndHost(t *testing.T) {
	store := objectstest.New(t)
	if err := objectsClient(store).Put(context.Background(), "AZaz09-._~/@[`{: $", []byte("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if r := store.Requests()[0]; r.Path != "/bucket/AZaz09-._~/%40%5B%60%7B%3A%20%24" || r.SignatureErr != nil {
		t.Fatalf("path %s, signature %v; want /bucket/AZaz09-._~/%%40%%5B%%60%%7B%%3A%%20%%24, valid", r.Path, r.SignatureErr)
	}

	portless := objectstest.New(t)
	s := objectsClient(portless)
	s.Endpoint, s.HTTP = "http://objects.test", portless.Client()
	if err := s.Put(context.Background(), "k", []byte("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if r := portless.Requests()[0]; r.SignatureErr != nil {
		t.Fatalf("an endpoint without a port: signature %v", r.SignatureErr)
	}
}
