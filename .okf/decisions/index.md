# Decisions

* [Transport only](transport-only-scope.md) - depot moves bytes; encryption, formats and policies belong to apps
* [Standard library + x/crypto only](dependency-policy.md) - Why the protocol clients are hand-written
* [Name length limits](name-length-limits.md) - Why names are capped at 768 bytes and prefixes at 255
* [Package layout](package-layout.md) - One package per backend, dependencies point inward
* [Release by hand from main](release-from-main.md) - Why the release branch was dropped
