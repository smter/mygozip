package sfxformat

const (
	// ManifestSchema is the only manifest schema understood by this version.
	ManifestSchema = "mygozip.sfx.manifest.v1"
	// Format7z is the only payload format. Codec names are not formats.
	Format7z = "7z"

	// FooterMagic, FooterVersion and FooterSize define the fixed footer.
	FooterMagic   = "MGSFX001"
	FooterVersion = 1
	FooterSize    = 112
	// MaxManifestBytes is the hard manifest bound from the SFX design.
	MaxManifestBytes = 64 << 10

	// Resource catalogue bounds.
	MaxResourceNameBytes      = 240
	MaxResourcePathComponents = 8
	MaxResourceBytes          = 256 << 20
	MaxResourcesTotalBytes    = 512 << 20
	MaxWorkerResources        = 1
	MaxCoreResources          = 1
	MaxSupportResources       = 4
	MaxLicenseResources       = 16
	MaxResources              = 22
	MaxTextBytes              = 128

	// Embedded Authenticode attribute-certificate table bounds.
	MaxCertificateTableBytes = 16 << 20
	MaxCertificateEntries    = 16
)

const (
	// maxFileBytes is the largest byte offset representable by the int64
	// ReaderAt/Writer APIs used by this package.
	maxFileBytes uint64 = 1<<63 - 1

	// PE structural bounds.
	maxPESections = 256

	// Strict JSON parser bounds.
	maxJSONDepth      = 6
	maxJSONObjectKeys = 16
	maxJSONArrayItems = 64
)

const (
	peMachineAMD64  uint16 = 0x8664
	peMachineARM64  uint16 = 0xaa64
	peMagicPE32Plus uint16 = 0x20b
)
