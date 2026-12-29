package sfxformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var sevenZipSignature = []byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}

// Metadata is the caller input for WriteContainer. Hashes for the template,
// payload and manifest are computed by the writer; resource hashes and sizes
// are caller-provided facts that the runtime host must verify against its own
// embedded files.
type Metadata struct {
	TargetArch      Arch
	TemplateBuildID string
	AppVersion      string
	EngineBuildID   string
	Resources       []Resource
}

// WriteResult reports exactly what WriteContainer wrote. All byte slices are
// owned by the result.
type WriteResult struct {
	Manifest       Manifest
	ManifestJSON   []byte
	Footer         Footer
	TemplateSHA256 [32]byte
	PayloadSHA256  [32]byte
	ManifestSHA256 [32]byte
	PayloadOffset  uint64
	PayloadSize    uint64
	ManifestOffset uint64
	ManifestSize   uint64
	FooterOffset   uint64
	Size           uint64
}

// Container is an immutable, verified view of a parsed SFX file. It borrows
// the ReaderAt supplied to OpenContainer; callers must keep that reader
// valid while using PayloadReader.
type Container struct {
	reader       io.ReaderAt
	footer       Footer
	manifest     Manifest
	manifestJSON []byte
	hasCert      bool
	certOffset   uint64
	certSize     uint64
}

func archMatchesPE(a Arch, machine uint16) error {
	switch a {
	case ArchAMD64:
		if machine == peMachineAMD64 {
			return nil
		}
	case ArchARM64:
		if machine == peMachineARM64 {
			return nil
		}
	}
	return fmt.Errorf("%w: target architecture does not match the PE machine", ErrArch)
}

func validateWriteMetadata(meta Metadata) error {
	if !meta.TargetArch.valid() {
		return fmt.Errorf("%w: unsupported target architecture", ErrArch)
	}
	if err := validateFactText("template buildId", meta.TemplateBuildID); err != nil {
		return err
	}
	if err := validateFactText("createdBy appVersion", meta.AppVersion); err != nil {
		return err
	}
	if err := validateFactText("createdBy engineBuildId", meta.EngineBuildID); err != nil {
		return err
	}
	return validateResources(meta.Resources)
}

func copyRangeTo(w io.Writer, r io.ReaderAt, size int64, off, n uint64) error {
	if _, ok := addWithinFile(off, n, size); !ok {
		return fmt.Errorf("%w: copy range exceeds file", ErrBounds)
	}
	if n == 0 {
		return nil
	}
	sr := io.NewSectionReader(r, int64(off), int64(n))
	buf := make([]byte, 64<<10)
	var copied uint64
	for {
		remaining := n - copied
		nr, err := sr.Read(buf)
		if nr < 0 || nr > len(buf) || uint64(nr) > remaining {
			return fmt.Errorf("%w: copy read returned invalid count", ErrIO)
		}
		if nr > 0 {
			if werr := writeAll(w, buf[:nr]); werr != nil {
				return werr
			}
			copied += uint64(nr)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: copy read failed", ErrIO)
		}
		if nr == 0 {
			return fmt.Errorf("%w: copy made no progress", ErrIO)
		}
	}
	if copied != n {
		return fmt.Errorf("%w: short copy", ErrIO)
	}
	return nil
}

// WriteContainer writes the unsigned container layout exactly once:
// template PE prefix, 7z payload, manifest, 112-byte footer. It never writes
// padding or a certificate table; external signing may append those after
// this call. The writer prescribes nothing about where w points; callers must
// use a private temporary file or stage and publish atomically.
//
// Metadata, template and the 7z payload signature are validated before any
// byte is written. A streaming read/write failure can leave a partial output;
// callers must discard it.
func WriteContainer(w io.Writer, template io.ReaderAt, templateSize int64, payload io.Reader, meta Metadata) (WriteResult, error) {
	var zero WriteResult
	if w == nil || template == nil || payload == nil {
		return zero, fmt.Errorf("%w: nil writer, template or payload", ErrIO)
	}
	if templateSize <= 0 {
		return zero, fmt.Errorf("%w: template size must be positive", ErrBounds)
	}
	if err := validateWriteMetadata(meta); err != nil {
		return zero, err
	}
	pe, err := parsePE(template, templateSize)
	if err != nil {
		return zero, err
	}
	if pe.certOffset != 0 || pe.certSize != 0 {
		return zero, fmt.Errorf("%w: template must not already contain a certificate table", ErrCertificate)
	}
	if pe.imageEnd != uint64(templateSize) {
		return zero, fmt.Errorf("%w: template must have no overlay after its PE image", ErrLayout)
	}
	if err := archMatchesPE(meta.TargetArch, pe.machine); err != nil {
		return zero, err
	}
	templateSHA, err := templateDigest(template, templateSize, uint64(templateSize), pe)
	if err != nil {
		return zero, err
	}
	var sig [6]byte
	sigRead := 0
	for sigRead < len(sig) {
		n, rerr := payload.Read(sig[sigRead:])
		if n < 0 || n > len(sig)-sigRead {
			return zero, fmt.Errorf("%w: payload read returned invalid count", ErrIO)
		}
		if n > 0 {
			sigRead += n
		}
		if sigRead == len(sig) {
			break
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return zero, fmt.Errorf("%w: can not read 7z payload signature", ErrIO)
		}
		if n == 0 {
			return zero, fmt.Errorf("%w: payload made no progress", ErrIO)
		}
	}
	if sigRead != len(sig) {
		return zero, fmt.Errorf("%w: can not read 7z payload signature", ErrIO)
	}
	if !bytes.Equal(sig[:], sevenZipSignature) {
		return zero, fmt.Errorf("%w: payload does not start with the 7z signature", ErrMalformed)
	}
	if uint64(templateSize) > maxFileBytes-FooterSize-MaxManifestBytes {
		return zero, fmt.Errorf("%w: template leaves no room for a payload", ErrBounds)
	}
	maxPayload := maxFileBytes - FooterSize - MaxManifestBytes - uint64(templateSize)
	if maxPayload < uint64(len(sig)) {
		return zero, fmt.Errorf("%w: template leaves no room for a payload", ErrBounds)
	}
	if err := copyRangeTo(w, template, templateSize, 0, uint64(templateSize)); err != nil {
		return zero, err
	}
	h := sha256.New()
	if err := writeAll(w, sig[:]); err != nil {
		return zero, err
	}
	_, _ = h.Write(sig[:])
	payloadLen := uint64(len(sig))
	buf := make([]byte, 64<<10)
	for {
		n, rerr := payload.Read(buf)
		if n < 0 || n > len(buf) {
			return zero, fmt.Errorf("%w: payload read returned invalid count", ErrIO)
		}
		if n > 0 {
			if uint64(n) > maxPayload-payloadLen {
				return zero, fmt.Errorf("%w: payload makes the container too large", ErrLimit)
			}
			payloadLen += uint64(n)
			_, _ = h.Write(buf[:n])
			if werr := writeAll(w, buf[:n]); werr != nil {
				return zero, werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return zero, fmt.Errorf("%w: payload read failed", ErrIO)
		}
		if n == 0 {
			return zero, fmt.Errorf("%w: payload made no progress", ErrIO)
		}
	}
	var payloadSHA [32]byte
	copy(payloadSHA[:], h.Sum(nil))
	resources := cloneResources(meta.Resources)
	manifest := Manifest{
		Schema:     ManifestSchema,
		Format:     Format7z,
		TargetArch: meta.TargetArch,
		Payload:    Payload{Size: payloadLen, SHA256: hexDigest(payloadSHA)},
		Template:   Template{SHA256: hexDigest(templateSHA), BuildID: meta.TemplateBuildID},
		CreatedBy:  Producer{AppVersion: meta.AppVersion, EngineBuildID: meta.EngineBuildID},
		Resources:  resources,
	}
	manifestJSON, err := EncodeManifest(manifest)
	if err != nil {
		return zero, err
	}
	manifestSHA := sha256.Sum256(manifestJSON)
	payloadOffset := uint64(templateSize)
	manifestOffset, ok := addU64(payloadOffset, payloadLen)
	if !ok {
		return zero, fmt.Errorf("%w: manifest offset overflows", ErrBounds)
	}
	footerOffset, ok := addU64(manifestOffset, uint64(len(manifestJSON)))
	if !ok {
		return zero, fmt.Errorf("%w: footer offset overflows", ErrBounds)
	}
	total, ok := addU64(footerOffset, FooterSize)
	if !ok || total > maxFileBytes {
		return zero, fmt.Errorf("%w: container size overflows", ErrBounds)
	}
	footer := Footer{
		Version:        FooterVersion,
		Flags:          0,
		PayloadOffset:  payloadOffset,
		PayloadSize:    payloadLen,
		ManifestOffset: manifestOffset,
		ManifestSize:   uint64(len(manifestJSON)),
		PayloadSHA256:  payloadSHA,
		ManifestSHA256: manifestSHA,
	}
	footerBytes, err := EncodeFooter(footer)
	if err != nil {
		return zero, err
	}
	if err := writeAll(w, manifestJSON); err != nil {
		return zero, err
	}
	if err := writeAll(w, footerBytes[:]); err != nil {
		return zero, err
	}
	return WriteResult{
		Manifest:       cloneManifest(manifest),
		ManifestJSON:   append([]byte(nil), manifestJSON...),
		Footer:         footer,
		TemplateSHA256: templateSHA,
		PayloadSHA256:  payloadSHA,
		ManifestSHA256: manifestSHA,
		PayloadOffset:  payloadOffset,
		PayloadSize:    payloadLen,
		ManifestOffset: manifestOffset,
		ManifestSize:   uint64(len(manifestJSON)),
		FooterOffset:   footerOffset,
		Size:           total,
	}, nil
}

func cloneResources(in []Resource) []Resource {
	if in == nil {
		return nil
	}
	out := make([]Resource, len(in))
	copy(out, in)
	return out
}

func checkFooterPlacement(f Footer, imageEnd, footerEnd uint64) error {
	if f.PayloadOffset != imageEnd {
		return fmt.Errorf("%w: payload does not start at the PE image end", ErrLayout)
	}
	if footerEnd < FooterSize {
		return fmt.Errorf("%w: footer is too close to the start of the file", ErrLayout)
	}
	manifestEnd, ok := addU64(f.ManifestOffset, f.ManifestSize)
	if !ok {
		return fmt.Errorf("%w: manifest range overflows", ErrBounds)
	}
	if manifestEnd != footerEnd-FooterSize {
		return fmt.Errorf("%w: manifest does not end at the footer", ErrLayout)
	}
	return nil
}

// OpenContainer verifies a complete SFX file structurally and cryptographically
// for integrity (not authenticity). It validates the PE32+ image, unsigned or
// signed footer placement, manifest schema and limits, 7z payload signature,
// architecture match and all SHA-256 digests. It streams the payload hash and
// never allocates the payload in memory. It performs no OS signature or trust
// check; HasEmbeddedCertificate is structural presence only.
func OpenContainer(r io.ReaderAt, size int64) (*Container, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrIO)
	}
	if size <= 0 {
		return nil, fmt.Errorf("%w: file size must be positive", ErrBounds)
	}
	fileSize := uint64(size)
	pe, err := parsePE(r, size)
	if err != nil {
		return nil, err
	}
	var footer Footer
	hasCert := false
	var certOffset, certSize uint64
	switch {
	case pe.certOffset == 0 && pe.certSize == 0:
		if fileSize < FooterSize {
			return nil, fmt.Errorf("%w: file is too small for a footer", ErrBounds)
		}
		footerEnd := fileSize
		var fb [FooterSize]byte
		if err := readAtExact(r, size, footerEnd-FooterSize, fb[:]); err != nil {
			return nil, err
		}
		footer, err = ParseFooter(fb[:])
		if err != nil {
			return nil, err
		}
		if err := checkFooterPlacement(footer, pe.imageEnd, footerEnd); err != nil {
			return nil, err
		}
	case pe.certOffset == 0 || pe.certSize == 0:
		return nil, fmt.Errorf("%w: Security Directory must have both offset and size or neither", ErrCertificate)
	default:
		if err := validateCertificateTable(r, size, pe); err != nil {
			return nil, err
		}
		hasCert = true
		certOffset = pe.certOffset
		certSize = pe.certSize
		found := false
		for pad := uint64(0); pad <= 7; pad++ {
			if certOffset < pad || certOffset-pad < FooterSize {
				continue
			}
			footerEnd := certOffset - pad
			var fb [FooterSize]byte
			if err := readAtExact(r, size, footerEnd-FooterSize, fb[:]); err != nil {
				continue
			}
			f, perr := ParseFooter(fb[:])
			if perr != nil {
				continue
			}
			if err := zeroRange(r, size, footerEnd, certOffset); err != nil {
				continue
			}
			if err := checkFooterPlacement(f, pe.imageEnd, footerEnd); err != nil {
				continue
			}
			if found {
				return nil, fmt.Errorf("%w: ambiguous footer before certificate table", ErrLayout)
			}
			found = true
			footer = f
		}
		if !found {
			return nil, fmt.Errorf("%w: no valid footer before the certificate table", ErrLayout)
		}
	}
	manifestSize := int(footer.ManifestSize)
	manifestJSON := make([]byte, manifestSize)
	if err := readAtExact(r, size, footer.ManifestOffset, manifestJSON); err != nil {
		return nil, err
	}
	if sha256.Sum256(manifestJSON) != footer.ManifestSHA256 {
		return nil, fmt.Errorf("%w: manifest digest does not match the footer", ErrHash)
	}
	manifest, err := ParseManifest(manifestJSON)
	if err != nil {
		return nil, err
	}
	if manifest.Payload.Size != footer.PayloadSize || !digestMatchesText(footer.PayloadSHA256, manifest.Payload.SHA256) {
		return nil, fmt.Errorf("%w: manifest and footer payload facts disagree", ErrHash)
	}
	if err := archMatchesPE(manifest.TargetArch, pe.machine); err != nil {
		return nil, err
	}
	templateSHA, err := templateDigest(r, size, footer.PayloadOffset, pe)
	if err != nil {
		return nil, err
	}
	if !digestMatchesText(templateSHA, manifest.Template.SHA256) {
		return nil, fmt.Errorf("%w: template digest does not match the manifest", ErrHash)
	}
	if footer.PayloadSize < uint64(len(sevenZipSignature)) {
		return nil, fmt.Errorf("%w: payload is too short for a 7z signature", ErrMalformed)
	}
	var sig [6]byte
	if err := readAtExact(r, size, footer.PayloadOffset, sig[:]); err != nil {
		return nil, err
	}
	if !bytes.Equal(sig[:], sevenZipSignature) {
		return nil, fmt.Errorf("%w: payload does not start with the 7z signature", ErrMalformed)
	}
	payloadSHA, err := hashRange(r, size, footer.PayloadOffset, footer.PayloadSize)
	if err != nil {
		return nil, err
	}
	if payloadSHA != footer.PayloadSHA256 {
		return nil, fmt.Errorf("%w: payload digest does not match the footer", ErrHash)
	}
	return &Container{
		reader:       r,
		footer:       footer,
		manifest:     cloneManifest(manifest),
		manifestJSON: append([]byte(nil), manifestJSON...),
		hasCert:      hasCert,
		certOffset:   certOffset,
		certSize:     certSize,
	}, nil
}

func align8(n uint64) (uint64, bool) {
	if n > ^uint64(0)-7 {
		return 0, false
	}
	return (n + 7) &^ 7, true
}

func validateCertificateTable(r io.ReaderAt, size int64, pe peInfo) error {
	fileSize := uint64(size)
	if pe.certOffset == 0 || pe.certSize == 0 {
		return fmt.Errorf("%w: incomplete certificate table", ErrCertificate)
	}
	if pe.certOffset%8 != 0 {
		return fmt.Errorf("%w: certificate table is not 8-byte aligned", ErrCertificate)
	}
	if pe.certSize < 8 || pe.certSize > MaxCertificateTableBytes {
		return fmt.Errorf("%w: certificate table size is outside limits", ErrCertificate)
	}
	if pe.certOffset < pe.imageEnd {
		return fmt.Errorf("%w: certificate table overlaps the PE image", ErrCertificate)
	}
	certEnd, ok := addU64(pe.certOffset, pe.certSize)
	if !ok || certEnd != fileSize {
		return fmt.Errorf("%w: certificate table must end at EOF", ErrCertificate)
	}
	off := pe.certOffset
	remaining := pe.certSize
	entries := 0
	for remaining > 0 {
		if remaining < 8 {
			return fmt.Errorf("%w: truncated WIN_CERTIFICATE header", ErrCertificate)
		}
		var hdr [8]byte
		if err := readAtExact(r, size, off, hdr[:]); err != nil {
			return err
		}
		dwLength := uint64(binary.LittleEndian.Uint32(hdr[0:4]))
		revision := binary.LittleEndian.Uint16(hdr[4:6])
		certType := binary.LittleEndian.Uint16(hdr[6:8])
		if dwLength < 8 {
			return fmt.Errorf("%w: WIN_CERTIFICATE length is too small", ErrCertificate)
		}
		aligned, ok := align8(dwLength)
		if !ok || aligned > remaining {
			return fmt.Errorf("%w: WIN_CERTIFICATE length exceeds the table", ErrCertificate)
		}
		if revision != 0x0100 && revision != 0x0200 {
			return fmt.Errorf("%w: unsupported WIN_CERTIFICATE revision", ErrCertificate)
		}
		if certType != 0x0002 {
			return fmt.Errorf("%w: certificate entry is not PKCS signed data", ErrCertificate)
		}
		entries++
		if entries > MaxCertificateEntries {
			return fmt.Errorf("%w: too many certificate entries", ErrLimit)
		}
		if aligned > dwLength {
			padOff, ok := addU64(off, dwLength)
			if !ok {
				return fmt.Errorf("%w: certificate padding offset overflows", ErrCertificate)
			}
			if err := zeroRange(r, size, padOff, off+aligned); err != nil {
				if errors.Is(err, ErrIO) {
					return err
				}
				return fmt.Errorf("%w: non-zero certificate entry padding", ErrCertificate)
			}
		}
		off += aligned
		remaining -= aligned
	}
	if entries == 0 {
		return fmt.Errorf("%w: empty certificate table", ErrCertificate)
	}
	return nil
}

// Footer returns the parsed footer.
func (c *Container) Footer() Footer {
	if c == nil {
		return Footer{}
	}
	return c.footer
}

// Manifest returns a deep copy of the parsed manifest.
func (c *Container) Manifest() Manifest {
	if c == nil {
		return Manifest{}
	}
	return cloneManifest(c.manifest)
}

// ManifestJSON returns a copy of the exact manifest bytes covered by the
// footer digest.
func (c *Container) ManifestJSON() []byte {
	if c == nil {
		return nil
	}
	return append([]byte(nil), c.manifestJSON...)
}

// PayloadReader returns a bounded reader over the 7z payload bytes. The reader
// borrows the ReaderAt supplied to OpenContainer. It may be called repeatedly;
// each call returns a fresh SectionReader.
func (c *Container) PayloadReader() *io.SectionReader {
	if c == nil || c.reader == nil {
		return nil
	}
	return io.NewSectionReader(c.reader, int64(c.footer.PayloadOffset), int64(c.footer.PayloadSize))
}

// HasEmbeddedCertificate reports only that a structurally valid Authenticode
// attribute-certificate table is embedded at EOF. It does NOT verify a
// signature chain or establish identity; OS trust verification is a separate
// caller decision.
func (c *Container) HasEmbeddedCertificate() bool {
	return c != nil && c.hasCert
}

// CertificateRange returns the embedded certificate table file offset/size.
// ok is false for unsigned containers. Range presence is not authenticity.
func (c *Container) CertificateRange() (offset, size uint64, ok bool) {
	if c == nil || !c.hasCert {
		return 0, 0, false
	}
	return c.certOffset, c.certSize, true
}
