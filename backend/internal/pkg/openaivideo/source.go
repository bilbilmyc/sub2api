package openaivideo

import (
	"bytes"
	"context"
	"io"

	"github.com/Wei-Shaw/sub2api/internal/pkg/videorelay"
)

// Source is immutable for the lifetime of a request. Each upload/retry gets a
// separate cursor. The request owns the backing file (or the staged MP4 lease).
type Source struct {
	reader io.ReaderAt
	relay  *videorelay.Object
	Size   int64
}

func (s Source) IsRelayed() bool { return s.relay != nil }

func memorySource(data []byte) Source {
	return Source{reader: bytes.NewReader(data), Size: int64(len(data))}
}

func (s Source) Open() io.Reader {
	if s.reader == nil {
		return bytes.NewReader(nil)
	}
	return io.NewSectionReader(s.reader, 0, s.Size)
}

func WithSource(ctx context.Context, id, filename string, source Source) context.Context {
	return context.WithValue(ctx, fileKey{}, stagedFile{id: id, filename: sanitizeFilename(filename), source: source})
}

func RequestSource(ctx context.Context) Source {
	return fileFromContext(ctx).source
}
