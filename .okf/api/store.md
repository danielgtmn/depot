---
type: Go Interface
title: depot.Store
description: The single interface with Put, PutNew, Get, GetRange, Stat, List and Delete that every backend implements.
resource: https://github.com/ownlabs-dev/depot/blob/main/depot.go
tags: [api, core]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: depot-go
    resource: /depot.go
    title: depot.go
  - id: c-store
    resource: https://github.com/ownlabs-dev/depot/commit/6cef3ba
    title: "feat: add the Store interface, name rules and errors"
---

# Schema

| Method | Behaviour |
|--------|-----------|
| `Put(ctx, name, r, size, opts)` | Atomic write. `size` is exact or `depot.UnknownSize` (-1). |
| `PutNew(...)` | Like Put, but `ErrExists` if the name is taken. Exactly one winner: the basis for locks. |
| `Get(ctx, name)` | Reader for the blob. |
| `GetRange(ctx, name, offset, length)` | Negative length reads to the end. |
| `Stat(ctx, name)` | Returns `Info`. |
| `List(ctx, prefix, fn)` | Calls `fn` for every blob with the prefix, order unspecified. |
| `Delete(ctx, name)` | Deleting a missing name is not an error. |

All methods are safe for concurrent use.[^depot-go]

## Info

`Name`, `Size`, `ModTime`, `ContentType`, `ETag`, `Metadata`. ContentType and Metadata come back only from backends that keep them (s3, azblob), and only from `Stat`, not `List`. `ETag` is a version tag, not necessarily a content hash.[^c-store]

## PutOptions

`ContentType` and `Metadata`. A nil `*PutOptions` is valid. Rules in [names](/api/names.md).

# Related

* [Guarantees](/api/guarantees.md), [Errors](/api/errors.md), [Optional capabilities](/api/optional-capabilities.md)
* `depot.DeleteMany(ctx, s, names)` in `batch.go` checks every name first, then uses the store's `BatchDeleter` or one `Delete` per name.

[^depot-go]: depot.go
[^c-store]: feat: add the Store interface, name rules and errors
