package storetest

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/ownlabs-dev/depot"
)

// testDeleteMany checks depot.DeleteMany, which uses the store's
// depot.BatchDeleter if it has one, and the BatchDeleter itself.
func testDeleteMany(t *testing.T, s depot.Store) {
	c := ctx(t)
	if err := depot.DeleteMany(c, s, nil); err != nil {
		t.Errorf("DeleteMany of no names = %v", err)
	}
	var many []string
	for i := range 25 {
		name := fmt.Sprintf("many/%02d", i)
		put(t, s, name, []byte(name))
		many = append(many, name)
	}
	put(t, s, "keep", []byte("keep"))
	put(t, s, "many-not", []byte("not"))

	// Missing names and duplicates are fine.
	batch := append(slices.Clone(many[:10]), "missing", "many/03", "a/b/missing")
	if err := depot.DeleteMany(c, s, batch); err != nil {
		t.Fatalf("DeleteMany = %v", err)
	}
	for _, name := range many[:10] {
		wantMissing(t, s, name)
	}
	wantContent(t, s, "many/10", []byte("many/10"))

	// One bad name: ErrInvalidName, and nothing is deleted.
	for _, bad := range []string{"../escape", "", "a//b", ".depot-tmp"} {
		err := depot.DeleteMany(c, s, []string{"many/10", bad})
		if !errors.Is(err, depot.ErrInvalidName) {
			t.Errorf("DeleteMany with %q = %v, want ErrInvalidName", bad, err)
		}
		if b, ok := s.(depot.BatchDeleter); ok {
			if err := b.DeleteMany(c, []string{"many/10", bad}); !errors.Is(err, depot.ErrInvalidName) {
				t.Errorf("BatchDeleter.DeleteMany with %q = %v, want ErrInvalidName", bad, err)
			}
		}
	}
	wantContent(t, s, "many/10", []byte("many/10"))

	if err := depot.DeleteMany(c, s, many[10:]); err != nil {
		t.Fatalf("DeleteMany = %v", err)
	}
	if got := slices.Sorted(slices.Values(names(list(t, s, "")))); !slices.Equal(got, []string{"keep", "many-not"}) {
		t.Errorf("List = %q, want [keep many-not]", got)
	}
	// After deleting everything below "many", the name can be used again.
	put(t, s, "many", []byte("again"))
	wantContent(t, s, "many", []byte("again"))
}
