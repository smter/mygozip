package sfxformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"testing"
)

func baseTestFooter() Footer {
	return Footer{
		Version:        FooterVersion,
		Flags:          0,
		PayloadOffset:  0x1000,
		PayloadSize:    0x200,
		ManifestOffset: 0x1200,
		ManifestSize:   128,
		PayloadSHA256:  sha256.Sum256([]byte("payload")),
		ManifestSHA256: sha256.Sum256([]byte("manifest")),
	}
}

func TestFooterRoundTripAndEncoding(t *testing.T) {
	f := baseTestFooter()
	enc, err := EncodeFooter(f)
	if err != nil {
		t.Fatalf("EncodeFooter: %v", err)
	}
	if len(enc) != FooterSize || FooterSize != 112 {
		t.Fatalf("footer length = %d, want 112", len(enc))
	}
	if string(enc[0:8]) != FooterMagic {
		t.Fatalf("magic = %q", enc[0:8])
	}
	if got := binary.LittleEndian.Uint32(enc[8:12]); got != 1 {
		t.Fatalf("version at offset 8 = %d, want 1", got)
	}
	if got := binary.LittleEndian.Uint32(enc[12:16]); got != 0 {
		t.Fatalf("flags at offset 12 = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint64(enc[16:24]); got != f.PayloadOffset {
		t.Fatalf("payload offset = %#x", got)
	}
	if got := binary.LittleEndian.Uint64(enc[24:32]); got != f.PayloadSize {
		t.Fatalf("payload size = %#x", got)
	}
	if got := binary.LittleEndian.Uint64(enc[32:40]); got != f.ManifestOffset {
		t.Fatalf("manifest offset = %#x", got)
	}
	if got := binary.LittleEndian.Uint64(enc[40:48]); got != f.ManifestSize {
		t.Fatalf("manifest size = %#x", got)
	}
	if !bytes.Equal(enc[48:80], f.PayloadSHA256[:]) || !bytes.Equal(enc[80:112], f.ManifestSHA256[:]) {
		t.Fatal("footer digest bytes do not match fields")
	}
	dec, err := ParseFooter(enc[:])
	if err != nil {
		t.Fatalf("ParseFooter: %v", err)
	}
	if dec != f {
		t.Fatalf("round trip footer = %+v, want %+v", dec, f)
	}
	if _, err := ParseFooter(enc[:len(enc)-1]); !errors.Is(err, ErrBounds) {
		t.Fatalf("short footer error = %v, want ErrBounds", err)
	}

	max := f
	max.ManifestSize = MaxManifestBytes
	if _, err := EncodeFooter(max); err != nil {
		t.Fatalf("64 KiB manifest size must be accepted: %v", err)
	}
}

func TestFooterRejectsInvalidFields(t *testing.T) {
	baseEnc, err := EncodeFooter(baseTestFooter())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		f    Footer
		want error
	}{
		{"version", func() Footer { f := baseTestFooter(); f.Version = 2; return f }(), ErrLayout},
		{"flags", func() Footer { f := baseTestFooter(); f.Flags = 1; return f }(), ErrLayout},
		{"zero payload offset", func() Footer { f := baseTestFooter(); f.PayloadOffset = 0; f.ManifestOffset = f.PayloadSize; return f }(), ErrLayout},
		{"zero payload size", func() Footer { f := baseTestFooter(); f.PayloadSize = 0; f.ManifestOffset = f.PayloadOffset; return f }(), ErrLayout},
		{"zero manifest size", func() Footer { f := baseTestFooter(); f.ManifestSize = 0; return f }(), ErrLayout},
		{"manifest too large", func() Footer { f := baseTestFooter(); f.ManifestSize = MaxManifestBytes + 1; return f }(), ErrLimit},
		{"one mebibyte manifest", func() Footer { f := baseTestFooter(); f.ManifestSize = 1 << 20; return f }(), ErrLimit},
		{"manifest not adjacent", func() Footer { f := baseTestFooter(); f.ManifestOffset++; return f }(), ErrLayout},
		{"payload range overflow", func() Footer {
			f := baseTestFooter()
			f.PayloadOffset = ^uint64(0) - 7
			f.PayloadSize = 16
			f.ManifestOffset = 0
			return f
		}(), ErrBounds},
		{"payload offset too large", func() Footer { f := baseTestFooter(); f.PayloadOffset = maxFileBytes + 1; return f }(), ErrBounds},
		{"payload size too large", func() Footer { f := baseTestFooter(); f.PayloadSize = maxFileBytes + 1; return f }(), ErrBounds},
		{"manifest offset overflow", func() Footer {
			f := baseTestFooter()
			f.PayloadOffset = maxFileBytes - 0x1000
			f.PayloadSize = 0x1000
			f.ManifestOffset = maxFileBytes
			f.ManifestSize = 1
			return f
		}(), ErrBounds},
		{"zero payload digest", func() Footer { f := baseTestFooter(); f.PayloadSHA256 = [32]byte{}; return f }(), ErrLayout},
		{"zero manifest digest", func() Footer { f := baseTestFooter(); f.ManifestSHA256 = [32]byte{}; return f }(), ErrLayout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := EncodeFooter(tc.f); !errors.Is(err, tc.want) {
				t.Fatalf("EncodeFooter error = %v, want %v", err, tc.want)
			}
			if _, err := ParseFooter(mustFooterBytes(t, tc.f)); err == nil {
				t.Fatal("ParseFooter accepted invalid fields")
			}
		})
	}

	// Mutate bytes of an otherwise valid footer directly.
	bad := append([]byte(nil), baseEnc[:]...)
	bad[0] ^= 0xff
	if _, err := ParseFooter(bad); err == nil {
		t.Fatal("ParseFooter accepted bad magic")
	}
	bad = append([]byte(nil), baseEnc[:]...)
	binary.LittleEndian.PutUint32(bad[8:12], 2)
	if _, err := ParseFooter(bad); !errors.Is(err, ErrLayout) {
		t.Fatalf("ParseFooter version error = %v", err)
	}
	bad = append([]byte(nil), baseEnc[:]...)
	binary.LittleEndian.PutUint32(bad[40:48], 1<<20)
	if _, err := ParseFooter(bad); !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseFooter 1 MiB manifest error = %v", err)
	}
}

func mustFooterBytes(t *testing.T, f Footer) []byte {
	t.Helper()
	// Build the raw 112 bytes without validateFooter so negative parse cases
	// can be exercised through ParseFooter.
	out := make([]byte, FooterSize)
	copy(out[0:8], FooterMagic)
	binary.LittleEndian.PutUint32(out[8:12], f.Version)
	binary.LittleEndian.PutUint32(out[12:16], f.Flags)
	binary.LittleEndian.PutUint64(out[16:24], f.PayloadOffset)
	binary.LittleEndian.PutUint64(out[24:32], f.PayloadSize)
	binary.LittleEndian.PutUint64(out[32:40], f.ManifestOffset)
	binary.LittleEndian.PutUint64(out[40:48], f.ManifestSize)
	copy(out[48:80], f.PayloadSHA256[:])
	copy(out[80:112], f.ManifestSHA256[:])
	return out
}
