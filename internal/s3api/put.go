package s3api

import (
	"bufio"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"bskystore/internal/store"
)

const (
	maxUserMeta = 2 << 10
	metaPrefix  = "X-Amz-Meta-"
)

// fakeOwner is stored as every object's owner until requests are authenticated.
const fakeOwner = "anonymous"

var storedHeaders = []string{"Content-Type", "Cache-Control", "Content-Disposition",
	"Content-Encoding", "Content-Language", "Expires"}

var unsupportedPutHeaders = []string{"If-Match", "If-None-Match", "X-Amz-Copy-Source", "X-Amz-Tagging",
	"X-Amz-Server-Side-Encryption", "X-Amz-Server-Side-Encryption-Customer-Algorithm",
	"X-Amz-Object-Lock-Mode", "X-Amz-Object-Lock-Legal-Hold", "X-Amz-Write-Offset-Bytes",
	"X-Amz-Website-Redirect-Location", "X-Amz-Grant-Read", "X-Amz-Grant-Full-Control"}

func (h *handler) put(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	if err := checkPutHeaders(r.Header); err != nil {
		return err
	}
	headers, userMeta, err := objectHeaders(r.Header)
	if err != nil {
		return err
	}
	verify, err := newVerifier(r.Header)
	if err != nil {
		return err
	}

	body, size := io.Reader(r.Body), r.ContentLength
	trailers := func() http.Header { return nil }
	if isChunked(r.Header) {
		chunked := newChunkedReader(bufio.NewReader(r.Body))
		body, trailers = chunked, chunked.Trailers
		size, err = strconv.ParseInt(r.Header.Get("X-Amz-Decoded-Content-Length"), 10, 64)
		if err != nil {
			size = -1
		}
	}
	if size < 0 {
		return &apiError{411, "MissingContentLength", "You must provide the Content-Length HTTP header."}
	}

	meta, err := h.store.Put(store.PutInput{
		Bucket: bucket, Key: key, Size: size, Headers: headers, UserMeta: userMeta, Owner: fakeOwner,
		Body: io.TeeReader(body, verify),
		Finalize: func(md5 []byte) (*store.Checksum, error) {
			return verify.Finalize(md5, trailers())
		},
	})
	if err != nil {
		return err
	}
	w.Header().Set("ETag", quoteETag(meta.MD5))
	setChecksum(w.Header(), meta.Checksum)
	w.WriteHeader(http.StatusOK)
	return nil
}

func checkPutHeaders(h http.Header) error {
	if err := rejectHeaders(h, unsupportedPutHeaders...); err != nil {
		return err
	}
	if acl := h.Get("X-Amz-Acl"); acl != "" && acl != "private" {
		return notImplemented("ACL " + acl)
	}
	if class := h.Get("X-Amz-Storage-Class"); class != "" && class != "STANDARD" {
		return notImplemented("storage class " + class)
	}
	return nil
}

func isChunked(h http.Header) bool {
	return strings.HasPrefix(h.Get("X-Amz-Content-Sha256"), "STREAMING-") ||
		strings.Contains(h.Get("Content-Encoding"), "aws-chunked")
}

func objectHeaders(h http.Header) (headers, userMeta map[string]string, err error) {
	headers, userMeta = map[string]string{"Content-Type": "binary/octet-stream"}, map[string]string{}
	for _, name := range storedHeaders {
		value := strings.Join(h.Values(name), ",")
		if name == "Content-Encoding" {
			value = withoutAWSChunked(value)
		}
		if value != "" {
			headers[name] = value
		}
	}
	size := 0
	for name, values := range h {
		if suffix, ok := strings.CutPrefix(name, metaPrefix); ok {
			suffix = strings.ToLower(suffix)
			userMeta[suffix] = strings.Join(values, ",")
			size += len(suffix) + len(userMeta[suffix])
		}
	}
	if size > maxUserMeta {
		return nil, nil, badRequest("MetadataTooLarge", "Your metadata headers exceed the maximum allowed size.")
	}
	for _, m := range []map[string]string{headers, userMeta} {
		for _, value := range m {
			if !utf8.ValidString(value) {
				return nil, nil, badRequest("InvalidArgument", "Header values must be valid UTF-8.")
			}
		}
	}
	return headers, userMeta, nil
}

// aws-chunked describes the transfer, not the object, so it is not stored.
func withoutAWSChunked(encoding string) string {
	var kept []string
	for _, e := range strings.Split(encoding, ",") {
		if e = strings.TrimSpace(e); e != "" && e != "aws-chunked" {
			kept = append(kept, e)
		}
	}
	return strings.Join(kept, ",")
}

func quoteETag(md5 string) string { return `"` + md5 + `"` }

func setChecksum(h http.Header, c *store.Checksum) {
	if c != nil {
		h.Set(checksumPrefix+c.Algorithm, c.Value)
		h.Set("X-Amz-Checksum-Type", "FULL_OBJECT")
	}
}
