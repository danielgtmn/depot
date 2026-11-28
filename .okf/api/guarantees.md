---
type: Contract
title: Store guarantees
description: The behaviour every backend keeps, each checked by the storetest conformance suite.
tags: [api, contract, testing]
generated: { by: claude-code/claude-opus-5-5, at: 2026-11-28T20:19:05Z }
sources:
  - id: wiki-guarantees
    resource: /wiki/Guarantees.md
    title: wiki/Guarantees.md
    author: human:danielgtmn
  - id: wiki-backends
    resource: /wiki/Backends.md
    title: "wiki/Backends.md"
    author: human:danielgtmn
---

# Guarantees

| | Guarantee |
|---|---|
| Names | Checked with `ValidName` (List: `ValidPrefix`) and `CheckPutOptions` before any I/O. |
| Atomic Put | Readers see the old blob or the new one, never half-written, not in Get and not in List. A failed or canceled Put, or `ErrSize`, leaves the old blob. |
| PutNew | Stores only if the name is free, otherwise `ErrExists`. Of concurrent PutNew calls, exactly one wins. |
| Not found | Get, GetRange, Stat → `ErrNotFound`. Delete and DeleteMany of a missing name succeed. |
| Ranges | Range is cut to the blob, offset at/after the end → empty reader, negative offset → error. |
| List | Every matching blob, however many. An error from `fn` stops List and is returned. |
| Context | Cancellation stops every method with `context.Canceled`, mid-Put too (nothing stored). |
| Concurrency | Concurrent Puts of one name leave one complete blob. Writes succeed while other calls delete the last blobs of the same folder. |

[^wiki-guarantees]

# Where backends differ

* File backends (local, sftp): `a` and `a/b` cannot both exist.
* Case-insensitive file systems: `A` and `a` are the same blob.
* Only s3 and azblob keep ContentType/Metadata.

# Known edge case: PutNew retry

If a PutNew response is lost and the retry finds the name taken, s3 and azblob check with one HEAD whether the stored blob has the ETag/MD5 of the bytes they sent; if so, PutNew succeeds. Another writer with identical bytes looks the same, so **lock blobs should hold an owner id**.[^wiki-backends]

A guarantee is added as a test in [storetest](/testing/storetest.md), never in one backend.

[^wiki-guarantees]: wiki/Guarantees.md
[^wiki-backends]: wiki/Backends.md
