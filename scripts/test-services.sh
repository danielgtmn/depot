#!/usr/bin/env bash
# Starts the servers the s3 and sftp tests run against, on localhost, and
# prints the environment variables the tests read. Used by
# `make test-services` and by CI; without these variables the tests skip.
#
#   eval "$(scripts/test-services.sh start)"   # start, export the variables
#   scripts/test-services.sh env               # print the variables again
#   scripts/test-services.sh stop              # stop everything
#
# MinIO no longer publishes container images, so it is built from source
# (pinned below, cached in $DEPOT_TEST_CACHE) and runs as a local process.
# The SFTP server is OpenSSH in a Docker container. Keys and other state
# live in $DEPOT_TEST_STATE. Nothing here is secret: credentials and keys
# are made for these throwaway servers, which listen on 127.0.0.1 only.
set -euo pipefail

cache=${DEPOT_TEST_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/depot-test}
state=${DEPOT_TEST_STATE:-${TMPDIR:-/tmp}/depot-test-services}
state=${state%/}

# Dependabot cannot see this pin: check now and then for a newer MinIO
# commit (go list -m -versions github.com/minio/minio) and update it here.
minio_version=${MINIO_VERSION:-v0.0.0-20260212201848-7aac2a2c5b7c}
minio_port=${DEPOT_TEST_MINIO_PORT:-19000}

sftp_port=${DEPOT_TEST_SFTP_PORT:-2222}
sftp_name=depot-test-sftp
# atmoz/sftp runs OpenSSH's internal-sftp. Only amd64 images exist; on
# other machines Docker emulates it.
sftp_image=atmoz/sftp:alpine@sha256:c5fb9e4beb8b7054a4c0b65c5e11df47cc20da95ad6002e88aecff62bab06372

log() { echo "$*" >&2; }

start_minio() {
  stop_minio
  local bin="$cache/minio-$minio_version"
  if [ ! -x "$bin" ]; then
    log "Building MinIO $minio_version (once)..."
    mkdir -p "$cache/gobin"
    (cd "$cache" && GOBIN="$cache/gobin" GOFLAGS=-mod=mod go install "github.com/minio/minio@$minio_version") >&2
    mv "$cache/gobin/minio" "$bin"
  fi
  mkdir -p "$state/minio/data"
  log "Starting MinIO on 127.0.0.1:$minio_port"
  # MINIO_DOMAIN enables virtual-hosted URLs (bucket.localhost). Every test
  # writes below its own random prefix, so old data does not matter.
  MINIO_ROOT_USER=depot-test MINIO_ROOT_PASSWORD=depot-test-secret MINIO_BROWSER=off MINIO_DOMAIN=localhost \
    nohup "$bin" server --quiet --address "127.0.0.1:$minio_port" "$state/minio/data" \
    >"$state/minio/log" 2>&1 &
  echo $! >"$state/minio/pid"
  for _ in $(seq 1 60); do
    if curl -fsS "http://127.0.0.1:$minio_port/minio/health/ready" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  log "MinIO did not become ready:"
  cat "$state/minio/log" >&2
  return 1
}

stop_minio() {
  if [ -f "$state/minio/pid" ]; then
    kill "$(cat "$state/minio/pid")" 2>/dev/null || true
    rm -f "$state/minio/pid"
  fi
}

env_minio() {
  [ -f "$state/minio/pid" ] || return 0
  cat <<EOF
export DEPOT_TEST_S3_ENDPOINT=http://localhost:$minio_port
export DEPOT_TEST_S3_VIRTUAL_HOSTED=1
export DEPOT_TEST_S3_REGION=us-east-1
export DEPOT_TEST_S3_BUCKET=depot-test
export DEPOT_TEST_S3_ACCESS_KEY=depot-test
export DEPOT_TEST_S3_SECRET_KEY=depot-test-secret
EOF
}

start_sftp() {
  mkdir -p "$state/sftp"
  if [ ! -f "$state/sftp/id_ed25519" ]; then
    ssh-keygen -q -t ed25519 -N '' -C depot-test -f "$state/sftp/id_ed25519"
  fi
  stop_sftp
  log "Starting the SFTP server on 127.0.0.1:$sftp_port"
  docker run -d --name "$sftp_name" --platform linux/amd64 \
    -p "127.0.0.1:$sftp_port:22" \
    -v "$state/sftp/id_ed25519.pub:/home/depot/.ssh/keys/id.pub:ro" \
    "$sftp_image" depot::1001:100:data >/dev/null
  # The container makes its host key on first start; wait for sshd.
  for _ in $(seq 1 60); do
    if docker exec "$sftp_name" sh -c 'test -f /etc/ssh/ssh_host_ed25519_key.pub && pgrep sshd' >/dev/null 2>&1 &&
      docker exec "$sftp_name" cat /etc/ssh/ssh_host_ed25519_key.pub >"$state/sftp/hostkey.pub" 2>/dev/null; then
      return 0
    fi
    sleep 1
  done
  log "The SFTP server did not start:"
  docker logs "$sftp_name" >&2 || true
  return 1
}

stop_sftp() {
  docker rm -f "$sftp_name" >/dev/null 2>&1 || true
}

env_sftp() {
  [ -f "$state/sftp/hostkey.pub" ] || return 0
  cat <<EOF
export DEPOT_TEST_SFTP_ADDR=127.0.0.1:$sftp_port
export DEPOT_TEST_SFTP_USER=depot
export DEPOT_TEST_SFTP_KEY='$state/sftp/id_ed25519'
export DEPOT_TEST_SFTP_HOSTKEY='$(cut -d' ' -f1,2 "$state/sftp/hostkey.pub")'
export DEPOT_TEST_SFTP_ROOT=data
EOF
}

print_env() {
  env_minio
  env_sftp
}

case ${1:-} in
  start)
    start_minio
    start_sftp
    print_env
    ;;
  env) print_env ;;
  stop)
    stop_minio
    stop_sftp
    ;;
  *)
    echo "usage: scripts/test-services.sh start|env|stop" >&2
    exit 2
    ;;
esac
