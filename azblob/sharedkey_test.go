package azblob

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Microsoft's "Authorize with Shared Key" page shows strings-to-sign for
// example requests, but no signature computed with a known key (its sample
// Authorization headers all carry the same placeholder value). So the
// signer is pinned at the string-to-sign: the first tests below use the
// documented examples verbatim, the others are derived by hand from the
// rules on that page. That the HMAC and the header are right shows in the
// conformance suite against Azurite, which checks every signature.
//
// Never edit the expected strings to make a test pass: a mismatch means the
// signer is wrong.

var docKey = &sharedKey{account: "myaccount", key: []byte("key")}

func docRequest(t *testing.T, method, rawURL string, header map[string]string, contentLength int64) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.ContentLength = contentLength
	return req
}

func TestStringToSignDocExamples(t *testing.T) {
	date := "Fri, 26 Jun 2015 23:39:12 GMT"
	for _, tc := range []struct {
		name, method, url string
		header            map[string]string
		contentLength     int64
		want              string
	}{
		{
			// "Constructing the signature string": the Get Container
			// Metadata example.
			name:   "get container metadata",
			method: "GET", url: "http://myaccount.blob.core.windows.net/mycontainer?restype=container&comp=metadata&timeout=20",
			header: map[string]string{"x-ms-date": date, "x-ms-version": "2015-02-21"},
			want:   "GET\n\n\n\n\n\n\n\n\n\n\n\nx-ms-date:Fri, 26 Jun 2015 23:39:12 GMT\nx-ms-version:2015-02-21\n/myaccount/mycontainer\ncomp:metadata\nrestype:container\ntimeout:20",
		},
		{
			// "Content-Length header in version 2014-02-14 and earlier":
			// the Create Container example for 2015-02-21 and later, where
			// a zero Content-Length is empty.
			name:   "create container, zero length",
			method: "PUT", url: "http://myaccount/mycontainer?restype=container&timeout=30",
			header: map[string]string{"x-ms-date": date, "x-ms-version": "2015-02-21"},
			want:   "PUT\n\n\n\n\n\n\n\n\n\n\n\nx-ms-date:Fri, 26 Jun 2015 23:39:12 GMT\nx-ms-version:2015-02-21\n/myaccount/mycontainer\nrestype:container\ntimeout:30",
		},
		{
			// Derived: Put Block List as Put sends it, with a body, the
			// content type of the request, the condition of PutNew, the
			// blob's content type and metadata.
			name:   "put block list",
			method: "PUT", url: "https://myaccount.blob.core.windows.net/mycontainer/a/b?comp=blocklist",
			header: map[string]string{
				"Content-Type":           "application/xml",
				"If-None-Match":          "*",
				"x-ms-blob-content-type": "text/plain",
				"x-ms-date":              date,
				"x-ms-meta-kind":         "greeting",
				"x-ms-meta-v_2":          "x  y",
				"x-ms-version":           "2024-11-04",
			},
			contentLength: 120,
			want: "PUT\n\n\n120\n\napplication/xml\n\n\n\n*\n\n\n" +
				"x-ms-blob-content-type:text/plain\nx-ms-date:Fri, 26 Jun 2015 23:39:12 GMT\nx-ms-meta-kind:greeting\nx-ms-meta-v_2:x  y\nx-ms-version:2024-11-04\n" +
				"/myaccount/mycontainer/a/b\ncomp:blocklist",
		},
		{
			// Derived: Get Blob with x-ms-range (the standard Range line
			// stays empty) against Azurite, where the path starts with the
			// account again, as the page says.
			name:   "get blob range, emulator",
			method: "GET", url: "http://127.0.0.1:10000/myaccount/mycontainer/x?",
			header: map[string]string{"x-ms-date": date, "x-ms-range": "bytes=0-9", "x-ms-version": "2024-11-04"},
			want:   "GET\n\n\n\n\n\n\n\n\n\n\n\nx-ms-date:Fri, 26 Jun 2015 23:39:12 GMT\nx-ms-range:bytes=0-9\nx-ms-version:2024-11-04\n/myaccount/myaccount/mycontainer/x",
		},
	} {
		req := docRequest(t, tc.method, tc.url, tc.header, tc.contentLength)
		if got := docKey.stringToSign(req); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestCanonicalResourceDocExamples(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		// The examples of "Shared Key format for 2009-09-19 and later". (The
		// page's List Blobs URL says /container but its result
		// /mycontainer; the URL here is fixed to match.)
		{"http://myaccount.blob.core.windows.net/mycontainer?restype=container&comp=metadata",
			"/myaccount/mycontainer\ncomp:metadata\nrestype:container"},
		{"http://myaccount.blob.core.windows.net/mycontainer?restype=container&comp=list&include=snapshots&include=metadata&include=uncommittedblobs",
			"/myaccount/mycontainer\ncomp:list\ninclude:metadata,snapshots,uncommittedblobs\nrestype:container"},
		{"https://myaccount-secondary.blob.core.windows.net/mycontainer/myblob",
			"/myaccount/mycontainer/myblob"},
		// Derived: names lower-cased, values URL-decoded (block ids are
		// base64 with '+', '/' and '=').
		{"https://myaccount.blob.core.windows.net/c/b?Comp=block&blockid=YWJj%2B%2F%3D%3D",
			"/myaccount/c/b\nblockid:YWJj+/==\ncomp:block"},
	} {
		u, _ := url.Parse(tc.url)
		if got := canonicalResource("myaccount", u); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.url, got, tc.want)
		}
	}
}

// Header order follows the service, not byte order: '-' does not count and
// '_' comes before digits. Byte order would put x-ms-meta-_1st first, and
// Azurite refuses that signature.
func TestHeaderOrder(t *testing.T) {
	h := http.Header{}
	want := []string{
		"x-ms-blob-content-type", "x-ms-blob-type", "x-ms-date",
		"x-ms-meta-__dash", "x-ms-meta-_1st", "x-ms-meta-1", "x-ms-meta-a", "x-ms-meta-a_b", "x-ms-meta-ab",
		"x-ms-meta-content_hash", "x-ms-range", "x-ms-version",
	}
	for _, name := range want {
		h.Set(name, "v")
	}
	h.Set("Content-Type", "not signed here")
	got := canonicalHeaders(h)
	if w := strings.Join(want, ":v\n") + ":v\n"; got != w {
		t.Errorf("got\n%s\nwant\n%s", got, w)
	}
}

// The signature is base64(HMAC-SHA256(key, string-to-sign)), in the header
// "SharedKey account:signature".
func TestSignHeader(t *testing.T) {
	key := []byte("0123456789abcdef")
	k := &sharedKey{account: "myaccount", key: key}
	req := docRequest(t, "GET", "https://myaccount.blob.core.windows.net/c/b", map[string]string{"x-ms-version": APIVersion}, 0)
	k.sign(req, time.Date(2015, 6, 26, 23, 39, 12, 0, time.UTC))
	if got := req.Header.Get("X-Ms-Date"); got != "Fri, 26 Jun 2015 23:39:12 GMT" {
		t.Errorf("x-ms-date = %q", got)
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte("GET\n\n\n\n\n\n\n\n\n\n\n\nx-ms-date:Fri, 26 Jun 2015 23:39:12 GMT\nx-ms-version:" + APIVersion + "\n/myaccount/c/b"))
	want := "SharedKey myaccount:" + base64.StdEncoding.EncodeToString(m.Sum(nil))
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
}

// Derived from "Create a service SAS", version 2020-12-06 and later, with
// the blob example's canonicalized resource ("/blob/myaccount/music/intro.mp3").
func TestServiceSASStringToSign(t *testing.T) {
	s := sas{permissions: "r", resource: "b", path: "music/intro.mp3", protocol: "https"}
	got := docKey.sasStringToSign(s, "2030-01-02T03:04:05Z")
	want := "r\n\n2030-01-02T03:04:05Z\n/blob/myaccount/music/intro.mp3\n\n\nhttps\n" + APIVersion + "\nb\n\n\n\n\n\n\n"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	q := docKey.serviceSAS(sas{permissions: "cw", expiry: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC), resource: "b", path: "music/intro.mp3", protocol: "https"})
	if q.Get("sv") != APIVersion || q.Get("sr") != "b" || q.Get("sp") != "cw" || q.Get("se") != "2030-01-02T03:04:05Z" ||
		q.Get("spr") != "https" || q.Get("sig") == "" || strings.Contains(q.Encode(), "st=") {
		t.Errorf("SAS query = %v", q)
	}
}
