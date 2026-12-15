package s3api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// get serves GET and HEAD, which differ only in sending the body.
func (h *handler) get(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	obj, err := h.store.Get(bucket, key)
	if err != nil {
		return err
	}
	defer obj.Close()
	meta := obj.Meta()
	etag := quoteETag(meta.MD5)
	// HTTP dates have no fractions of a second.
	modified := meta.Modified.Truncate(time.Second)

	head := w.Header()
	head.Set("ETag", etag)
	head.Set("Last-Modified", modified.Format(http.TimeFormat))
	switch checkConditions(r.Header, etag, modified) {
	case http.StatusNotModified:
		w.WriteHeader(http.StatusNotModified)
		return nil
	case http.StatusPreconditionFailed:
		return &apiError{412, "PreconditionFailed", "At least one of the preconditions you specified did not hold."}
	}

	status, off, n := http.StatusOK, int64(0), meta.Size
	if rng := r.Header.Get("Range"); rng != "" && ifRangeHolds(r.Header.Get("If-Range"), etag, modified) {
		start, length, kind := parseRange(rng, meta.Size)
		switch kind {
		case rangeUnsatisfiable:
			head.Set("Content-Range", fmt.Sprintf("bytes */%d", meta.Size))
			return &apiError{416, "InvalidRange", "The requested range is not satisfiable."}
		case rangeOK:
			status, off, n = http.StatusPartialContent, start, length
			head.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, meta.Size))
		}
	}

	for name, value := range meta.Headers {
		head.Set(name, value)
	}
	for name, value := range meta.UserMeta {
		// Clients use the name as the metadata key, so avoid Set, which capitalises it.
		head["x-amz-meta-"+name] = []string{value}
	}
	head.Set("Accept-Ranges", "bytes")
	head.Set("Content-Length", strconv.FormatInt(n, 10))
	if status == http.StatusOK && strings.EqualFold(r.Header.Get("X-Amz-Checksum-Mode"), "ENABLED") {
		setChecksum(head, meta.Checksum)
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return nil
	}
	return obj.Stream(w, off, n)
}

// checkConditions applies RFC 9110 section 13.2.2: ETags win over dates.
func checkConditions(h http.Header, etag string, modified time.Time) int {
	if match := h.Get("If-Match"); match != "" {
		if !etagInList(match, etag) {
			return http.StatusPreconditionFailed
		}
	} else if t, err := http.ParseTime(h.Get("If-Unmodified-Since")); err == nil && modified.After(t) {
		return http.StatusPreconditionFailed
	}
	if match := h.Get("If-None-Match"); match != "" {
		if etagInList(match, etag) {
			return http.StatusNotModified
		}
	} else if t, err := http.ParseTime(h.Get("If-Modified-Since")); err == nil && !modified.After(t) {
		return http.StatusNotModified
	}
	return http.StatusOK
}

func etagInList(list, etag string) bool {
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimPrefix(strings.TrimSpace(item), "W/")
		if item == "*" || strings.Trim(item, `"`) == strings.Trim(etag, `"`) {
			return true
		}
	}
	return false
}

func ifRangeHolds(value, etag string, modified time.Time) bool {
	if value == "" || value == etag {
		return true
	}
	t, err := http.ParseTime(value)
	return err == nil && t.Equal(modified)
}

// rangeKind is how a GET treats the Range header.
type rangeKind int

const (
	rangeIgnored rangeKind = iota // malformed or multiple: send the whole object
	rangeOK
	rangeUnsatisfiable
)

func parseRange(header string, size int64) (start, length int64, kind rangeKind) {
	spec, ok := strings.CutPrefix(header, "bytes=")
	first, last, ok2 := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok || !ok2 || first == "" && last == "" {
		return 0, 0, rangeIgnored
	}
	a, okA := parsePosition(first)
	b, okB := parsePosition(last)
	if !okA || !okB {
		return 0, 0, rangeIgnored
	}
	switch {
	case first == "":
		a, b = max(size-b, 0), size-1
		if last != "" && a > b {
			return 0, 0, rangeUnsatisfiable
		}
	case last == "":
		b = size - 1
	case a > b:
		return 0, 0, rangeIgnored
	}
	if a >= size {
		return 0, 0, rangeUnsatisfiable
	}
	b = min(b, size-1)
	return a, b - a + 1, rangeOK
}

// parsePosition reads digits only, treating values too large for int64 as the maximum.
func parsePosition(s string) (int64, bool) {
	if s == "" {
		return 0, true
	}
	if strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if errors.Is(err, strconv.ErrRange) {
		return math.MaxInt64, true
	}
	return n, err == nil
}
