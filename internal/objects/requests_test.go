package objects_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

func objectsClient(s *objectstest.Store) *factoryd.S3 {
	return &factoryd.S3{Endpoint: s.URL, Region: s.Region, Bucket: s.Bucket, AccessKey: s.AccessKey, SecretKey: s.SecretKey}
}

func TestAPutStoresTheBodyUnderItsKeyWithAValidSignature(t *testing.T) {
	store := objectstest.New(t)
	body := []byte(`{"kind":"tool_call"}` + "\n")
	if err := objectsClient(store).Put(context.Background(), "sessions/t1/s1.jsonl", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got, ok := store.Object("sessions/t1/s1.jsonl"); !ok || string(got) != string(body) {
		t.Fatalf("stored = (%q, %v), want (%q, true)", got, ok, body)
	}
	reqs := store.Requests()
	if len(reqs) != 1 || reqs[0].Method != "PUT" || reqs[0].Path != "/bucket/sessions/t1/s1.jsonl" || reqs[0].SignatureErr != nil {
		t.Fatalf("requests = %+v, want one signed PUT /bucket/sessions/t1/s1.jsonl", reqs)
	}
}

func TestAKeyIsEncodedInThePathButItsSlashesAreNot(t *testing.T) {
	store := objectstest.New(t)
	s := objectsClient(store)
	if err := s.Put(context.Background(), "sessions/t1/x y$.jsonl", []byte("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got, err := s.Get(context.Background(), "sessions/t1/x y$.jsonl"); err != nil || string(got) != "x" {
		t.Fatalf("Get = (%q, %v), want (x, nil)", got, err)
	}
	if p := store.Requests()[0].Path; p != "/bucket/sessions/t1/x%20y%24.jsonl" {
		t.Fatalf("path = %s, want /bucket/sessions/t1/x%%20y%%24.jsonl", p)
	}
}

func TestAGetReadsTheObjectAndAMissingOneIsNil(t *testing.T) {
	store := objectstest.New(t)
	store.Put("sessions/t1/timeline.jsonl", []byte("line\n"))
	s := objectsClient(store)
	if got, err := s.Get(context.Background(), "sessions/t1/timeline.jsonl"); err != nil || string(got) != "line\n" {
		t.Fatalf("Get = (%q, %v), want (line, nil)", got, err)
	}
	if got, err := s.Get(context.Background(), "sessions/t1/absent.jsonl"); err != nil || got != nil {
		t.Fatalf("Get absent = (%q, %v), want (nil, nil)", got, err)
	}
}

func TestADeleteRemovesTheObjectAndAMissingOneIsNoError(t *testing.T) {
	store := objectstest.New(t)
	store.Put("k", []byte("x"))
	s := objectsClient(store)
	if err := s.Delete(context.Background(), "k"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := store.Object("k"); ok {
		t.Fatal("the object is still there")
	}
	if err := s.Delete(context.Background(), "k"); err != nil {
		t.Fatalf("Delete of a missing object: %v", err)
	}
}

func TestTheStoresRefusalIsAnErrorWithItsStatus(t *testing.T) {
	store := objectstest.New(t)
	s := objectsClient(store)
	s.SecretKey = "wrong"
	err := s.Put(context.Background(), "k", []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "status 403") || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Fatalf("err = %v, want the 403 refusal with its body", err)
	}
	if len(store.Requests()) != 1 {
		t.Fatalf("requests = %d, want 1: a refusal is not retried", len(store.Requests()))
	}
}

// An endpoint without a port: the request carries the bare host name, and
// the signature must cover that host and not one with a default port.
func TestAnEndpointWithoutAPortSignsTheHostTheRequestCarries(t *testing.T) {
	store := objectstest.New(t)
	s := objectsClient(store)
	s.Endpoint, s.HTTP = "http://objects.test", store.Client()
	if err := s.Put(context.Background(), "k", []byte("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if r := store.Requests()[0]; r.SignatureErr != nil {
		t.Fatalf("signature: %v", r.SignatureErr)
	}
}

// The bytes at each edge of the kept ranges: A-Z, a-z, 0-9 stay, and the
// byte just outside each range is encoded.
func TestAKeyKeepsLettersDigitsAndUnreservedAndEncodesTheBytesBesideThem(t *testing.T) {
	store := objectstest.New(t)
	if err := objectsClient(store).Put(context.Background(), "AZaz09-._~/@[`{:", []byte("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if r := store.Requests()[0]; r.Path != "/bucket/AZaz09-._~/%40%5B%60%7B%3A" || r.SignatureErr != nil {
		t.Fatalf("path %s, signature %v; want /bucket/AZaz09-._~/%%40%%5B%%60%%7B%%3A, valid", r.Path, r.SignatureErr)
	}
}
