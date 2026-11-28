#!/usr/bin/env bash
# Starts the servers the s3 and sftp tests run against and prints the
# environment variables the tests read. Used by `make test-services` and
# the CI; without these variables the tests skip.
#
# MinIO no longer publishes container images, so it is built from source
# (pinned below, cached in $DEPOT_TEST_CACHE) and runs as a local process.
#
#   eval "$(scripts/test-services.sh start)"   # start, export the variables
#   scripts/test-services.sh env               # print the variables again
#   scripts/test-services.sh stop              # remove the containers
#
# Everything listens on 127.0.0.1 only, with throwaway credentials.
set -euo pipefail

CACHE=${DEPOT_TEST_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/depot-test}
MINIO_VERSION=${MINIO_VERSION:-v0.0.0-20260212201848-7aac2a2c5b7c}
MINIO_PORT=${MINIO_PORT:-19000}

start_minio() {
  stop_minio
  local bin="$CACHE/minio-$MINIO_VERSION"
  if [ ! -x "$bin" ]; then
    echo "Building MinIO $MINIO_VERSION (once)..." >&2
    mkdir -p "$CACHE/gobin"
    (cd "$CACHE" && GOBIN="$CACHE/gobin" GOFLAGS=-mod=mod go install "github.com/minio/minio@$MINIO_VERSION") >&2
    mv "$CACHE/gobin/minio" "$bin"
  fi
  rm -rf "$CACHE/minio-data"
  mkdir -p "$CACHE/minio-data"
  MINIO_ROOT_USER=depot-test MINIO_ROOT_PASSWORD=depot-test-secret MINIO_BROWSER=off MINIO_DOMAIN=localhost \
    nohup "$bin" server --quiet --address "127.0.0.1:$MINIO_PORT" "$CACHE/minio-data" \
    >"$CACHE/minio.log" 2>&1 &
  echo $! >"$CACHE/minio.pid"
  for _ in $(seq 60); do
    if curl -fsS "http://127.0.0.1:$MINIO_PORT/minio/health/ready" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "MinIO did not become ready:" >&2
  cat "$CACHE/minio.log" >&2
  return 1
}

stop_minio() {
  if [ -f "$CACHE/minio.pid" ]; then
    kill "$(cat "$CACHE/minio.pid")" 2>/dev/null || true
    rm -f "$CACHE/minio.pid"
  fi
}

env_minio() {
  cat <<EOF
export DEPOT_TEST_S3_ENDPOINT=http://localhost:$MINIO_PORT
export DEPOT_TEST_S3_VIRTUAL_HOSTED=1
export DEPOT_TEST_S3_REGION=us-east-1
export DEPOT_TEST_S3_BUCKET=depot-test
export DEPOT_TEST_S3_ACCESS_KEY=depot-test
export DEPOT_TEST_S3_SECRET_KEY=depot-test-secret
EOF
}

case ${1:-} in
  start)
    start_minio
    env_minio
    ;;
  env)
    env_minio
    ;;
  stop)
    stop_minio
    ;;
  *)
    echo "usage: scripts/test-services.sh start|env|stop" >&2
    exit 2
    ;;
esac
