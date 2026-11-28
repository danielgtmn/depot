package s3

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeS3 is a small in-memory S3 for unit tests: PUT (with If-None-Match),
// HEAD, GET, DELETE and multipart uploads, with S3's ETags. Hooks let a
// test fail or drop single requests.
type fakeS3 struct {
	t       *testing.T
	mu      sync.Mutex
	objects map[string]fakeObject
	uploads map[string]map[int][]byte // upload id → part number → data
	nextID  int
	counts  map[string]int // "PUT", "HEAD", "PART", "COMPLETE", ...
	// deleteFail maps keys to the error code DeleteObjects reports for
	// them instead of deleting them.
	deleteFail map[string]string
	// batches has the number of keys of every DeleteObjects request.
	batches []int

	// before runs first for every request, with its kind; returning true
	// means it has answered the request.
	before func(kind string, w http.ResponseWriter, r *http.Request) bool
	// after runs once the request was carried out, before the response is
	// written; returning true means it has answered (or dropped) it.
	after func(kind string, w http.ResponseWriter, r *http.Request) bool
}

type fakeObject struct {
	data []byte
	etag string
}

func newFakeS3(t *testing.T) (*fakeS3, *Store) {
	f := &fakeS3{t: t, objects: map[string]fakeObject{}, uploads: map[string]map[int][]byte{}, counts: map[string]int{}}
	return f, fakeStore(t, f.serve)
}

func (f *fakeS3) count(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[kind]
}

func (f *fakeS3) object(key string) (fakeObject, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objects[key]
	return o, ok
}

func (f *fakeS3) setObject(key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := md5.Sum(data)
	f.objects[key] = fakeObject{data: data, etag: hex.EncodeToString(sum[:])}
}

// drop closes the connection without a response, as if it was lost.
func drop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

func kindOf(r *http.Request) string {
	q := r.URL.Query()
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		return "CREATE"
	case r.Method == "PUT" && q.Has("partNumber"):
		return "PART"
	case r.Method == "POST" && q.Has("uploadId"):
		return "COMPLETE"
	case r.Method == "DELETE" && q.Has("uploadId"):
		return "ABORT"
	case r.Method == "POST" && q.Has("delete"):
		return "DELETEMANY"
	}
	return r.Method
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	kind := kindOf(r)
	f.mu.Lock()
	f.counts[kind]++
	f.mu.Unlock()
	if f.before != nil && f.before(kind, w, r) {
		return
	}
	status, header, resp := f.handle(kind, key, r, body)
	if f.after != nil && f.after(kind, w, r) {
		return
	}
	for k, v := range header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(status)
	w.Write([]byte(resp))
}

func errorXML(code string) string {
	return "<Error><Code>" + code + "</Code></Error>"
}

func (f *fakeS3) handle(kind, key string, r *http.Request, body []byte) (int, map[string]string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	exclusive := r.Header.Get("If-None-Match") == "*"
	switch kind {
	case "PUT":
		if _, ok := f.objects[key]; ok && exclusive {
			return 412, nil, errorXML("PreconditionFailed")
		}
		sum := md5.Sum(body)
		etag := hex.EncodeToString(sum[:])
		f.objects[key] = fakeObject{data: body, etag: etag}
		return 200, map[string]string{"ETag": `"` + etag + `"`}, ""
	case "HEAD", "GET":
		o, ok := f.objects[key]
		if !ok {
			return 404, nil, ""
		}
		h := map[string]string{"ETag": `"` + o.etag + `"`, "Content-Length": strconv.Itoa(len(o.data))}
		if kind == "HEAD" {
			return 200, h, ""
		}
		return 200, h, string(o.data)
	case "DELETE":
		delete(f.objects, key)
		return 204, nil, ""
	case "CREATE":
		f.nextID++
		id := fmt.Sprintf("u%d", f.nextID)
		f.uploads[id] = map[int][]byte{}
		return 200, nil, "<InitiateMultipartUploadResult><UploadId>" + id + "</UploadId></InitiateMultipartUploadResult>"
	case "PART":
		parts, ok := f.uploads[q.Get("uploadId")]
		if !ok {
			return 404, nil, errorXML("NoSuchUpload")
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		parts[n] = body
		sum := md5.Sum(body)
		return 200, map[string]string{"ETag": `"` + hex.EncodeToString(sum[:]) + `"`}, ""
	case "COMPLETE":
		parts, ok := f.uploads[q.Get("uploadId")]
		if !ok {
			return 404, nil, errorXML("NoSuchUpload")
		}
		if _, ok := f.objects[key]; ok && exclusive {
			return 412, nil, errorXML("PreconditionFailed")
		}
		var doc struct {
			Parts []struct {
				PartNumber int
				ETag       string
			} `xml:"Part"`
		}
		if err := xml.Unmarshal(body, &doc); err != nil {
			return 400, nil, errorXML("MalformedXML")
		}
		var data []byte
		var sums []byte
		for i, p := range doc.Parts {
			part, ok := parts[p.PartNumber]
			sum := md5.Sum(part)
			if !ok || p.PartNumber != i+1 || p.ETag != `"`+hex.EncodeToString(sum[:])+`"` {
				return 400, nil, errorXML("InvalidPart")
			}
			data = append(data, part...)
			sums = append(sums, sum[:]...)
		}
		if len(doc.Parts) != len(parts) {
			// Not an S3 rule, but every part sent should be listed.
			f.t.Errorf("Complete lists %d of %d parts", len(doc.Parts), len(parts))
		}
		total := md5.Sum(sums)
		etag := hex.EncodeToString(total[:]) + "-" + strconv.Itoa(len(doc.Parts))
		f.objects[key] = fakeObject{data: data, etag: etag}
		delete(f.uploads, q.Get("uploadId"))
		return 200, nil, "<CompleteMultipartUploadResult><ETag>\"" + etag + "\"</ETag></CompleteMultipartUploadResult>"
	case "ABORT":
		delete(f.uploads, q.Get("uploadId"))
		return 204, nil, ""
	case "DELETEMANY":
		sum := md5.Sum(body)
		if r.Header.Get("Content-Md5") != base64.StdEncoding.EncodeToString(sum[:]) {
			return 400, nil, errorXML("InvalidDigest")
		}
		var doc struct {
			Quiet   bool
			Objects []struct{ Key string } `xml:"Object"`
		}
		if err := xml.Unmarshal(body, &doc); err != nil || len(doc.Objects) > 1000 {
			return 400, nil, errorXML("MalformedXML")
		}
		if !doc.Quiet {
			f.t.Error("DeleteObjects without Quiet")
		}
		f.batches = append(f.batches, len(doc.Objects))
		var resp strings.Builder
		resp.WriteString(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
		for _, o := range doc.Objects {
			if code, ok := f.deleteFail[o.Key]; ok {
				resp.WriteString("<Error><Key>" + o.Key + "</Key><Code>" + code + "</Code><Message>refused</Message></Error>")
				continue
			}
			delete(f.objects, o.Key)
		}
		resp.WriteString("</DeleteResult>")
		return 200, nil, resp.String()
	}
	return 501, nil, errorXML("NotImplemented")
}

// openUploads returns the ids of uploads neither completed nor aborted.
func (f *fakeS3) openUploads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for id := range f.uploads {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
