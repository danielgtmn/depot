<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/depot-logo-light.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/images/depot-logo-dark.svg">
  <img src="docs/images/depot-logo-dark.svg" alt="depot" height="56">
</picture>

# depot

Stores named blobs for your Go app, anywhere, behind one small interface:
a local directory or USB disk, S3 and S3-compatible object storage (AWS,
Cloudflare R2, Backblaze B2, MinIO and others), any SFTP server
(OpenSSH, a NAS, hosted storage), or Azure Blob Storage. Your app decides
what the bytes are; depot moves them.

```go
store, err := local.New("/mnt/backup") // or s3.New(…), sftp.New(…), azblob.New(…)
if err != nil { … }

err = store.Put(ctx, "snapshots/2026-11-28", f, size, nil)  // atomic
rc, err := store.Get(ctx, "snapshots/2026-11-28")
err = store.PutNew(ctx, "locks/backup", r, n, nil)          // ErrExists if taken
err = store.List(ctx, "snapshots/", func(i depot.Info) error { … })
```

## What you get

- **One interface, every backend the same.** Put, PutNew, Get, GetRange,
  Stat, List and Delete, with the same guarantees everywhere, checked by
  one conformance suite (`storetest`) that every backend passes.
- **Atomic writes.** Readers see the old blob or the new one, never half of
  it. A failed or canceled Put leaves the old blob.
- **Locks.** `PutNew` stores only if the name is free; of many concurrent
  callers exactly one wins.
- **Strict names.** `a/b/c` with letters, digits, `.`, `_` and `-`; no
  `..`, no leading `/`. A name that is valid works on every backend.
- **Errors you can check:** `ErrNotFound`, `ErrExists`, `ErrInvalidName`
  with `errors.Is`. Credentials never show up in errors or logs.
- **Few dependencies:** the standard library and `golang.org/x/crypto`
  (for SSH). The S3, SFTP and Azure clients are small and part of depot.

## Backends

| Package | Stores in | Notes |
|---|---|---|
| `local` | a directory | `os.Root`, nothing outside the directory; for tests and USB disks |
| `s3` | an S3 bucket | Amazon S3 and S3-compatible services (R2, B2, MinIO, …); multipart for large blobs; presigned URLs; batch deletes |
| `sftp` | an SFTP server | OpenSSH and compatible servers; host key required |
| `azblob` | an Azure Blob Storage container | Shared Key or SAS token; blocks for large blobs; presigned URLs |

## Not included

Encryption, backup formats, scheduling, permissions and upload checks
(size limits, MIME types) are up to your app. depot is the transport.

## Install

```sh
go get github.com/ownlabs-dev/depot@latest
```

The module moved from `github.com/danielgtmn/depot` to `github.com/ownlabs-dev/depot`. Versions up to v0.2.0 stay available under the old path; from v0.3.0 on, require the new one and change the imports. The code is the same.

## Documentation

The [wiki](https://github.com/ownlabs-dev/depot/wiki): getting started, backends, guarantees, security. The API with examples is on [pkg.go.dev](https://pkg.go.dev/github.com/ownlabs-dev/depot).

## Development

```sh
make test            # vet and tests with the race detector
make test-services   # the same with MinIO, an SFTP server and Azurite running
make fuzz            # fuzz the name checks and parsers (FUZZTIME=5m)
make lint            # shellcheck, script tests, actionlint
```

See [AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache-2.0](LICENSE).
