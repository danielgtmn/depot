.PHONY: test test-services fuzz lint

# go vet and the tests with the race detector. Tests against MinIO and an
# SFTP server are skipped unless the servers run (make test-services).
test:
	go vet ./... && go test -race ./...

# The tests with MinIO and an SFTP server running (scripts/test-services.sh),
# so the s3 and sftp backends run the conformance suite too.
test-services:
	@eval "$$(scripts/test-services.sh start)" && go vet ./... && go test -race -count=1 ./...; \
	status=$$?; scripts/test-services.sh stop; exit $$status

# Every fuzz target for a while (FUZZTIME=5m for longer).
FUZZTIME ?= 1m
fuzz:
	go test -run '^$$' -fuzz '^FuzzValidName$$' -fuzztime $(FUZZTIME) .
	go test -run '^$$' -fuzz '^FuzzPacket$$' -fuzztime $(FUZZTIME) ./sftp

lint:
	shellcheck scripts/*.sh && scripts/commit-type_test.sh && go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
