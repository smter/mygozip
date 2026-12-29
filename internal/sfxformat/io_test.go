package sfxformat

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stallRangeReaderAt is deliberately non-compliant with io.ReaderAt: for
// offsets in [stallFrom, stallTo) it first returns a short count with a nil
// error and then (0, nil). The ticket-157 counterexample used the same shape
// inside the payload range. It must never be treated as a compliant reader.
// Reads outside the chunk and stall windows are full reads so that the PE
// header/footer/manifest reads through readAtExact still succeed.
type stallRangeReaderAt struct {
	data      []byte
	chunkFrom int64
	chunkTo   int64
	chunk     int
	stallFrom int64
	stallTo   int64
	short     int
	stalled   bool
}

func (r *stallRangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	if off >= r.stallFrom && off < r.stallTo {
		if r.stalled {
			return 0, nil
		}
		r.stalled = true
		n := r.short
		if n > len(p) {
			n = len(p)
		}
		if n > int(r.stallTo-off) {
			n = int(r.stallTo - off)
		}
		return copy(p[:n], r.data[off:off+int64(n)]), nil
	}
	if off >= r.chunkFrom && off < r.chunkTo && len(p) > r.chunk {
		p = p[:r.chunk]
	}
	return copy(p, r.data[off:]), nil
}

// positiveProgressReaderAt returns short counts with a nil error, always making
// positive progress. hashRangeInto (via io.SectionReader) has always tolerated
// this; the no-progress guard must only reject a zero-progress read.
type positiveProgressReaderAt struct {
	data []byte
	max  int
}

func (r *positiveProgressReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	if r.max > 0 && len(p) > r.max {
		p = p[:r.max]
	}
	return copy(p, r.data[off:]), nil
}

// readErrorReaderAt fails every read with a non-EOF error.
type readErrorReaderAt struct{}

func (readErrorReaderAt) ReadAt([]byte, int64) (int, error) {
	return 0, errors.New("read failed")
}

// runHashRangeWithin runs fn in a goroutine and fails the test if it does not
// return within two seconds, so a missing no-progress guard is a fast test
// failure instead of a hung test binary.
func runHashRangeWithin(t *testing.T, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("hash path did not return within 2s; no-progress guard is missing")
		return nil
	}
}

func testRangeData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*29 + 5)
	}
	return b
}

func TestHashRangeIntoNoProgressReturnsErrIO(t *testing.T) {
	data := testRangeData(0x1000)
	for _, tc := range []struct {
		name  string
		short int
	}{
		{"zero immediately", 0},
		{"short then zero", 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &stallRangeReaderAt{
				data:      data,
				chunkFrom: 0,
				chunkTo:   0x400,
				chunk:     64,
				stallFrom: 0x400,
				stallTo:   0x600,
				short:     tc.short,
			}
			h := sha256.New()
			err := runHashRangeWithin(t, func() error {
				return hashRangeInto(h, r, int64(len(data)), 0, uint64(len(data)))
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), "no progress") {
				t.Fatalf("error = %q, want no-progress diagnostic", err)
			}
		})
	}
}

func TestHashRangeIntoCompliantReaders(t *testing.T) {
	data := testRangeData(0x1234)
	full := sha256.Sum256(data)
	t.Run("bytes.Reader full range", func(t *testing.T) {
		h := sha256.New()
		if err := hashRangeInto(h, bytes.NewReader(data), int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("hashRangeInto: %v", err)
		}
		if got := h.Sum(nil); !bytes.Equal(got, full[:]) {
			t.Fatal("full-range hash mismatch")
		}
	})
	t.Run("bytes.Reader partial range", func(t *testing.T) {
		off, end := 13, len(data)-7
		h := sha256.New()
		if err := hashRangeInto(h, bytes.NewReader(data), int64(len(data)), uint64(off), uint64(end)); err != nil {
			t.Fatalf("hashRangeInto: %v", err)
		}
		want := sha256.Sum256(data[off:end])
		if got := h.Sum(nil); !bytes.Equal(got, want[:]) {
			t.Fatal("partial-range hash mismatch")
		}
	})
	t.Run("positive-progress short reader", func(t *testing.T) {
		h := sha256.New()
		r := &positiveProgressReaderAt{data: data, max: 7}
		if err := hashRangeInto(h, r, int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("hashRangeInto: %v", err)
		}
		if got := h.Sum(nil); !bytes.Equal(got, full[:]) {
			t.Fatal("positive-progress hash mismatch")
		}
	})
	t.Run("os.File", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "range.bin")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer f.Close()
		h := sha256.New()
		if err := hashRangeInto(h, f, int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("hashRangeInto: %v", err)
		}
		if got := h.Sum(nil); !bytes.Equal(got, full[:]) {
			t.Fatal("os.File hash mismatch")
		}
	})
	t.Run("empty range does not read", func(t *testing.T) {
		h := sha256.New()
		if err := hashRangeInto(h, readErrorReaderAt{}, 16, 4, 4); err != nil {
			t.Fatalf("empty range error = %v, want nil", err)
		}
		if got, want := h.Sum(nil), sha256.New().Sum(nil); !bytes.Equal(got, want) {
			t.Fatal("empty range changed hash state")
		}
	})
	t.Run("reversed range", func(t *testing.T) {
		if err := hashRangeInto(sha256.New(), bytes.NewReader(data), int64(len(data)), 8, 4); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
	t.Run("range exceeds file", func(t *testing.T) {
		if err := hashRangeInto(sha256.New(), bytes.NewReader(data), int64(len(data)), 0, uint64(len(data))+1); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
	t.Run("read error", func(t *testing.T) {
		err := runHashRangeWithin(t, func() error {
			return hashRangeInto(sha256.New(), readErrorReaderAt{}, 16, 0, 16)
		})
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
	})
	t.Run("zero bytes then EOF is a short hash read", func(t *testing.T) {
		err := runHashRangeWithin(t, func() error {
			return hashRangeInto(sha256.New(), bytes.NewReader(nil), 16, 0, 16)
		})
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
	})
	t.Run("early EOF is a short hash read", func(t *testing.T) {
		err := runHashRangeWithin(t, func() error {
			return hashRangeInto(sha256.New(), bytes.NewReader(data[:64]), 128, 0, 128)
		})
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
	})
}

func TestOpenContainerNoProgressReaderAtReturnsErrIO(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	payload := testPayload(64)
	base, res := writeTestContainer(t, pe, payload, baseTestMetadata(ArchAMD64))
	for _, tc := range []struct {
		name      string
		chunkFrom int64
		chunkTo   int64
		chunk     int
		stallFrom int64
		stallTo   int64
		short     int
	}{
		// The template digest hashes [0, checksum), [checksum+4, securityDir) and
		// [securityDir+8, imageEnd). Target the middle range: 0x9c..0x118.
		{"template digest stall", 0x9c, 0xac, 8, 0xac, 0x118, 10},
		{"template digest zero immediately", 0x9c, 0xac, 8, 0xac, 0x118, 0},
		{"payload digest stall", int64(res.PayloadOffset), int64(res.PayloadOffset) + 10, 10, int64(res.PayloadOffset) + 10, int64(res.ManifestOffset), 10},
		{"payload digest zero immediately", int64(res.PayloadOffset), int64(res.PayloadOffset) + 10, 10, int64(res.PayloadOffset) + 10, int64(res.ManifestOffset), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &stallRangeReaderAt{
				data:      base,
				chunkFrom: tc.chunkFrom,
				chunkTo:   tc.chunkTo,
				chunk:     tc.chunk,
				stallFrom: tc.stallFrom,
				stallTo:   tc.stallTo,
				short:     tc.short,
			}
			err := runHashRangeWithin(t, func() error {
				_, err := OpenContainer(r, int64(len(base)))
				return err
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), "no progress") {
				t.Fatalf("error = %q, want no-progress diagnostic", err)
			}
		})
	}
}

func TestWriteContainerNoProgressReaderAtReturnsErrIO(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	payload := testPayload(64)
	for _, tc := range []struct {
		name  string
		short int
	}{
		{"short then zero", 10},
		{"zero immediately", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &stallRangeReaderAt{
				data:      pe.data,
				chunkFrom: 0x9c,
				chunkTo:   0xac,
				chunk:     8,
				stallFrom: 0xac,
				stallTo:   0x118,
				short:     tc.short,
			}
			var buf bytes.Buffer
			err := runHashRangeWithin(t, func() error {
				_, err := WriteContainer(&buf, r, int64(len(pe.data)), bytes.NewReader(payload), meta)
				return err
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), "no progress") {
				t.Fatalf("error = %q, want no-progress diagnostic", err)
			}
			if buf.Len() != 0 {
				t.Fatalf("template digest failure wrote %d bytes, want 0", buf.Len())
			}
		})
	}
	t.Run("ordinary os.File template still writes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "template.exe")
		if err := os.WriteFile(path, pe.data, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer f.Close()
		var buf bytes.Buffer
		res, err := WriteContainer(&buf, f, int64(len(pe.data)), bytes.NewReader(payload), meta)
		if err != nil {
			t.Fatalf("WriteContainer: %v", err)
		}
		if res.Size != uint64(buf.Len()) {
			t.Fatalf("result size = %d, buffer = %d", res.Size, buf.Len())
		}
		c := openTestContainer(t, buf.Bytes())
		got, err := io.ReadAll(c.PayloadReader())
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch: %v", err)
		}
	})
}

func TestOpenContainerCompliantFileReaderStillWorks(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	payload := testPayload(64)
	base, _ := writeTestContainer(t, pe, payload, baseTestMetadata(ArchAMD64))
	path := filepath.Join(t.TempDir(), "container.sfx")
	if err := os.WriteFile(path, base, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()
	c, err := OpenContainer(f, int64(len(base)))
	if err != nil {
		t.Fatalf("OpenContainer: %v", err)
	}
	got, err := io.ReadAll(c.PayloadReader())
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: %v", err)
	}
}
