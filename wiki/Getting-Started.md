# Getting started

```sh
go get github.com/ownlabs-dev/depot@latest
```

The module moved from `github.com/danielgtmn/depot` to `github.com/ownlabs-dev/depot`. Versions up to v0.2.0 stay available under the old path; from v0.3.0 on, require the new one and change the imports. The code is the same.

## Open a store

Each backend has its own package and config. Write the rest of the app against `depot.Store`, so the backend is a setting:

```go
import (
	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/local"
)

var store depot.Store
store, err := local.New("/var/lib/myapp/blobs") // the directory must exist
```

See [[Backends|Backends]] for S3, SFTP and Azure Blob Storage.

## Names

A name is `/`-separated segments of letters, digits, `.`, `_` and `-`: `snapshots/2026-11-28/manifest`. No leading `/`, no empty segments, no segment ending in `.` (so no `.` or `..`), no segment starting with `.depot-`, at most 768 bytes (255 per segment). Every method checks the name first and returns `depot.ErrInvalidName` for a bad one.

depot does not turn arbitrary strings into names. If your users choose file names, map them yourself, for example to an id or a hash, and keep the original name in your database.

## Store and read

```go
// size is the exact length of r, or depot.UnknownSize.
err := store.Put(ctx, "reports/42.pdf", f, size, &depot.PutOptions{ContentType: "application/pdf"})

rc, err := store.Get(ctx, "reports/42.pdf")
if errors.Is(err, depot.ErrNotFound) { … }
defer rc.Close()

// 1 KiB from offset 4096; a negative length reads to the end.
rc, err = store.GetRange(ctx, "reports/42.pdf", 4096, 1024)

info, err := store.Stat(ctx, "reports/42.pdf") // Name, Size, ModTime (+ ContentType, ETag on S3)
```

If the reader delivers more or fewer bytes than `size`, Put fails with `depot.ErrSize` and stores nothing.

## List and delete

```go
err := store.List(ctx, "reports/", func(i depot.Info) error {
	fmt.Println(i.Name, i.Size)
	return nil // or an error to stop
})

err = store.Delete(ctx, "reports/42.pdf") // a missing name is not an error
```

The prefix is a plain string prefix: `reports/4` matches `reports/42.pdf`. The order is not specified; sort if you need it.

## Locks

`PutNew` stores only if the name is free and returns `depot.ErrExists` otherwise:

```go
err := store.PutNew(ctx, "locks/backup", strings.NewReader(hostname), int64(len(hostname)), nil)
if errors.Is(err, depot.ErrExists) {
	// someone else holds the lock
}
defer store.Delete(ctx, "locks/backup")
```

A lock blob outlives a crashed process. Put a time or host into it, so an app can recognise and remove a stale lock.

## Testing with depot

Use `local.New(t.TempDir())` in tests. If you write your own backend (or a wrapper, such as one that encrypts), run the conformance suite against it:

```go
func TestConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) depot.Store { return newEmptyStore(t) })
}
```
