package sfxformat

import (
	"encoding/binary"
	"fmt"
	"io"
	"sort"
)

type peInfo struct {
	machine              uint16
	imageEnd             uint64
	optionalHeaderOffset uint64
	checksumOffset       uint64
	securityDirOffset    uint64
	certOffset           uint64
	certSize             uint64
}

// parsePE validates the PE32+ subset needed by the SFX container and returns
// the exact raw-data image end (including every raw section, such as Go
// symbol and debug sections). No overlay is assumed: the image end is the end
// of the last raw section or SizeOfHeaders, whichever is larger.
func parsePE(r io.ReaderAt, size int64) (peInfo, error) {
	var p peInfo
	if r == nil {
		return p, fmt.Errorf("%w: nil reader", ErrIO)
	}
	if size <= 0 {
		return p, fmt.Errorf("%w: file size must be positive", ErrBounds)
	}
	total := uint64(size)
	var dos [64]byte
	if err := readAtExact(r, size, 0, dos[:]); err != nil {
		return p, err
	}
	if dos[0] != 'M' || dos[1] != 'Z' {
		return p, fmt.Errorf("%w: missing MZ signature", ErrMalformed)
	}
	lfanew := uint64(binary.LittleEndian.Uint32(dos[0x3c:0x40]))
	if lfanew < 0x40 {
		return p, fmt.Errorf("%w: invalid PE header offset", ErrMalformed)
	}
	peEnd, ok := addU64(lfanew, 24)
	if !ok || peEnd > total {
		return p, fmt.Errorf("%w: PE header out of bounds", ErrBounds)
	}
	var peHdr [24]byte
	if err := readAtExact(r, size, lfanew, peHdr[:]); err != nil {
		return p, err
	}
	if peHdr[0] != 'P' || peHdr[1] != 'E' || peHdr[2] != 0 || peHdr[3] != 0 {
		return p, fmt.Errorf("%w: missing PE signature", ErrMalformed)
	}
	p.machine = binary.LittleEndian.Uint16(peHdr[4:6])
	if p.machine != peMachineAMD64 && p.machine != peMachineARM64 {
		return p, fmt.Errorf("%w: PE machine is not amd64 or arm64", ErrArch)
	}
	numSections := uint64(binary.LittleEndian.Uint16(peHdr[6:8]))
	optSize := uint64(binary.LittleEndian.Uint16(peHdr[20:22]))
	chars := binary.LittleEndian.Uint16(peHdr[22:24])
	if chars&0x0002 == 0 || chars&0x2000 != 0 || chars&0x0100 != 0 {
		return p, fmt.Errorf("%w: PE must be a 64-bit executable image", ErrMalformed)
	}
	if numSections == 0 {
		return p, fmt.Errorf("%w: PE has no sections", ErrMalformed)
	}
	if numSections > maxPESections {
		return p, fmt.Errorf("%w: too many PE sections", ErrLimit)
	}
	if optSize < 152 {
		return p, fmt.Errorf("%w: PE optional header is too small", ErrMalformed)
	}
	optOff, ok := addU64(lfanew, 24)
	if !ok {
		return p, fmt.Errorf("%w: optional header offset overflows", ErrBounds)
	}
	optEnd, ok := addU64(optOff, optSize)
	if !ok || optEnd > total {
		return p, fmt.Errorf("%w: optional header out of bounds", ErrBounds)
	}
	var opt [152]byte
	if err := readAtExact(r, size, optOff, opt[:]); err != nil {
		return p, err
	}
	if binary.LittleEndian.Uint16(opt[0:2]) != peMagicPE32Plus {
		return p, fmt.Errorf("%w: PE optional header is not PE32+", ErrArch)
	}
	numDirs := uint64(binary.LittleEndian.Uint32(opt[108:112]))
	dirsBytes, ok := mulU64(numDirs, 8)
	if !ok {
		return p, fmt.Errorf("%w: data directory size overflows", ErrBounds)
	}
	dirsEnd, ok := addU64(112, dirsBytes)
	if !ok || dirsEnd > optSize {
		return p, fmt.Errorf("%w: data directories exceed optional header", ErrMalformed)
	}
	if numDirs < 5 {
		return p, fmt.Errorf("%w: PE lacks a Security Directory entry", ErrMalformed)
	}
	sizeOfHeaders := uint64(binary.LittleEndian.Uint32(opt[60:64]))
	if sizeOfHeaders == 0 || sizeOfHeaders > total {
		return p, fmt.Errorf("%w: invalid PE SizeOfHeaders", ErrMalformed)
	}
	secTableBytes, ok := mulU64(numSections, 40)
	if !ok {
		return p, fmt.Errorf("%w: section table size overflows", ErrBounds)
	}
	headerEnd, ok := addU64(optEnd, secTableBytes)
	if !ok || headerEnd > total {
		return p, fmt.Errorf("%w: section table out of bounds", ErrBounds)
	}
	if sizeOfHeaders < headerEnd {
		return p, fmt.Errorf("%w: SizeOfHeaders overlaps the section table", ErrMalformed)
	}
	imageEnd := sizeOfHeaders
	ranges := make([][2]uint64, 0, numSections)
	for i := uint64(0); i < numSections; i++ {
		var sh [40]byte
		off, ok := addU64(optEnd, mul64Unchecked(i, 40))
		if !ok {
			return p, fmt.Errorf("%w: section header offset overflows", ErrBounds)
		}
		if err := readAtExact(r, size, off, sh[:]); err != nil {
			return p, err
		}
		rawSize := uint64(binary.LittleEndian.Uint32(sh[16:20]))
		rawPtr := uint64(binary.LittleEndian.Uint32(sh[20:24]))
		if rawSize == 0 {
			continue
		}
		if rawPtr < sizeOfHeaders || rawPtr > total {
			return p, fmt.Errorf("%w: section raw data starts outside the image", ErrMalformed)
		}
		rawEnd, ok := addU64(rawPtr, rawSize)
		if !ok || rawEnd > total {
			return p, fmt.Errorf("%w: section raw data out of bounds", ErrBounds)
		}
		ranges = append(ranges, [2]uint64{rawPtr, rawEnd})
		if rawEnd > imageEnd {
			imageEnd = rawEnd
		}
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i][0] == ranges[j][0] {
			return ranges[i][1] < ranges[j][1]
		}
		return ranges[i][0] < ranges[j][0]
	})
	for i := 1; i < len(ranges); i++ {
		if ranges[i][0] < ranges[i-1][1] {
			return p, fmt.Errorf("%w: PE sections overlap", ErrMalformed)
		}
	}
	if imageEnd > total {
		return p, fmt.Errorf("%w: PE image end exceeds file", ErrBounds)
	}
	p.imageEnd = imageEnd
	p.optionalHeaderOffset = optOff
	p.checksumOffset = optOff + 64
	p.securityDirOffset = optOff + 144
	p.certOffset = uint64(binary.LittleEndian.Uint32(opt[144:148]))
	p.certSize = uint64(binary.LittleEndian.Uint32(opt[148:152]))
	return p, nil
}

func mulU64(a, b uint64) (uint64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a > ^uint64(0)/b {
		return 0, false
	}
	return a * b, true
}

func mul64Unchecked(a, b uint64) uint64 {
	return a * b
}
