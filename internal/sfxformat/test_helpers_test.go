package sfxformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"testing"
)

const testPETemplateSize = 0x600

type testPEFile struct {
	data              []byte
	machine           uint16
	checksumOffset    int
	securityDirOffset int
}

// newTestPE builds a minimal valid unsigned PE32+ executable with two raw
// sections and the same field layout that Go emits (including a trailing
// symbol/debug-like raw section).
func newTestPE(machine uint16) testPEFile {
	const (
		peOff          = 0x40
		optSize        = 240
		sectionCount   = 2
		sizeOfHeaders  = 0x200
		sectionRawSize = 0x200
	)
	data := make([]byte, sizeOfHeaders+sectionCount*sectionRawSize)
	data[0] = 'M'
	data[1] = 'Z'
	binary.LittleEndian.PutUint32(data[0x3c:0x40], peOff)
	copy(data[peOff:peOff+4], []byte{'P', 'E', 0, 0})
	binary.LittleEndian.PutUint16(data[peOff+4:], machine)
	binary.LittleEndian.PutUint16(data[peOff+6:], sectionCount)
	binary.LittleEndian.PutUint16(data[peOff+20:], optSize)
	binary.LittleEndian.PutUint16(data[peOff+22:], 0x0022)
	optOff := peOff + 24
	binary.LittleEndian.PutUint16(data[optOff:], peMagicPE32Plus)
	binary.LittleEndian.PutUint32(data[optOff+60:], sizeOfHeaders)
	binary.LittleEndian.PutUint32(data[optOff+108:], 16)
	secTable := optOff + optSize
	putSection := func(i int, name string, vaddr, rawPtr uint32, chars uint32) {
		off := secTable + i*40
		copy(data[off:off+8], []byte(name))
		binary.LittleEndian.PutUint32(data[off+8:], sectionRawSize)
		binary.LittleEndian.PutUint32(data[off+12:], vaddr)
		binary.LittleEndian.PutUint32(data[off+16:], sectionRawSize)
		binary.LittleEndian.PutUint32(data[off+20:], rawPtr)
		binary.LittleEndian.PutUint32(data[off+36:], chars)
	}
	putSection(0, ".text", 0x1000, sizeOfHeaders, 0x60000020)
	putSection(1, ".debug", 0x2000, sizeOfHeaders+sectionRawSize, 0x42000040)
	for i := sizeOfHeaders; i < len(data); i++ {
		data[i] = byte(i*37 + 11)
	}
	return testPEFile{
		data:              data,
		machine:           machine,
		checksumOffset:    optOff + 64,
		securityDirOffset: optOff + 144,
	}
}

func testHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func testResource(role ResourceRole, name, content string) Resource {
	return Resource{Role: role, Name: name, Size: uint64(len(content)), SHA256: testHash([]byte(content))}
}

func baseTestResources() []Resource {
	return []Resource{
		testResource(RoleWorker, "engine-worker.exe", "worker-bytes"),
		testResource(RoleCore, "NanaZip.Core.dll", "core-bytes"),
		testResource(RoleSupport, "K7Base.dll", "support-bytes"),
		testResource(RoleLicense, "licenses/NanaZip-License.md", "license-text"),
	}
}

func baseTestManifest(arch Arch) Manifest {
	return Manifest{
		Schema:     ManifestSchema,
		Format:     Format7z,
		TargetArch: arch,
		Payload:    Payload{Size: 123, SHA256: testHash([]byte("payload"))},
		Template:   Template{SHA256: testHash([]byte("template")), BuildID: "build-1"},
		CreatedBy:  Producer{AppVersion: "0.1.0", EngineBuildID: "engine-1"},
		Resources:  baseTestResources(),
	}
}

func baseTestMetadata(arch Arch) Metadata {
	return Metadata{
		TargetArch:      arch,
		TemplateBuildID: "build-1",
		AppVersion:      "0.1.0",
		EngineBuildID:   "engine-1",
		Resources:       baseTestResources(),
	}
}

func cloneTestResources(in []Resource) []Resource {
	out := make([]Resource, len(in))
	copy(out, in)
	return out
}

func testPayload(size int) []byte {
	if size < len(sevenZipSignature) {
		size = len(sevenZipSignature)
	}
	b := make([]byte, size)
	copy(b, sevenZipSignature)
	for i := len(sevenZipSignature); i < len(b); i++ {
		b[i] = byte(i*13 + 7)
	}
	return b
}

func writeTestContainer(t *testing.T, pe testPEFile, payload []byte, meta Metadata) ([]byte, WriteResult) {
	t.Helper()
	var buf bytes.Buffer
	res, err := WriteContainer(&buf, bytes.NewReader(pe.data), int64(len(pe.data)), bytes.NewReader(payload), meta)
	if err != nil {
		t.Fatalf("WriteContainer: %v", err)
	}
	return buf.Bytes(), res
}

func rawTestManifest(t *testing.T, m Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal test manifest: %v", err)
	}
	return b
}

func makeTestCertificate(body []byte) []byte {
	if body == nil {
		body = []byte("fake-pkcs7-structure-only")
	}
	dwLength := 8 + len(body)
	aligned, _ := align8(uint64(dwLength))
	cert := make([]byte, int(aligned))
	binary.LittleEndian.PutUint32(cert[0:4], uint32(dwLength))
	binary.LittleEndian.PutUint16(cert[4:6], 0x0200)
	binary.LittleEndian.PutUint16(cert[6:8], 0x0002)
	copy(cert[8:], body)
	return cert
}

// signTestContainer simulates the final external Authenticode step: it pads
// zero bytes after the existing footer to an 8-byte boundary, appends cert as
// the attribute certificate table, patches the PE Security Directory and
// writes a nonzero checksum. It does not create a real signature.
func signTestContainer(t *testing.T, base []byte, pe testPEFile, cert []byte) (signed []byte, certOffset, pad int) {
	t.Helper()
	if cert == nil {
		cert = makeTestCertificate(nil)
	}
	if len(cert)%8 != 0 || len(cert) < 8 {
		t.Fatalf("test certificate table must be a non-empty multiple of 8 bytes")
	}
	return signTestContainerRaw(t, base, pe, cert)
}

// signTestContainerRaw is signTestContainer without the multiple-of-8 check,
// so malformed-certificate tests can append a truncated trailing entry.
func signTestContainerRaw(t *testing.T, base []byte, pe testPEFile, cert []byte) (signed []byte, certOffset, pad int) {
	t.Helper()
	if len(cert) == 0 {
		t.Fatalf("test certificate table must not be empty")
	}
	out := append([]byte(nil), base...)
	pad = (8 - len(out)%8) % 8
	certOffset = len(out) + pad
	binary.LittleEndian.PutUint32(out[pe.checksumOffset:], 0xdeadbeef)
	binary.LittleEndian.PutUint32(out[pe.securityDirOffset:], uint32(certOffset))
	binary.LittleEndian.PutUint32(out[pe.securityDirOffset+4:], uint32(len(cert)))
	out = append(out, make([]byte, pad)...)
	out = append(out, cert...)
	return out, certOffset, pad
}
