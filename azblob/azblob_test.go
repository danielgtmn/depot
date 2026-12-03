package azblob

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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

// envConfig returns the test server from DEPOT_TEST_AZURE_* (set by
// scripts/test-services.sh for an Azurite container), or skips the test.
func envConfig(t *testing.T) Config {
	t.Helper()
	endpoint := os.Getenv("DEPOT_TEST_AZURE_ENDPOINT")
	if endpoint == "" {
		t.Skip("no Azure test server: run scripts/test-services.sh, or make test-services")
	}
	return Config{
		Endpoint:  endpoint,
		Account:   os.Getenv("DEPOT_TEST_AZURE_ACCOUNT"),
		Container: envOr("DEPOT_TEST_AZURE_CONTAINER", "depot-test"),
		SharedKey: os.Getenv("DEPOT_TEST_AZURE_KEY"),
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// newTestStore returns a store under a fresh random prefix of the
// container, creating the container if needed (with a SharedKey), and
// deletes everything under the prefix when the test ends.
func newTestStore(t *testing.T, cfg Config) *Store {
	t.Helper()
	return newTestStoreWith(t, cfg, true)
}

func newTestStoreWith(t *testing.T, cfg Config, createContainer bool) *Store {
	t.Helper()
	var b [6]byte
	rand.Read(b[:])
	base := cfg.Prefix
	cfg.Prefix = "depot-test-" + hex.EncodeToString(b[:])
	if base != "" {
		cfg.Prefix = base + "/" + cfg.Prefix
	}
	if cfg.BlockSize == 0 {
		cfg.BlockSize = MinBlockSize // so storetest.LargeSize takes several blocks
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Small pages, so storetest.ListCount takes several.
	s.pageSize = 1000
	if createContainer && s.key != nil {
		ensureContainer(t, s)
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

func ensureContainer(t *testing.T, s *Store) {
	t.Helper()
	resp, err := s.do(t.Context(), request{method: "PUT", query: url.Values{"restype": {"container"}}})
	if err == nil {
		resp.Body.Close()
		return
	}
	var se *Error
	if errors.As(err, &se) && se.Code == "ContainerAlreadyExists" {
		return
	}
	t.Fatalf("create container: %v", err)
}

func TestConformance(t *testing.T) {
	cfg := envConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

// The whole suite again with a container SAS instead of the key.
func TestConformanceSAS(t *testing.T) {
	cfg := envConfig(t)
	cfg.SASToken = containerSAS(t, cfg)
	cfg.SharedKey = ""
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

// containerSAS makes the container (with the key) and returns a SAS for
// it that allows everything a store does.
func containerSAS(t *testing.T, cfg Config) string {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ensureContainer(t, s)
	return s.key.serviceSAS(sas{
		permissions: "rcwdl",
		expiry:      time.Now().Add(time.Hour),
		resource:    "c",
		path:        cfg.Container,
		protocol:    "https,http",
	}).Encode()
}

// Presigned URLs work with a plain HTTP client and no credentials.
func TestPresign(t *testing.T) {
	testPresign(t, newTestStore(t, envConfig(t)))
}

func testPresign(t *testing.T, s *Store) {
	ctx := t.Context()
	putURL, err := s.PresignPut(ctx, "shared/file.txt", time.Minute, &depot.PutOptions{ContentType: "text/plain"})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("PUT", putURL, strings.NewReader("uploaded"))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-Ms-Blob-Type", "BlockBlob")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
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
	// A GET URL does not allow writing.
	req, _ = http.NewRequest("PUT", getURL, strings.NewReader("overwritten"))
	req.Header.Set("X-Ms-Blob-Type", "BlockBlob")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Error("PUT with a presigned GET URL accepted")
		}
	}
	// A changed signature is refused.
	resp, err = http.Get(strings.Replace(getURL, "sig=", "sig=AAAA", 1))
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
	const wrong = "d3Jvbmcta2V5LXZhbHVl" // base64 "wrong-key-value"
	cfg.SharedKey = wrong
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
	if strings.Contains(err.Error(), wrong) {
		t.Errorf("error contains the key: %v", err)
	}
}

// Metadata keys that are not C# identifiers come back unchanged.
func TestMetadataNames(t *testing.T) {
	s := newTestStore(t, envConfig(t))
	meta := map[string]string{"content-hash": "abc", "1st": "one", "-dash": "d", "a": "two  spaces"}
	if err := s.Put(t.Context(), "m", strings.NewReader("x"), 1, &depot.PutOptions{Metadata: meta}); err != nil {
		t.Fatal(err)
	}
	info, err := s.Stat(t.Context(), "m")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(info.Metadata) != fmt.Sprint(meta) {
		t.Errorf("Metadata = %v, want %v", info.Metadata, meta)
	}
}

func TestMetaNameRoundTrip(t *testing.T) {
	for _, k := range []string{"a", "kind", "v-2", "content-hash", "1", "1st", "-", "-a", "--", "a--b", "9-"} {
		n := metaName(k)
		for i := 0; i < len(n); i++ {
			c := n[i]
			if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_') || i == 0 && '0' <= c && c <= '9' {
				t.Errorf("metaName(%q) = %q, not a C# identifier", k, n)
			}
		}
		if got := metaKey(n); got != k {
			t.Errorf("metaKey(metaName(%q)) = %q (via %q)", k, got, n)
		}
	}
}

func TestConfigRedacts(t *testing.T) {
	cfg := Config{Account: "acct", Container: "box", SharedKey: "c2VjcmV0LWtleQ==", SASToken: "sv=1&sig=s1gn4ture"}
	for _, out := range []string{cfg.String(), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), fmt.Sprint(&cfg)} {
		if strings.Contains(out, "c2VjcmV0LWtleQ") || strings.Contains(out, "s1gn4ture") {
			t.Errorf("config printed with secrets: %s", out)
		}
		if !strings.Contains(out, "acct") {
			t.Errorf("config printed without the account: %s", out)
		}
	}
}

func TestNewChecksConfig(t *testing.T) {
	good := Config{Account: "myaccount", Container: "my-box", SharedKey: "a2V5"}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	sas := good
	sas.SharedKey, sas.SASToken = "", "?sv=2024-11-04&sr=c&sp=r&se=2030-01-01T00:00:00Z&sig=abc"
	if _, err := New(sas); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"no account":       func(c *Config) { c.Account = "" },
		"bad account":      func(c *Config) { c.Account = "My_Account" },
		"no container":     func(c *Config) { c.Container = "" },
		"bad container":    func(c *Config) { c.Container = "my--box" },
		"container dash":   func(c *Config) { c.Container = "-box" },
		"no credentials":   func(c *Config) { c.SharedKey = "" },
		"both credentials": func(c *Config) { c.SASToken = "sig=x" },
		"key not base64":   func(c *Config) { c.SharedKey = "not base64!" },
		"sas without sig":  func(c *Config) { c.SharedKey, c.SASToken = "", "sv=2024-11-04" },
		"endpoint query":   func(c *Config) { c.Endpoint = "https://host/?a=b" },
		"endpoint scheme":  func(c *Config) { c.Endpoint = "ftp://host" },
		"endpoint user":    func(c *Config) { c.Endpoint = "https://user:pass@host" },
		"bad prefix":       func(c *Config) { c.Prefix = "/abs" },
		"small blocks":     func(c *Config) { c.BlockSize = 1 << 10 },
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
		{Config{Account: "acct", Container: "box"}, "https://acct.blob.core.windows.net/box/x/y"},
		{Config{Account: "acct", Container: "box", Endpoint: "https://acct.blob.core.chinacloudapi.cn/"}, "https://acct.blob.core.chinacloudapi.cn/box/x/y"},
		{Config{Account: "devstoreaccount1", Container: "box", Endpoint: "http://127.0.0.1:10000/devstoreaccount1", Prefix: "app/one"}, "http://127.0.0.1:10000/devstoreaccount1/box/app/one/x/y"},
	} {
		tc.cfg.SharedKey = "a2V5"
		s, err := New(tc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.url(s.prefix+"x/y", nil).String(); got != tc.want {
			t.Errorf("URL = %s, want %s", got, tc.want)
		}
	}
}

// fakeStore returns a store talking to handler, without waiting between
// retries.
func fakeStore(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	return fakeStoreWith(t, Config{SharedKey: "a2V5"}, handler)
}

func fakeStoreWith(t *testing.T, cfg Config, handler http.HandlerFunc) *Store {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cfg.Endpoint = srv.URL + "/acct"
	cfg.Account, cfg.Container, cfg.BlockSize = "acct", "box", MinBlockSize
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	return s
}

func azError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("X-Ms-Error-Code", code)
	w.WriteHeader(status)
	fmt.Fprintf(w, "<?xml version=\"1.0\" encoding=\"utf-8\"?><Error><Code>%s</Code><Message>it failed\nRequestId:r1\nTime:t</Message></Error>", code)
}

func TestRetries(t *testing.T) {
	var calls atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if calls.Add(1) < 3 {
			azError(w, 503, "ServerBusy")
			return
		}
		if string(body) != "data" {
			t.Errorf("retried body = %q", body)
		}
		w.WriteHeader(201)
	})
	if err := s.Put(t.Context(), "x", strings.NewReader("data"), 4, nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Errorf("%d calls, want 3", calls.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	var calls atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			azError(w, 503, "ServerBusy")
			return
		}
	})
	var waited time.Duration
	s.sleep = func(ctx context.Context, d time.Duration) error { waited = d; return nil }
	if _, err := s.Stat(t.Context(), "x"); err != nil {
		t.Fatal(err)
	}
	if waited != 7*time.Second {
		t.Errorf("waited %v, want the 7s of Retry-After", waited)
	}
}

func TestNoRetryOnClientErrors(t *testing.T) {
	var calls atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		azError(w, 403, "AuthorizationFailure")
	})
	err := s.Put(t.Context(), "x", strings.NewReader("data"), 4, nil)
	var se *Error
	if !errors.As(err, &se) || se.Code != "AuthorizationFailure" || se.Message != "it failed" || calls.Load() != 1 {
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

func TestErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		status   int
		code     string
		notFound bool
	}{
		{404, "BlobNotFound", true},
		{404, "", true},
		{404, "ContainerNotFound", false},
	} {
		s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "HEAD" {
				// No body for HEAD: the code is only in the header.
				w.Header().Set("X-Ms-Error-Code", tc.code)
				w.WriteHeader(tc.status)
				return
			}
			azError(w, tc.status, tc.code)
		})
		_, gerr := s.Get(t.Context(), "x")
		_, serr := s.Stat(t.Context(), "x")
		derr := s.Delete(t.Context(), "x")
		if errors.Is(gerr, depot.ErrNotFound) != tc.notFound || errors.Is(serr, depot.ErrNotFound) != tc.notFound {
			t.Errorf("%d %s: Get = %v, Stat = %v", tc.status, tc.code, gerr, serr)
		}
		if (derr == nil) != tc.notFound {
			t.Errorf("%d %s: Delete = %v", tc.status, tc.code, derr)
		}
	}
	for _, tc := range []struct {
		status int
		code   string
	}{{409, "BlobAlreadyExists"}, {412, "ConditionNotMet"}} {
		var conditional atomic.Bool
		s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
			conditional.Store(r.Header.Get("If-None-Match") == "*")
			azError(w, tc.status, tc.code)
		})
		if err := s.PutNew(t.Context(), "x", strings.NewReader("x"), 1, nil); !errors.Is(err, depot.ErrExists) || !conditional.Load() {
			t.Errorf("%d %s: PutNew = %v (If-None-Match: * sent: %t), want ErrExists", tc.status, tc.code, err, conditional.Load())
		}
		if err := s.Put(t.Context(), "x", strings.NewReader("x"), 1, nil); errors.Is(err, depot.ErrExists) {
			t.Errorf("%d %s: Put = %v", tc.status, tc.code, err)
		}
	}
}

// Large blobs go up as blocks of one id length, committed in order, with
// the options on the commit only.
func TestBlocks(t *testing.T) {
	var blocks []string
	var committed, commitMD5 string
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		switch {
		case r.Method == "PUT" && q.Get("comp") == "block":
			if r.Header.Get("If-None-Match") != "" || r.Header.Get("X-Ms-Meta-Kind") != "" {
				t.Error("options sent with a block")
			}
			blocks = append(blocks, q.Get("blockid"))
		case r.Method == "PUT" && q.Get("comp") == "blocklist":
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Ms-Meta-Kind") != "big" ||
				r.Header.Get("X-Ms-Blob-Content-Type") != "app/x" {
				t.Errorf("commit headers = %v", r.Header)
			}
			committed = string(body)
			commitMD5 = r.Header.Get("X-Ms-Blob-Content-Md5")
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		w.WriteHeader(201)
	})
	data := bytes.Repeat([]byte("x"), 2*MinBlockSize+10)
	opts := &depot.PutOptions{ContentType: "app/x", Metadata: map[string]string{"kind": "big"}}
	if err := s.PutNew(t.Context(), "big", bytes.NewReader(data), depot.UnknownSize, opts); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 {
		t.Fatalf("%d blocks, want 3", len(blocks))
	}
	want := `<?xml version="1.0" encoding="UTF-8"?>` + "\n<BlockList>"
	for _, b := range blocks {
		if len(b) != len(blocks[0]) {
			t.Errorf("block ids of different lengths: %q", blocks)
		}
		want += "<Latest>" + b + "</Latest>"
	}
	want += "</BlockList>"
	if committed != want {
		t.Errorf("block list = %s\nwant %s", committed, want)
	}
	if sum := md5.Sum(data); commitMD5 != base64.StdEncoding.EncodeToString(sum[:]) {
		t.Errorf("x-ms-blob-content-md5 = %q, want the MD5 of the blob", commitMD5)
	}
}

// An exclusive commit that finds its blocks discarded by a winning writer
// reports ErrExists.
func TestBlocksLostRace(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch {
		case r.URL.Query().Get("comp") == "blocklist":
			azError(w, 400, "InvalidBlockList")
		case r.Method == "HEAD":
			w.Header().Set("Content-Length", "5")
		default:
			w.WriteHeader(201)
		}
	})
	data := bytes.Repeat([]byte("x"), MinBlockSize+10)
	err := s.PutNew(t.Context(), "big", bytes.NewReader(data), int64(len(data)), nil)
	if !errors.Is(err, depot.ErrExists) {
		t.Errorf("PutNew = %v, want ErrExists", err)
	}
}

func TestListPaging(t *testing.T) {
	var markers []string
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("restype") != "container" || q.Get("comp") != "list" || q.Get("maxresults") == "" {
			t.Errorf("list query = %v", q)
		}
		markers = append(markers, q.Get("marker"))
		switch q.Get("marker") {
		case "":
			io.WriteString(w, `<EnumerationResults><Blobs><Blob><Name>a</Name><Properties><Last-Modified>Mon, 02 Jan 2006 15:04:05 GMT</Last-Modified><Content-Length>3</Content-Length><Etag>0x1</Etag></Properties></Blob><Blob><Name>bad//name</Name></Blob></Blobs><NextMarker>m2</NextMarker></EnumerationResults>`)
		case "m2":
			io.WriteString(w, `<EnumerationResults><Blobs><Blob><Name Encoded="true">b%2Fc</Name></Blob></Blobs><NextMarker/></EnumerationResults>`)
		}
	})
	var got []depot.Info
	if err := s.List(t.Context(), "", func(i depot.Info) error { got = append(got, i); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[0].Size != 3 || got[0].ETag != "0x1" || got[0].ModTime.Year() != 2006 || got[1].Name != "b/c" {
		t.Errorf("List = %+v", got)
	}
	if fmt.Sprint(markers) != "[ m2]" {
		t.Errorf("markers = %q", markers)
	}
}

func TestListStopsOnRepeatedMarker(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<EnumerationResults><Blobs/><NextMarker>same</NextMarker></EnumerationResults>`)
	})
	if err := s.List(t.Context(), "", func(depot.Info) error { return nil }); err == nil {
		t.Error("List of an endless listing succeeded")
	}
}

func TestResponseSizeLimit(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<EnumerationResults><Blobs>")
		chunk := strings.Repeat("<Blob><Name>a</Name></Blob>", 1000)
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

// A server that ignores the range gets it cut out on the client.
func TestRangeIgnoredByServer(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Ms-Range") != "bytes=3-6" {
			t.Errorf("x-ms-range = %q", r.Header.Get("X-Ms-Range"))
		}
		io.WriteString(w, "0123456789")
	})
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

// Requests with a SAS token carry it in the query, without an
// Authorization header, and errors never show it.
func TestSASToken(t *testing.T) {
	s := fakeStoreWith(t, Config{SASToken: "?sv=2024-11-04&sr=c&sp=rcwdl&se=2030-01-01T00%3A00%3A00Z&sig=s3cr3t%2Bsig"}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sig") != "s3cr3t+sig" || r.Header.Get("Authorization") != "" {
			t.Errorf("request %s with headers %v", r.URL, r.Header)
		}
		if r.Header.Get("X-Ms-Version") != APIVersion || r.Header.Get("X-Ms-Date") == "" {
			t.Errorf("version and date headers missing: %v", r.Header)
		}
		w.Header().Set("Content-Length", "1")
	})
	if _, err := s.Stat(t.Context(), "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PresignGet(t.Context(), "x", time.Minute); err == nil {
		t.Error("PresignGet without a key succeeded")
	}
	// A network error names the URL (net/http puts it into the error), but
	// not the token.
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	_, err := s.Stat(t.Context(), "x")
	if err == nil || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "sig=") {
		t.Errorf("network error = %v", err)
	}
}

func TestPresignChecks(t *testing.T) {
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {})
	ctx := t.Context()
	if _, err := s.PresignGet(ctx, "../x", time.Minute); !errors.Is(err, depot.ErrInvalidName) {
		t.Errorf("bad name: %v", err)
	}
	if _, err := s.PresignGet(ctx, "x", 8*24*time.Hour); err == nil {
		t.Error("8 days accepted")
	}
	if _, err := s.PresignPut(ctx, "x", time.Minute, &depot.PutOptions{Metadata: map[string]string{"a": "b"}}); !errors.Is(err, depot.ErrInvalidOptions) {
		t.Errorf("metadata: %v", err)
	}
}

// lostResponseServer keeps one blob. The first commit (Put Blob or Put
// Block List) of the test is stored but answered with 500, as if the
// response were lost; later commits with If-None-Match: * on a taken name
// get 409. other, if set, is the MD5 of a blob that is there from the
// start, and the first commit is then not stored.
func lostResponseServer(t *testing.T, other string) (*Store, *atomic.Int32) {
	var stored atomic.Value
	if other != "" {
		stored.Store(other)
	}
	var commits atomic.Int32
	s := fakeStore(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		q := r.URL.Query()
		switch {
		case r.Method == "HEAD":
			md5, ok := stored.Load().(string)
			if !ok {
				w.Header().Set("X-Ms-Error-Code", "BlobNotFound")
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Md5", md5)
		case r.Method == "PUT" && q.Get("comp") == "block":
			w.WriteHeader(201)
		case r.Method == "PUT":
			if _, taken := stored.Load().(string); taken && r.Header.Get("If-None-Match") == "*" {
				commits.Add(1)
				azError(w, 409, "BlobAlreadyExists")
				return
			}
			if commits.Add(1) == 1 {
				stored.Store(r.Header.Get("X-Ms-Blob-Content-Md5"))
				w.WriteHeader(500)
				return
			}
			stored.Store(r.Header.Get("X-Ms-Blob-Content-Md5"))
			w.WriteHeader(201)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	return s, &commits
}

// A PutNew whose first attempt stored the blob but lost the response
// succeeds, for one request and for blocks.
func TestPutNewLostResponse(t *testing.T) {
	for _, size := range []int{5, MinBlockSize + 10} {
		s, commits := lostResponseServer(t, "")
		data := bytes.Repeat([]byte("x"), size)
		if err := s.PutNew(t.Context(), "lock", bytes.NewReader(data), int64(size), nil); err != nil {
			t.Errorf("size %d: PutNew = %v, want success", size, err)
		}
		if commits.Load() != 2 {
			t.Errorf("size %d: %d commits, want 2", size, commits.Load())
		}
	}
}

// A blob of another writer is not mistaken for ours.
func TestPutNewRetryFindsOtherBlob(t *testing.T) {
	for _, size := range []int{5, MinBlockSize + 10} {
		s, _ := lostResponseServer(t, "b3RoZXI=")
		var calls atomic.Int32
		s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			// The first commit fails like a lost response.
			if r.Method == "PUT" && r.URL.Query().Get("comp") != "block" && calls.Add(1) == 1 {
				return nil, errors.New("connection reset")
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
		data := bytes.Repeat([]byte("x"), size)
		if err := s.PutNew(t.Context(), "lock", bytes.NewReader(data), int64(size), nil); !errors.Is(err, depot.ErrExists) {
			t.Errorf("size %d: PutNew = %v, want ErrExists", size, err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
