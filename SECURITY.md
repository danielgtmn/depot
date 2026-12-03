# Security policy

depot moves backups and other data between apps and storage, holding the credentials for it, so security reports are welcome and taken seriously.

## Reporting a vulnerability

**Please do not open a public issue.** Report it privately instead:

1. Go to [Security → Report a vulnerability](https://github.com/ownlabs-dev/depot/security/advisories/new).
2. Describe what is affected, how to reproduce it (ideally a Go test), and what an attacker gains. Add the version from your `go.mod` and the backend. Never include real credentials.

You get an answer within a week. Once a fix is released, the advisory is published, and you are credited unless you prefer not to be.

## Supported versions

depot is before 1.0. Fixes go into `main` and into the next release, which is cut promptly for security fixes. Only the **latest release** receives fixes.

## Scope

In scope: the packages in this repository, for example names that escape a backend's directory or prefix, credentials leaking into errors or logs, a missing host key check, or crashes and unbounded memory use caused by a malicious server.

Out of scope: vulnerabilities in Go or `golang.org/x/crypto` (report them upstream), the storage providers themselves, attackers who control the app's process or its configuration, and the confidentiality of the stored data: depot does not encrypt, so encrypt in the app before storing anything sensitive with someone else.
