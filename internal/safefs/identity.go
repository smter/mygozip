package safefs

import (
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
)

// FileIdentity is the stable identity of an opened file or directory:
// st_dev plus st_ino on Unix, volume serial number plus the 128-bit file ID
// on Windows. It is comparable and safe to send over the worker protocol.
type FileIdentity struct {
	Volume uint64
	ID     [16]byte
}

// String returns the stable text form v1:<16 hex volume>:<32 hex id>.
func (id FileIdentity) String() string {
	return "v1:" + hex.EncodeToString(volumeBytes(id.Volume)) + ":" + hex.EncodeToString(id.ID[:])
}

func volumeBytes(volume uint64) []byte {
	var b [8]byte
	for i := 7; i >= 0; i-- {
		b[i] = byte(volume)
		volume >>= 8
	}
	return b[:]
}

func (id FileIdentity) isZero() bool {
	return id == FileIdentity{}
}

// ParseFileIdentity parses the stable text form produced by [FileIdentity.String].
func ParseFileIdentity(s string) (FileIdentity, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 || parts[0] != "v1" || len(parts[1]) != 16 || len(parts[2]) != 32 {
		return FileIdentity{}, fail("parse identity", "", ErrInvalidIdentity, nil)
	}
	volume, err := strconv.ParseUint(parts[1], 16, 64)
	if err != nil {
		return FileIdentity{}, fail("parse identity", "", ErrInvalidIdentity, nil)
	}
	raw, err := hex.DecodeString(parts[2])
	if err != nil || len(raw) != 16 {
		return FileIdentity{}, fail("parse identity", "", ErrInvalidIdentity, nil)
	}
	var id FileIdentity
	id.Volume = volume
	copy(id.ID[:], raw)
	return id, nil
}

// MarshalText implements encoding.TextMarshaler.
func (id FileIdentity) MarshalText() ([]byte, error) {
	return []byte(id.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (id *FileIdentity) UnmarshalText(text []byte) error {
	parsed, err := ParseFileIdentity(string(text))
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// MarshalJSON encodes the identity as its stable text string.
func (id FileIdentity) MarshalJSON() ([]byte, error) {
	return json.Marshal(id.String())
}

// UnmarshalJSON decodes the stable text string.
func (id *FileIdentity) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fail("parse identity", "", ErrInvalidIdentity, nil)
	}
	parsed, err := ParseFileIdentity(s)
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}
