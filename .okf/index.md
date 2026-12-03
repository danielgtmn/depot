---
okf_version: "0.2"
---

# depot knowledge bundle

Knowledge about depot (`github.com/ownlabs-dev/depot`): a Go library that stores named blobs behind one `depot.Store` interface. Built from the code, `wiki/`, AGENTS.md and the git history (as of v0.2.0).

* [Overview](overview.md) - What depot is, what it is not, and how the repository is laid out

# Sections

* [API](api/) - The Store contract, guarantees, names, errors and optional capabilities
* [Backends](backends/) - local, s3, sftp and azblob: how each keeps the contract
* [Testing](testing/) - The storetest conformance suite and the test commands
* [Decisions](decisions/) - Durable "why we do it this way" decisions
* [Process](process/) - Git, pull requests, releases, docs, and what is still open
