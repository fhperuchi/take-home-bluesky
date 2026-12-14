package s3api

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

func TestChunkedReader(t *testing.T) {
	cases := []struct {
		name, in, want, trailer string
		fails                   bool
	}{
		{name: "signed chunks", in: "5;chunk-signature=abc\r\nhello\r\n6;chunk-signature=def\r\n world\r\n0;chunk-signature=ghi\r\n\r\n", want: "hello world"},
		{name: "unsigned with trailer", in: "5\r\nhello\r\n0\r\nx-amz-checksum-crc32:NhCmhg==\r\n\r\n", want: "hello", trailer: "NhCmhg=="},
		{name: "upper-case size", in: "A\r\n0123456789\r\n0\r\n\r\n", want: "0123456789"},
		{name: "empty body", in: "0\r\n\r\n", want: ""},
		{name: "bad size", in: "zz\r\nhello\r\n0\r\n\r\n", fails: true},
		{name: "negative size", in: "-5\r\nhello\r\n0\r\n\r\n", fails: true},
		{name: "chunk without CRLF", in: "5\r\nhelloXX0\r\n\r\n", fails: true},
		{name: "cut inside a chunk", in: "5\r\nhel", fails: true},
		{name: "no final chunk", in: "5\r\nhello\r\n", fails: true},
		{name: "cut before the trailer ends", in: "0\r\nx-amz-checksum-crc32:Nh", fails: true},
		{name: "endless header", in: "5;" + strings.Repeat("a", 5000) + "\r\nhello\r\n0\r\n\r\n", fails: true},
		{name: "endless trailers", in: "0\r\n" + strings.Repeat("a:b\r\n", 100) + "\r\n", fails: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newChunkedReader(bufio.NewReader(strings.NewReader(c.in)))
			got, err := io.ReadAll(r)
			if c.fails {
				if err == nil {
					t.Fatalf("accepted bad input, got %q", got)
				}
				return
			}
			if err != nil || string(got) != c.want {
				t.Fatalf("got %q, %v; want %q", got, err, c.want)
			}
			if v := r.Trailers().Get("x-amz-checksum-crc32"); v != c.trailer {
				t.Errorf("trailer %q, want %q", v, c.trailer)
			}
		})
	}
}
