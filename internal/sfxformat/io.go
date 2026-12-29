package sfxformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
)

func addWithinFile(off, n uint64, size int64) (uint64, bool) {
	if size <= 0 || off > uint64(size) {
		return 0, false
	}
	end, ok := addU64(off, n)
	if !ok || end > uint64(size) {
		return 0, false
	}
	return end, true
}

func readAtExact(r io.ReaderAt, size int64, off uint64, dst []byte) error {
	if r == nil {
		return fmt.Errorf("%w: nil reader", ErrIO)
	}
	if _, ok := addWithinFile(off, uint64(len(dst)), size); !ok {
		return fmt.Errorf("%w: read exceeds file", ErrBounds)
	}
	n, err := r.ReadAt(dst, int64(off))
	if n != len(dst) {
		return fmt.Errorf("%w: short read", ErrIO)
	}
	if err != nil && err != io.EOF {
		return fmt.Errorf("%w: read failed", ErrIO)
	}
	return nil
}

func writeAll(w io.Writer, p []byte) error {
	if w == nil {
		return fmt.Errorf("%w: nil writer", ErrIO)
	}
	for len(p) > 0 {
		n, err := w.Write(p)
		if n < 0 || n > len(p) || n == 0 {
			return fmt.Errorf("%w: short write", ErrIO)
		}
		p = p[n:]
		if err != nil {
			return fmt.Errorf("%w: write failed", ErrIO)
		}
	}
	return nil
}

func hashRangeInto(h hash.Hash, r io.ReaderAt, size int64, off, end uint64) error {
	if end < off {
		return fmt.Errorf("%w: reversed hash range", ErrBounds)
	}
	if _, ok := addWithinFile(off, end-off, size); !ok {
		return fmt.Errorf("%w: hash range exceeds file", ErrBounds)
	}
	if end == off {
		return nil
	}
	sr := io.NewSectionReader(r, int64(off), int64(end-off))
	buf := make([]byte, 64<<10)
	var got uint64
	for {
		remaining := (end - off) - got
		n, err := sr.Read(buf)
		if n < 0 || n > len(buf) || uint64(n) > remaining {
			return fmt.Errorf("%w: hash read returned invalid count", ErrIO)
		}
		if n > 0 {
			_, _ = h.Write(buf[:n])
			got += uint64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: hash read failed", ErrIO)
		}
		if n == 0 {
			return fmt.Errorf("%w: hash made no progress", ErrIO)
		}
	}
	if got != end-off {
		return fmt.Errorf("%w: short hash read", ErrIO)
	}
	return nil
}

func hashRange(r io.ReaderAt, size int64, off, n uint64) ([32]byte, error) {
	var out [32]byte
	if r == nil {
		return out, fmt.Errorf("%w: nil reader", ErrIO)
	}
	end, ok := addWithinFile(off, n, size)
	if !ok {
		return out, fmt.Errorf("%w: hash range exceeds file", ErrBounds)
	}
	h := sha256.New()
	if err := hashRangeInto(h, r, size, off, end); err != nil {
		return out, err
	}
	copy(out[:], h.Sum(nil))
	return out, nil
}

func zeroRange(r io.ReaderAt, size int64, off, end uint64) error {
	if end < off {
		return fmt.Errorf("%w: reversed zero range", ErrBounds)
	}
	cur := off
	var buf [16]byte
	for cur < end {
		n := end - cur
		if n > uint64(len(buf)) {
			n = uint64(len(buf))
		}
		if err := readAtExact(r, size, cur, buf[:n]); err != nil {
			return err
		}
		if !bytes.Equal(buf[:n], make([]byte, n)) {
			return fmt.Errorf("%w: non-zero alignment padding", ErrLayout)
		}
		cur += n
	}
	return nil
}

func hexDigest(d [32]byte) string {
	return hex.EncodeToString(d[:])
}

func digestMatchesText(d [32]byte, text string) bool {
	return text == hexDigest(d)
}

func templateDigest(r io.ReaderAt, size int64, prefixLen uint64, p peInfo) ([32]byte, error) {
	var out [32]byte
	if prefixLen > uint64(size) || prefixLen > maxFileBytes {
		return out, fmt.Errorf("%w: template prefix out of bounds", ErrBounds)
	}
	if p.checksumOffset > p.securityDirOffset || p.securityDirOffset+8 > prefixLen || p.checksumOffset+4 > p.securityDirOffset {
		return out, fmt.Errorf("%w: PE signing fields are outside the template prefix", ErrMalformed)
	}
	h := sha256.New()
	if err := hashRangeInto(h, r, size, 0, p.checksumOffset); err != nil {
		return out, err
	}
	_, _ = h.Write([]byte{0, 0, 0, 0})
	if err := hashRangeInto(h, r, size, p.checksumOffset+4, p.securityDirOffset); err != nil {
		return out, err
	}
	_, _ = h.Write([]byte{0, 0, 0, 0, 0, 0, 0, 0})
	if err := hashRangeInto(h, r, size, p.securityDirOffset+8, prefixLen); err != nil {
		return out, err
	}
	copy(out[:], h.Sum(nil))
	return out, nil
}
