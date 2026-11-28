package s3

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The expected signatures below are AWS's published examples. Never edit
// them to make a test pass: a mismatch means the signer is wrong.

// From "Signature Calculations for the Authorization Header" in the
// Amazon S3 API reference (sig-v4-header-based-auth.html).
var s3DocSigner = &signer{
	accessKey: "AKIAIOSFODNN7EXAMPLE",
	secretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	region:    "us-east-1",
	service:   "s3",
}

var s3DocTime = time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)

func TestSignS3Examples(t *testing.T) {
	for _, tc := range []struct {
		name, method, url string
		header            map[string]string
		payloadHash       string
		wantSignedHeaders string
		wantSignature     string
	}{
		{
			name:   "GET object",
			method: "GET", url: "https://examplebucket.s3.amazonaws.com/test.txt",
			header:            map[string]string{"Range": "bytes=0-9"},
			payloadHash:       emptySHA256,
			wantSignedHeaders: "host;range;x-amz-content-sha256;x-amz-date",
			wantSignature:     "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			name:   "PUT object",
			method: "PUT", url: "https://examplebucket.s3.amazonaws.com/test$file.text",
			header: map[string]string{
				"Date":                "Fri, 24 May 2013 00:00:00 GMT",
				"X-Amz-Storage-Class": "REDUCED_REDUNDANCY",
			},
			payloadHash:       "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			wantSignedHeaders: "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			wantSignature:     "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			name:   "GET bucket lifecycle",
			method: "GET", url: "https://examplebucket.s3.amazonaws.com/?lifecycle",
			payloadHash:       emptySHA256,
			wantSignedHeaders: "host;x-amz-content-sha256;x-amz-date",
			wantSignature:     "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			name:   "GET bucket (list objects)",
			method: "GET", url: "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J",
			payloadHash:       emptySHA256,
			wantSignedHeaders: "host;x-amz-content-sha256;x-amz-date",
			wantSignature:     "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			req.Header.Set("X-Amz-Content-Sha256", tc.payloadHash)
			s3DocSigner.sign(req, tc.payloadHash, s3DocTime)
			want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
				"SignedHeaders=" + tc.wantSignedHeaders + ", Signature=" + tc.wantSignature
			if got := req.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization =\n %s\nwant\n %s", got, want)
			}
		})
	}
}

// From "Authenticating Requests: Using Query Parameters" in the Amazon S3
// API reference (sigv4-query-string-auth.html).
func TestPresignS3Example(t *testing.T) {
	u, _ := url.Parse("https://examplebucket.s3.amazonaws.com/test.txt")
	got := s3DocSigner.presign("GET", u, nil, 86400*time.Second, s3DocTime)
	want := "https://examplebucket.s3.amazonaws.com/test.txt" +
		"?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host" +
		"&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if got.String() != want {
		t.Errorf("presigned URL =\n %s\nwant\n %s", got, want)
	}
}

// From the AWS Signature Version 4 test suite (aws-sig-v4-test-suite):
// generic requests to the made-up service "service".
func TestSignTestSuite(t *testing.T) {
	sg := &signer{
		accessKey: "AKIDEXAMPLE",
		secretKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		region:    "us-east-1",
		service:   "service",
	}
	now := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, method, url, wantSignature string
	}{
		{"get-vanilla", "GET", "https://example.amazonaws.com/", "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
		{"get-vanilla-query-order-key-case", "GET", "https://example.amazonaws.com/?Param2=value2&Param1=value1", "b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500"},
		{"post-vanilla", "POST", "https://example.amazonaws.com/", "5da7c1a2acd57cee7505fc6676e4e544621c30862966e37dddb68e92efbe5d6b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, tc.url, nil)
			sg.sign(req, emptySHA256, now)
			want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, " +
				"SignedHeaders=host;x-amz-date, Signature=" + tc.wantSignature
			if got := req.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization =\n %s\nwant\n %s", got, want)
			}
		})
	}
}

func TestSessionTokenIsSigned(t *testing.T) {
	sg := *s3DocSigner
	sg.sessionToken = "token"
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/x", nil)
	sg.sign(req, emptySHA256, s3DocTime)
	if req.Header.Get("X-Amz-Security-Token") != "token" ||
		!strings.Contains(req.Header.Get("Authorization"), "x-amz-security-token") {
		t.Errorf("session token not sent or not signed: %v", req.Header)
	}
}

func TestURIEncode(t *testing.T) {
	for in, want := range map[string]string{
		"a/b c":     "a/b%20c",
		"a~b-c_d.e": "a~b-c_d.e",
		"$&+,:;=?@": "%24%26%2B%2C%3A%3B%3D%3F%40",
		"ä":         "%C3%A4",
	} {
		if got := uriEncode(in, false); got != want {
			t.Errorf("uriEncode(%q) = %q, want %q", in, got, want)
		}
	}
	if got := uriEncode("a/b", true); got != "a%2Fb" {
		t.Errorf("uriEncode with slash = %q", got)
	}
}
