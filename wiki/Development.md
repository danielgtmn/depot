# Development

## Prerequisites

- **Go:** the version in `go.mod`.
- **shellcheck** for `make lint`.

## Make targets

| Target | What it does |
|---|---|
| `make test` | `go vet` and `go test -race` |
| `make fuzz` | every fuzz target for a minute (`FUZZTIME=5m` for longer) |
| `make lint` | shellcheck, the commit message check's tests, actionlint |

CI runs the tests, 30 seconds of each fuzz target, and checks that the module depends on nothing but `golang.org/x/crypto`.

## Tests

- `storetest` is the conformance suite. Every backend's `TestConformance` runs it. A new guarantee is a new test there, for all backends at once.
- `FuzzValidName` checks that every accepted name has the documented shape, and that every start of a valid name is a valid prefix.
- The local backend's tests also check that no temporary file is left behind and that symbolic links do not lead out of the directory.
- The examples in `example_test.go` are shown on pkg.go.dev and run as tests.

## Releases

Pull requests go into `main` with a merge commit; titles and commits follow Conventional Commits. Merging `main` into `release` tags the next version from the commits (`fix:` patch, `feat:` minor, `!` major) and publishes a GitHub release. Apps then use `go get github.com/danielgtmn/depot@vX.Y.Z`.

## Conventions

See [AGENTS.md](https://github.com/danielgtmn/depot/blob/main/AGENTS.md): every guarantee is in the suite, names are checked first, no credentials in errors, dependencies limited to `golang.org/x/crypto`.
