package s3api

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"bskystore/internal/store"
)

type server struct {
	t   *testing.T
	url string
	dir string
}

func startWith(t *testing.T, minFree uint64) *server {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	st, err := store.Open(dir, store.Options{Log: log, MinFree: minFree})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, log))
	t.Cleanup(func() { srv.Close(); st.Close() })
	s := &server{t, srv.URL, dir}
	s.do("PUT", "/bkt", "").status(200)
	return s
}

func start(t *testing.T) *server { return startWith(t, 0) }

type reply struct {
	t    *testing.T
	what string
	*http.Response
	body string
}

// do sends a request. Headers are given as "Name: value".
func (s *server) do(method, path, body string, headers ...string) *reply {
	s.t.Helper()
	req, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		req.Header.Set(name, value)
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	return &reply{s.t, fmt.Sprintf("%s %s %q", method, path, headers), res, string(b)}
}

func (r *reply) status(want int) *reply {
	r.t.Helper()
	if r.StatusCode != want {
		r.t.Errorf("%s: status %d, want %d; body %s", r.what, r.StatusCode, want, r.body)
	}
	return r
}

func (r *reply) fails(status int, code string) *reply {
	r.t.Helper()
	r.status(status)
	var e struct{ Code, Message, RequestId string }
	if err := xml.Unmarshal([]byte(r.body), &e); err != nil || e.Code != code || e.RequestId == "" {
		r.t.Errorf("%s: got error %+v (%v), want code %s", r.what, e, err, code)
	}
	return r
}

func (r *reply) header(name, want string) *reply {
	r.t.Helper()
	if got := r.Header.Get(name); got != want {
		r.t.Errorf("%s: %s is %q, want %q", r.what, name, got, want)
	}
	return r
}

func (r *reply) content(want string) *reply {
	r.t.Helper()
	if r.body != want {
		r.t.Errorf("%s: body %q, want %q", r.what, r.body, want)
	}
	return r
}

func etag(data string) string {
	sum := md5.Sum([]byte(data))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func TestObjectLifecycle(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "hello", "Content-Type: text/plain", "Cache-Control: no-store",
		"x-amz-meta-owner: fabio", "x-amz-checksum-crc32: NhCmhg==").
		status(200).header("ETag", etag("hello")).header("x-amz-checksum-crc32", "NhCmhg==")

	for _, method := range []string{"GET", "HEAD"} {
		r := s.do(method, "/bkt/k", "", "x-amz-checksum-mode: ENABLED").status(200).
			header("ETag", etag("hello")).header("Content-Length", "5").header("Content-Type", "text/plain").
			header("Cache-Control", "no-store").header("x-amz-meta-owner", "fabio").
			header("Accept-Ranges", "bytes").header("x-amz-checksum-crc32", "NhCmhg==")
		if _, err := http.ParseTime(r.Header.Get("Last-Modified")); err != nil {
			t.Errorf("%s: bad Last-Modified: %v", method, err)
		}
		if r.Header.Get("x-amz-request-id") == "" {
			t.Errorf("%s: no request ID", method)
		}
	}
	s.do("GET", "/bkt/k", "").content("hello").header("x-amz-checksum-crc32", "")
	s.do("HEAD", "/bkt/k", "").content("")

	s.do("DELETE", "/bkt/k", "").status(204)
	s.do("DELETE", "/bkt/k", "").status(204)
	s.do("GET", "/bkt/k", "").fails(404, "NoSuchKey")
	s.do("HEAD", "/bkt/k", "").status(404).content("")
}

func TestETagFollowsContent(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/a", "one").header("ETag", etag("one"))
	s.do("PUT", "/bkt/a", "two").header("ETag", etag("two"))
	s.do("PUT", "/bkt/b", "two").header("ETag", etag("two"))
	s.do("HEAD", "/bkt/a", "").header("ETag", etag("two"))
}

func TestDefaultContentType(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "<html>")
	s.do("GET", "/bkt/k", "").header("Content-Type", "binary/octet-stream")
}

func TestBuckets(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt", "").fails(409, "BucketAlreadyOwnedByYou")
	s.do("PUT", "/Bad_Name", "").fails(400, "InvalidBucketName")
	s.do("HEAD", "/bkt", "").status(200)
	s.do("HEAD", "/bkt/", "").status(200)
	s.do("HEAD", "/nope", "").status(404)
	s.do("PUT", "/nope/k", "x").fails(404, "NoSuchBucket")
	s.do("GET", "/nope/k", "").fails(404, "NoSuchBucket")
	s.do("DELETE", "/nope/k", "").fails(404, "NoSuchBucket")
	s.do("GET", "/nope?list-type=2", "").fails(404, "NoSuchBucket")
}

func TestRange(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "0123456789")
	s.do("PUT", "/bkt/empty", "")
	for _, c := range []struct{ rng, body, contentRange string }{
		{"bytes=0-4", "01234", "bytes 0-4/10"},
		{"bytes=5-", "56789", "bytes 5-9/10"},
		{"bytes=-3", "789", "bytes 7-9/10"},
		{"bytes=-999", "0123456789", "bytes 0-9/10"},
		{"bytes=5-999999", "56789", "bytes 5-9/10"},
		{"bytes=5-99999999999999999999", "56789", "bytes 5-9/10"},
		{"bytes=9-9", "9", "bytes 9-9/10"},
	} {
		s.do("GET", "/bkt/k", "", "Range: "+c.rng).status(206).content(c.body).
			header("Content-Range", c.contentRange).header("ETag", etag("0123456789"))
	}
	s.do("HEAD", "/bkt/k", "", "Range: bytes=0-4").status(206).header("Content-Length", "5")
	for _, bad := range []string{"bytes=10-", "bytes=10-20", "bytes=-0"} {
		s.do("GET", "/bkt/k", "", "Range: "+bad).fails(416, "InvalidRange").header("Content-Range", "bytes */10")
	}
	s.do("GET", "/bkt/empty", "", "Range: bytes=0-").fails(416, "InvalidRange").header("Content-Range", "bytes */0")
	for _, ignored := range []string{"bytes=4-2", "bytes=a-b", "lines=0-1", "bytes=0-1,3-4", "bytes=-", "bytes=+1-2"} {
		s.do("GET", "/bkt/k", "", "Range: "+ignored).status(200).content("0123456789").header("Content-Range", "")
	}
}

func TestConditionalReads(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "data")
	tag, other := etag("data"), etag("other")
	past, future := "Mon, 02 Jan 2006 15:04:05 GMT", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)

	s.do("GET", "/bkt/k", "", "If-Match: "+tag).status(200)
	s.do("GET", "/bkt/k", "", "If-Match: "+other+", "+tag).status(200)
	s.do("GET", "/bkt/k", "", "If-Match: *").status(200)
	s.do("GET", "/bkt/k", "", "If-Match: "+other).fails(412, "PreconditionFailed")
	s.do("GET", "/bkt/k", "", "If-None-Match: "+tag).status(304).content("").header("ETag", tag)
	s.do("HEAD", "/bkt/k", "", "If-None-Match: "+tag).status(304)
	s.do("GET", "/bkt/k", "", "If-None-Match: "+other).status(200)
	s.do("GET", "/bkt/k", "", "If-Modified-Since: "+future).status(304)
	s.do("GET", "/bkt/k", "", "If-Modified-Since: "+past).status(200)
	s.do("GET", "/bkt/k", "", "If-Unmodified-Since: "+past).fails(412, "PreconditionFailed")
	s.do("GET", "/bkt/k", "", "If-Unmodified-Since: "+future).status(200)
	s.do("GET", "/bkt/k", "", "If-Match: "+tag, "If-Unmodified-Since: "+past).status(200)

	s.do("GET", "/bkt/k", "", "Range: bytes=0-1", "If-Range: "+tag).status(206).content("da")
	s.do("GET", "/bkt/k", "", "Range: bytes=0-1", "If-Range: "+other).status(200).content("data")
}

func TestChunkedUpload(t *testing.T) {
	s := start(t)
	body := "5\r\nhello\r\n0\r\nx-amz-checksum-crc32:%s\r\n\r\n"
	h := []string{"Content-Encoding: gzip,aws-chunked", "x-amz-content-sha256: STREAMING-UNSIGNED-PAYLOAD-TRAILER",
		"x-amz-decoded-content-length: 5", "x-amz-trailer: x-amz-checksum-crc32"}
	s.do("PUT", "/bkt/k", fmt.Sprintf(body, "NhCmhg=="), h...).status(200).header("ETag", etag("hello"))
	s.do("GET", "/bkt/k", "", "Accept-Encoding: identity").content("hello").header("Content-Encoding", "gzip")

	s.do("PUT", "/bkt/k", fmt.Sprintf(body, "AAAAAA=="), h...).fails(400, "BadDigest")
	h[2] = "x-amz-decoded-content-length: 6"
	s.do("PUT", "/bkt/k", fmt.Sprintf(body, "NhCmhg=="), h...).fails(400, "IncompleteBody")
	s.do("GET", "/bkt/k", "", "Accept-Encoding: identity").content("hello")
}

func TestRejectedPuts(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "old")
	s.do("PUT", "/bkt/"+strings.Repeat("k", 1024), "x").status(200)
	s.do("PUT", "/bkt/"+strings.Repeat("k", 1025), "x").fails(400, "KeyTooLongError")
	s.do("PUT", "/bkt/%ff", "x").fails(400, "InvalidURI")
	s.do("PUT", "/bkt/m", "x", "x-amz-meta-a: "+strings.Repeat("v", 2047)).status(200)
	s.do("PUT", "/bkt/m", "x", "x-amz-meta-a: "+strings.Repeat("v", 2048)).fails(400, "MetadataTooLarge")
	s.do("PUT", "/bkt/k", "new", "Content-MD5: AAAAAAAAAAAAAAAAAAAAAA==").fails(400, "BadDigest")

	for _, h := range []string{"x-amz-copy-source: /bkt/k", "If-None-Match: *", "If-Match: x", "x-amz-tagging: a=b",
		"x-amz-acl: public-read", "x-amz-server-side-encryption: AES256", "x-amz-storage-class: GLACIER"} {
		s.do("PUT", "/bkt/k", "new", h).fails(501, "NotImplemented")
	}
	for _, q := range []string{"partNumber=1&uploadId=x", "acl", "tagging", "versionId=1"} {
		s.do("PUT", "/bkt/k?"+q, "new").fails(501, "NotImplemented")
		s.do("DELETE", "/bkt/k?"+q, "").fails(501, "NotImplemented")
	}
	s.do("POST", "/bkt/k?uploads", "").fails(501, "NotImplemented")
	s.do("POST", "/bkt?delete", "").fails(501, "NotImplemented")
	s.do("DELETE", "/bkt", "").fails(501, "NotImplemented")
	s.do("GET", "/", "").fails(501, "NotImplemented")
	s.do("GET", "/bkt/k", "").content("old")
	s.do("GET", "/bkt/k?x-id=GetObject", "").content("old")
}

func TestPutWithoutLength(t *testing.T) {
	s := start(t)
	req, _ := http.NewRequest("PUT", s.url+"/bkt/k", io.MultiReader(strings.NewReader("x")))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	(&reply{t, "PUT without length", res, string(b)}).fails(411, "MissingContentLength")
}

// rawPut sends headers that promise 100 bytes, sends 4, then runs after.
func rawPut(t *testing.T, s *server, after func(net.Conn)) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(s.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "PUT /bkt/k HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\nhalf")
	after(conn)
}

func (s *server) waitForEmptyTmp() {
	s.t.Helper()
	for range 100 {
		if files, _ := os.ReadDir(filepath.Join(s.dir, "tmp")); len(files) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Error("temp file was not removed")
}

func TestClientDisconnectsMidUpload(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "old")
	rawPut(t, s, func(net.Conn) { time.Sleep(50 * time.Millisecond) })
	s.waitForEmptyTmp()
	s.do("GET", "/bkt/k", "").content("old")
}

func TestStalledUploadTimesOut(t *testing.T) {
	old := stallTimeout
	stallTimeout = 100 * time.Millisecond
	s := start(t)
	t.Cleanup(func() { stallTimeout = old })
	s.do("PUT", "/bkt/k", "old")
	rawPut(t, s, func(conn net.Conn) {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || !strings.Contains(line, "400") {
			t.Errorf("got %q, %v; want a 400", line, err)
		}
	})
	s.waitForEmptyTmp()
	s.do("GET", "/bkt/k", "").content("old")
}

func TestNoSpace(t *testing.T) {
	startWith(t, math.MaxUint64).do("PUT", "/bkt/k", "x").fails(507, "InsufficientStorage")
}

func TestCorruptObject(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "hello")
	files, err := filepath.Glob(filepath.Join(s.dir, "buckets", "bkt", "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("object files: %v, %v", files, err)
	}
	flip := func(off int64) {
		f, err := os.OpenFile(files[0], os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b := make([]byte, 1)
		f.ReadAt(b, off)
		f.WriteAt([]byte{b[0] ^ 1}, off)
	}
	flip(0)
	// The headers may already be out, so all we can do is break the response.
	if res, err := http.Get(s.url + "/bkt/k"); err == nil {
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err == nil {
			t.Errorf("client accepted corrupt data: %d %q", res.StatusCode, body)
		}
	}
	flip(0)
	s.do("GET", "/bkt/k", "").content("hello")
	flip(10)
	s.do("GET", "/bkt/k", "").fails(500, "InternalError")
}

type listing struct {
	Name, Prefix, Delimiter, StartAfter string
	ContinuationToken                   string
	NextContinuationToken               string
	EncodingType                        string
	KeyCount, MaxKeys                   int
	IsTruncated                         bool
	Contents                            []struct {
		Key, ETag, LastModified, StorageClass string
		Size                                  int64
		Owner                                 *struct{ ID, DisplayName string }
	}
	CommonPrefixes []struct{ Prefix string }
}

func (s *server) list(query string) listing {
	s.t.Helper()
	r := s.do("GET", "/bkt?list-type=2&"+query, "").status(200)
	var l listing
	if err := xml.Unmarshal([]byte(r.body), &l); err != nil {
		s.t.Fatal(err)
	}
	return l
}

func (l listing) keys() (keys []string) {
	for _, c := range l.Contents {
		keys = append(keys, c.Key)
	}
	return keys
}

func TestList(t *testing.T) {
	s := start(t)
	for _, k := range []string{"a/1", "a/2", "b", "c"} {
		s.do("PUT", "/bkt/"+k, k)
	}
	l := s.list("prefix=a/")
	if !slices.Equal(l.keys(), []string{"a/1", "a/2"}) || l.KeyCount != 2 || l.Name != "bkt" || l.Prefix != "a/" || l.MaxKeys != 1000 {
		t.Errorf("got %+v", l)
	}
	if c := l.Contents[0]; c.ETag != etag("a/1") || c.Size != 3 || c.StorageClass != "STANDARD" {
		t.Errorf("entry %+v", c)
	}
	if _, err := time.Parse(time.RFC3339, l.Contents[0].LastModified); err != nil {
		t.Error(err)
	}
	l = s.list("delimiter=/")
	if !slices.Equal(l.keys(), []string{"b", "c"}) || len(l.CommonPrefixes) != 1 || l.CommonPrefixes[0].Prefix != "a/" || l.KeyCount != 3 {
		t.Errorf("delimiter: %+v", l)
	}
	if l = s.list("start-after=a/2"); !slices.Equal(l.keys(), []string{"b", "c"}) || l.StartAfter != "a/2" {
		t.Errorf("start-after: %+v", l)
	}
	if l = s.list("max-keys=5000"); l.MaxKeys != 1000 {
		t.Errorf("max-keys not capped: %d", l.MaxKeys)
	}
	if l = s.list("max-keys=0"); l.KeyCount != 0 || l.IsTruncated {
		t.Errorf("max-keys=0: %+v", l)
	}

	var got []string
	for token := ""; ; {
		q := "max-keys=1&delimiter=/"
		if token != "" {
			q += "&continuation-token=" + url.QueryEscape(token)
		}
		l := s.list(q)
		got = append(got, l.keys()...)
		for _, p := range l.CommonPrefixes {
			got = append(got, p.Prefix)
		}
		if !l.IsTruncated {
			break
		}
		token = l.NextContinuationToken
	}
	if !slices.Equal(got, []string{"a/", "b", "c"}) {
		t.Errorf("paged: %q", got)
	}
}

func TestListErrors(t *testing.T) {
	s := start(t)
	for _, q := range []string{"continuation-token=!!", "continuation-token=", "max-keys=x", "max-keys=-1", "encoding-type=xml"} {
		s.do("GET", "/bkt?list-type=2&"+q, "").fails(400, "InvalidArgument")
	}
	for _, q := range []string{"", "?location", "?list-type=1", "?list-type=2&versions"} {
		s.do("GET", "/bkt"+q, "").fails(501, "NotImplemented")
	}
	s.do("GET", "/bkt?list-type=2&fetch-owner=x", "").fails(400, "InvalidArgument")
}

func TestListFetchOwner(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "v").status(200)
	for _, q := range []string{"fetch-owner=true", "fetch-owner=TRUE"} {
		if o := s.list(q).Contents[0].Owner; o == nil || o.ID != "anonymous" || o.DisplayName != "anonymous" {
			t.Errorf("%s: owner %+v, want anonymous", q, o)
		}
	}
	for _, q := range []string{"", "fetch-owner=false"} {
		if o := s.list(q).Contents[0].Owner; o != nil {
			t.Errorf("%q: owner %+v, want none", q, o)
		}
	}
}

func TestOddKeys(t *testing.T) {
	s := start(t)
	keys := []string{"a", "a/b", "a//b", "a/../b", "/lead", "trail/", "sp ace", "pl+us", "per%cent", "%2F", "ção/日本", "q?x=1&y#z", "<&>\"'", "."}
	for _, k := range keys {
		s.do("PUT", "/bkt/"+url.PathEscape(k), k).status(200)
	}
	for _, k := range keys {
		s.do("GET", "/bkt/"+url.PathEscape(k), "").status(200).content(k)
	}
	slices.Sort(keys)
	if got := s.list("").keys(); !slices.Equal(got, keys) {
		t.Errorf("plain listing\n got %q\nwant %q", got, keys)
	}
	l := s.list("encoding-type=url")
	var decoded []string
	for _, k := range l.keys() {
		d, err := url.QueryUnescape(k)
		if err != nil {
			t.Fatal(err)
		}
		decoded = append(decoded, d)
	}
	if !slices.Equal(decoded, keys) || l.EncodingType != "url" {
		t.Errorf("encoded listing\n got %q\nwant %q", decoded, keys)
	}
}

type slowReader struct {
	r     io.Reader
	pause time.Duration
}

func (s slowReader) Read(p []byte) (int, error) {
	time.Sleep(s.pause)
	return s.r.Read(p[:min(len(p), 1<<20)])
}

// A transfer may take far longer than the stall timeout, as long as it moves.
func TestSlowTransfersAreNotStalls(t *testing.T) {
	old := stallTimeout
	stallTimeout = 300 * time.Millisecond
	s := start(t)
	t.Cleanup(func() { stallTimeout = old })
	small, big := strings.Repeat("x", 1<<20), strings.Repeat("x", 20<<20)

	req, _ := http.NewRequest("PUT", s.url+"/bkt/k", slowReader{strings.NewReader(small), 20 * time.Millisecond})
	req.ContentLength = int64(len(small))
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("slow upload: %v, %v", res, err)
	}
	res.Body.Close()

	s.do("PUT", "/bkt/k", big).status(200)
	res, err = http.Get(s.url + "/bkt/k")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var got strings.Builder
	_, err = io.CopyBuffer(struct{ io.Writer }{&got}, slowReader{res.Body, 20 * time.Millisecond}, make([]byte, 1<<20))
	if err != nil || got.String() != big {
		t.Errorf("slow download: %d bytes, %v", got.Len(), err)
	}
}

// Clients use the header name as the metadata key, so its case matters. Go's
// own client hides this by canonicalising names; read the raw response instead.
func TestMetadataNamesAreLowerCase(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "x", "x-amz-meta-Owner: me")
	conn, err := net.Dial("tcp", strings.TrimPrefix(s.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "HEAD /bkt/k HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	raw, _ := io.ReadAll(conn)
	if !strings.Contains(string(raw), "\r\nx-amz-meta-owner: me\r\n") {
		t.Errorf("got\n%s", raw)
	}
}

// url.Values drops parameters it cannot parse. Treating such a request as a
// plain PUT would overwrite the object.
func TestMalformedQueryIsRejected(t *testing.T) {
	s := start(t)
	s.do("PUT", "/bkt/k", "old")
	s.do("PUT", "/bkt/k?partNumber=1;uploadId=x", "part").fails(400, "InvalidURI")
	s.do("GET", "/bkt?list-type=2&prefix=%zz", "").fails(400, "InvalidURI")
	s.do("GET", "/bkt/k", "").content("old")
}

func TestUnavailableErrors(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("open: %w", store.ErrTooManyOpenFiles): "SlowDown",
		store.ErrWritesDisabled:                           "ServiceUnavailable",
	} {
		if got := toAPIError(err); got.Status != 503 || got.Code != want {
			t.Errorf("%v: got %d %s, want 503 %s", err, got.Status, got.Code, want)
		}
	}
}
