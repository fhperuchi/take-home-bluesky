#!/bin/bash
# End-to-end tests with real S3 clients, against a throwaway server.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in go aws uv node npm; do
  command -v $tool >/dev/null || { echo "missing tool: $tool"; exit 1; }
done

WORK=$(mktemp -d)
PORT=$((20000 + RANDOM % 20000))
SERVER=
cleanup() {
  [ -n "$SERVER" ] && kill "$SERVER" 2>/dev/null && wait "$SERVER" 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT

# Dummy credentials and an empty config: a real AWS account is never contacted.
unset AWS_PROFILE AWS_SESSION_TOKEN
export AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test AWS_REGION=us-east-1 AWS_PAGER=
export AWS_ENDPOINT_URL="http://127.0.0.1:$PORT"

go build -o "$WORK/bskystore" .
"$WORK/bskystore" -addr "127.0.0.1:$PORT" -data "$WORK/data" 2>"$WORK/server.log" &
SERVER=$!
for _ in $(seq 100); do nc -z 127.0.0.1 "$PORT" 2>/dev/null && break; sleep 0.1; done

check() { # check "name" "got" "want"
  if [ "$2" = "$3" ]; then echo "  ok    $1"; else
    echo "  FAIL  $1"; echo "        got:  $2"; echo "        want: $3"; tail -5 "$WORK/server.log"; exit 1
  fi
}
check_fails() { # check_fails "name" "text expected in the error" command...
  local name=$1 want=$2 out; shift 2
  if out=$("$@" 2>&1); then check "$name" "command succeeded" "failure with $want"; fi
  case "$out" in *"$want"*) check "$name" ok ok ;; *) check "$name" "$out" "$want" ;; esac
}
api() { aws s3api "$@" --output text; }
cd "$WORK"

echo "== $(aws --version | cut -d' ' -f1)"
printf 'hello bluesky' > hello.txt
MD5="\"$(openssl md5 -r hello.txt | cut -d' ' -f1)\""
aws s3api create-bucket --bucket cli >/dev/null
check "put-object returns the MD5 ETag" \
  "$(api put-object --bucket cli --key docs/hello.txt --body hello.txt --content-type text/plain --metadata owner=me --query ETag)" "$MD5"
check "head-object" \
  "$(api head-object --bucket cli --key docs/hello.txt --query '[ContentLength,ContentType,ETag,Metadata.owner]')" "13	text/plain	$MD5	me"
api get-object --bucket cli --key docs/hello.txt out.txt >/dev/null
check "get-object" "$(cat out.txt)" "hello bluesky"
check "get-object with a range" \
  "$(api get-object --bucket cli --key docs/hello.txt --range bytes=6-9 out.txt --query ContentRange) $(cat out.txt)" "bytes 6-9/13 blue"
check_fails "range past the end is 416" "InvalidRange" api get-object --bucket cli --key docs/hello.txt --range bytes=99- out.txt
check_fails "missing key is 404" "NoSuchKey" api get-object --bucket cli --key nope out.txt
check_fails "missing bucket is 404" "NoSuchBucket" api put-object --bucket nope --key k --body hello.txt
check_fails "If-None-Match is 304" "304" api get-object --bucket cli --key docs/hello.txt --if-none-match "$MD5" out.txt

for i in 1 2 3 4 5; do api put-object --bucket cli --key "logs/$i" --body hello.txt >/dev/null; done
check "list-objects-v2 with a prefix" \
  "$(api list-objects-v2 --bucket cli --prefix logs/ --query 'Contents[].Key')" "logs/1	logs/2	logs/3	logs/4	logs/5"
PAGE=$(aws s3api list-objects-v2 --bucket cli --prefix logs/ --max-keys 2 --no-paginate --query '[Contents[].Key,IsTruncated,NextContinuationToken]' --output json)
TOKEN=$(node -p "JSON.parse(process.argv[1])[2]" "$PAGE")
check "first page of 2" "$(node -p "JSON.parse(process.argv[1]).slice(0,2).join()" "$PAGE")" "logs/1,logs/2,true"
check "second page follows the token" \
  "$(api list-objects-v2 --bucket cli --prefix logs/ --max-keys 2 --continuation-token "$TOKEN" --no-paginate --query 'Contents[].Key')" "logs/3	logs/4"
check "automatic pagination" \
  "$(api list-objects-v2 --bucket cli --prefix logs/ --page-size 2 --query 'Contents[].Key' | tr '\n' '\t' | xargs)" "logs/1 logs/2 logs/3 logs/4 logs/5"

api delete-object --bucket cli --key logs/1 >/dev/null
api delete-object --bucket cli --key logs/1 >/dev/null
check_fails "deleted key is gone" "404" api head-object --bucket cli --key logs/1
check "aws s3 ls shows folders" "$(aws s3 ls s3://cli/ | xargs)" "PRE docs/ PRE logs/"
aws s3 cp --quiet hello.txt s3://cli/cp.txt
check "aws s3 cp round trip" "$(aws s3 cp --quiet s3://cli/cp.txt -)" "hello bluesky"

head -c 9000000 /dev/zero > 9mb
check_fails "aws s3 cp over 8 MB needs multipart: clear 501" "NotImplemented" aws s3 cp --only-show-errors 9mb s3://cli/cp.txt
check "the failed cp did not touch the object" "$(aws s3 cp --quiet s3://cli/cp.txt -)" "hello bluesky"

echo "== restart"
kill -9 "$SERVER"; wait "$SERVER" 2>/dev/null || true
"$WORK/bskystore" -addr "127.0.0.1:$PORT" -data "$WORK/data" 2>>"$WORK/server.log" &
SERVER=$!
for _ in $(seq 100); do nc -z 127.0.0.1 "$PORT" 2>/dev/null && break; sleep 0.1; done
check "objects survive kill -9" "$(api head-object --bucket cli --key docs/hello.txt --query ETag)" "$MD5"

echo "== boto3"
uv run -q --no-project --with 'boto3[crt]' "$OLDPWD/e2e/boto3_test.py"
echo "== AWS SDK for Go v2"
(cd "$OLDPWD/e2e/gosdk" && go run .)
echo "== AWS SDK for JavaScript v3"
cp "$OLDPWD"/e2e/js/* . && npm install --silent --no-audit --no-fund && node streaming.mjs

echo "== 1 GB object"
head -c 1073741824 /dev/urandom > big
(while kill -0 "$SERVER" 2>/dev/null; do ps -o rss= -p "$SERVER" >> rss; sleep 0.1; done) &
check "1 GB put-object" "$(api put-object --bucket cli --key big --body big --query ETag)" "\"$(openssl md5 -r big | cut -d' ' -f1)\""
api get-object --bucket cli --key big big.out >/dev/null
check "1 GB get-object" "$(cmp big big.out && echo same)" "same"
PEAK=$(($(sort -n rss | tail -1) / 1024))
check "server memory stays under 100 MB (peak ${PEAK} MB)" "$((PEAK < 100))" 1

echo "ALL PASSED"
