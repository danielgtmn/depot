---
type: Test Suite
title: storetest conformance suite
description: An importable package with 25 named subtests that every backend runs; a backend is done only when it passes all of them.
resource: https://github.com/ownlabs-dev/depot/tree/main/storetest
tags: [testing, contract]
generated: { by: claude-code/claude-opus-5-5, at: 2026-12-03T12:00:00Z }
sources:
  - id: storetest-go
    resource: /storetest/storetest.go
    title: storetest/storetest.go
  - id: commit-storetest
    resource: https://github.com/ownlabs-dev/depot/commit/0c3f6c5
    title: "test: add the storetest conformance suite"
  - id: agents
    resource: /AGENTS.md
    title: AGENTS.md
    author: human:danielgtmn
---

# Overview

`storetest.Run(t, newStore)` lives in a normal (non-`_test`) package so backend tests can import it.[^commit-storetest] Each backend calls it from its own `TestConformance`.

**Rules:** every guarantee is a test here, not in one backend; backends never skip suite tests; a backend that cannot keep a guarantee is not done.[^agents]

# Subtests

`InvalidNames`, `ValidNames`, `PutGet`, `Overwrite`, `Empty`, `UnknownSize`, `SizeMismatch`, `ReaderError`, `InvalidOptions`, `AtomicPut`, `NotFound`, `Delete`, `DeleteMany`, `PutNew`, `PutNewRace`, `GetRange`, `List`, `ListPagination`, `Concurrent`, `ConcurrentPutDeleteInFolder`, `Large`, `ContextCanceled`, `ContextCanceledDuringPut`, `ContextCanceledDuringGet`, `RemoveTemp`.[^storetest-go]

Tests that write many or large blobs skip under `-short`. s3/sftp/azblob suites skip unless their test services run (see [commands](/testing/commands.md)).

Contract they check: [guarantees](/api/guarantees.md).

[^storetest-go]: storetest/storetest.go
[^commit-storetest]: test: add the storetest conformance suite
[^agents]: AGENTS.md
