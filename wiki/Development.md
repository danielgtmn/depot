# Development

## Prerequisites

- **Go:** the version in `go.mod`.
- **shellcheck** for `make lint`.
- **Docker** for the SFTP and Azurite test servers in `make test-services`; **curl**.

## Make targets

| Target | What it does |
|---|---|
| `make test` | `go vet` and `go test -race`; the s3, sftp and azblob suites skip |
| `make test-services` | the same with MinIO, an SFTP server and Azurite running: every backend runs the suite |
| `make fuzz` | every fuzz target for a minute (`FUZZTIME=5m` for longer) |
| `make lint` | shellcheck, the commit message check's tests, actionlint |

CI runs `make test-services`, checks that `go.mod` is tidy, runs the tests on Windows (core and `local`; the s3 and sftp suites need the Linux servers), 30 seconds of each fuzz target, and checks that the module depends on nothing but `golang.org/x/crypto`.

## Tests

- `storetest` is the conformance suite. Every backend's `TestConformance` runs it. A new guarantee is a new test there, for all backends at once.
- `FuzzPacket` feeds arbitrary server bytes to the SFTP packet reader and every response parser: no panics, no allocations beyond the limits.
- `FuzzValidName` checks that every accepted name has the documented shape, and that every start of a valid name is a valid prefix.
- The local backend's tests also check that no temporary file is left behind and that symbolic links do not lead out of the directory.
- `scripts/test-services.sh start` starts the servers and prints the `DEPOT_TEST_*` variables the tests read (`eval "$(scripts/test-services.sh start)"`, then `go test ./s3/`). MinIO no longer publishes container images, so the script builds a pinned version from source once (about a minute) and runs it as a local process on port 19000; the cache is `~/.cache/depot-test`. Azurite (Microsoft's Azure Storage emulator) runs from its official image on port 10000, with its public development account and key.
- The servers listen on fixed ports (MinIO 19000, SFTP 2222, Azurite 10000) and use fixed container names. If another project's test servers already use them, set `DEPOT_TEST_STATE`, `DEPOT_TEST_MINIO_PORT`, `DEPOT_TEST_SFTP_PORT`, `DEPOT_TEST_AZURITE_PORT`, `DEPOT_TEST_SFTP_NAME` and `DEPOT_TEST_AZURITE_NAME` to run a separate set; otherwise the tests may talk to the other project's servers.
- On macOS, MinIO itself has the race from #23: when objects in one folder are put and deleted at the same moment, its `mkdir` sometimes fails with "invalid argument", which it reports as `IncompleteBody`. `ConcurrentPutDeleteInFolder` can therefore fail for s3 on a Mac. That is MinIO's storage, not depot's client; CI runs on Linux, where it does not happen.
- `s3/sigv4_test.go` pins the signer with AWS's published examples (S3 header and query signing, and the generic SigV4 test suite). Never edit the expected values.
- `azblob/sharedkey_test.go` pins the Shared Key signer with the strings-to-sign from Microsoft's "Authorize with Shared Key" page, and with strings derived by hand from its rules. Microsoft publishes no signatures for a known key, so the HMAC itself is proven by the suite against Azurite, which checks every signature. The suite runs twice there: with the Shared Key and with a container SAS.
- s3 unit tests use a fake server for retries, error mapping, the "error with status 200" of CompleteMultipartUpload, endless listings and oversized responses. `s3/fake_test.go` is a small in-memory S3 (objects, ETags, multipart uploads) with hooks to fail or drop single requests, for PutNew after a lost response and for parallel part uploads (parts in flight, a failed part, cancellation). `TestConformanceSequential` runs the suite with `Concurrency: 1` too. DeleteObjects tests cover batches of 1000, Content-MD5 and per-key errors. azblob's unit tests use a fake server for retries, error mapping, block uploads, PutNew after a lost response, listings and SAS tokens.
- The examples in `example_test.go` are shown on pkg.go.dev and run as tests.

## Releases

Pull requests go into `main` with a merge commit; titles and commits follow Conventional Commits. A release is made by hand from `main`: in the Actions tab, run **Release** (or `gh workflow run release.yml --ref main`). It tags the next version from the commits since the last tag (`fix:` patch, `feat:` minor, `!` major) on `main`'s head and publishes a GitHub release; without such commits it releases nothing. Apps then use `go get github.com/ownlabs-dev/depot@vX.Y.Z`, or `@main` for the latest commit.

A Go version is just a git tag, and the Go module proxy keeps every version it has seen for good: a published version cannot be changed or deleted, only marked as retracted in `go.mod`. So release on purpose, when `main` is in a state worth keeping.

## Conventions

See [AGENTS.md](https://github.com/ownlabs-dev/depot/blob/main/AGENTS.md): every guarantee is in the suite, names are checked first, no credentials in errors, dependencies limited to `golang.org/x/crypto`.

## Live tests

Tests against real providers are behind the build tag `live` and read credentials from the environment. They write below a random prefix and delete it afterwards. The bucket must exist.

```sh
DEPOT_LIVE_S3_ENDPOINT=https://fsn1.your-objectstorage.com DEPOT_LIVE_S3_REGION=fsn1 \
DEPOT_LIVE_S3_BUCKET=… DEPOT_LIVE_S3_ACCESS_KEY=… DEPOT_LIVE_S3_SECRET_KEY=… \
go test -tags live -run Live -v ./s3/
```

For Azure, the container must exist:

```sh
DEPOT_LIVE_AZURE_ACCOUNT=… DEPOT_LIVE_AZURE_CONTAINER=… DEPOT_LIVE_AZURE_KEY=… \
go test -tags live -run Live -v ./azblob/
```

`DEPOT_LIVE_AZURE_SAS` instead of `_KEY` tests a SAS token.


For an SFTP server, set `DEPOT_LIVE_SFTP_ADDR`, `_USER`, `_PASSWORD` (or `_KEY`, a key file), `_HOSTKEY` and `_ROOT` (see `sftp/live_test.go`) and run `go test -tags live -run Live -v ./sftp/`. `TestLiveServer` logs which extensions the server offers; `TestLiveConformanceWithoutHardlink` shows whether its plain rename is safe for PutNew.

Run them before relying on a new provider, and after changes to the S3, SFTP or Azure client.
