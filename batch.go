package depot

import "context"

// BatchDeleter is implemented by backends that can delete many blobs in
// few requests (s3). Use it through DeleteMany, which falls back to Delete
// for other backends.
type BatchDeleter interface {
	// DeleteMany deletes the named blobs. Missing names are not an error,
	// and a name may appear more than once. Every name is checked with
	// ValidName before any I/O; one bad name fails the call with
	// ErrInvalidName and nothing is deleted. If DeleteMany fails
	// otherwise, some of the blobs may be deleted and others not.
	DeleteMany(ctx context.Context, names []string) error
}

// DeleteMany deletes the named blobs from s, with s's BatchDeleter if it
// has one and one Delete per name otherwise. Missing names are not an
// error. Every name is checked with ValidName first: one bad name fails
// the call with ErrInvalidName before anything is deleted. On another
// error some blobs may be deleted already; deleting the same names again
// is safe.
func DeleteMany(ctx context.Context, s Store, names []string) error {
	for _, name := range names {
		if err := ValidName(name); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b, ok := s.(BatchDeleter); ok {
		return b.DeleteMany(ctx, names)
	}
	for _, name := range names {
		if err := s.Delete(ctx, name); err != nil {
			return err
		}
	}
	return nil
}
