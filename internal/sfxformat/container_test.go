package sfxformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 0, nil }

type countingWriter struct {
	bytes.Buffer
	calls int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.calls++
	return w.Buffer.Write(p)
}

type failingReaderAt struct{}

func (failingReaderAt) ReadAt([]byte, int64) (int, error) { return 0, errors.New("read failed") }

type payloadErrorReader struct {
	sent bool
}

func (r *payloadErrorReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		n := copy(p, sevenZipSignature)
		return n, nil
	}
	return 0, errors.New("payload read failed")
}

func patchSecurityDir(data []byte, pe testPEFile, off, size uint32) {
	binary.LittleEndian.PutUint32(data[pe.securityDirOffset:], off)
	binary.LittleEndian.PutUint32(data[pe.securityDirOffset+4:], size)
}

func patchFooter(t *testing.T, data []byte, mutate func(*Footer)) []byte {
	t.Helper()
	if len(data) < FooterSize {
		t.Fatal("container too small to patch footer")
	}
	out := append([]byte(nil), data...)
	f, err := ParseFooter(out[len(out)-FooterSize:])
	if err != nil {
		t.Fatalf("ParseFooter: %v", err)
	}
	mutate(&f)
	enc, err := EncodeFooter(f)
	if err != nil {
		t.Fatalf("EncodeFooter: %v", err)
	}
	copy(out[len(out)-FooterSize:], enc[:])
	return out
}

func patchFooterRaw(t *testing.T, data []byte, mutate func([]byte)) []byte {
	t.Helper()
	if len(data) < FooterSize {
		t.Fatal("container too small to patch footer")
	}
	out := append([]byte(nil), data...)
	mutate(out[len(out)-FooterSize:])
	return out
}

func mutateUnsignedManifest(t *testing.T, data []byte, edit func([]byte) []byte) []byte {
	t.Helper()
	f, err := ParseFooter(data[len(data)-FooterSize:])
	if err != nil {
		t.Fatalf("ParseFooter: %v", err)
	}
	out := append([]byte(nil), data...)
	start := int(f.ManifestOffset)
	end := start + int(f.ManifestSize)
	old := append([]byte(nil), out[start:end]...)
	newManifest := edit(append([]byte(nil), old...))
	if len(newManifest) != len(old) {
		t.Fatalf("manifest edit changed length: %d -> %d", len(old), len(newManifest))
	}
	if bytes.Equal(newManifest, old) {
		t.Fatal("manifest edit did not change bytes")
	}
	copy(out[start:end], newManifest)
	h := sha256.Sum256(newManifest)
	f.ManifestSHA256 = h
	enc, err := EncodeFooter(f)
	if err != nil {
		t.Fatalf("EncodeFooter: %v", err)
	}
	copy(out[len(out)-FooterSize:], enc[:])
	return out
}

func craftTestContainer(t *testing.T, pe testPEFile, payload []byte, mutate func(*Manifest)) []byte {
	t.Helper()
	info, err := parsePE(bytes.NewReader(pe.data), int64(len(pe.data)))
	if err != nil {
		t.Fatalf("parsePE: %v", err)
	}
	tsha, err := templateDigest(bytes.NewReader(pe.data), int64(len(pe.data)), uint64(len(pe.data)), info)
	if err != nil {
		t.Fatalf("templateDigest: %v", err)
	}
	m := baseTestManifest(ArchAMD64)
	m.Payload = Payload{Size: uint64(len(payload)), SHA256: testHash(payload)}
	m.Template.SHA256 = hexDigest(tsha)
	if mutate != nil {
		mutate(&m)
	}
	raw, err := EncodeManifest(m)
	if err != nil {
		t.Fatalf("EncodeManifest: %v", err)
	}
	f := Footer{
		Version:        FooterVersion,
		PayloadOffset:  uint64(len(pe.data)),
		PayloadSize:    uint64(len(payload)),
		ManifestOffset: uint64(len(pe.data) + len(payload)),
		ManifestSize:   uint64(len(raw)),
		PayloadSHA256:  sha256.Sum256(payload),
		ManifestSHA256: sha256.Sum256(raw),
	}
	enc, err := EncodeFooter(f)
	if err != nil {
		t.Fatalf("EncodeFooter: %v", err)
	}
	out := append([]byte(nil), pe.data...)
	out = append(out, payload...)
	out = append(out, raw...)
	out = append(out, enc[:]...)
	return out
}

func openTestContainer(t *testing.T, data []byte) *Container {
	t.Helper()
	c, err := OpenContainer(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenContainer: %v", err)
	}
	if c == nil {
		t.Fatal("OpenContainer returned nil container")
	}
	return c
}

func expectOpenError(t *testing.T, data []byte, want error) error {
	t.Helper()
	_, err := OpenContainer(bytes.NewReader(data), int64(len(data)))
	if err == nil {
		t.Fatal("OpenContainer accepted invalid container")
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("OpenContainer error = %v, want %v", err, want)
	}
	return err
}

func TestWriteContainerRoundTripUnsigned(t *testing.T) {
	for _, tc := range []struct {
		arch    Arch
		machine uint16
	}{{ArchAMD64, peMachineAMD64}, {ArchARM64, peMachineARM64}} {
		t.Run(string(tc.arch), func(t *testing.T) {
			pe := newTestPE(tc.machine)
			meta := baseTestMetadata(tc.arch)
			originalResources := cloneTestResources(meta.Resources)
			payload := testPayload(1024)
			data, res := writeTestContainer(t, pe, payload, meta)
			if res.PayloadOffset != uint64(len(pe.data)) {
				t.Fatalf("PayloadOffset = %#x, want %#x", res.PayloadOffset, len(pe.data))
			}
			if res.PayloadSize != uint64(len(payload)) {
				t.Fatalf("PayloadSize = %d, want %d", res.PayloadSize, len(payload))
			}
			if res.ManifestOffset != res.PayloadOffset+res.PayloadSize {
				t.Fatal("manifest offset does not follow payload")
			}
			if res.ManifestSize != uint64(len(res.ManifestJSON)) {
				t.Fatal("manifest size does not match manifest JSON")
			}
			if res.FooterOffset != res.ManifestOffset+res.ManifestSize {
				t.Fatal("footer offset does not follow manifest")
			}
			if res.FooterOffset+FooterSize != res.Size || res.Size != uint64(len(data)) {
				t.Fatalf("size = %d result = %d data = %d", res.Size, res.Size, len(data))
			}
			if res.PayloadSHA256 != sha256.Sum256(payload) {
				t.Fatal("result payload digest mismatch")
			}
			if res.ManifestSHA256 != sha256.Sum256(res.ManifestJSON) {
				t.Fatal("result manifest digest mismatch")
			}
			if res.Footer.PayloadOffset != res.PayloadOffset || res.Footer.PayloadSize != res.PayloadSize || res.Footer.ManifestOffset != res.ManifestOffset || res.Footer.ManifestSize != res.ManifestSize {
				t.Fatal("result footer offsets disagree with result")
			}
			if res.Manifest.Format != Format7z || res.Manifest.Schema != ManifestSchema || res.Manifest.TargetArch != tc.arch {
				t.Fatalf("manifest facts = %+v", res.Manifest)
			}
			if res.Manifest.Payload.Size != uint64(len(payload)) || res.Manifest.Payload.SHA256 != testHash(payload) {
				t.Fatal("manifest payload facts mismatch")
			}
			if !reflect.DeepEqual(res.Manifest.Resources, originalResources) {
				t.Fatal("manifest resources changed order or content")
			}
			if res.Manifest.CreatedBy.AppVersion != meta.AppVersion || res.Manifest.CreatedBy.EngineBuildID != meta.EngineBuildID || res.Manifest.Template.BuildID != meta.TemplateBuildID {
				t.Fatal("manifest metadata facts mismatch")
			}
			info, err := parsePE(bytes.NewReader(pe.data), int64(len(pe.data)))
			if err != nil {
				t.Fatal(err)
			}
			tsha, err := templateDigest(bytes.NewReader(pe.data), int64(len(pe.data)), res.PayloadOffset, info)
			if err != nil || tsha != res.TemplateSHA256 || !digestMatchesText(tsha, res.Manifest.Template.SHA256) {
				t.Fatalf("template digest mismatch: %v", err)
			}
			if !bytes.Equal(data[int(res.PayloadOffset):int(res.ManifestOffset)], payload) {
				t.Fatal("written payload bytes differ")
			}
			if !bytes.Equal(data[int(res.ManifestOffset):int(res.FooterOffset)], res.ManifestJSON) {
				t.Fatal("written manifest bytes differ")
			}
			c := openTestContainer(t, data)
			if !reflect.DeepEqual(c.Footer(), res.Footer) {
				t.Fatalf("parsed footer = %+v, want %+v", c.Footer(), res.Footer)
			}
			if !reflect.DeepEqual(c.Manifest(), res.Manifest) {
				t.Fatalf("parsed manifest = %+v, want %+v", c.Manifest(), res.Manifest)
			}
			if !bytes.Equal(c.ManifestJSON(), res.ManifestJSON) {
				t.Fatal("parsed manifest JSON differs")
			}
			gotPayload, err := io.ReadAll(c.PayloadReader())
			if err != nil || !bytes.Equal(gotPayload, payload) {
				t.Fatalf("payload reader = %d bytes, err=%v", len(gotPayload), err)
			}
			if c.HasEmbeddedCertificate() {
				t.Fatal("unsigned container reports a certificate table")
			}
			if off, size, ok := c.CertificateRange(); ok || off != 0 || size != 0 {
				t.Fatalf("unsigned certificate range = %d/%d/%v", off, size, ok)
			}
			// The returned manifest must not alias the caller metadata.
			meta.Resources[0].Name = "changed-worker.exe"
			if res.Manifest.Resources[0].Name != originalResources[0].Name {
				t.Fatal("result manifest aliases caller resources")
			}
			c2 := openTestContainer(t, data)
			if c2.Manifest().Resources[0].Name != originalResources[0].Name {
				t.Fatal("container manifest aliases caller resources")
			}
			// Determinism: identical inputs must produce identical bytes.
			var second bytes.Buffer
			if _, err := WriteContainer(&second, bytes.NewReader(pe.data), int64(len(pe.data)), bytes.NewReader(payload), baseTestMetadata(tc.arch)); err != nil {
				t.Fatalf("second WriteContainer: %v", err)
			}
			if !bytes.Equal(data, second.Bytes()) {
				t.Fatal("WriteContainer is not deterministic")
			}
		})
	}
}

func TestWriteContainerUsesOnlyTemplatePrefix(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	withTail := append(append([]byte(nil), pe.data...), []byte("excluded reader tail")...)
	payload := testPayload(200)
	var buf bytes.Buffer
	res, err := WriteContainer(&buf, bytes.NewReader(withTail), int64(len(pe.data)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
	if err != nil {
		t.Fatalf("WriteContainer: %v", err)
	}
	if res.PayloadOffset != uint64(len(pe.data)) {
		t.Fatalf("payload starts at %#x, want %#x", res.PayloadOffset, len(pe.data))
	}
	data := buf.Bytes()
	if bytes.Contains(data, []byte("excluded reader tail")) {
		t.Fatal("writer copied reader bytes past templateSize")
	}
	got, err := io.ReadAll(openTestContainer(t, data).PayloadReader())
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: %v", err)
	}
}

func TestContainerAccessorsDoNotAlias(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	payload := testPayload(128)
	base, res := writeTestContainer(t, pe, payload, baseTestMetadata(ArchAMD64))
	c := openTestContainer(t, base)
	m := c.Manifest()
	m.Resources[0].Name = "tampered.exe"
	if got := c.Manifest().Resources[0].Name; got != res.Manifest.Resources[0].Name {
		t.Fatalf("Container.Manifest aliases caller copy: %q", got)
	}
	j := c.ManifestJSON()
	j[0] = 'X'
	if !bytes.Equal(c.ManifestJSON(), res.ManifestJSON) {
		t.Fatal("Container.ManifestJSON aliases caller copy")
	}
	f := c.Footer()
	f.Flags = 1
	if c.Footer().Flags != res.Footer.Flags {
		t.Fatal("Container.Footer returned an aliased value")
	}
	r1 := c.PayloadReader()
	var head [8]byte
	if _, err := io.ReadFull(r1, head[:]); err != nil {
		t.Fatalf("read first payload reader: %v", err)
	}
	got, err := io.ReadAll(c.PayloadReader())
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("second PayloadReader = %d bytes, err=%v", len(got), err)
	}
	if !bytes.Equal(head[:], payload[:len(head)]) {
		t.Fatalf("first PayloadReader head mismatch")
	}
}

func TestWriteContainerValidationLeavesNoOutput(t *testing.T) {
	goodPE := newTestPE(peMachineAMD64)
	payload := testPayload(128)
	signedPE := newTestPE(peMachineAMD64)
	patchSecurityDir(signedPE.data, signedPE, 0x400, 8)
	overlayPE := append(append([]byte(nil), goodPE.data...), []byte("overlay")...)
	badMagicPE := newTestPE(peMachineAMD64)
	badMagicPE.data[0] = 'X'
	cases := []struct {
		name string
		want error
		run  func(io.Writer) error
	}{
		{"nil writer", ErrIO, func(io.Writer) error {
			_, err := WriteContainer(nil, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"nil template", ErrIO, func(w io.Writer) error {
			_, err := WriteContainer(w, nil, int64(len(goodPE.data)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"nil payload", ErrIO, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), nil, baseTestMetadata(ArchAMD64))
			return err
		}},
		{"zero template size", ErrBounds, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), 0, bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"negative template size", ErrBounds, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), -1, bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"invalid target arch", ErrArch, func(w io.Writer) error {
			m := baseTestMetadata(ArchAMD64)
			m.TargetArch = "386"
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader(payload), m)
			return err
		}},
		{"arch mismatch", ErrArch, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader(payload), baseTestMetadata(ArchARM64))
			return err
		}},
		{"invalid template build id", ErrManifest, func(w io.Writer) error {
			m := baseTestMetadata(ArchAMD64)
			m.TemplateBuildID = ""
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader(payload), m)
			return err
		}},
		{"invalid resources", ErrResource, func(w io.Writer) error {
			m := baseTestMetadata(ArchAMD64)
			m.Resources = nil
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader(payload), m)
			return err
		}},
		{"invalid PE", ErrMalformed, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(badMagicPE.data), int64(len(badMagicPE.data)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"template reader error", ErrIO, func(w io.Writer) error {
			_, err := WriteContainer(w, failingReaderAt{}, int64(len(goodPE.data)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"template with overlay", ErrLayout, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(overlayPE), int64(len(overlayPE)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"template with certificate table", ErrCertificate, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(signedPE.data), int64(len(signedPE.data)), bytes.NewReader(payload), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"bad 7z signature", ErrMalformed, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader([]byte("not-7z-payload")), baseTestMetadata(ArchAMD64))
			return err
		}},
		{"short 7z signature", ErrIO, func(w io.Writer) error {
			_, err := WriteContainer(w, bytes.NewReader(goodPE.data), int64(len(goodPE.data)), bytes.NewReader([]byte{0x37, 0x7a}), baseTestMetadata(ArchAMD64))
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := tc.run(&buf)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if buf.Len() != 0 {
				t.Fatalf("writer produced %d bytes before rejecting input", buf.Len())
			}
		})
	}
}

func TestWriteContainerStreamingAndWriterErrors(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	payload := testPayload(200 << 10)

	t.Run("large payload is streamed in multiple writes", func(t *testing.T) {
		var cw countingWriter
		res, err := WriteContainer(&cw, bytes.NewReader(pe.data), int64(len(pe.data)), bytes.NewReader(payload), meta)
		if err != nil {
			t.Fatalf("WriteContainer: %v", err)
		}
		if cw.calls < 2 {
			t.Fatalf("writer calls = %d, want multiple streamed writes", cw.calls)
		}
		if res.Size != uint64(cw.Len()) {
			t.Fatalf("result size = %d, buffer = %d", res.Size, cw.Len())
		}
		c := openTestContainer(t, cw.Bytes())
		got, err := io.ReadAll(c.PayloadReader())
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("streamed payload mismatch: %v", err)
		}
	})

	t.Run("writer error", func(t *testing.T) {
		_, err := WriteContainer(errorWriter{}, bytes.NewReader(pe.data), int64(len(pe.data)), bytes.NewReader(payload), meta)
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
	})

	t.Run("short writer", func(t *testing.T) {
		_, err := WriteContainer(shortWriter{}, bytes.NewReader(pe.data), int64(len(pe.data)), bytes.NewReader(payload), meta)
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
	})

	t.Run("payload read error", func(t *testing.T) {
		var buf bytes.Buffer
		_, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), &payloadErrorReader{}, meta)
		if !errors.Is(err, ErrIO) {
			t.Fatalf("error = %v, want ErrIO", err)
		}
		if buf.Len() == 0 {
			t.Fatal("expected partial output before payload read error")
		}
	})
}

func TestOpenContainerUnsignedTampering(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	meta := baseTestMetadata(ArchAMD64)
	payload := testPayload(512)
	base, res := writeTestContainer(t, pe, payload, meta)
	openTestContainer(t, base)

	if _, err := OpenContainer(nil, int64(len(base))); !errors.Is(err, ErrIO) {
		t.Fatalf("nil reader error = %v, want ErrIO", err)
	}
	if _, err := OpenContainer(bytes.NewReader(base), 0); !errors.Is(err, ErrBounds) {
		t.Fatalf("zero size error = %v, want ErrBounds", err)
	}
	expectOpenError(t, []byte("MZ"), nil)

	t.Run("pe byte", func(t *testing.T) {
		b := append([]byte(nil), base...)
		b[0x200] ^= 0xff
		expectOpenError(t, b, ErrHash)
	})
	t.Run("payload byte", func(t *testing.T) {
		b := append([]byte(nil), base...)
		b[int(res.PayloadOffset)+10] ^= 0xff
		expectOpenError(t, b, ErrHash)
	})
	t.Run("manifest byte", func(t *testing.T) {
		b := append([]byte(nil), base...)
		b[int(res.ManifestOffset)+5] ^= 0x01
		expectOpenError(t, b, ErrHash)
	})
	t.Run("footer magic", func(t *testing.T) {
		b := append([]byte(nil), base...)
		b[int(res.FooterOffset)] ^= 0xff
		expectOpenError(t, b, ErrMalformed)
	})
	t.Run("footer version", func(t *testing.T) {
		b := patchFooterRaw(t, base, func(fb []byte) { binary.LittleEndian.PutUint32(fb[8:12], 2) })
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("footer flags", func(t *testing.T) {
		b := patchFooterRaw(t, base, func(fb []byte) { binary.LittleEndian.PutUint32(fb[12:16], 1) })
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("footer payload offset", func(t *testing.T) {
		b := patchFooterRaw(t, base, func(fb []byte) {
			v := binary.LittleEndian.Uint64(fb[16:24])
			binary.LittleEndian.PutUint64(fb[16:24], v+1)
		})
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("footer payload size", func(t *testing.T) {
		b := patchFooterRaw(t, base, func(fb []byte) {
			v := binary.LittleEndian.Uint64(fb[24:32])
			binary.LittleEndian.PutUint64(fb[24:32], v-1)
		})
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("footer manifest size beyond footer", func(t *testing.T) {
		b := patchFooterRaw(t, base, func(fb []byte) {
			v := binary.LittleEndian.Uint64(fb[40:48])
			binary.LittleEndian.PutUint64(fb[40:48], v+1)
		})
		expectOpenError(t, b, ErrLayout)
	})
	t.Run("footer manifest size too large", func(t *testing.T) {
		b := patchFooterRaw(t, base, func(fb []byte) {
			binary.LittleEndian.PutUint64(fb[40:48], MaxManifestBytes+1)
		})
		expectOpenError(t, b, ErrLimit)
	})
	t.Run("footer manifest hash", func(t *testing.T) {
		b := patchFooter(t, base, func(f *Footer) { f.ManifestSHA256 = sha256.Sum256([]byte("other manifest")) })
		expectOpenError(t, b, ErrHash)
	})
	t.Run("footer payload hash", func(t *testing.T) {
		b := patchFooter(t, base, func(f *Footer) { f.PayloadSHA256 = sha256.Sum256([]byte("other payload")) })
		expectOpenError(t, b, ErrHash)
	})
	t.Run("manifest payload hash disagreement", func(t *testing.T) {
		other := testHash([]byte("other payload"))
		b := mutateUnsignedManifest(t, base, func(m []byte) []byte {
			return bytes.Replace(m, []byte(res.Manifest.Payload.SHA256), []byte(other), 1)
		})
		expectOpenError(t, b, ErrHash)
	})
	t.Run("manifest payload size disagreement", func(t *testing.T) {
		old := `"size":512`
		newSize := `"size":513`
		b := mutateUnsignedManifest(t, base, func(m []byte) []byte {
			return bytes.Replace(m, []byte(old), []byte(newSize), 1)
		})
		expectOpenError(t, b, ErrHash)
	})
	t.Run("manifest template hash mismatch", func(t *testing.T) {
		other := testHash([]byte("other template"))
		b := mutateUnsignedManifest(t, base, func(m []byte) []byte {
			return bytes.Replace(m, []byte(res.Manifest.Template.SHA256), []byte(other), 1)
		})
		expectOpenError(t, b, ErrHash)
	})
	t.Run("trailing byte", func(t *testing.T) {
		b := append(append([]byte(nil), base...), 0)
		expectOpenError(t, b, ErrMalformed)
	})
	t.Run("truncated", func(t *testing.T) {
		b := append([]byte(nil), base[:len(base)-1]...)
		expectOpenError(t, b, nil)
	})
	t.Run("zero padding after footer", func(t *testing.T) {
		b := append(append([]byte(nil), base...), make([]byte, 8)...)
		expectOpenError(t, b, ErrMalformed)
	})
}

func TestOpenContainerChecksumAndSecurityDirectoryRules(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	base, _ := writeTestContainer(t, pe, testPayload(256), baseTestMetadata(ArchAMD64))

	t.Run("checksum changed is ignored by template digest", func(t *testing.T) {
		b := append([]byte(nil), base...)
		binary.LittleEndian.PutUint32(b[pe.checksumOffset:], 0x12345678)
		openTestContainer(t, b)
	})
	t.Run("security directory offset only", func(t *testing.T) {
		b := append([]byte(nil), base...)
		patchSecurityDir(b, pe, 0x400, 0)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("security directory size only", func(t *testing.T) {
		b := append([]byte(nil), base...)
		patchSecurityDir(b, pe, 0, 8)
		expectOpenError(t, b, ErrCertificate)
	})
	t.Run("security directory points past EOF", func(t *testing.T) {
		b := append([]byte(nil), base...)
		patchSecurityDir(b, pe, 0x400, 8)
		expectOpenError(t, b, ErrCertificate)
	})
}

func TestOpenContainerCraftedConsistencyChecks(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	t.Run("wrong 7z signature with self-consistent hashes", func(t *testing.T) {
		payload := []byte("NOT-7Z-PAYLOAD-AT-ALL")
		b := craftTestContainer(t, pe, payload, nil)
		expectOpenError(t, b, ErrMalformed)
	})
	t.Run("self-consistent arch mismatch", func(t *testing.T) {
		b := craftTestContainer(t, pe, testPayload(64), func(m *Manifest) { m.TargetArch = ArchARM64 })
		expectOpenError(t, b, ErrArch)
	})
	t.Run("self-consistent wrong template digest", func(t *testing.T) {
		b := craftTestContainer(t, pe, testPayload(64), func(m *Manifest) { m.Template.SHA256 = testHash([]byte("different template")) })
		expectOpenError(t, b, ErrHash)
	})
	t.Run("self-consistent manifest payload size disagreement", func(t *testing.T) {
		b := craftTestContainer(t, pe, testPayload(64), func(m *Manifest) { m.Payload.Size++ })
		expectOpenError(t, b, ErrHash)
	})
	t.Run("self-consistent manifest payload hash disagreement", func(t *testing.T) {
		b := craftTestContainer(t, pe, testPayload(64), func(m *Manifest) { m.Payload.SHA256 = testHash([]byte("different payload")) })
		expectOpenError(t, b, ErrHash)
	})
	t.Run("crafted valid container opens", func(t *testing.T) {
		payload := testPayload(64)
		b := craftTestContainer(t, pe, payload, nil)
		c := openTestContainer(t, b)
		if c.Manifest().TargetArch != ArchAMD64 || c.Footer().PayloadSize != uint64(len(payload)) {
			t.Fatal("crafted container metadata mismatch")
		}
	})
}

func TestOpenContainerManifestHardLimit(t *testing.T) {
	pe := newTestPE(peMachineAMD64)
	base, res := writeTestContainer(t, pe, testPayload(64), baseTestMetadata(ArchAMD64))
	if res.ManifestSize > MaxManifestBytes {
		t.Fatal("base manifest unexpectedly large")
	}
	// Grow the manifest in place to just below the footer by using a crafted
	// manifest with a large trailing JSON string field is not allowed; instead
	// verify the footer parser rejects an oversized declared manifest size.
	b := patchFooterRaw(t, base, func(fb []byte) {
		binary.LittleEndian.PutUint64(fb[40:48], MaxManifestBytes+1)
	})
	if err := expectOpenError(t, b, ErrLimit); !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("error = %v, want manifest limit context", err)
	}
}
