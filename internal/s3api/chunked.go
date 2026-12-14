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

func newChunkedReader(r *bufio.Reader) *chunkedReader {
	return &chunkedReader{r: r, trailers: http.Header{}}
}

// Trailers is complete once Read has returned io.EOF.
func (c *chunkedReader) Trailers() http.Header { return c.trailers }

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

func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
