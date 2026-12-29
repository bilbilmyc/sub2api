package openaivideo

import (
	"encoding/binary"
	"errors"
	"io"
)

type mp4Box struct {
	typ  string
	body Source
}

// Walk headers only. Skip media payloads, including mdat before moov. Bound
// metadata work even for a file composed entirely of minimum-size boxes.
func (s Source) boxes(count *int, visit func(mp4Box) error) error {
	var header [16]byte
	for off := int64(0); off < s.Size; {
		*count++
		if *count > 16384 {
			return errors.New("too many MP4 boxes")
		}
		if _, err := s.reader.ReadAt(header[:8], off); err != nil {
			return errors.New("truncated box header")
		}
		size := int64(binary.BigEndian.Uint32(header[:4]))
		for _, b := range header[4:8] {
			if b < 0x20 || b > 0x7e {
				return errors.New("invalid box type")
			}
		}
		prefix := int64(8)
		switch size {
		case 0:
			size = s.Size - off
		case 1:
			if _, err := s.reader.ReadAt(header[8:], off+8); err != nil {
				return errors.New("truncated box header")
			}
			size = int64(binary.BigEndian.Uint64(header[8:]))
			prefix = 16
		}
		if size < prefix || size > s.Size-off {
			return errors.New("invalid or truncated box size")
		}
		body := Source{reader: io.NewSectionReader(s.reader, off+prefix, size-prefix), Size: size - prefix}
		if err := visit(mp4Box{typ: string(header[4:8]), body: body}); err != nil {
			return err
		}
		off += size
	}
	return nil
}

func (s Source) validateMP4() error {
	var moov Source
	var count, top, moovCount, mdatCount int
	err := s.boxes(&count, func(b mp4Box) error {
		top++
		if top > 4096 {
			return errors.New("too many top-level MP4 boxes")
		}
		if top == 1 && b.typ != "ftyp" {
			return errors.New("missing ftyp box")
		}
		switch b.typ {
		case "ftyp":
			if top != 1 {
				return errors.New("duplicate ftyp box")
			}
			if b.body.Size < 8 || b.body.Size > 4096 || b.body.Size%4 != 0 {
				return errors.New("invalid ftyp box")
			}
			ftyp := make([]byte, b.body.Size)
			if _, err := b.body.reader.ReadAt(ftyp, 0); err != nil {
				return errors.New("truncated ftyp")
			}
			for i := 0; i < len(ftyp); i += 4 {
				if i != 4 && mp4Brands[string(ftyp[i:i+4])] {
					return nil
				}
			}
			return errors.New("unsupported brand")
		case "moov":
			moovCount++
			moov = b.body
		case "mdat":
			mdatCount++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if moovCount != 1 {
		return errors.New("expected exactly one moov box")
	}
	if mdatCount == 0 {
		return errors.New("missing mdat box")
	}
	hasVideo := false
	var inspect func(Source, []string) error
	inspect = func(parent Source, path []string) error {
		return parent.boxes(&count, func(b mp4Box) error {
			if b.typ != path[0] {
				return nil
			}
			if len(path) > 1 {
				return inspect(b.body, path[1:])
			}
			var handler [4]byte
			if _, err := b.body.reader.ReadAt(handler[:], 8); err == nil && string(handler[:]) == "vide" {
				hasVideo = true
			}
			return nil
		})
	}
	if err := inspect(moov, []string{"trak", "mdia", "hdlr"}); err != nil {
		return err
	}
	if !hasVideo {
		return errors.New("missing video track")
	}
	return nil
}
