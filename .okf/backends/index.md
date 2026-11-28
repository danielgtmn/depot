# Backends

Each backend is its own package, implements `depot.Store` and passes the full [conformance suite](/testing/storetest.md).

* [local](local.md) - A directory on disk via os.Root; for tests and USB disks
* [s3](s3.md) - AWS S3 and S3-compatible services, own SigV4 client
* [sftp](sftp.md) - Any SFTP server, own SFTP v3 client on x/crypto/ssh
* [azblob](azblob.md) - Azure Blob Storage, own Shared Key / SAS client
