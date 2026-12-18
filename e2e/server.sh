# Sourced by run.sh and demo.sh from the repository root. Needs PORT.
WORK=$(mktemp -d "${TMPDIR:-/tmp}/bskystore-e2e.XXXXXX")
SERVER=
cleanup() {
  [ -n "$SERVER" ] && kill "$SERVER" 2>/dev/null && wait "$SERVER" 2>/dev/null || true
  # Only ever remove the scratch dir this script created, never the repo.
  case "$WORK" in "${TMPDIR:-/tmp}"/bskystore-e2e.*) rm -rf "$WORK" ;; esac
}
trap cleanup EXIT

# Dummy credentials and an empty config: a real AWS account is never contacted.
unset AWS_PROFILE AWS_SESSION_TOKEN
export AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test AWS_REGION=us-east-1 AWS_PAGER=
export AWS_ENDPOINT_URL="http://127.0.0.1:$PORT"

start_server() { # FD_LIMIT, if set, caps the server's open files (ulimit -n)
  (if [ -n "${FD_LIMIT:-}" ]; then ulimit -n "$FD_LIMIT"; fi
   exec "$WORK/bskystore" -addr "127.0.0.1:$PORT" -data "$WORK/data" 2>>"$WORK/server.log") &
  SERVER=$!
  for _ in $(seq 100); do
    kill -0 "$SERVER" 2>/dev/null || break
    nc -z 127.0.0.1 "$PORT" 2>/dev/null && return
    sleep 0.1
  done
  echo "server did not start:"; cat "$WORK/server.log"; exit 1
}

go build -o "$WORK/bskystore" .
start_server
