package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ownlabs-dev/depot"
)

// countingReader counts the bytes read from it.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// Parts go up in parallel, never more than Concurrency at a time, and are
// completed in order.
func TestMultipartParallel(t *testing.T) {
	const conc, nparts = 3, 7
	f, s := newFakeS3(t)
	s.conc = conc
	var inFlight, peak atomic.Int32
	var once sync.Once
	full := make(chan struct{})
	f.before = func(kind string, w http.ResponseWriter, r *http.Request) bool {
		if kind != "PART" {
			return false
		}
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if n == conc {
			once.Do(func() { close(full) })
		}
		// Hold the first parts until all slots are taken, so the test
		// sees that they run at the same time.
		select {
		case <-full:
		case <-time.After(5 * time.Second):
			t.Error("parts were not sent in parallel")
		}
		return false
	}
	f.after = func(kind string, w http.ResponseWriter, r *http.Request) bool {
		if kind == "PART" {
			inFlight.Add(-1)
		}
		return false
	}
	data := make([]byte, nparts*MinPartSize-100)
	for i := range data {
		data[i] = byte(i * 7)
	}
	if err := s.Put(t.Context(), "big", bytes.NewReader(data), int64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	if p := peak.Load(); p != conc {
		t.Errorf("at most %d parts in flight, want %d", p, conc)
	}
	o, _ := f.object("big")
	if !bytes.Equal(o.data, data) {
		t.Errorf("stored %d bytes, content differs", len(o.data))
	}
	if f.count("PART") != nparts {
		t.Errorf("%d parts, want %d", f.count("PART"), nparts)
	}
}

// One failed part aborts the upload: nothing visible, no upload left, the
// other parts canceled and the source no longer read.
func TestMultipartPartFails(t *testing.T) {
	f, s := newFakeS3(t)
	src := &countingReader{r: bytes.NewReader(make([]byte, 50*MinPartSize))}
	var readAtFailure atomic.Int64
	f.before = func(kind string, w http.ResponseWriter, r *http.Request) bool {
		if kind == "PART" && r.URL.Query().Get("partNumber") == "2" {
			// Other parts may finish (and free their buffers for more
			// reading) before this answer arrives, depending on timing;
			// what counts is how much is read after it.
			readAtFailure.Store(src.n.Load())
			w.WriteHeader(403)
			io.WriteString(w, errorXML("AccessDenied"))
			return true
		}
		return false
	}
	err := s.Put(t.Context(), "big", src, depot.UnknownSize, nil)
	var se *Error
	if !errors.As(err, &se) || se.Code != "AccessDenied" {
		t.Fatalf("Put = %v, want AccessDenied", err)
	}
	if _, ok := f.object("big"); ok {
		t.Error("object visible after a failed upload")
	}
	if ids := f.openUploads(); len(ids) != 0 || f.count("ABORT") != 1 {
		t.Errorf("open uploads %v, %d aborts", ids, f.count("ABORT"))
	}
	if f.count("COMPLETE") != 0 {
		t.Error("upload completed")
	}
	// After part 2 failed, at most the buffers in flight and the one being
	// read were filled.
	if n := src.n.Load() - readAtFailure.Load(); n > int64(1+DefaultConcurrency)*MinPartSize {
		t.Errorf("read %d bytes of the source after the failure", n)
	}
}

// A canceled context stops the upload: the source is no longer read, the
// upload is aborted and Put returns the context's error.
func TestMultipartCanceled(t *testing.T) {
	f, s := newFakeS3(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.before = func(kind string, w http.ResponseWriter, r *http.Request) bool {
		if kind == "PART" && r.URL.Query().Get("partNumber") == "3" {
			cancel()
		}
		return false
	}
	src := &countingReader{r: bytes.NewReader(make([]byte, 50*MinPartSize))}
	err := s.Put(ctx, "big", src, depot.UnknownSize, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Put = %v, want context.Canceled", err)
	}
	if ids := f.openUploads(); len(ids) != 0 {
		t.Errorf("open uploads %v", ids)
	}
	if n := src.n.Load(); n > int64(3+DefaultConcurrency)*MinPartSize {
		t.Errorf("read %d bytes of the source after the cancel", n)
	}
}

// A reader error stops the upload the same way, with the reader's error.
func TestMultipartReaderFails(t *testing.T) {
	f, s := newFakeS3(t)
	errBroken := errors.New("broken source")
	src := io.MultiReader(bytes.NewReader(make([]byte, 3*MinPartSize+5)), errReader{errBroken})
	err := s.Put(t.Context(), "big", src, depot.UnknownSize, nil)
	if !errors.Is(err, errBroken) {
		t.Fatalf("Put = %v, want the reader's error", err)
	}
	if ids := f.openUploads(); len(ids) != 0 || f.count("COMPLETE") != 0 {
		t.Errorf("open uploads %v, %d completes", ids, f.count("COMPLETE"))
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestConcurrencyConfig(t *testing.T) {
	cfg := Config{Region: "r", Bucket: "bucket", AccessKeyID: "a", SecretAccessKey: "b"}
	s, err := New(cfg)
	if err != nil || s.conc != DefaultConcurrency {
		t.Fatalf("default Concurrency = %d, %v", s.conc, err)
	}
	cfg.Concurrency = -1
	if _, err := New(cfg); err == nil {
		t.Error("negative Concurrency accepted")
	}
}
