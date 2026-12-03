---
type: Storage Backend
title: azblob
description: Azure Blob Storage through depot's own client with a Shared Key signer and SAS support; added in v0.2.0.
resource: https://github.com/ownlabs-dev/depot/tree/main/azblob
tags: [backend, azure, cloud]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: wiki-backends
    resource: /wiki/Backends.md
    title: wiki/Backends.md
    author: human:danielgtmn
  - id: sharedkey-test
    resource: /azblob/sharedkey_test.go
    title: azblob/sharedkey_test.go
---

# Behaviour

* Credentials: account **Shared Key** or a **SAS token** (a container SAS with read, create, write, delete, list is enough).[^wiki-backends]
* `Endpoint` defaults to `https://<Account>.blob.core.windows.net`; set it for Azurite in tests.
* Blobs up to `BlockSize` (16 MiB) in one Put Blob; larger ones as blocks committed by Put Block List. Overlapping large Puts of one name: first commit wins, others fail with `InvalidBlockList`.
* **PutNew** sends `If-None-Match: *` on the request that makes the blob visible; a lost-response retry is checked by Content-MD5.
* Implements `Presigner` (service SAS URLs, max 7 days) only with a Shared Key.
* Keeps ContentType and Metadata.

# Signer tests

`azblob/sharedkey_test.go` pins the signer with Microsoft's documented strings-to-sign. Never edit the expected values.[^sharedkey-test]

[^wiki-backends]: wiki/Backends.md
[^sharedkey-test]: azblob/sharedkey_test.go
