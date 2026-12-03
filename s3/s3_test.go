package s3

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/storetest"
)

// envConfig returns the test server from DEPOT_TEST_S3_* (set by
// scripts/test-services.sh for a MinIO container), or skips the test.
func envConfig(t *testing.T) Config {
	t.Helper()
	endpoint := os.Getenv("DEPOT_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("no S3 test server: run scripts/test-services.sh, or make test-services")
	}
	return Config{
		Endpoint:        endpoint,
		Region:          envOr("DEPOT_TEST_S3_REGION", "us-east-1"),
		Bucket:          envOr("DEPOT_TEST_S3_BUCKET", "depot-test"),
		AccessKeyID:     os.Getenv("DEPOT_TEST_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("DEPOT_TEST_S3_SECRET_KEY"),
		PathStyle:       os.Getenv("DEPOT_TEST_S3_PATH_STYLE") != "false",
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// newTestStore returns a store under a fresh random prefix of the bucket,
// creating the bucket if needed, and deletes everything under the prefix
// when the test ends.
func newTestStore(t *testing.T, cfg Config) *Store {
	t.Helper()
	return newStoreAt(t, cfg, true)
}

// newTestStoreNoBucket is newTestStore for a bucket that must exist.
func newTestStoreNoBucket(t *testing.T, cfg Config) *Store {
	t.Helper()
	return newStoreAt(t, cfg, false)
}

func newStoreAt(t *testing.T, cfg Config, createBucket bool) *Store {
	t.Helper()
	var b [6]byte
	rand.Read(b[:])
	base := cfg.Prefix
	cfg.Prefix = "depot-test-" + hex.EncodeToString(b[:])
	if base != "" {
		cfg.Prefix = base + "/" + cfg.Prefix
	}
	if cfg.PartSize == 0 {
		cfg.PartSize = MinPartSize // so storetest.LargeSize takes several parts
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if createBucket {
		ensureBucket(t, s)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		var names []string
		s.List(ctx, "", func(i depot.Info) error { names = append(names, i.Name); return nil })
		for _, n := range names {
			s.Delete(ctx, n)
		}
	})
	return s
}

func ensureBucket(t *testing.T, s *Store) {
	t.Helper()
	resp, err := s.do(t.Context(), request{method: "PUT", key: "", body: []byte{}})
	if err == nil {
		resp.Body.Close()
		return
	}
	var se *Error
	if errors.As(err, &se) && (se.Code == "BucketAlreadyOwnedByYou" || se.Code == "BucketAlreadyExists") {
		return
	}
	t.Fatalf("create bucket: %v", err)
}

func TestConformance(t *testing.T) {
	cfg := envConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

// TestConformance sends the parts of large blobs in parallel (the default
// Concurrency); this runs the suite with one part at a time.
func TestConformanceSequential(t *testing.T) {
	cfg := envConfig(t)
	cfg.Concurrency = 1
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

func TestConformanceVirtualHosted(t *testing.T) {
	cfg := envConfig(t)
	if os.Getenv("DEPOT_TEST_S3_VIRTUAL_HOSTED") == "" {
		t.Skip("set DEPOT_TEST_S3_VIRTUAL_HOSTED=1 for a server that resolves bucket.host")
	}
	cfg.PathStyle = false
	u, _ := url.Parse(cfg.Endpoint)
	if _, err := net.LookupHost(cfg.Bucket + "." + u.Hostname()); err != nil {
		t.Skipf("%s.%s does not resolve: %v", cfg.Bucket, u.Hostname(), err)
	}
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

// Presigned URLs work with a plain HTTP client and no credentials.
func TestPresign(t *testing.T) {
	s := newTestStore(t, envConfig(t))
	ctx := t.Context()
	putURL, err := s.PresignPut(ctx, "shared/file.txt", time.Minute, &depot.PutOptions{ContentType: "text/plain"})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("PUT", putURL, strings.NewReader("uploaded"))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("presigned PUT: %s", resp.Status)
	}
	getURL, err := s.PresignGet(ctx, "shared/file.txt", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(getURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "uploaded" {
		t.Fatalf("presigned GET: %s %q", resp.Status, body)
	}
	info, err := s.Stat(ctx, "shared/file.txt")
	if err != nil || info.ContentType != "text/plain" {
		t.Errorf("Stat = %+v, %v", info, err)
	}
	// A changed signature is refused.
	resp, err = http.Get(strings.Replace(getURL, "X-Amz-Signature=", "X-Amz-Signature=0", 1))
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Error("tampered presigned URL accepted")
		}
	}
}

func TestWrongCredentials(t *testing.T) {
	cfg := envConfig(t)
	s := newTestStore(t, cfg)
	cfg.SecretAccessKey = "wrong-secret-key-value"
	cfg.Prefix = s.prefix[:len(s.prefix)-1]
	bad, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	err = bad.Put(t.Context(), "x", strings.NewReader("x"), 1, nil)
	var se *Error
	if !errors.As(err, &se) || se.StatusCode != 403 {
		t.Fatalf("Put with a wrong key = %v, want 403", err)
	}
	if strings.Contains(err.Error(), "wrong-secret-key-value") {
		t.Errorf("error contains the secret key: %v", err)
	}
}

func TestConfigRedacts(t *testing.T) {
	cfg := Config{Region: "r", Bucket: "bucket", AccessKeyID: "AKID", SecretAccessKey: "s3cr3t-key", SessionToken: "t0ken"}
	for _, out := range []string{cfg.String(), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), fmt.Sprint(&cfg)} {
		if strings.Contains(out, "s3cr3t-key") || strings.Contains(out, "t0ken") {
			t.Errorf("config printed with secrets: %s", out)
		}
		if !strings.Contains(out, "AKID") {
			t.Errorf("config printed without the access key id: %s", out)
		}
	}
}

func TestNewChecksConfig(t *testing.T) {
	good := Config{Region: "eu-central-1", Bucket: "my-bucket", AccessKeyID: "a", SecretAccessKey: "b"}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"no region":       func(c *Config) { c.Region = "" },
		"no bucket":       func(c *Config) { c.Bucket = "" },
		"bad bucket":      func(c *Config) { c.Bucket = "My_Bucket" },
		"no key":          func(c *Config) { c.SecretAccessKey = "" },
		"endpoint path":   func(c *Config) { c.Endpoint = "https://host/path" },
		"endpoint scheme": func(c *Config) { c.Endpoint = "ftp://host" },
		"endpoint user":   func(c *Config) { c.Endpoint = "https://user:pass@host" },
		"bad prefix":      func(c *Config) { c.Prefix = "/abs" },
		"small parts":     func(c *Config) { c.PartSize = 1 << 20 },
	} {
		c := good
		mod(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: New succeeded", name)
		}
	}
}

func TestURLs(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{Region: "eu-central-1", Bucket: "b-1"}, "https://b-1.s3.eu-central-1.amazonaws.com/x/y"},
		{Config{Region: "fsn1", Bucket: "b-1", Endpoint: "https://fsn1.your-objectstorage.com"}, "https://b-1.fsn1.your-objectstorage.com/x/y"},
		{Config{Region: "us-east-1", Bucket: "b-1", Endpoint: "http://localhost:9000", PathStyle: true}, "http://localhost:9000/b-1/x/y"},
		{Config{Region: "us-east-1", Bucket: "b-1", Endpoint: "http://localhost:9000/", PathStyle: true, Prefix: "app/one"}, "http://localhost:9000/b-1/app/one/x/y"},
	} {
		tc.cfg.AccessKeyID, tc.cfg.SecretAccessKey = "a", "b"
		s, err := New(tc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.objectURL(s.prefix+"x/y", nil).String(); got != tc.want {
			t.Errorf("URL = %s, want %s", got, tc.want)
		}
	}
}

// fakeStore returns a store talking to handler, without waiting between
// retries.
func fakeStore(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	s, err := New(Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", PathStyle: true,
		AccessKeyID: "a", SecretAccessKey: "b", PartSize: MinPartSize})
	if err != nil {
		t.Fatal(err)
	}
	s.sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	return s
}

func TestRetries(t *testing.T) {
	var calls atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if calls.Add(1) < 3 {
			w.WriteHeader(503)
			io.WriteString(w, "<Error><Code>SlowDown</Code><Message>slow down</Message></Error>")
			return
		}
		if string(body) != "data" {
			t.Errorf("retried body = %q", body)
		}
	})
	if err := s.Put(t.Context(), "x", strings.NewReader("data"), 4, nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Errorf("%d calls, want 3", calls.Load())
	}
}

func TestNoRetryOnClientErrors(t *testing.T) {
	var calls atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(403)
		io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>no</Message></Error>")
	})
	err := s.Put(t.Context(), "x", strings.NewReader("data"), 4, nil)
	var se *Error
	if !errors.As(err, &se) || se.Code != "AccessDenied" || calls.Load() != 1 {
		t.Errorf("err = %v after %d calls", err, calls.Load())
	}
}

func TestRetriesGiveUp(t *testing.T) {
	var calls atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(500)
	})
	_, err := s.Stat(t.Context(), "x")
	if err == nil || calls.Load() != 5 {
		t.Errorf("err = %v after %d calls, want an error after 5", err, calls.Load())
	}
}

func TestRetryWaitHonoursContext(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	s.sleep = sleepCtx
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.Stat(ctx, "x")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestNoSuchBucketIsNotNotFound(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		io.WriteString(w, "<Error><Code>NoSuchBucket</Code></Error>")
	})
	_, err := s.Get(t.Context(), "x")
	if errors.Is(err, depot.ErrNotFound) {
		t.Errorf("missing bucket reported as missing blob: %v", err)
	}
}

// CompleteMultipartUpload may fail with status 200 and an <Error> body.
func TestCompleteErrorWithStatus200(t *testing.T) {
	var aborted atomic.Bool
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		q := r.URL.Query()
		switch {
		case r.Method == "POST" && q.Has("uploads"):
			io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>u1</UploadId></InitiateMultipartUploadResult>")
		case r.Method == "PUT" && q.Has("partNumber"):
			w.Header().Set("ETag", `"etag"`)
		case r.Method == "POST" && q.Has("uploadId"):
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>nope</Message></Error>")
		case r.Method == "DELETE" && q.Get("uploadId") == "u1":
			aborted.Store(true)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	data := bytes.Repeat([]byte("x"), MinPartSize+10)
	err := s.Put(t.Context(), "big", bytes.NewReader(data), int64(len(data)), nil)
	var se *Error
	if !errors.As(err, &se) || se.Code != "AccessDenied" {
		t.Errorf("err = %v, want AccessDenied", err)
	}
	if !aborted.Load() {
		t.Error("upload not aborted")
	}
}

func TestListStopsOnRepeatedToken(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>`)
	})
	err := s.List(t.Context(), "", func(depot.Info) error { return nil })
	if err == nil {
		t.Error("List of an endless listing succeeded")
	}
}

func TestResponseSizeLimit(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<ListBucketResult>")
		chunk := strings.Repeat("<Contents><Key>a</Key></Contents>", 1000)
		for written := 0; written <= maxResponseBody; written += len(chunk) {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
	})
	if err := s.List(t.Context(), "", func(depot.Info) error { return nil }); err == nil {
		t.Error("oversized list response accepted")
	}
}

// A server that ignores Range gets the range cut out on the client.
func TestRangeIgnoredByServer(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "0123456789") })
	rc, err := s.GetRange(t.Context(), "x", 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "3456" {
		t.Errorf("GetRange = %q", got)
	}
}
