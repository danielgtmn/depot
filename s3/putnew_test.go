package s3

import (
	"bytes"
	"crypto/md5"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ownlabs-dev/depot"
)

// failOnce makes the first request of kind fail with a server error, or
// with a dropped connection if lost is true. With carriedOut it fails after
// the fake carried the request out, as if only the response was lost.
func failOnce(kind string, carriedOut, lost bool) (before, after func(string, http.ResponseWriter, *http.Request) bool) {
	var done atomic.Bool
	fail := func(w http.ResponseWriter) {
		if lost {
			drop(w)
			return
		}
		w.WriteHeader(500)
		w.Write([]byte(errorXML("InternalError")))
	}
	hook := func(k string, w http.ResponseWriter, _ *http.Request) bool {
		if k != kind || done.Swap(true) {
			return false
		}
		fail(w)
		return true
	}
	if carriedOut {
		return nil, hook
	}
	return hook, nil
}

// The first PutNew attempt stores the blob but its response is lost; the
// retry gets 412. PutNew must still succeed: the blob is ours.
func TestPutNewRetryAfterLostResponse(t *testing.T) {
	for _, lost := range []bool{true, false} {
		f, s := newFakeS3(t)
		f.before, f.after = failOnce("PUT", true, lost)
		if err := s.PutNew(t.Context(), "locks/a", strings.NewReader("owner 1"), 7, nil); err != nil {
			t.Fatalf("lost=%t: PutNew = %v, want success", lost, err)
		}
		if f.count("PUT") != 2 || f.count("HEAD") != 1 {
			t.Errorf("lost=%t: %d PUTs and %d HEADs, want 2 and 1", lost, f.count("PUT"), f.count("HEAD"))
		}
		if o, _ := f.object("locks/a"); string(o.data) != "owner 1" {
			t.Errorf("stored %q", o.data)
		}
	}
}

// A retry that finds another writer's blob still reports ErrExists.
func TestPutNewRetryFindsOtherBlob(t *testing.T) {
	f, s := newFakeS3(t)
	f.setObject("locks/a", []byte("owner 2"))
	// The first attempt fails before writing; the retry sees owner 2.
	f.before, f.after = failOnce("PUT", false, false)
	err := s.PutNew(t.Context(), "locks/a", strings.NewReader("owner 1"), 7, nil)
	if !errors.Is(err, depot.ErrExists) {
		t.Fatalf("PutNew = %v, want ErrExists", err)
	}
	if o, _ := f.object("locks/a"); string(o.data) != "owner 2" {
		t.Errorf("blob changed to %q", o.data)
	}
}

// Without a retry a 412 is ErrExists right away: no extra request.
func TestPutNewTakenIsOneRequest(t *testing.T) {
	f, s := newFakeS3(t)
	f.setObject("locks/a", []byte("owner 1"))
	err := s.PutNew(t.Context(), "locks/a", strings.NewReader("owner 1"), 7, nil)
	if !errors.Is(err, depot.ErrExists) {
		t.Fatalf("PutNew = %v, want ErrExists", err)
	}
	if n := f.count("PUT") + f.count("HEAD"); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// If the check itself fails, the outcome is unknown: neither success nor
// ErrExists.
func TestPutNewRetryCheckFails(t *testing.T) {
	f, s := newFakeS3(t)
	f.after = func(k string, w http.ResponseWriter, _ *http.Request) bool {
		switch k {
		case "PUT":
			if f.count("PUT") == 1 {
				drop(w)
				return true
			}
		case "HEAD":
			w.WriteHeader(403)
			return true
		}
		return false
	}
	err := s.PutNew(t.Context(), "locks/a", strings.NewReader("owner 1"), 7, nil)
	var se *Error
	if err == nil || errors.Is(err, depot.ErrExists) || !errors.As(err, &se) || se.StatusCode != 403 {
		t.Fatalf("PutNew = %v, want the 403 of the check", err)
	}
}

// The same for multipart uploads: Complete went through, its response was
// lost, and the retry gets 412 (PutNew) or NoSuchUpload (both).
func TestMultipartRetryAfterLostComplete(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), (2*MinPartSize+1000)/16)
	for _, exclusive := range []bool{true, false} {
		f, s := newFakeS3(t)
		f.before, f.after = failOnce("COMPLETE", true, true)
		put := s.Put
		if exclusive {
			put = s.PutNew
		}
		if err := put(t.Context(), "big", bytes.NewReader(data), int64(len(data)), nil); err != nil {
			t.Fatalf("exclusive=%t: %v, want success", exclusive, err)
		}
		if f.count("COMPLETE") != 2 || f.count("HEAD") != 1 || f.count("ABORT") != 0 {
			t.Errorf("exclusive=%t: %d Completes, %d HEADs, %d aborts", exclusive, f.count("COMPLETE"), f.count("HEAD"), f.count("ABORT"))
		}
		if o, _ := f.object("big"); !bytes.Equal(o.data, data) || !strings.HasSuffix(o.etag, "-3") {
			t.Errorf("exclusive=%t: stored %d bytes, ETag %s", exclusive, len(o.data), o.etag)
		}
	}
}

// A retried Complete that finds another writer's blob is ErrExists, and
// the upload is aborted.
func TestMultipartRetryFindsOtherBlob(t *testing.T) {
	data := bytes.Repeat([]byte("x"), MinPartSize+10)
	f, s := newFakeS3(t)
	f.setObject("big", []byte("other"))
	f.before, f.after = failOnce("COMPLETE", false, false)
	err := s.PutNew(t.Context(), "big", bytes.NewReader(data), int64(len(data)), nil)
	if !errors.Is(err, depot.ErrExists) {
		t.Fatalf("PutNew = %v, want ErrExists", err)
	}
	if ids := f.openUploads(); len(ids) != 0 {
		t.Errorf("uploads left open: %v", ids)
	}
}

func TestMultipartETag(t *testing.T) {
	// Two parts "a" and "b": md5(md5("a") ‖ md5("b")) and "-2".
	sums := [][md5.Size]byte{md5.Sum([]byte("a")), md5.Sum([]byte("b"))}
	if got, want := multipartETag(sums), "96e024ba2074fe77e8e965ba43a704be-2"; got != want {
		t.Errorf("multipartETag = %s, want %s", got, want)
	}
}
