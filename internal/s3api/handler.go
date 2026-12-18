// Package s3api translates S3's REST API into calls to the storage engine.
package s3api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"bskystore/internal/store"
)

const maxKeyLength = 1024

// stallTimeout limits how long a connection may go without moving any bytes.
var stallTimeout = 60 * time.Second

// handler turns S3 HTTP requests into calls to the store.
type handler struct {
	store *store.Store
	log   *slog.Logger
}

func New(s *store.Store, log *slog.Logger) http.Handler { return &handler{s, log} }

func (h *handler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := make([]byte, 8)
	rand.Read(id)
	requestID := hex.EncodeToString(id)

	w := &responseWriter{ResponseWriter: rw, rc: http.NewResponseController(rw)}
	w.extendRead()
	w.extendWrite()
	w.Header().Set("X-Amz-Request-Id", requestID)
	w.Header().Set("Server", "bskystore")
	r.Body = &bodyReader{r.Body, w}

	err := h.route(w, r)
	if err != nil && w.status == 0 {
		writeError(w, r, toAPIError(err))
	}
	level := slog.LevelInfo
	if w.status >= 500 && w.status != 501 || err != nil && w.status < 300 {
		level = slog.LevelError
	}
	h.log.Log(r.Context(), level, "request", "id", requestID, "method", r.Method, "uri", r.RequestURI,
		"status", w.status, "bytes_out", w.bytes, "ms", time.Since(start).Milliseconds(), "err", err)
	if err != nil && w.status < 300 {
		// The success status is already out. Cutting the connection is the only
		// way left to tell the client that the body is bad.
		panic(http.ErrAbortHandler)
	}
}

// Routing is by hand because http.ServeMux rewrites keys containing "//" or "..".
func (h *handler) route(w http.ResponseWriter, r *http.Request) error {
	rawBucket, rawKey, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	bucket, err1 := url.PathUnescape(rawBucket)
	key, err2 := url.PathUnescape(rawKey)
	query, err3 := url.ParseQuery(r.URL.RawQuery)
	if errors.Join(err1, err2, err3) != nil || !utf8.ValidString(key) {
		return badRequest("InvalidURI", "Couldn't parse the specified URI.")
	}
	if len(key) > maxKeyLength {
		return badRequest("KeyTooLongError", "Your key is too long.")
	}
	if bucket == "" {
		return notImplemented("ListBuckets")
	}

	if key == "" && r.Method == http.MethodGet {
		return h.list(w, query, bucket)
	}
	// Ignoring a parameter could be destructive: an UploadPart without its
	// partNumber looks like a PutObject.
	if err := allowOnly(query); err != nil {
		return err
	}
	switch {
	case key == "" && r.Method == http.MethodPut:
		if err := h.store.CreateBucket(bucket); err != nil {
			return err
		}
		w.Header().Set("Location", "/"+bucket)
		w.WriteHeader(http.StatusOK)
		return nil
	case key == "" && r.Method == http.MethodHead:
		if !h.store.BucketExists(bucket) {
			return store.ErrNoSuchBucket
		}
		// Load balancers use this as a health check, so it must fail when PUTs do.
		if h.store.WritesDisabled() {
			return store.ErrWritesDisabled
		}
		w.WriteHeader(http.StatusOK)
		return nil
	case key == "":
		return notImplemented(r.Method + " on a bucket")
	case r.Method == http.MethodPut:
		return h.put(w, r, bucket, key)
	case r.Method == http.MethodGet, r.Method == http.MethodHead:
		return h.get(w, r, bucket, key)
	case r.Method == http.MethodDelete:
		if err := rejectHeaders(r.Header, "If-Match"); err != nil {
			return err
		}
		if err := h.store.Delete(bucket, key); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return notImplemented(r.Method + " on an object")
}

// allowOnly rejects unknown query parameters. SDKs add x-id, which is harmless.
func allowOnly(query url.Values, names ...string) error {
	for name := range query {
		if name != "x-id" && !slices.Contains(names, name) {
			return notImplemented("query parameter " + name)
		}
	}
	return nil
}

func rejectHeaders(h http.Header, names ...string) error {
	for _, name := range names {
		if h.Get(name) != "" {
			return notImplemented("header " + name)
		}
	}
	return nil
}

// responseWriter records what was sent and keeps the stall timeout moving.
type responseWriter struct {
	http.ResponseWriter
	rc     *http.ResponseController
	status int
	bytes  int64
}

func (w *responseWriter) extendRead()  { w.rc.SetReadDeadline(time.Now().Add(stallTimeout)) }
func (w *responseWriter) extendWrite() { w.rc.SetWriteDeadline(time.Now().Add(stallTimeout)) }

func (w *responseWriter) WriteHeader(status int) {
	w.status = status
	w.extendWrite()
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.extendWrite()
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// bodyReader extends the read stall timeout each time the body is read.
type bodyReader struct {
	io.ReadCloser
	w *responseWriter
}

func (b *bodyReader) Read(p []byte) (int, error) {
	b.w.extendRead()
	return b.ReadCloser.Read(p)
}
