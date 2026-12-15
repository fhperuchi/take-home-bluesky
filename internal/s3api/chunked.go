package s3api

import (
	"bufio"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const (
	maxChunkLine = 4 << 10
	maxTrailers  = 16
)

var errMalformedChunk = badRequest("InvalidRequest", "The aws-chunked body is malformed.")

// chunkedReader decodes the "aws-chunked" format that AWS clients wrap around
// uploads. Chunk signatures are ignored because SigV4 is out of scope.
//
//	<hex size>[;chunk-signature=...]\r\n<data>\r\n ... 0\r\n[trailer:value\r\n...]\r\n
type chunkedReader struct {
	r        *bufio.Reader
	left     int64 // bytes left in the current chunk
	started  bool
	err      error
	trailers http.Header
}

// newChunkedReader wraps the request body so reads return only the object's bytes.
func newChunkedReader(r *bufio.Reader) *chunkedReader {
	return &chunkedReader{r: r, trailers: http.Header{}}
}

// Trailers is complete once Read has returned io.EOF.
func (c *chunkedReader) Trailers() http.Header { return c.trailers }

// Read returns the data of the current chunk, moving to the next chunk when it
// runs out. After the last chunk and its trailers it returns io.EOF.
func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.err == nil && c.left == 0 {
		c.err = c.nextChunk()
	}
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)
	if err != nil {
		c.err = unexpectedEOF(err)
	}
	return n, c.err
}

// nextChunk reads the CRLF that ends the previous chunk, then the next size
// line. A size of 0 means the data is over and the trailers follow.
func (c *chunkedReader) nextChunk() error {
	if c.started {
		if line, err := c.line(); err != nil {
			return err
		} else if line != "" {
			return errMalformedChunk
		}
	}
	c.started = true
	line, err := c.line()
	if err != nil {
		return err
	}
	size, _, _ := strings.Cut(line, ";")
	n, err := strconv.ParseUint(size, 16, 63)
	if err != nil {
		return errMalformedChunk
	}
	if n == 0 {
		return c.readTrailers()
	}
	c.left = int64(n)
	return nil
}

// readTrailers reads "name:value" lines, such as the checksum, until an empty
// line. It allows at most maxTrailers of them.
func (c *chunkedReader) readTrailers() error {
	for range maxTrailers {
		line, err := c.line()
		if err != nil {
			return err
		}
		if line == "" {
			return io.EOF
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return errMalformedChunk
		}
		c.trailers.Set(name, strings.TrimSpace(value))
	}
	return errMalformedChunk
}

// line reads one line ending in CRLF and returns it without the CRLF. Lines
// longer than maxChunkLine are rejected, so a client cannot use up memory.
func (c *chunkedReader) line() (string, error) {
	var line []byte
	for len(line) < maxChunkLine {
		b, err := c.r.ReadByte()
		if err != nil {
			return "", unexpectedEOF(err)
		}
		if b == '\n' {
			s, ok := strings.CutSuffix(string(line), "\r")
			if !ok {
				return "", errMalformedChunk
			}
			return s, nil
		}
		line = append(line, b)
	}
	return "", errMalformedChunk
}

// unexpectedEOF turns io.EOF into io.ErrUnexpectedEOF: a body that ends before
// the final chunk is cut off, not complete.
func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
