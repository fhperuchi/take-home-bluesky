#!/bin/bash
# Guided demo. Press Enter to move on, or set NOPAUSE=1 to run straight through.
set -euo pipefail
cd "$(dirname "$0")"

PORT=${PORT:-9100}
. e2e/server.sh

title() { printf '\n\033[1m%s\033[0m\n' "$1"; [ -n "${NOPAUSE:-}" ] || read -r; }
run() { printf '\033[36m$ %s\033[0m\n' "$*"; "$@" || true; }

cd "$WORK"
echo "hello bluesky" > hello.txt
head -c 50000000 /dev/urandom > big.bin

title "1. PutObject: the ETag is the MD5 of the content"
run aws s3api create-bucket --bucket demo
run aws s3api put-object --bucket demo --key docs/hello.txt --body hello.txt
run openssl md5 hello.txt

title "2. HeadObject and GetObject"
run aws s3api head-object --bucket demo --key docs/hello.txt
run aws s3api get-object --bucket demo --key docs/hello.txt out.txt
run cat out.txt

title "3. Range: 206 Partial Content, and 416 Range Not Satisfiable past the end"
run curl -si -H "Range: bytes=6-12" "$AWS_ENDPOINT_URL/demo/docs/hello.txt"
echo
run curl -s -o /dev/null -w '%{http_code}\n' -H "Range: bytes=999-" "$AWS_ENDPOINT_URL/demo/docs/hello.txt"

title "4. ListObjectsV2: prefix and pagination"
for i in 1 2 3; do aws s3api put-object --bucket demo --key "logs/$i" --body hello.txt >/dev/null; done
run aws s3api list-objects-v2 --bucket demo --prefix logs/ --query 'Contents[].Key'
run aws s3api list-objects-v2 --bucket demo --prefix logs/ --max-keys 2 --no-paginate --query '[Contents[].Key, IsTruncated, NextContinuationToken]'

title "5. DeleteObject: 204 No content, then 404 Not found"
run curl -s -o /dev/null -w '%{http_code}\n' -X DELETE "$AWS_ENDPOINT_URL/demo/logs/1"
#run aws s3api delete-object --bucket demo --key logs/1
run aws s3api get-object --bucket demo --key logs/1 out.txt

title "6. kill -9 while a 50 MB upload is overwriting docs/hello.txt"
curl -s --limit-rate 5M -T big.bin "$AWS_ENDPOINT_URL/demo/docs/hello.txt" &
UPLOAD=$!
sleep 2
run ls -lh data/tmp
run kill -9 "$SERVER"
wait "$SERVER" "$UPLOAD" 2>/dev/null || true

title "7. Restart: the old object is intact and the partial upload is gone"
start_server
run ls -lh data/tmp
run aws s3api get-object --bucket demo --key docs/hello.txt out.txt
run cat out.txt
