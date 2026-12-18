package s3api

import (
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"

	"bskystore/internal/store"
)

// apiError is an S3 error reply: an HTTP status and an S3 error code.
type apiError struct {
	Status        int
	Code, Message string
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func badRequest(code, message string) *apiError { return &apiError{400, code, message} }

func notImplemented(what string) *apiError {
	return &apiError{501, "NotImplemented", what + " is not supported by this server"}
}

func toAPIError(err error) *apiError {
	var api *apiError
	var body *store.BodyError
	switch {
	case errors.As(err, &api):
		return api
	case errors.Is(err, store.ErrNoSuchKey):
		return &apiError{404, "NoSuchKey", "The specified key does not exist."}
	case errors.Is(err, store.ErrNoSuchBucket):
		return &apiError{404, "NoSuchBucket", "The specified bucket does not exist."}
	case errors.Is(err, store.ErrBucketExists):
		return &apiError{409, "BucketAlreadyOwnedByYou", "The bucket already exists."}
	case errors.Is(err, store.ErrInvalidBucketName):
		return badRequest("InvalidBucketName", "The specified bucket is not valid.")
	case errors.Is(err, os.ErrDeadlineExceeded):
		return badRequest("RequestTimeout", "The connection was idle for too long.")
	case errors.Is(err, store.ErrIncompleteBody), errors.As(err, &body):
		return badRequest("IncompleteBody", "The body does not match the declared length.")
	case errors.Is(err, store.ErrNoSpace):
		return &apiError{507, "InsufficientStorage", "Not enough disk space."}
	case errors.Is(err, store.ErrWritesDisabled):
		return &apiError{503, "ServiceUnavailable", "Writes are disabled after a disk error."}
	case errors.Is(err, store.ErrTooManyOpenFiles):
		return &apiError{503, "SlowDown", "Please reduce your request rate."}
	default:
		return &apiError{500, "InternalError", "We encountered an internal error."}
	}
}

func writeError(w http.ResponseWriter, r *http.Request, e *apiError) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(e.Status)
	writeXML(w, struct {
		XMLName                            xml.Name `xml:"Error"`
		Code, Message, Resource, RequestId string
	}{Code: e.Code, Message: e.Message, Resource: r.URL.Path, RequestId: w.Header().Get("X-Amz-Request-Id")})
}

func writeXML(w http.ResponseWriter, v any) error {
	out, err := xml.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s%s", xml.Header, out)
	return err
}
