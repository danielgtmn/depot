package s3

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ownlabs-dev/depot"
)

// 2500 names go in three requests of at most 1000 keys.
func TestDeleteManyBatches(t *testing.T) {
	f, s := newFakeS3(t)
	var names []string
	for i := range 2500 {
		name := fmt.Sprintf("chunks/%04d", i)
		f.setObject(name, []byte("x"))
		names = append(names, name)
	}
	f.setObject("keep", []byte("x"))
	// Duplicates are sent once.
	if err := depot.DeleteMany(t.Context(), s, append(names, names[:10]...)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.batches, []int{1000, 1000, 500}) {
		t.Errorf("batches %v, want [1000 1000 500]", f.batches)
	}
	if f.count("DELETE") != 0 {
		t.Errorf("%d single DELETEs", f.count("DELETE"))
	}
	if len(f.objects) != 1 {
		t.Errorf("%d objects left, want 1", len(f.objects))
	}
}

// Keys the service refused are reported by name; missing ones are not.
func TestDeleteManyPerKeyErrors(t *testing.T) {
	f, s := newFakeS3(t)
	f.deleteFail = map[string]string{"b": "AccessDenied", "gone": "NoSuchKey"}
	for _, n := range []string{"a", "b", "c"} {
		f.setObject(n, []byte(n))
	}
	err := s.DeleteMany(t.Context(), []string{"a", "b", "c", "gone"})
	var de *DeleteError
	if !errors.As(err, &de) {
		t.Fatalf("DeleteMany = %v, want *DeleteError", err)
	}
	if len(de.Failed) != 1 || de.Failed[0] != (DeleteFailure{Name: "b", Code: "AccessDenied", Message: "refused"}) {
		t.Errorf("Failed = %+v", de.Failed)
	}
	if !strings.Contains(err.Error(), `"b" (AccessDenied: refused)`) {
		t.Errorf("error does not name the key: %v", err)
	}
	if _, ok := f.object("a"); ok {
		t.Error("a not deleted")
	}
	if _, ok := f.object("b"); !ok {
		t.Error("b deleted")
	}
}

func TestDeleteErrorMessageIsBounded(t *testing.T) {
	e := &DeleteError{}
	for i := range 50 {
		e.Failed = append(e.Failed, DeleteFailure{Name: fmt.Sprintf("n%d", i), Code: "AccessDenied"})
	}
	msg := e.Error()
	if !strings.Contains(msg, "50 blobs") || !strings.Contains(msg, "and 40 more") || strings.Contains(msg, `"n10"`) {
		t.Errorf("Error() = %s", msg)
	}
}

// A failed request is reported with the service's error.
func TestDeleteManyRequestFails(t *testing.T) {
	f, s := newFakeS3(t)
	f.before = func(kind string, w http.ResponseWriter, r *http.Request) bool {
		if kind == "DELETEMANY" {
			w.WriteHeader(403)
			w.Write([]byte(errorXML("AccessDenied")))
			return true
		}
		return false
	}
	err := s.DeleteMany(t.Context(), []string{"a"})
	var se *Error
	if !errors.As(err, &se) || se.Code != "AccessDenied" {
		t.Errorf("DeleteMany = %v, want AccessDenied", err)
	}
}

// Reported names are without the store's prefix.
func TestDeleteManyStripsPrefix(t *testing.T) {
	f, s := newFakeS3(t)
	s.prefix = "app/"
	f.deleteFail = map[string]string{"app/x": "AccessDenied"}
	var de *DeleteError
	if err := s.DeleteMany(t.Context(), []string{"x"}); !errors.As(err, &de) || de.Failed[0].Name != "x" {
		t.Errorf("DeleteMany = %v, want x refused", err)
	}
}
