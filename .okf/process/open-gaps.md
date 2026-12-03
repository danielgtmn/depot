---
type: Status Report
title: Open gaps
description: "What depot has not yet verified or built as of v0.2.0: real-provider tests, PutNew locks on untested providers, use in ownpanel."
tags: [status, testing]
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
stale_after: 2027-02-28
sources:
  - id: issue5
    resource: https://github.com/ownlabs-dev/depot/issues/5
    title: "#5 Run the live tests against hosted providers"
  - id: issue13
    resource: https://github.com/ownlabs-dev/depot/issues/13
    title: "#13 Check and document Google Cloud Storage through the s3 backend"
  - id: notes
    resource: "maintainer project notes (Hindsight memory, as of 2026-11-28); not published"
    title: Maintainer project notes
    author: process:hindsight
    last_modified: 2026-11-28
---

# Open

* **Live tests never run against hosted providers** (AWS, Azure, hosted S3 and SFTP). They compile behind `-tags live`.[^issue5]
* **PutNew as a lock** is verified only on MinIO, OpenSSH and Azurite in CI; other providers are untested.
* **Google Cloud Storage via the s3 backend** is not checked or documented.[^issue13]
* **SFTP password login** has not been tested, only keys.[^notes]
* **ownpanel** has not yet used the v0.2.0 APIs (`DeleteMany`, `TempCleaner`, S3 `Concurrency`, SFTP `Sessions`) in practice.[^notes]

Check the issue tracker before relying on this list; it is a snapshot.

[^issue5]: #5 Run the live tests against hosted providers
[^issue13]: #13 Check and document Google Cloud Storage through the s3 backend
[^notes]: Maintainer project notes
