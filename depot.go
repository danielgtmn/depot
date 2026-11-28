// Package depot stores named blobs behind one small interface, with
// backends for S3 and S3-compatible object storage (package s3), SFTP
// servers (package sftp), Azure Blob Storage (package azblob) and a local
// directory (package local).
//
// depot is a transport layer only: it moves bytes to and from a name. What
// the bytes mean (formats, encryption, retention, upload checks) is up to
// the app.
//
// Every backend gives the same guarantees, checked by the conformance suite
// in package storetest:
//
//   - Put is atomic: readers see the old content or the new content, never a
//     partly written blob. If Put fails, the old content (or nothing) stays.
//   - PutNew stores a blob only if the name is free, and returns ErrExists
//     otherwise. Of many concurrent PutNew calls for one name, exactly one
//     succeeds, so it can be used for locks.
//   - Get, GetRange and Stat return ErrNotFound for a missing name; Delete of
//     a missing name succeeds.
//   - Every method checks the name with ValidName first and returns
//     ErrInvalidName for a bad one, before any I/O.
//
// Extra capabilities are optional interfaces, discovered with a type
// assertion, such as Presigner and TempCleaner.
package depot

import (
	"context"
	"errors"
	"io"
	"time"
)

// Errors returned by every backend. Check them with errors.Is: backends wrap
// them with detail (never with credentials).
var (
	// ErrNotFound means no blob has the name.
	ErrNotFound = errors.New("depot: not found")
	// ErrExists means PutNew found the name taken.
	ErrExists = errors.New("depot: already exists")
	// ErrInvalidName means a name (or a List prefix) breaks the rules of
	// ValidName.
	ErrInvalidName = errors.New("depot: invalid name")
	// ErrInvalidOptions means PutOptions break the rules of
	// CheckPutOptions.
	ErrInvalidOptions = errors.New("depot: invalid put options")
	// ErrSize means the reader given to Put or PutNew did not deliver the
	// announced number of bytes. Nothing was stored.
	ErrSize = errors.New("depot: reader length does not match size")
)

// UnknownSize may be passed as size to Put and PutNew when the length of
// the reader is not known in advance. Backends then buffer or stream as
// needed; a known size is cheaper.
const UnknownSize = -1

// Store is a place that keeps named blobs. All methods are safe for
// concurrent use.
type Store interface {
	// Put stores the bytes of r under name, replacing any blob of that name.
	// size is the exact length of r, or UnknownSize. If r delivers a
	// different number of bytes, Put fails with ErrSize. Put is atomic:
	// until it returns successfully, readers see the old blob (or none).
	Put(ctx context.Context, name string, r io.Reader, size int64, opts *PutOptions) error

	// PutNew is Put that only succeeds if no blob has the name yet, and
	// returns ErrExists otherwise. Concurrent PutNew calls for one name
	// have exactly one winner.
	PutNew(ctx context.Context, name string, r io.Reader, size int64, opts *PutOptions) error

	// Get opens the blob for reading. The caller must close it. The reader
	// fails when ctx is done.
	Get(ctx context.Context, name string) (io.ReadCloser, error)

	// GetRange opens length bytes of the blob, starting at offset. A
	// negative length reads to the end. The range is cut to the blob: an
	// offset at or past the end gives an empty reader, not an error. A
	// negative offset is an error.
	GetRange(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error)

	// Stat returns what is known about a blob without reading it.
	Stat(ctx context.Context, name string) (Info, error)

	// List calls fn for every blob whose name starts with prefix (a plain
	// string prefix: "logs/a" matches "logs/a1" and "logs/a/b"). An empty
	// prefix lists everything. The order is unspecified. If fn returns an
	// error, List stops and returns it. Blobs put or deleted while List
	// runs may or may not be seen.
	List(ctx context.Context, prefix string, fn func(Info) error) error

	// Delete removes the blob. Deleting a missing name is not an error.
	Delete(ctx context.Context, name string) error
}

// Info describes a stored blob.
type Info struct {
	Name    string
	Size    int64
	ModTime time.Time
	// ContentType is the type given to Put, where the backend keeps it
	// (s3, azblob). Empty otherwise, and always empty in List results.
	ContentType string
	// ETag is the backend's version tag, where it has one (s3, azblob), without
	// quotes. It changes when the content changes; it is not necessarily a
	// hash of the content.
	ETag string
	// Metadata is the map given to Put, where the backend keeps it (s3,
	// azblob), with keys in lower case. Only Stat fills it, not List.
	Metadata map[string]string
}

// PutOptions are optional details for Put and PutNew. A nil *PutOptions is
// the same as an empty one. Backends that cannot keep them (local, sftp)
// still check them with CheckPutOptions, so a mistake shows on every
// backend, and then ignore them.
type PutOptions struct {
	// ContentType, such as "application/octet-stream". At most 256
	// printable ASCII characters.
	ContentType string
	// Metadata is a small map of strings kept with the blob. Keys are
	// lower-case letters, digits and '-' (at most 64 characters); values
	// are printable ASCII; keys and values together at most 2 KiB.
	Metadata map[string]string
}

// Presigner is implemented by backends that can hand out URLs which let
// someone without credentials read or write one blob for a limited time
// (s3; azblob, which needs a Shared Key for it). Find it with a type
// assertion:
//
//	if p, ok := store.(depot.Presigner); ok { … }
type Presigner interface {
	// PresignGet returns a URL for an HTTP GET of the blob, valid for
	// expires. It does not check that the blob exists.
	PresignGet(ctx context.Context, name string, expires time.Duration) (string, error)
	// PresignPut returns a URL for an HTTP PUT of the blob, valid for
	// expires. The uploader must send the given ContentType as the
	// Content-Type header if opts sets one; metadata is not supported in
	// presigned uploads and is an error.
	PresignPut(ctx context.Context, name string, expires time.Duration, opts *PutOptions) (string, error)
}

// TempCleaner is implemented by backends that write temporary files next
// to their targets (local, sftp). A Put cut off by a crash or a killed
// process leaves its temporary file behind. List ignores such files, but
// they take space until RemoveTemp deletes them. Call it now and then, for
// example from a retention job:
//
//	if tc, ok := store.(depot.TempCleaner); ok {
//		n, err := tc.RemoveTemp(ctx, 24*time.Hour)
//	}
type TempCleaner interface {
	// RemoveTemp deletes the store's temporary files (names that start
	// with ReservedPrefix) last modified more than age ago, and returns
	// how many it deleted. It never deletes anything else, except
	// directories left empty, as Delete does. A Put still running has a
	// temporary file too, so age must be well above the longest Put; a
	// file deleted under a running Put makes that Put fail (nothing
	// stored, the old blob kept). age must be positive. RemoveTemp walks
	// the whole store, like List.
	RemoveTemp(ctx context.Context, age time.Duration) (int, error)
}
