package main

// nativeBackend is the platform seam behind the worker protocol. The macOS
// implementation is engine_darwin.go (cgo around the NanaZip C ABI). A future
// Windows adapter can implement the same interface in pure Go behind the same
// frames, password prompts and cancel semantics without cgo.
type nativeBackend interface {
	init(moduleDir string) error
	abiVersion() uint32
	capabilities() Capabilities
	inspect(path string, bridge Bridge) (*ArchiveInfo, error)
	test(path string, bridge Bridge) (Result, error)
	extract(path, destination string, bridge Bridge) (Result, error)
	create(opts CreateOptions, bridge Bridge) Result
}

var platformBackend nativeBackend = newPlatformBackend()

func Init(moduleDir string) error { return platformBackend.init(moduleDir) }

func engineABIVersion() uint32 { return platformBackend.abiVersion() }

func CapabilitiesSnapshot() Capabilities { return platformBackend.capabilities() }

func Inspect(path string, bridge Bridge) (*ArchiveInfo, error) {
	return platformBackend.inspect(path, bridge)
}

func TestArchive(path string, bridge Bridge) (Result, error) {
	return platformBackend.test(path, bridge)
}

func Extract(path, destination string, bridge Bridge) (Result, error) {
	return platformBackend.extract(path, destination, bridge)
}

func Create(opts CreateOptions, bridge Bridge) Result {
	return platformBackend.create(opts, bridge)
}
