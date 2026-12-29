package openaivideo

import (
	"bytes"
	"context"
	"io"
)

// Source is immutable for the lifetime of a request. Each upload/retry gets a
// separate cursor. The request owns the backing file (or the staged MP4 lease).
type Source struct {
	reader io.ReaderAt
	Size   int64
}

func memorySource(data []byte) Source {
	return Source{reader: bytes.NewReader(data), Size: int64(len(data))}
}

func (s Source) Open() io.Reader {
	return io.NewSectionReader(s.reader, 0, s.Size)
}

func WithSource(ctx context.Context, id, filename string, source Source) context.Context {
	return context.WithValue(ctx, fileKey{}, stagedFile{id: id, filename: sanitizeFilename(filename), source: source})
}

func RequestSource(ctx context.Context) Source {
	return fileFromContext(ctx).source
}
