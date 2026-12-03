// Package storetest is the conformance suite for depot.Store
// implementations. Every backend runs it; a new backend is done when it
// passes:
//
//	func TestConformance(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) depot.Store {
//			return newEmptyStore(t)
//		})
//	}
//
// newStore must return an empty store that no other test uses, and clean it
// up with t.Cleanup if needed. Tests that write many or large blobs are
// skipped with -short.
package storetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ownlabs-dev/depot"
)

// LargeSize is the size of the blob in the large-object tests: above the
// 5 MiB minimum part size of S3 multipart uploads, so a backend configured
// with that part size uses several parts.
const LargeSize = 12<<20 + 12345

// ListCount is the number of blobs in the list pagination test: more than
// the 1000 that S3 returns per page.
const ListCount = 1100

// Run runs the whole suite. Each subtest gets its own store from newStore.
func Run(t *testing.T, newStore func(t *testing.T) depot.Store) {
	tests := []struct {
		name string
		fn   func(*testing.T, depot.Store)
	}{
		{"InvalidNames", testInvalidNames},
		{"ValidNames", testValidNames},
		{"PutGet", testPutGet},
		{"Overwrite", testOverwrite},
		{"Empty", testEmpty},
		{"UnknownSize", testUnknownSize},
		{"SizeMismatch", testSizeMismatch},
		{"ReaderError", testReaderError},
		{"InvalidOptions", testInvalidOptions},
		{"AtomicPut", testAtomicPut},
		{"NotFound", testNotFound},
		{"Delete", testDelete},
		{"DeleteMany", testDeleteMany},
		{"PutNew", testPutNew},
		{"PutNewRace", testPutNewRace},
		{"GetRange", testGetRange},
		{"List", testList},
		{"ListPagination", testListPagination},
		{"Concurrent", testConcurrent},
		{"ConcurrentPutDeleteInFolder", testConcurrentPutDeleteInFolder},
		{"Large", testLarge},
		{"ContextCanceled", testContextCanceled},
		{"ContextCanceledDuringPut", testContextCanceledDuringPut},
		{"ContextCanceledDuringGet", testContextCanceledDuringGet},
		{"RemoveTemp", testRemoveTemp},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t, newStore(t))
		})
	}
}

func ctx(t *testing.T) context.Context { return t.Context() }

func put(t *testing.T, s depot.Store, name string, data []byte) {
	t.Helper()
	if err := s.Put(ctx(t), name, bytes.NewReader(data), int64(len(data)), nil); err != nil {
		t.Fatalf("Put(%q): %v", name, err)
	}
}

func get(t *testing.T, s depot.Store, name string) []byte {
	t.Helper()
	rc, err := s.Get(ctx(t), name)
	if err != nil {
		t.Fatalf("Get(%q): %v", name, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("Get(%q): read: %v", name, err)
	}
	return data
}

func getRange(t *testing.T, s depot.Store, name string, off, n int64) []byte {
	t.Helper()
	rc, err := s.GetRange(ctx(t), name, off, n)
	if err != nil {
		t.Fatalf("GetRange(%q, %d, %d): %v", name, off, n, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("GetRange(%q, %d, %d): read: %v", name, off, n, err)
	}
	return data
}

func wantContent(t *testing.T, s depot.Store, name string, want []byte) {
	t.Helper()
	got := get(t, s, name)
	if !bytes.Equal(got, want) {
		t.Fatalf("Get(%q) = %s, want %s", name, short(got), short(want))
	}
	info, err := s.Stat(ctx(t), name)
	if err != nil {
		t.Fatalf("Stat(%q): %v", name, err)
	}
	if info.Size != int64(len(want)) {
		t.Fatalf("Stat(%q).Size = %d, want %d", name, info.Size, len(want))
	}
}

func wantMissing(t *testing.T, s depot.Store, name string) {
	t.Helper()
	if _, err := s.Stat(ctx(t), name); !errors.Is(err, depot.ErrNotFound) {
		t.Fatalf("Stat(%q) = %v, want ErrNotFound", name, err)
	}
	rc, err := s.Get(ctx(t), name)
	if err == nil {
		rc.Close()
	}
	if !errors.Is(err, depot.ErrNotFound) {
		t.Fatalf("Get(%q) = %v, want ErrNotFound", name, err)
	}
}

func list(t *testing.T, s depot.Store, prefix string) []depot.Info {
	t.Helper()
	var infos []depot.Info
	err := s.List(ctx(t), prefix, func(i depot.Info) error {
		infos = append(infos, i)
		return nil
	})
	if err != nil {
		t.Fatalf("List(%q): %v", prefix, err)
	}
	slices.SortFunc(infos, func(a, b depot.Info) int { return strings.Compare(a.Name, b.Name) })
	return infos
}

func names(infos []depot.Info) []string {
	out := make([]string, len(infos))
	for i, info := range infos {
		out[i] = info.Name
	}
	return out
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func short(b []byte) string {
	if len(b) > 40 {
		return fmt.Sprintf("%q… (%d bytes)", b[:40], len(b))
	}
	return fmt.Sprintf("%q", b)
}

var invalidNames = []string{
	"", "/", "/a", "a/", "a//b", ".", "..", "a/./b", "a/../b", "../a", "a.", "a./b",
	"a b", "a\\b", "a\x00b", "ä", "a:b", "a*b", "a?b", "~a", "a\nb",
	".depot-tmp", "a/.depot-x", strings.Repeat("a", depot.MaxSegmentLength+1),
	strings.Repeat("abcdefg/", depot.MaxNameLength/8) + "x",
}

func testInvalidNames(t *testing.T, s depot.Store) {
	c := ctx(t)
	for _, name := range invalidNames {
		check := func(op string, err error) {
			t.Helper()
			if !errors.Is(err, depot.ErrInvalidName) {
				t.Errorf("%s(%q) = %v, want ErrInvalidName", op, name, err)
			}
		}
		check("Put", s.Put(c, name, strings.NewReader("x"), 1, nil))
		check("PutNew", s.PutNew(c, name, strings.NewReader("x"), 1, nil))
		_, err := s.Get(c, name)
		check("Get", err)
		_, err = s.GetRange(c, name, 0, 1)
		check("GetRange", err)
		_, err = s.Stat(c, name)
		check("Stat", err)
		check("Delete", s.Delete(c, name))
	}
	for _, prefix := range []string{"/", "/a", "a//", "./", "../", "a b", "a/../", ".depot-", "a/.depot-t"} {
		err := s.List(c, prefix, func(depot.Info) error { return nil })
		if !errors.Is(err, depot.ErrInvalidName) {
			t.Errorf("List(%q) = %v, want ErrInvalidName", prefix, err)
		}
	}
	if got := list(t, s, ""); len(got) != 0 {
		t.Errorf("store not empty after invalid calls: %v", names(got))
	}
}

func testValidNames(t *testing.T, s depot.Store) {
	seg := strings.Repeat("s", depot.MaxSegmentLength)
	long := strings.Repeat("x", 150)
	valid := []string{
		"a", "A-b_c.d", "x/y/z", "..a", "a..b", ".hidden", "-", "_",
		"0", "dir.d/file", "UPPER/lower", seg,
		// Close to MaxNameLength.
		strings.Join([]string{long, long, long, long, strings.Repeat("y", 160)}, "/"),
	}
	for i, name := range valid {
		data := fmt.Appendf(nil, "content %d", i)
		put(t, s, name, data)
		wantContent(t, s, name, data)
	}
	got := names(list(t, s, ""))
	want := slices.Clone(valid)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("List = %q, want %q", got, want)
	}
	for _, name := range valid {
		if err := s.Delete(ctx(t), name); err != nil {
			t.Fatalf("Delete(%q): %v", name, err)
		}
	}
	if got := list(t, s, ""); len(got) != 0 {
		t.Errorf("List after deleting everything = %q", names(got))
	}
}

func testPutGet(t *testing.T, s depot.Store) {
	before := time.Now().Add(-time.Hour)
	data := []byte("hello, depot")
	opts := &depot.PutOptions{
		ContentType: "text/plain; charset=utf-8",
		Metadata:    map[string]string{"kind": "greeting", "v-2": "x y"},
	}
	if err := s.Put(ctx(t), "dir/sub/hello.txt", bytes.NewReader(data), int64(len(data)), opts); err != nil {
		t.Fatal(err)
	}
	wantContent(t, s, "dir/sub/hello.txt", data)
	info, err := s.Stat(ctx(t), "dir/sub/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "dir/sub/hello.txt" {
		t.Errorf("Info.Name = %q", info.Name)
	}
	if info.ModTime.Before(before) || info.ModTime.After(time.Now().Add(time.Hour)) {
		t.Errorf("Info.ModTime = %v, want about now", info.ModTime)
	}
	if info.ContentType != "" && info.ContentType != opts.ContentType {
		t.Errorf("Info.ContentType = %q, want %q or empty", info.ContentType, opts.ContentType)
	}
	if info.Metadata != nil && !mapsEqual(info.Metadata, opts.Metadata) {
		t.Errorf("Info.Metadata = %v, want %v or nil", info.Metadata, opts.Metadata)
	}
	infos := list(t, s, "")
	if len(infos) != 1 || infos[0].Name != "dir/sub/hello.txt" || infos[0].Size != int64(len(data)) {
		t.Errorf("List = %+v", infos)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func testOverwrite(t *testing.T, s depot.Store) {
	put(t, s, "a", []byte("first version, longer"))
	put(t, s, "a", []byte("second"))
	wantContent(t, s, "a", []byte("second"))
	if got := names(list(t, s, "")); !slices.Equal(got, []string{"a"}) {
		t.Errorf("List = %q, want [a]", got)
	}
}

func testEmpty(t *testing.T, s depot.Store) {
	put(t, s, "empty", nil)
	wantContent(t, s, "empty", []byte{})
	if got := getRange(t, s, "empty", 0, 10); len(got) != 0 {
		t.Errorf("GetRange of empty blob = %q", got)
	}
	if err := s.PutNew(ctx(t), "empty2", strings.NewReader(""), 0, nil); err != nil {
		t.Fatal(err)
	}
	wantContent(t, s, "empty2", []byte{})
}

func testUnknownSize(t *testing.T, s depot.Store) {
	data := randomBytes(100_000)
	if err := s.Put(ctx(t), "u", onlyReader{bytes.NewReader(data)}, depot.UnknownSize, nil); err != nil {
		t.Fatal(err)
	}
	wantContent(t, s, "u", data)
	if err := s.PutNew(ctx(t), "u2", onlyReader{bytes.NewReader(data)}, depot.UnknownSize, nil); err != nil {
		t.Fatal(err)
	}
	wantContent(t, s, "u2", data)
	if err := s.Put(ctx(t), "u3", onlyReader{strings.NewReader("")}, depot.UnknownSize, nil); err != nil {
		t.Fatal(err)
	}
	wantContent(t, s, "u3", []byte{})
}

// onlyReader hides every method but Read (such as Len or Seek), so
// backends cannot take shortcuts.
type onlyReader struct{ r io.Reader }

func (o onlyReader) Read(p []byte) (int, error) { return o.r.Read(p) }

func testSizeMismatch(t *testing.T, s depot.Store) {
	put(t, s, "keep", []byte("old"))
	for _, tc := range []struct {
		data string
		size int64
	}{
		{"short", 10},
		{"too long", 3},
		{"", 1},
		{"x", 0},
	} {
		for _, name := range []string{"keep", "new"} {
			err := s.Put(ctx(t), name, onlyReader{strings.NewReader(tc.data)}, tc.size, nil)
			if !errors.Is(err, depot.ErrSize) {
				t.Errorf("Put(%q, %d bytes, size %d) = %v, want ErrSize", name, len(tc.data), tc.size, err)
			}
			err = s.PutNew(ctx(t), "new", onlyReader{strings.NewReader(tc.data)}, tc.size, nil)
			if !errors.Is(err, depot.ErrSize) {
				t.Errorf("PutNew(%d bytes, size %d) = %v, want ErrSize", len(tc.data), tc.size, err)
			}
		}
	}
	wantContent(t, s, "keep", []byte("old"))
	wantMissing(t, s, "new")
	if got := names(list(t, s, "")); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("List = %q, want [keep]", got)
	}
}

var errReader = errors.New("storetest: reader failed")

// failingReader delivers n bytes of data, then fails.
type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, errReader
	}
	m := min(len(p), f.n)
	for i := range p[:m] {
		p[i] = 'f'
	}
	f.n -= m
	return m, nil
}

func testReaderError(t *testing.T, s depot.Store) {
	put(t, s, "keep", []byte("old"))
	for _, n := range []int{0, 10, 100_000} {
		for _, size := range []int64{int64(n) + 10, depot.UnknownSize} {
			if err := s.Put(ctx(t), "keep", &failingReader{n: n}, size, nil); !errors.Is(err, errReader) {
				t.Errorf("Put with reader failing after %d bytes (size %d) = %v, want the reader's error", n, size, err)
			}
			if err := s.PutNew(ctx(t), "new", &failingReader{n: n}, size, nil); !errors.Is(err, errReader) {
				t.Errorf("PutNew with reader failing after %d bytes (size %d) = %v, want the reader's error", n, size, err)
			}
		}
	}
	wantContent(t, s, "keep", []byte("old"))
	wantMissing(t, s, "new")
	if got := names(list(t, s, "")); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("List = %q, want [keep]", got)
	}
}

func testInvalidOptions(t *testing.T, s depot.Store) {
	bad := []*depot.PutOptions{
		{ContentType: "text/plain\n"},
		{ContentType: strings.Repeat("a", depot.MaxContentTypeLength+1)},
		{Metadata: map[string]string{"Upper": "x"}},
		{Metadata: map[string]string{"": "x"}},
		{Metadata: map[string]string{"k": "ä"}},
		{Metadata: map[string]string{"k": " padded"}},
		{Metadata: map[string]string{"k": strings.Repeat("v", depot.MaxMetadataSize)}},
	}
	for _, opts := range bad {
		if err := s.Put(ctx(t), "x", strings.NewReader("x"), 1, opts); !errors.Is(err, depot.ErrInvalidOptions) {
			t.Errorf("Put with %+v = %v, want ErrInvalidOptions", opts, err)
		}
		if err := s.PutNew(ctx(t), "x", strings.NewReader("x"), 1, opts); !errors.Is(err, depot.ErrInvalidOptions) {
			t.Errorf("PutNew with %+v = %v, want ErrInvalidOptions", opts, err)
		}
	}
	wantMissing(t, s, "x")
}

// testAtomicPut holds a Put in the middle of writing and checks that
// nothing of it is visible yet.
func testAtomicPut(t *testing.T, s depot.Store) {
	old := []byte("old content")
	put(t, s, "a/blob", old)
	for _, name := range []string{"a/blob", "a/new"} {
		pr, pw := io.Pipe()
		first := randomBytes(64 << 10)
		second := randomBytes(64 << 10)
		done := make(chan error, 1)
		go func() {
			done <- s.Put(ctx(t), name, pr, int64(len(first)+len(second)), nil)
		}()
		if _, err := pw.Write(first); err != nil {
			t.Fatal(err)
		}
		// The first half is written (or buffered); the Put is waiting for
		// the rest.
		if name == "a/blob" {
			wantContent(t, s, name, old)
		} else {
			wantMissing(t, s, name)
		}
		if got := names(list(t, s, "")); !slices.Equal(got, []string{"a/blob"}) {
			t.Errorf("List during Put = %q, want [a/blob]", got)
		}
		pw.Write(second)
		pw.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		wantContent(t, s, name, append(first, second...))
	}
}

func testNotFound(t *testing.T, s depot.Store) {
	put(t, s, "dir/file", []byte("x"))
	for _, name := range []string{"missing", "dir", "dir/missing", "dir/file/below", "other/dir/file"} {
		wantMissing(t, s, name)
		rc, err := s.GetRange(ctx(t), name, 0, 1)
		if err == nil {
			rc.Close()
		}
		if !errors.Is(err, depot.ErrNotFound) {
			t.Errorf("GetRange(%q) = %v, want ErrNotFound", name, err)
		}
		rc, err = s.GetRange(ctx(t), name, 0, 0)
		if err == nil {
			rc.Close()
		}
		if !errors.Is(err, depot.ErrNotFound) {
			t.Errorf("GetRange(%q, 0, 0) = %v, want ErrNotFound", name, err)
		}
	}
	if got := list(t, s, "missing"); len(got) != 0 {
		t.Errorf("List(missing) = %q", names(got))
	}
	if got := list(t, s, "dir/file/"); len(got) != 0 {
		t.Errorf("List(dir/file/) = %q", names(got))
	}
}

func testDelete(t *testing.T, s depot.Store) {
	c := ctx(t)
	for _, name := range []string{"missing", "a/b/missing"} {
		if err := s.Delete(c, name); err != nil {
			t.Errorf("Delete(%q) of a missing name = %v, want nil", name, err)
		}
	}
	put(t, s, "a/b/c", []byte("1"))
	put(t, s, "a/b/d", []byte("2"))
	put(t, s, "top", []byte("3"))
	if err := s.Delete(c, "a/b"); err != nil {
		t.Errorf("Delete of a prefix that is no blob = %v, want nil", err)
	}
	if err := s.Delete(c, "a/b/c"); err != nil {
		t.Fatal(err)
	}
	wantMissing(t, s, "a/b/c")
	wantContent(t, s, "a/b/d", []byte("2"))
	if err := s.Delete(c, "a/b/c"); err != nil {
		t.Errorf("second Delete = %v, want nil", err)
	}
	if err := s.Delete(c, "a/b/d"); err != nil {
		t.Fatal(err)
	}
	if got := names(list(t, s, "")); !slices.Equal(got, []string{"top"}) {
		t.Errorf("List = %q, want [top]", got)
	}
	// After deleting everything below "a", the name can be used again
	// (file-based backends must remove the empty directories).
	put(t, s, "a", []byte("4"))
	wantContent(t, s, "a", []byte("4"))
}

func testPutNew(t *testing.T, s depot.Store) {
	c := ctx(t)
	if err := s.PutNew(c, "locks/one", strings.NewReader("first"), 5, nil); err != nil {
		t.Fatal(err)
	}
	err := s.PutNew(c, "locks/one", strings.NewReader("second"), 6, nil)
	if !errors.Is(err, depot.ErrExists) {
		t.Fatalf("second PutNew = %v, want ErrExists", err)
	}
	wantContent(t, s, "locks/one", []byte("first"))
	if err := s.Delete(c, "locks/one"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(c, "locks/one", strings.NewReader("third"), 5, nil); err != nil {
		t.Fatalf("PutNew after Delete: %v", err)
	}
	wantContent(t, s, "locks/one", []byte("third"))
	// Put still overwrites a blob made by PutNew.
	put(t, s, "locks/one", []byte("fourth"))
	wantContent(t, s, "locks/one", []byte("fourth"))
	if got := names(list(t, s, "")); !slices.Equal(got, []string{"locks/one"}) {
		t.Errorf("List = %q, want [locks/one]", got)
	}
}

func testPutNewRace(t *testing.T, s depot.Store) {
	const racers = 16
	for round := range 3 {
		name := fmt.Sprintf("race/%d", round)
		var wg sync.WaitGroup
		var wins atomic.Int32
		var winner atomic.Value
		start := make(chan struct{})
		errs := make(chan error, racers)
		for i := range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				data := fmt.Sprintf("racer %d", i)
				<-start
				err := s.PutNew(ctx(t), name, strings.NewReader(data), int64(len(data)), nil)
				switch {
				case err == nil:
					wins.Add(1)
					winner.Store(data)
				case !errors.Is(err, depot.ErrExists):
					errs <- err
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("PutNew racer: %v, want nil or ErrExists", err)
		}
		if n := wins.Load(); n != 1 {
			t.Fatalf("round %d: %d PutNew calls succeeded, want exactly 1", round, n)
		}
		wantContent(t, s, name, []byte(winner.Load().(string)))
	}
}

func testGetRange(t *testing.T, s depot.Store) {
	data := []byte("0123456789abcdefghij")
	put(t, s, "r", data)
	n := int64(len(data))
	for _, tc := range []struct {
		off, length int64
		want        string
	}{
		{0, -1, string(data)},
		{0, n, string(data)},
		{0, 1, "0"},
		{5, 5, "56789"},
		{10, -1, "abcdefghij"},
		{n - 1, 1, "j"},
		{n - 1, 100, "j"},
		{15, 1000, "fghij"},
		{3, 0, ""},
		{n, 1, ""},
		{n, -1, ""},
		{n + 100, 5, ""},
	} {
		if got := getRange(t, s, "r", tc.off, tc.length); string(got) != tc.want {
			t.Errorf("GetRange(%d, %d) = %q, want %q", tc.off, tc.length, got, tc.want)
		}
	}
	rc, err := s.GetRange(ctx(t), "r", -1, 5)
	if err == nil {
		rc.Close()
		t.Error("GetRange with a negative offset succeeded")
	}
}

func testList(t *testing.T, s depot.Store) {
	// No name is also the start of another followed by '/' ("a" and
	// "a/b"): file-based backends cannot store both.
	all := []string{"a1", "a/bc", "a/b/c", "a/b/d/e", "a-x", "ab/c", "b/a", "c.d/e", "d"}
	for _, name := range all {
		put(t, s, name, []byte(name))
	}
	for _, tc := range []struct {
		prefix string
		want   []string
	}{
		{"", all},
		{"a", []string{"a1", "a/bc", "a/b/c", "a/b/d/e", "a-x", "ab/c"}},
		{"a/", []string{"a/bc", "a/b/c", "a/b/d/e"}},
		{"a/b", []string{"a/bc", "a/b/c", "a/b/d/e"}},
		{"a/b/", []string{"a/b/c", "a/b/d/e"}},
		{"a/b/d/", []string{"a/b/d/e"}},
		{"a/b/d/e", []string{"a/b/d/e"}},
		{"a/bc", []string{"a/bc"}},
		{"ab", []string{"ab/c"}},
		{"b/", []string{"b/a"}},
		{"c", []string{"c.d/e"}},
		{"c.", []string{"c.d/e"}},
		{"d", []string{"d"}},
		{"d/", nil},
		{"x", nil},
		{"x/y/", nil},
		{"a/b/c/", nil},
	} {
		got := list(t, s, tc.prefix)
		want := slices.Clone(tc.want)
		slices.Sort(want)
		if !slices.Equal(names(got), want) {
			t.Errorf("List(%q) = %q, want %q", tc.prefix, names(got), want)
		}
		for _, info := range got {
			if info.Size != int64(len(info.Name)) {
				t.Errorf("List(%q): %s has size %d, want %d", tc.prefix, info.Name, info.Size, len(info.Name))
			}
			if info.ModTime.IsZero() {
				t.Errorf("List(%q): %s has no ModTime", tc.prefix, info.Name)
			}
		}
	}
	// An error from fn stops List and is returned as is.
	stop := errors.New("stop")
	calls := 0
	err := s.List(ctx(t), "", func(depot.Info) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("List with failing fn = %v after %d calls, want stop after 1", err, calls)
	}
}

func testListPagination(t *testing.T, s depot.Store) {
	if testing.Short() {
		t.Skip("writes many blobs")
	}
	want := make([]string, ListCount)
	for i := range want {
		want[i] = fmt.Sprintf("p/%02d/blob-%05d", i%7, i)
	}
	parallel(t, len(want), func(i int) error {
		return s.Put(ctx(t), want[i], strings.NewReader("x"), 1, nil)
	})
	put(t, s, "q", []byte("other"))
	slices.Sort(want)
	if got := names(list(t, s, "p/")); !slices.Equal(got, want) {
		t.Fatalf("List(p/) returned %d names, want %d (first difference near %v)", len(got), len(want), firstDiff(got, want))
	}
	if got := list(t, s, ""); len(got) != ListCount+1 {
		t.Errorf("List() returned %d names, want %d", len(got), ListCount+1)
	}
	// Stopping in the middle, after the first page.
	stop := errors.New("stop")
	calls := 0
	err := s.List(ctx(t), "p/", func(depot.Info) error {
		calls++
		if calls == ListCount-50 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || calls != ListCount-50 {
		t.Errorf("List stopped by fn = %v after %d calls", err, calls)
	}
}

func firstDiff(a, b []string) string {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return fmt.Sprintf("%q / %q", a[i], b[i])
		}
	}
	return "the end"
}

// parallel runs fn for 0..n-1 on a few goroutines and fails t on errors.
func parallel(t *testing.T, n int, fn func(i int) error) {
	t.Helper()
	var wg sync.WaitGroup
	var next atomic.Int64
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if err := fn(i); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// testConcurrentPutDeleteInFolder writes and deletes blobs in one folder
// from many goroutines at once, with no other blob in it. File-based
// backends remove a folder when its last blob is deleted, so writes race
// with that removal; every write must still succeed (#23).
func testConcurrentPutDeleteInFolder(t *testing.T, s depot.Store) {
	rounds := 40
	if testing.Short() {
		rounds = 10
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rounds {
				name := fmt.Sprintf("locks/w%d-%d", w, i)
				var err error
				if i%2 == 0 {
					err = s.PutNew(ctx(t), name, strings.NewReader("lock"), 4, nil)
				} else {
					err = s.Put(ctx(t), "locks/sub/"+name[len("locks/"):], strings.NewReader("lock"), 4, nil)
					name = "locks/sub/" + name[len("locks/"):]
				}
				if err != nil {
					errs <- fmt.Errorf("write %s: %w", name, err)
					return
				}
				if err := s.Delete(ctx(t), name); err != nil {
					errs <- fmt.Errorf("delete %s: %w", name, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := list(t, s, ""); len(got) != 0 {
		t.Errorf("List after deleting everything = %q", names(got))
	}
}

func testConcurrent(t *testing.T, s depot.Store) {
	const n = 32
	data := func(i int) []byte { return bytes.Repeat([]byte{byte('a' + i%26)}, 1000+i) }
	parallel(t, n, func(i int) error {
		d := data(i)
		return s.Put(ctx(t), fmt.Sprintf("c/%d/blob", i%4)+fmt.Sprint(i), bytes.NewReader(d), int64(len(d)), nil)
	})
	// Many writers of one name: the result is one of them, complete.
	parallel(t, n, func(i int) error {
		d := data(i)
		return s.Put(ctx(t), "same", bytes.NewReader(d), int64(len(d)), nil)
	})
	got := get(t, s, "same")
	ok := false
	for i := range n {
		if bytes.Equal(got, data(i)) {
			ok = true
		}
	}
	if !ok {
		t.Errorf("after concurrent Puts, content is none of the writers': %s", short(got))
	}
	// Readers and deleters at the same time.
	parallel(t, n, func(i int) error {
		name := fmt.Sprintf("c/%d/blob", i%4) + fmt.Sprint(i)
		if i%2 == 0 {
			return s.Delete(ctx(t), name)
		}
		rc, err := s.Get(ctx(t), name)
		if err != nil {
			return err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err == nil && !bytes.Equal(b, data(i)) {
			err = fmt.Errorf("%s: wrong content", name)
		}
		return err
	})
	if got := list(t, s, "c/"); len(got) != n/2 {
		t.Errorf("List(c/) after deleting half = %d names, want %d", len(got), n/2)
	}
}

func testLarge(t *testing.T, s depot.Store) {
	if testing.Short() {
		t.Skip("writes large blobs")
	}
	data := randomBytes(LargeSize)
	sum := sha256.Sum256(data)
	check := func(name string) {
		t.Helper()
		got := get(t, s, name)
		if sha256.Sum256(got) != sum {
			t.Fatalf("Get(%q): %d bytes, content differs", name, len(got))
		}
		info, err := s.Stat(ctx(t), name)
		if err != nil || info.Size != LargeSize {
			t.Fatalf("Stat(%q) = %+v, %v", name, info, err)
		}
	}
	if err := s.Put(ctx(t), "large/known", bytes.NewReader(data), LargeSize, nil); err != nil {
		t.Fatal(err)
	}
	check("large/known")
	if err := s.Put(ctx(t), "large/unknown", onlyReader{bytes.NewReader(data)}, depot.UnknownSize, nil); err != nil {
		t.Fatal(err)
	}
	check("large/unknown")
	if err := s.PutNew(ctx(t), "large/new", onlyReader{bytes.NewReader(data)}, LargeSize, nil); err != nil {
		t.Fatal(err)
	}
	check("large/new")
	if err := s.PutNew(ctx(t), "large/new", onlyReader{bytes.NewReader(data)}, LargeSize, nil); !errors.Is(err, depot.ErrExists) {
		t.Fatalf("second large PutNew = %v, want ErrExists", err)
	}
	// Ranges across the 5 MiB and 8 MiB marks where parts may end.
	for _, r := range [][2]int64{{5<<20 - 10, 20}, {8<<20 - 1, 2}, {LargeSize - 100, 100}, {1 << 20, 6 << 20}} {
		got := getRange(t, s, "large/known", r[0], r[1])
		if !bytes.Equal(got, data[r[0]:r[0]+r[1]]) {
			t.Errorf("GetRange(%d, %d): content differs", r[0], r[1])
		}
	}
	// A failure late in a large upload stores nothing.
	err := s.Put(ctx(t), "large/failed", io.MultiReader(bytes.NewReader(data), &failingReader{n: 0}), depot.UnknownSize, nil)
	if !errors.Is(err, errReader) {
		t.Errorf("large Put with failing reader = %v, want the reader's error", err)
	}
	err = s.Put(ctx(t), "large/short", bytes.NewReader(data), LargeSize+1, nil)
	if !errors.Is(err, depot.ErrSize) {
		t.Errorf("large Put of a short reader = %v, want ErrSize", err)
	}
	wantMissing(t, s, "large/failed")
	wantMissing(t, s, "large/short")
}

func testContextCanceled(t *testing.T, s depot.Store) {
	put(t, s, "x", []byte("x"))
	c, cancel := context.WithCancel(ctx(t))
	cancel()
	check := func(op string, err error) {
		t.Helper()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s with canceled context = %v, want context.Canceled", op, err)
		}
	}
	check("Put", s.Put(c, "y", strings.NewReader("y"), 1, nil))
	check("PutNew", s.PutNew(c, "y", strings.NewReader("y"), 1, nil))
	_, err := s.Get(c, "x")
	check("Get", err)
	_, err = s.GetRange(c, "x", 0, 1)
	check("GetRange", err)
	_, err = s.Stat(c, "x")
	check("Stat", err)
	check("List", s.List(c, "", func(depot.Info) error { return nil }))
	check("Delete", s.Delete(c, "x"))
	wantContent(t, s, "x", []byte("x"))
	wantMissing(t, s, "y")
}

// cancelingReader delivers data and cancels a context after the first
// after bytes, then keeps delivering.
type cancelingReader struct {
	r      io.Reader
	after  int
	cancel context.CancelFunc
}

func (c *cancelingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.after -= n
	if c.after <= 0 {
		c.cancel()
	}
	return n, err
}

func testContextCanceledDuringPut(t *testing.T, s depot.Store) {
	size := 1 << 20
	if !testing.Short() {
		size = LargeSize
	}
	data := randomBytes(size)
	for _, sz := range []int64{int64(size), depot.UnknownSize} {
		for _, name := range []string{"put", "putnew"} {
			c, cancel := context.WithCancel(ctx(t))
			r := &cancelingReader{r: onlyReader{bytes.NewReader(data)}, after: size / 2, cancel: cancel}
			var err error
			if name == "put" {
				err = s.Put(c, name, r, sz, nil)
			} else {
				err = s.PutNew(c, name, r, sz, nil)
			}
			cancel()
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s canceled midway (size %d) = %v, want context.Canceled", name, sz, err)
			}
			wantMissing(t, s, name)
		}
	}
	if got := list(t, s, ""); len(got) != 0 {
		t.Errorf("List after canceled puts = %q", names(got))
	}
}

func testContextCanceledDuringGet(t *testing.T, s depot.Store) {
	data := randomBytes(4 << 20)
	put(t, s, "g", data)
	c, cancel := context.WithCancel(ctx(t))
	defer cancel()
	rc, err := s.Get(c, "g")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := io.ReadFull(rc, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	cancel()
	_, err = io.ReadAll(rc)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("reading after cancel = %v, want context.Canceled", err)
	}
}

// pausingReader delivers the first half of data, closes started and waits
// for release before it delivers the rest.
type pausingReader struct {
	data     []byte
	started  chan struct{}
	release  chan struct{}
	pos      int
	isPaused bool
}

func (p *pausingReader) Read(b []byte) (int, error) {
	if p.pos >= len(p.data) {
		return 0, io.EOF
	}
	half := len(p.data) / 2
	if p.pos >= half && !p.isPaused {
		p.isPaused = true
		close(p.started)
		<-p.release
	}
	end := len(p.data)
	if p.pos < half {
		end = half
	}
	n := copy(b, p.data[p.pos:end])
	p.pos += n
	return n, nil
}

// testRemoveTemp checks depot.TempCleaner, for backends that have it: it
// never removes blobs, and it leaves the temporary file of a running Put
// alone. Tests with old temporary files are backend-specific, since only
// the backend knows where they are.
func testRemoveTemp(t *testing.T, s depot.Store) {
	tc, ok := s.(depot.TempCleaner)
	if !ok {
		t.Skip("the store is no depot.TempCleaner")
	}
	c := ctx(t)
	a, b := randomBytes(100), randomBytes(200)
	put(t, s, "a", a)
	put(t, s, "dir/sub/b", b)
	for _, age := range []time.Duration{0, -time.Hour} {
		if _, err := tc.RemoveTemp(c, age); err == nil {
			t.Errorf("RemoveTemp(%v) succeeded, want an error", age)
		}
	}

	// A Put that is halfway through while RemoveTemp runs.
	slow := randomBytes(256 << 10)
	r := &pausingReader{data: slow, started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- s.Put(c, "dir/slow", r, int64(len(slow)), nil) }()
	select {
	case <-r.started:
	case err := <-done:
		t.Fatalf("Put returned before reading everything: %v", err)
	}
	n, err := tc.RemoveTemp(c, time.Minute)
	close(r.release)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("RemoveTemp(1m) removed %d files, want 0", n)
	}
	if err := <-done; err != nil {
		t.Fatalf("Put while RemoveTemp ran: %v", err)
	}

	// Without temporary files, nothing goes, whatever the age.
	if n, err := tc.RemoveTemp(c, time.Nanosecond); err != nil || n != 0 {
		t.Errorf("RemoveTemp(1ns) = %d, %v; want 0, nil", n, err)
	}
	wantContent(t, s, "a", a)
	wantContent(t, s, "dir/sub/b", b)
	wantContent(t, s, "dir/slow", slow)
	if got := names(list(t, s, "")); !slices.Equal(got, []string{"a", "dir/slow", "dir/sub/b"}) {
		t.Errorf("List = %q, want [a dir/slow dir/sub/b]", got)
	}
}
