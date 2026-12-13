package media

import (
	"context"
	"io"
	"sync"
)

var streamBuffers = sync.Pool{New: func() any { return new([256 * 1024]byte) }}

// CopyStream copies media or backup data with a reusable bounded buffer.
func CopyStream(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := streamBuffers.Get().(*[256 * 1024]byte)
	defer streamBuffers.Put(buf)
	return io.CopyBuffer(streamWriter{dst}, streamReader{ctx, src}, buf[:])
}

// Hide optional ReaderFrom and WriterTo methods so the copy always checks
// cancellation and uses the checked-out buffer.
type streamWriter struct{ io.Writer }

type streamReader struct {
	ctx context.Context
	io.Reader
}

func (r streamReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
