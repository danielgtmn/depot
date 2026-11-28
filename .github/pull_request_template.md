<!-- Title: Conventional Commits, e.g. "feat(s3): add presigned uploads". Every commit on main must follow it too. -->

Closes #

## What changes

## How it was tested

- [ ] `make test` (and `make fuzz` for changes to name checks or the SFTP packet parser)
- [ ] `make test-services` for changes to s3, sftp or azblob (MinIO, an SFTP server and Azurite)
- [ ] Live tests (`-tags live`) against a real provider, if the change touches provider behaviour
- [ ] Tried in an app (ownpanel) for changes to the API
- [ ] Wiki, README and package docs updated where they describe this

## Not tested / open questions
