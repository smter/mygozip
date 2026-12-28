package sfxformat

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"reflect"
	"testing"
)

func makeMinimalCert() []byte {
	cert := make([]byte, 8)
	binary.LittleEndian.PutUint32(cert[0:4], 8)
	binary.LittleEndian.PutUint16(cert[4:6], 0x0200)
	binary.LittleEndian.PutUint16(cert[6:8], 0x0002)
	return cert
}

func writeContainerForPad(t *testing.T, pe testPEFile, meta Metadata, wantPad int) ([]byte, WriteResult, []byte) {
	t.Helper()
	for n := 64; n < 100; n++ {
		payload := testPayload(n)
		data, res := writeTestContainer(t, pe, payload, meta)
		if (8-len(data)%8)%8 == wantPad {
			return data, res, payload
		}
	}
	t.Fatalf("could not find a payload yielding footer padding %d", wantPad)
	return nil, WriteResult{}, nil
}

func TestOpenContainerSignedFooterPlacements(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	defaultCert := makeTestCertificate(nil)
	for wantPad := 0; wantPad <= 7; wantPad++ {
		t.Run("pad"+string(rune('0'+wantPad)), func(t *testing.T) {
			base, res, payload := writeContainerForPad(t, pe, meta, wantPad)
			signed, certOffset, pad := signTestContainer(t, base, pe, nil)
			if pad != wantPad {
				t.Fatalf("signing padding = %d, want %d", pad, wantPad)
			}
			if certOffset != len(base)+pad || certOffset%8 != 0 {
				t.Fatalf("certOffset=%d base=%d pad=%d", certOffset, len(base), pad)
			}
			if certOffset-pad != len(base) {
				t.Fatal("footer does not end at the start of the alignment gap")
			}
			if !bytes.Equal(signed[len(base):certOffset], make([]byte, pad)) {
				t.Fatal("alignment gap is not zero")
			}
			if !bytes.Equal(signed[certOffset:], defaultCert) {
				t.Fatal("certificate table bytes differ")
			}
			// Signing patched the PE checksum and Security Directory; the footer
			// and manifest stayed byte-identical, and the footer is not at EOF.
			if !bytes.Equal(signed[int(res.FooterOffset):int(res.FooterOffset)+FooterSize], base[int(res.FooterOffset):]) {
				t.Fatal("footer bytes changed by signing")
			}
			if len(signed) <= int(res.FooterOffset)+FooterSize {
				t.Fatal("footer is at EOF of the signed container")
			}
			c := openTestContainer(t, signed)
			if !c.HasEmbeddedCertificate() {
				t.Fatal("signed container not recognized as signed")
			}
			off, size, ok := c.CertificateRange()
			if !ok || off != uint64(certOffset) || size != uint64(len(defaultCert)) {
				t.Fatalf("certificate range = %d/%d/%v, want %d/%d/true", off, size, ok, certOffset, len(defaultCert))
			}
			if !reflect.DeepEqual(c.Footer(), res.Footer) {
				t.Fatalf("footer differs: %+v vs %+v", c.Footer(), res.Footer)
			}
			if !reflect.DeepEqual(c.Manifest(), res.Manifest) {
				t.Fatal("manifest differs after signing")
			}
			got, err := io.ReadAll(c.PayloadReader())
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("payload reader mismatch: %v", err)
			}
		})
	}
}

func TestOpenContainerSignedCertificateTableRules(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	base, _, _ := writeContainerForPad(t, pe, meta, 3)
	signed, certOffset, pad := signTestContainer(t, base, pe, nil)
	certLen := len(makeTestCertificate(nil))
	footerOffset := certOffset - pad - FooterSize
	openTestContainer(t, signed)

	t.Run("non-zero alignment gap", func(t *testing.T) {
		if pad == 0 {
			t.Skip("no alignment gap for this base")
		}
		b := append([]byte(nil), signed...)
		b[certOffset-1] = 1
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("trailing byte after certificate table", func(t *testing.T) {
		b := append(append([]byte(nil), signed...), 0)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("truncated certificate table", func(t *testing.T) {
		b := append([]byte(nil), signed[:len(signed)-1]...)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("corrupt footer before certificate table", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		b[footerOffset] ^= 0xff
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("certificate body is opaque to this package", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		b[certOffset+8] ^= 0xff
		c := openTestContainer(t, b)
		if !c.HasEmbeddedCertificate() {
			t.Fatal("structurally intact certificate table not recognized")
		}
	})
	t.Run("unsupported revision", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		binary.LittleEndian.PutUint16(b[certOffset+4:certOffset+6], 0x0300)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("wrong certificate type", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		binary.LittleEndian.PutUint16(b[certOffset+6:certOffset+8], 0x0001)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("dwLength too small", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		binary.LittleEndian.PutUint32(b[certOffset:certOffset+4], 7)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("dwLength exceeds table", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		binary.LittleEndian.PutUint32(b[certOffset:certOffset+4], uint32(certLen+8))
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("certificate offset not 8-byte aligned", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		patchSecurityDir(b, pe, uint32(certOffset-1), uint32(certLen))
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("certificate offset zero with size", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		patchSecurityDir(b, pe, 0, uint32(certLen))
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("certificate size zero with offset", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		patchSecurityDir(b, pe, uint32(certOffset), 0)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("certificate table exceeds limit", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		patchSecurityDir(b, pe, uint32(certOffset), MaxCertificateTableBytes+8)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("certificate table overlaps PE image", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		patchSecurityDir(b, pe, 0x200, uint32(len(b)-0x200))
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("two certificate entries", func(t *testing.T) {
		table := append(append([]byte(nil), makeTestCertificate([]byte("one"))...), makeTestCertificate([]byte("two"))...)
		s, off, _ := signTestContainer(t, base, pe, table)
		c := openTestContainer(t, s)
		ro, rs, ok := c.CertificateRange()
		if !ok || ro != uint64(off) || rs != uint64(len(table)) {
			t.Fatalf("range = %d/%d/%v", ro, rs, ok)
		}
	})
	t.Run("sixteen certificate entries accepted", func(t *testing.T) {
		table := bytes.Repeat(makeMinimalCert(), 16)
		s, _, _ := signTestContainer(t, base, pe, table)
		c := openTestContainer(t, s)
		if !c.HasEmbeddedCertificate() {
			t.Fatal("16-entry certificate table not accepted")
		}
	})
	t.Run("seventeen certificate entries rejected", func(t *testing.T) {
		table := bytes.Repeat(makeMinimalCert(), 17)
		s, _, _ := signTestContainer(t, base, pe, table)
		expectOpenError(t, s, ErrLimit)
	})
	t.Run("truncated trailing certificate entry", func(t *testing.T) {
		table := append(append([]byte(nil), makeMinimalCert()...), 1, 2, 3, 4)
		s, _, _ := signTestContainerRaw(t, base, pe, table)
		expectOpenError(t, s, ErrCertificate)
	})
	t.Run("non-zero internal certificate padding", func(t *testing.T) {
		cert := makeTestCertificate([]byte("12345"))
		if len(cert) != 16 {
			t.Fatalf("test certificate len = %d, want 16", len(cert))
		}
		cert[13] = 1
		s, _, _ := signTestContainer(t, base, pe, cert)
		expectOpenError(t, s, ErrCertificate)
	})
}

func TestOpenContainerSignedTemplateDigestCanonical(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	base, _, _ := writeContainerForPad(t, pe, baseTestMetadata(ArchAMD64), 2)
	signed, _, _ := signTestContainer(t, base, pe, nil)
	openTestContainer(t, signed)

	t.Run("PE .text change invalidates template digest", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		b[0x200] ^= 0xff
		expectOpenError(t, b, ErrHash)
	})
	t.Run("PE checksum change remains accepted", func(t *testing.T) {
		b := append([]byte(nil), signed...)
		b[pe.checksumOffset] ^= 0xff
		openTestContainer(t, b)
	})
}

func TestContainerRealGoPE(t *testing.T) {
	cases := []struct {
		env     string
		arch    Arch
		machine uint16
	}{
		{"MYGOZIP_SFX_REAL_PE_AMD64", ArchAMD64, peMachineAMD64},
		{"MYGOZIP_SFX_REAL_PE_ARM64", ArchARM64, peMachineARM64},
	}
	seen := 0
	for _, tc := range cases {
		path := os.Getenv(tc.env)
		if path == "" {
			continue
		}
		seen++
		t.Run(string(tc.arch), func(t *testing.T) {
			template, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", tc.env, err)
			}
			payload := testPayload(333)
			meta := baseTestMetadata(tc.arch)
			var buf bytes.Buffer
			res, err := WriteContainer(&buf, bytes.NewReader(template), int64(len(template)), bytes.NewReader(payload), meta)
			if err != nil {
				t.Fatalf("WriteContainer: %v", err)
			}
			data := buf.Bytes()
			if res.PayloadOffset != uint64(len(template)) {
				t.Fatalf("payload offset = %d, template size = %d", res.PayloadOffset, len(template))
			}
			c := openTestContainer(t, data)
			if c.Manifest().TargetArch != tc.arch {
				t.Fatalf("arch = %s", c.Manifest().TargetArch)
			}
			got, err := io.ReadAll(c.PayloadReader())
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("payload mismatch: %v", err)
			}
			info, err := parsePE(bytes.NewReader(template), int64(len(template)))
			if err != nil || info.machine != tc.machine || info.imageEnd != uint64(len(template)) {
				t.Fatalf("real PE parse: %+v %v", info, err)
			}
		})
	}
	if seen == 0 {
		t.Skip("set MYGOZIP_SFX_REAL_PE_AMD64 and/or MYGOZIP_SFX_REAL_PE_ARM64 to run real Go PE container checks")
	}
}
