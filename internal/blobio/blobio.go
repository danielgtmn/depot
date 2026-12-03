// Package blobio has small reader helpers shared by the backends.
package blobio

import (
	"context"
	"fmt"
	"io"

	"github.com/ownlabs-dev/depot"
)

// Exact returns a reader that delivers the bytes of r and then io.EOF, but
// fails with depot.ErrSize if r ends before size bytes or has more than
// size bytes. With size == depot.UnknownSize it returns r unchanged.
//
// Excess bytes are only noticed by a Read after the first size bytes, so
// the consumer must read until io.EOF (io.Copy and io.ReadAll do).
func Exact(r io.Reader, size int64) io.Reader {
	if size == depot.UnknownSize {
		return r
	}
	return &exact{r: r, left: size, size: size}
}

type exact struct {
	r    io.Reader
	left int64
	size int64
	err  error
}

func (e *exact) Read(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	if e.left == 0 {
		var probe [1]byte
		for {
			n, err := e.r.Read(probe[:])
			if n > 0 {
				e.err = fmt.Errorf("%w: more than %d bytes", depot.ErrSize, e.size)
				return 0, e.err
			}
			if err == io.EOF {
				e.err = io.EOF
				return 0, io.EOF
			}
			if err != nil {
				e.err = err
				return 0, err
			}
		}
	}
	if int64(len(p)) > e.left {
		p = p[:e.left]
	}
	n, err := e.r.Read(p)
	e.left -= int64(n)
	if err == io.EOF {
		if e.left > 0 {
			e.err = fmt.Errorf("%w: got %d of %d bytes", depot.ErrSize, e.size-e.left, e.size)
			return n, e.err
		}
		err = nil // the probe on the next call confirms the end
	}
	if err != nil {
		e.err = err
	}
	return n, err
}

// WithContext returns a reader whose Read fails with ctx.Err() once ctx is
// done. It does not interrupt a Read that is already blocked.
func WithContext(ctx context.Context, r io.Reader) io.Reader {
	if ctx.Done() == nil {
		return r
	}
	return &ctxReader{ctx: ctx, r: r}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// ReadCloser combines a reader with a close function.
type ReadCloser struct {
	io.Reader
	CloseFunc func() error
}

// Close calls CloseFunc once.
func (rc *ReadCloser) Close() error {
	f := rc.CloseFunc
	rc.CloseFunc = nil
	if f == nil {
		return nil
	}
	return f()
}

// Empty returns a reader with no bytes.
func Empty() io.ReadCloser { return io.NopCloser(eofReader{}) }

type eofReader struct{}

func (eofReader) Read([]byte) (int, error) { return 0, io.EOF }

// Range checks GetRange arguments against a blob of the given size and
// returns the offset and length to read, cut to the blob.
func Range(size, offset, length int64) (int64, int64, error) {
	if offset < 0 {
		return 0, 0, fmt.Errorf("depot: negative offset %d", offset)
	}
	if offset >= size {
		return size, 0, nil
	}
	if length < 0 || length > size-offset {
		length = size - offset
	}
	return offset, length, nil
}
