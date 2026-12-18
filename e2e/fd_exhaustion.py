"""Runs out the server's file descriptors, then checks that writes come back.

Start the server with a low `ulimit -n` (run.sh uses FD_LIMIT=64). Usage:
    python3 fd_exhaustion.py http://127.0.0.1:PORT

While a flood of idle connections holds every descriptor, uploads may fail,
but only with a retryable 503 SlowDown or a dropped connection, never a 500.
Once the flood stops, uploads must succeed again without a restart, and the
HEAD-bucket health check must agree with what PutObject does.
"""

import http.client
import socket
import sys
import threading
import time
import urllib.parse

BUCKET = "fd-flood"
FLOOD_SECONDS = 5
HOLDERS = 200  # threads that keep connections open
WRITERS = 16  # threads that keep uploading during the flood

url = urllib.parse.urlparse(sys.argv[1])
HOST, PORT = url.hostname, url.port


def request(method, path, body=None, timeout=5):
    conn = http.client.HTTPConnection(HOST, PORT, timeout=timeout)
    try:
        conn.request(method, path, body=body)
        resp = conn.getresponse()
        return resp.status, resp.read().decode(errors="replace")
    finally:
        conn.close()


def error_code(body):
    start = body.find("<Code>")
    return body[start + 6 : body.find("</Code>")] if start >= 0 else ""


def fail(msg):
    print(f"  FAIL  {msg}")
    sys.exit(1)


def ok(msg):
    print(f"  ok    {msg}")


status, body = request("PUT", f"/{BUCKET}")
if status != 200:
    fail(f"create bucket: {status} {body}")

stop = threading.Event()
lock = threading.Lock()
results = {}  # "200", "503 SlowDown", "connection error", ...


def record(outcome):
    with lock:
        results[outcome] = results.get(outcome, 0) + 1


def holder():
    # Each connection costs the server one descriptor until it is closed.
    while not stop.is_set():
        try:
            s = socket.create_connection((HOST, PORT), timeout=2)
        except OSError:
            time.sleep(0.01)
            continue
        time.sleep(0.2)
        s.close()


def writer(n):
    i = 0
    while not stop.is_set():
        i += 1
        try:
            status, body = request("PUT", f"/{BUCKET}/w{n}/{i}", body=b"x" * 1024)
            record(f"{status} {error_code(body)}".strip())
        except OSError:
            record("connection error")


threads = [threading.Thread(target=holder) for _ in range(HOLDERS)]
threads += [threading.Thread(target=writer, args=(n,)) for n in range(WRITERS)]
for t in threads:
    t.start()
time.sleep(FLOOD_SECONDS)
stop.set()
for t in threads:
    t.join()
print(f"        uploads during the flood: {dict(sorted(results.items()))}")

if set(results) == {"200"}:
    fail("the flood never ran the server out of descriptors; lower FD_LIMIT")
bad = {r: n for r, n in results.items() if r not in ("200", "503 SlowDown", "connection error")}
if bad:
    fail(f"uploads during the flood failed with something other than 503 SlowDown: {bad}")
ok("uploads under fd exhaustion fail only with a retryable 503 SlowDown")

# Recovery: no restart, a fresh upload must work within a few seconds.
deadline = time.time() + 15
while True:
    try:
        status, body = request("PUT", f"/{BUCKET}/after", body=b"recovered")
    except OSError as e:
        status, body = 0, str(e)
    if status == 200 or time.time() > deadline:
        break
    time.sleep(0.5)
if status != 200:
    fail(f"PutObject after the flood: {status} {error_code(body) or body}")
ok("PutObject works again after the flood, without a restart")

status, body = request("GET", f"/{BUCKET}/after")
if (status, body) != (200, "recovered"):
    fail(f"GetObject after the flood: {status} {body}")
ok("GetObject reads the new object")

status, _ = request("HEAD", f"/{BUCKET}")
if status != 200:
    fail(f"HEAD bucket health check after recovery: {status}")
ok("HEAD bucket health check is 200")
