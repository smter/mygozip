package sfxformat

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

func TestParsePEAcceptsSyntheticLayout(t *testing.T) {
	for _, tc := range []struct {
		machine uint16
		arch    Arch
	}{{peMachineAMD64, ArchAMD64}, {peMachineARM64, ArchARM64}} {
		pe := newTestPE(tc.machine)
		info, err := parsePE(bytes.NewReader(pe.data), int64(len(pe.data)))
		if err != nil {
			t.Fatalf("parsePE(%s): %v", tc.arch, err)
		}
		if info.machine != tc.machine {
			t.Fatalf("machine = %#x, want %#x", info.machine, tc.machine)
		}
		if info.imageEnd != uint64(len(pe.data)) {
			t.Fatalf("imageEnd = %#x, want %#x", info.imageEnd, len(pe.data))
		}
		if info.checksumOffset != uint64(pe.checksumOffset) || info.securityDirOffset != uint64(pe.securityDirOffset) {
			t.Fatalf("signing offsets = %#x/%#x, want %#x/%#x", info.checksumOffset, info.securityDirOffset, pe.checksumOffset, pe.securityDirOffset)
		}
		if info.certOffset != 0 || info.certSize != 0 {
			t.Fatalf("unsigned PE cert = %#x/%#x", info.certOffset, info.certSize)
		}
	}
}

func TestParsePEIgnoresOverlayForImageEnd(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	baseline := len(pe.data)
	withOverlay := append(append([]byte(nil), pe.data...), []byte("overlay-after-image")...)
	info, err := parsePE(bytes.NewReader(withOverlay), int64(len(withOverlay)))
	if err != nil {
		t.Fatalf("parsePE with overlay: %v", err)
	}
	if info.imageEnd != uint64(baseline) {
		t.Fatalf("imageEnd = %#x, want %#x", info.imageEnd, baseline)
	}
}

func TestParsePEOffsetClamping(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	optOff := 0x40 + 24
	secTable := optOff + 240

	t.Run("pe offset below DOS header", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[0x3c:0x40], 0x20)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("pe offset out of bounds", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[0x3c:0x40], uint32(len(b)))
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
	t.Run("pe signature", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		b[0x40] = 'X'
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("xp machine", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[0x44:], 0x014c)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrArch) {
			t.Fatalf("error = %v, want ErrArch", err)
		}
	})
	t.Run("not executable", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[0x56:], 0x0020)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("dll", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[0x56:], 0x2022)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("no sections", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[0x46:], 0)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("too many sections", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[0x46:], maxPESections+1)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrLimit) {
			t.Fatalf("error = %v, want ErrLimit", err)
		}
	})
	t.Run("optional header too small", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[0x54:], 151)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("pe32 not pe32plus", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint16(b[optOff:], 0x10b)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrArch) {
			t.Fatalf("error = %v, want ErrArch", err)
		}
	})
	t.Run("missing security directory", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[optOff+108:], 4)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("data directories exceed optional header", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[optOff+108:], 0xffffffff)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("zero size of headers", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[optOff+60:], 0)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("size of headers exceeds file", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[optOff+60:], uint32(len(b)+0x200))
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("section table out of bounds", func(t *testing.T) {
		b := append([]byte(nil), pe.data[:0x180]...)
		binary.LittleEndian.PutUint32(b[optOff+60:], 0x180)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
	t.Run("size of headers overlaps section table", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[optOff+60:], 0x100)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("raw pointer inside headers", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[secTable+20:], 0x100)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("raw pointer past eof", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[secTable+20:], uint32(len(b)+8))
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("raw range past eof", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[secTable+16:], 0x500)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
	t.Run("overlapping raw sections", func(t *testing.T) {
		b := append([]byte(nil), pe.data...)
		binary.LittleEndian.PutUint32(b[secTable+40+20:], 0x200)
		if _, err := parsePE(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("nil reader", func(t *testing.T) {
		if _, err := parsePE(nil, 10); !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
	})
	t.Run("nonpositive size", func(t *testing.T) {
		if _, err := parsePE(bytes.NewReader(pe.data), 0); !errors.Is(err, ErrBounds) {
			t.Fatalf("error = %v, want ErrBounds", err)
		}
	})
}

// TestParsePERealGoProbe verifies the parser against real Go cross-compiled
// PE32+ templates. Paths are supplied through environment variables so no
// private checkout paths are committed.
func TestParsePERealGoProbe(t *testing.T) {
	cases := []struct {
		env     string
		machine uint16
		arch    Arch
	}{
		{"MYGOZIP_SFX_REAL_PE_AMD64", peMachineAMD64, ArchAMD64},
		{"MYGOZIP_SFX_REAL_PE_ARM64", peMachineARM64, ArchARM64},
	}
	seen := 0
	for _, tc := range cases {
		path := os.Getenv(tc.env)
		if path == "" {
			continue
		}
		seen++
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.env, err)
		}
		info, err := parsePE(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("parsePE(%s): %v", tc.env, err)
		}
		if info.machine != tc.machine || info.imageEnd != uint64(len(data)) {
			t.Fatalf("%s: machine=%#x imageEnd=%#x size=%#x", tc.env, info.machine, info.imageEnd, len(data))
		}
		if info.certOffset != 0 || info.certSize != 0 {
			t.Fatalf("%s: expected unsigned probe, cert=%#x/%#x", tc.env, info.certOffset, info.certSize)
		}
	}
	if seen == 0 {
		t.Skip("set MYGOZIP_SFX_REAL_PE_AMD64 and/or MYGOZIP_SFX_REAL_PE_ARM64 to run real Go PE checks")
	}
}
