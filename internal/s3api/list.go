package s3api

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"bskystore/internal/store"
)

const maxPage = 1000

// listResult is the XML reply to ListObjectsV2.
type listResult struct {
	XMLName               xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name                  string
	Prefix                string
	Delimiter             string `xml:",omitempty"`
	StartAfter            string `xml:",omitempty"`
	EncodingType          string `xml:",omitempty"`
	ContinuationToken     string `xml:",omitempty"`
	NextContinuationToken string `xml:",omitempty"`
	KeyCount, MaxKeys     int
	IsTruncated           bool
	Contents              []listEntry
	CommonPrefixes        []listPrefix
}

// listEntry is one object in a listResult.
type listEntry struct {
	Key, LastModified, ETag string
	Size                    int64
	Owner                   *listOwner `xml:",omitempty"`
	StorageClass            string
}

// listOwner is an object's owner, sent only when the client asks with fetch-owner.
type listOwner struct{ ID, DisplayName string }

// listPrefix is one group of keys in a listResult, when a delimiter is used.
type listPrefix struct{ Prefix string }

func (h *handler) list(w http.ResponseWriter, q url.Values, bucket string) error {
	if q.Get("list-type") != "2" {
		return notImplemented("this bucket operation")
	}
	if err := allowOnly(q, "list-type", "prefix", "delimiter", "max-keys", "start-after",
		"continuation-token", "encoding-type", "fetch-owner"); err != nil {
		return err
	}
	fetchOwner := strings.EqualFold(q.Get("fetch-owner"), "true")
	if v := q.Get("fetch-owner"); v != "" && !fetchOwner && !strings.EqualFold(v, "false") {
		return badRequest("InvalidArgument", "fetch-owner is not valid.")
	}

	in := store.ListInput{Prefix: q.Get("prefix"), Delimiter: q.Get("delimiter"), After: q.Get("start-after"), Max: maxPage}
	if s := q.Get("max-keys"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return badRequest("InvalidArgument", "max-keys is not valid.")
		}
		in.Max = min(n, maxPage)
	}
	if q.Has("continuation-token") {
		var ok bool
		if in.After, in.AfterIsPrefix, ok = decodeToken(q.Get("continuation-token")); !ok {
			return badRequest("InvalidArgument", "The continuation token provided is incorrect.")
		}
	}
	encode := func(s string) string { return s }
	switch q.Get("encoding-type") {
	case "":
	case "url":
		encode = urlEncode
	default:
		return badRequest("InvalidArgument", "Invalid Encoding Method specified in Request")
	}

	page, err := h.store.List(bucket, in)
	if err != nil {
		return err
	}
	out := listResult{
		Name: bucket, Prefix: encode(in.Prefix), Delimiter: encode(in.Delimiter),
		StartAfter: encode(q.Get("start-after")), EncodingType: q.Get("encoding-type"),
		ContinuationToken: q.Get("continuation-token"), MaxKeys: in.Max,
		KeyCount: len(page.Entries) + len(page.Prefixes), IsTruncated: page.Truncated,
	}
	for _, e := range page.Entries {
		entry := listEntry{
			Key: encode(e.Key), ETag: quoteETag(e.MD5), Size: e.Size, StorageClass: "STANDARD",
			LastModified: e.Modified.Format("2006-01-02T15:04:05.000Z"),
		}
		if fetchOwner {
			owner := e.Owner
			if owner == "" { // stored before owners were recorded; all writes were anonymous
				owner = fakeOwner
			}
			entry.Owner = &listOwner{ID: owner, DisplayName: owner}
		}
		out.Contents = append(out.Contents, entry)
	}
	for _, p := range page.Prefixes {
		out.CommonPrefixes = append(out.CommonPrefixes, listPrefix{encode(p)})
	}
	if page.Truncated {
		out.NextContinuationToken = encodeToken(page.Last, page.LastIsPrefix)
	}
	w.Header().Set("Content-Type", "application/xml")
	return writeXML(w, out)
}

// A token is the last item returned, tagged as a key or a prefix, so the server
// keeps no paging state.
func encodeToken(last string, isPrefix bool) string {
	tag := "k"
	if isPrefix {
		tag = "p"
	}
	return base64.RawURLEncoding.EncodeToString([]byte(tag + last))
}

func decodeToken(token string) (last string, isPrefix, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) < 2 || raw[0] != 'k' && raw[0] != 'p' {
		return "", false, false
	}
	return string(raw[1:]), raw[0] == 'p', true
}

func urlEncode(s string) string {
	return strings.NewReplacer("+", "%20", "%2F", "/").Replace(url.QueryEscape(s))
}
