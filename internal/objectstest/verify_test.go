package objectstest_test

import (
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

// The PUT Object example of the AWS S3 Signature Version 4 walkthrough
// (docs.aws.amazon.com, "Examples of how to derive a signing key", PUT
// Object): its request, keys and published signature.
func awsExample(signature string) *http.Request {
	r, _ := http.NewRequest(http.MethodPut, "https://examplebucket.s3.amazonaws.com/test$file.text", nil)
	r.Header.Set("Date", "Fri, 24 May 2013 00:00:00 GMT")
	r.Header.Set("x-amz-date", "20130524T000000Z")
	r.Header.Set("x-amz-storage-class", "REDUCED_REDUNDANCY")
	r.Header.Set("x-amz-content-sha256", "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072")
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,"+
		"SignedHeaders=date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class,Signature="+signature)
	return r
}

const (
	exampleKey    = "AKIAIOSFODNN7EXAMPLE"
	exampleSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	exampleSig    = "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"
)

// Verify accepts AWS's own signed PutObject example and refuses it once
// anything the signature covers is changed, so a client's signature that the
// fake accepts is one S3 accepts.
func TestVerifyHoldsToTheAWSPutObjectExample(t *testing.T) {
	body := []byte("Welcome to Amazon S3.")
	if err := objectstest.Verify(awsExample(exampleSig), body, exampleKey, exampleSecret, "us-east-1"); err != nil {
		t.Fatalf("Verify(AWS example) = %v, want nil", err)
	}
	for _, c := range []struct {
		name               string
		req                *http.Request
		body               []byte
		key, secret, where string
	}{
		{"another secret", awsExample(exampleSig), body, exampleKey, "other", "us-east-1"},
		{"another region", awsExample(exampleSig), body, exampleKey, exampleSecret, "eu-central-1"},
		{"another body", awsExample(exampleSig), []byte("Welcome to Amazon S4."), exampleKey, exampleSecret, "us-east-1"},
		{"another header value", func() *http.Request {
			r := awsExample(exampleSig)
			r.Header.Set("x-amz-storage-class", "STANDARD")
			return r
		}(), body, exampleKey, exampleSecret, "us-east-1"},
		{"another path", func() *http.Request {
			r := awsExample(exampleSig)
			r.URL.Path = "/test$file.txt"
			return r
		}(), body, exampleKey, exampleSecret, "us-east-1"},
	} {
		if err := objectstest.Verify(c.req, c.body, c.key, c.secret, c.where); err == nil {
			t.Errorf("%s: Verify accepted it", c.name)
		}
	}
}
