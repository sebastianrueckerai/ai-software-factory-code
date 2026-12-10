package objectstest_test

import (
	"net/http"
	"strings"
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

func TestVerifyAcceptsTheAWSPutObjectExample(t *testing.T) {
	if err := objectstest.Verify(awsExample(exampleSig), []byte("Welcome to Amazon S3."), exampleKey, exampleSecret, "us-east-1"); err != nil {
		t.Fatalf("Verify(AWS example) = %v, want nil", err)
	}
}

func TestVerifyRefusesWhatTheSignatureDoesNotCover(t *testing.T) {
	body := []byte("Welcome to Amazon S3.")
	for _, c := range []struct {
		name               string
		req                *http.Request
		body               []byte
		key, secret, where string
		want               string
	}{
		{"another signature", awsExample(strings.Repeat("0", 64)), body, exampleKey, exampleSecret, "us-east-1", "signature does not match"},
		{"another secret", awsExample(exampleSig), body, exampleKey, "other", "us-east-1", "signature does not match"},
		{"another access key", awsExample(exampleSig), body, "AKIDOTHER", exampleSecret, "us-east-1", "credential"},
		{"another region", awsExample(exampleSig), body, exampleKey, exampleSecret, "eu-central-1", "credential"},
		{"another body", awsExample(exampleSig), []byte("Welcome to Amazon S4."), exampleKey, exampleSecret, "us-east-1", "x-amz-content-sha256"},
		{"another header value", func() *http.Request {
			r := awsExample(exampleSig)
			r.Header.Set("x-amz-storage-class", "STANDARD")
			return r
		}(), body, exampleKey, exampleSecret, "us-east-1", "signature does not match"},
		{"another path", func() *http.Request {
			r := awsExample(exampleSig)
			r.URL.Path = "/test$file.txt"
			return r
		}(), body, exampleKey, exampleSecret, "us-east-1", "signature does not match"},
		{"no authorization", func() *http.Request {
			r := awsExample(exampleSig)
			r.Header.Del("Authorization")
			return r
		}(), body, exampleKey, exampleSecret, "us-east-1", "no AWS4-HMAC-SHA256"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := objectstest.Verify(c.req, c.body, c.key, c.secret, c.where)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Verify = %v, want an error naming %q", err, c.want)
			}
		})
	}
}
