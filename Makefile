.PHONY: test fuzz lint

# go vet and the tests with the race detector. Tests against MinIO and an
# SFTP server are skipped unless their containers run (make test-services).
test:
	go vet ./... && go test -race ./...

# Every fuzz target for a while (FUZZTIME=5m for longer).
FUZZTIME ?= 1m
fuzz:
	go test -run '^$$' -fuzz '^FuzzValidName$$' -fuzztime $(FUZZTIME) .

lint:
	shellcheck scripts/*.sh && scripts/commit-type_test.sh && go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
