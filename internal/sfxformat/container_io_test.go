package sfxformat

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runCopyWithinRecover runs fn in a goroutine, converts a panic to an error
// and fails the test if it does not return within two seconds. It keeps a
// malicious-count regression from crashing or hanging the test binary.
func runCopyWithinRecover(t *testing.T, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v", r)
			}
		}()
		done <- fn()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("copy path did not return within 2s; invalid-count guard is missing")
		return nil
	}
}

// prefixThenBadCountReaderAt serves prefix bytes normally, then returns an
// out-of-range count (violating io.ReaderAt). It verifies that an invalid
// chunk is rejected before any of its bytes reach the writer.
type prefixThenBadCountReaderAt struct {
	data    []byte
	prefix  int
	n       int
	readErr error
}

func (r *prefixThenBadCountReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	if off >= int64(r.prefix) {
		return r.n, r.readErr
	}
	n := int64(len(p))
	if n > int64(r.prefix)-off {
		n = int64(r.prefix) - off
	}
	if n > int64(len(r.data))-off {
		n = int64(len(r.data)) - off
	}
	return copy(p[:n], r.data[off:off+n]), nil
}

// lateCopyBadCountReaderAt behaves like a valid template reader for parsePE and
// templateDigest (the first two reads at offset zero), then returns a bad count
// when copyRangeTo starts its third read at offset zero. withEOF makes the
// trigger return valid data together with io.EOF instead.
type lateCopyBadCountReaderAt struct {
	data      []byte
	n         int
	readErr   error
	withEOF   bool
	trigger   int
	zeroReads int
}

func (r *lateCopyBadCountReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off == 0 {
		r.zeroReads++
		if r.zeroReads >= r.trigger {
			if r.withEOF {
				if len(r.data) == 0 {
					return 0, io.EOF
				}
				return copy(p, r.data), io.EOF
			}
			return r.n, r.readErr
		}
	}
	if off < 0 || off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	return copy(p, r.data[off:]), nil
}

// badPayloadReader serves an optional prefix, then returns a caller-chosen
// invalid count and/or error from Read.
type badPayloadReader struct {
	prefix []byte
	n      int
	err    error
	served int
}

func (r *badPayloadReader) Read(p []byte) (int, error) {
	if r.served < len(r.prefix) {
		n := copy(p, r.prefix[r.served:])
		r.served += n
		return n, nil
	}
	return r.n, r.err
}

// positiveProgressReader is a legal io.Reader returning short positive reads.
type positiveProgressReader struct {
	data []byte
	max  int
	off  int
}

func (r *positiveProgressReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	if r.max > 0 && len(p) > r.max {
		p = p[:r.max]
	}
	n := copy(p, r.data[r.off:])
	r.off += n
	return n, nil
}

// eofWithDataReader is a legal io.Reader returning data together with io.EOF.
type eofWithDataReader struct {
	data []byte
}

func (r *eofWithDataReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, io.EOF
}

func TestCopyRangeToRejectsInvalidCounts(t *testing.T) {
	data := testRangeData(0x20000)
	for _, tc := range []struct {
		name    string
		size    int64
		count   uint64
		n       int
		readErr error
	}{
		{"negative count", int64(len(data)), uint64(len(data)), -1, nil},
		{"large negative count", int64(len(data)), uint64(len(data)), -100, nil},
		{"count far beyond buffer", int64(len(data)), uint64(len(data)), 1 << 20, nil},
		{"count beyond 64KiB buffer", int64(len(data)), uint64(len(data)), (64 << 10) + 1, nil},
		{"count beyond remaining range", 0x1000, 0x1000, 0x1001, nil},
		{"negative count with EOF", int64(len(data)), uint64(len(data)), -1, io.EOF},
		{"oversized count with EOF", 0x1000, 0x1000, 0x1001, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &badCountReaderAt{data: data, at: 0, to: 1 << 30, n: tc.n, readErr: tc.readErr}
			var buf bytes.Buffer
			err := runCopyWithinRecover(t, func() error {
				return copyRangeTo(&buf, r, tc.size, 0, tc.count)
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), "invalid count") {
				t.Fatalf("error = %q, want invalid-count diagnostic", err)
			}
			if buf.Len() != 0 {
				t.Fatalf("invalid first chunk wrote %d bytes, want 0", buf.Len())
			}
		})
	}
}

func TestCopyRangeToInvalidChunkDoesNotWritePrefix(t *testing.T) {
	data := testRangeData(0x1000)
	const prefix = 100
	for _, tc := range []struct {
		name    string
		n       int
		readErr error
	}{
		{"count far beyond buffer", 1 << 20, nil},
		{"count beyond remaining range", len(data) - prefix + 1, nil},
		{"negative count", -1, nil},
		{"negative count with EOF", -1, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &prefixThenBadCountReaderAt{data: data, prefix: prefix, n: tc.n, readErr: tc.readErr}
			var buf bytes.Buffer
			err := runCopyWithinRecover(t, func() error {
				return copyRangeTo(&buf, r, int64(len(data)), 0, uint64(len(data)))
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), "invalid count") {
				t.Fatalf("error = %q, want invalid-count diagnostic", err)
			}
			if buf.Len() != prefix {
				t.Fatalf("bytes written = %d, want only the valid prefix %d", buf.Len(), prefix)
			}
			if !bytes.Equal(buf.Bytes(), data[:prefix]) {
				t.Fatal("written prefix bytes differ from source")
			}
		})
	}
	t.Run("zero-nil after prefix keeps prefix and reports no progress", func(t *testing.T) {
		r := &prefixThenBadCountReaderAt{data: data, prefix: prefix, n: 0}
		var buf bytes.Buffer
		err := runCopyWithinRecover(t, func() error {
			return copyRangeTo(&buf, r, int64(len(data)), 0, uint64(len(data)))
		})
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
		if !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("error = %q, want no-progress diagnostic", err)
		}
		if buf.Len() != prefix || !bytes.Equal(buf.Bytes(), data[:prefix]) {
			t.Fatalf("prefix not preserved: len=%d", buf.Len())
		}
	})
}

func TestCopyRangeToPreservesLegalSemantics(t *testing.T) {
	data := testRangeData(0x1234)
	t.Run("bytes.Reader full range", func(t *testing.T) {
		var buf bytes.Buffer
		if err := copyRangeTo(&buf, bytes.NewReader(data), int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("copyRangeTo: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), data) {
			t.Fatal("full copy mismatch")
		}
	})
	t.Run("bytes.Reader partial range", func(t *testing.T) {
		var buf bytes.Buffer
		off, n := 13, len(data)-20
		if err := copyRangeTo(&buf, bytes.NewReader(data), int64(len(data)), uint64(off), uint64(n)); err != nil {
			t.Fatalf("copyRangeTo: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), data[off:off+n]) {
			t.Fatal("partial copy mismatch")
		}
	})
	t.Run("positive-progress short reads", func(t *testing.T) {
		var buf bytes.Buffer
		r := &positiveProgressReaderAt{data: data, max: 7}
		if err := copyRangeTo(&buf, r, int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("copyRangeTo: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), data) {
			t.Fatal("short-read copy mismatch")
		}
	})
	t.Run("positive count with EOF", func(t *testing.T) {
		var buf bytes.Buffer
		r := &eofWithDataReaderAt{data: data}
		if err := copyRangeTo(&buf, r, int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("copyRangeTo: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), data) {
			t.Fatal("EOF-with-data copy mismatch")
		}
	})
	t.Run("os.File", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "copy.bin")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer f.Close()
		var buf bytes.Buffer
		if err := copyRangeTo(&buf, f, int64(len(data)), 0, uint64(len(data))); err != nil {
			t.Fatalf("copyRangeTo: %v", err)
		}
		if !bytes.Equal(buf.Bytes(), data) {
			t.Fatal("os.File copy mismatch")
		}
	})
	t.Run("empty range does not read", func(t *testing.T) {
		var buf bytes.Buffer
		if err := copyRangeTo(&buf, readErrorReaderAt{}, 16, 4, 0); err != nil {
			t.Fatalf("empty range error = %v, want nil", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("empty range wrote %d bytes", buf.Len())
		}
	})
	t.Run("range exceeds file", func(t *testing.T) {
		var buf bytes.Buffer
		if err := copyRangeTo(&buf, bytes.NewReader(data), int64(len(data)), 0, uint64(len(data))+1); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
	t.Run("zero-nil is no progress", func(t *testing.T) {
		var buf bytes.Buffer
		r := &badCountReaderAt{data: data, at: 0, to: 1 << 30, n: 0}
		err := runCopyWithinRecover(t, func() error {
			return copyRangeTo(&buf, r, int64(len(data)), 0, uint64(len(data)))
		})
		if !errors.Is(err, ErrIO) || !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("error = %v, want ErrIO no progress", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("no-progress read wrote %d bytes", buf.Len())
		}
	})
	t.Run("read error", func(t *testing.T) {
		var buf bytes.Buffer
		err := runCopyWithinRecover(t, func() error {
			return copyRangeTo(&buf, readErrorReaderAt{}, int64(len(data)), 0, uint64(len(data)))
		})
		if !errors.Is(err, ErrIO) || !strings.Contains(err.Error(), "read failed") {
			t.Fatalf("error = %v, want ErrIO read failed", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("read error wrote %d bytes", buf.Len())
		}
	})
	t.Run("early EOF keeps real partial prefix", func(t *testing.T) {
		var buf bytes.Buffer
		if err := copyRangeTo(&buf, bytes.NewReader(data[:64]), 128, 0, 128); !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		} else if !strings.Contains(err.Error(), "short copy") {
			t.Fatalf("error = %q, want short copy", err)
		}
		if buf.Len() != 64 || !bytes.Equal(buf.Bytes(), data[:64]) {
			t.Fatalf("partial output = %d bytes, want the 64 real bytes", buf.Len())
		}
	})
}

func TestWriteContainerLateBadCountTemplateReader(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	payload := testPayload(64)
	for _, tc := range []struct {
		name    string
		n       int
		readErr error
	}{
		{"count far beyond buffer", 1 << 20, nil},
		{"count beyond remaining copy range", len(pe.data) + 1, nil},
		{"negative count", -1, nil},
		{"negative count with EOF", -1, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &lateCopyBadCountReaderAt{data: pe.data, n: tc.n, readErr: tc.readErr, trigger: 3}
			var buf bytes.Buffer
			err := runCopyWithinRecover(t, func() error {
				_, err := WriteContainer(&buf, r, int64(len(pe.data)), bytes.NewReader(payload), meta)
				return err
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), "invalid count") {
				t.Fatalf("error = %q, want invalid-count diagnostic", err)
			}
			if buf.Len() != 0 {
				t.Fatalf("invalid first copy chunk wrote %d bytes, want 0", buf.Len())
			}
		})
	}
	t.Run("zero-nil at copy start is no progress", func(t *testing.T) {
		r := &lateCopyBadCountReaderAt{data: pe.data, n: 0, trigger: 3}
		var buf bytes.Buffer
		err := runCopyWithinRecover(t, func() error {
			_, err := WriteContainer(&buf, r, int64(len(pe.data)), bytes.NewReader(payload), meta)
			return err
		})
		if !errors.Is(err, ErrIO) || !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("error = %v, want ErrIO no progress", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("no-progress copy wrote %d bytes", buf.Len())
		}
	})
	t.Run("legal positive count with EOF at copy start still writes", func(t *testing.T) {
		r := &lateCopyBadCountReaderAt{data: pe.data, withEOF: true, trigger: 3}
		var buf bytes.Buffer
		res, err := WriteContainer(&buf, r, int64(len(pe.data)), bytes.NewReader(payload), meta)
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

func TestWriteContainerInvalidPayloadCounts(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	prefixLen := len(pe.data) + len(sevenZipSignature)
	for _, tc := range []struct {
		name string
		n    int
		err  error
		want string
	}{
		{"count far beyond buffer", 1 << 20, nil, "invalid count"},
		{"count beyond 64KiB buffer", (64 << 10) + 1, nil, "invalid count"},
		{"negative count", -1, nil, "invalid count"},
		{"negative count with EOF", -1, io.EOF, "invalid count"},
		{"oversized count with EOF", 1 << 20, io.EOF, "invalid count"},
		{"zero-nil is no progress", 0, nil, "no progress"},
		{"read error", 0, errors.New("payload read failed"), "payload read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &badPayloadReader{prefix: sevenZipSignature, n: tc.n, err: tc.err}
			var buf bytes.Buffer
			err := runCopyWithinRecover(t, func() error {
				_, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), r, meta)
				return err
			})
			if !errors.Is(err, ErrIO) {
				t.Fatalf("error = %v, want ErrIO", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want %q", err, tc.want)
			}
			if buf.Len() != prefixLen {
				t.Fatalf("bytes written = %d, want template+signature prefix %d (no invalid chunk)", buf.Len(), prefixLen)
			}
		})
	}
	t.Run("over-count on signature read writes nothing", func(t *testing.T) {
		r := &badPayloadReader{n: 100}
		var buf bytes.Buffer
		err := runCopyWithinRecover(t, func() error {
			_, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), r, meta)
			return err
		})
		if !errors.Is(err, ErrIO) || !strings.Contains(err.Error(), "invalid count") {
			t.Fatalf("error = %v, want ErrIO invalid count", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("invalid signature count wrote %d bytes, want 0", buf.Len())
		}
	})
	t.Run("negative count on signature read writes nothing", func(t *testing.T) {
		r := &badPayloadReader{n: -1}
		var buf bytes.Buffer
		err := runCopyWithinRecover(t, func() error {
			_, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), r, meta)
			return err
		})
		if !errors.Is(err, ErrIO) || !strings.Contains(err.Error(), "invalid count") {
			t.Fatalf("error = %v, want ErrIO invalid count", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("negative signature count wrote %d bytes, want 0", buf.Len())
		}
	})
	t.Run("legal short-read payload still writes", func(t *testing.T) {
		payload := testPayload(200)
		r := &positiveProgressReader{data: payload, max: 3}
		var buf bytes.Buffer
		res, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), r, meta)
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
	t.Run("legal positive count with EOF payload still writes", func(t *testing.T) {
		payload := testPayload(200)
		r := &eofWithDataReader{data: payload}
		var buf bytes.Buffer
		res, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), r, meta)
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
