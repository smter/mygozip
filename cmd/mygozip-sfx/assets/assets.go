// Package assets embeds the fixed SFX host runtime tree (worker, Core,
// optional support DLLs, licenses and engine-build.json) and the separate
// license/notices tree shown by the host.
//
// A source checkout contains only embed/PLACEHOLDER and notices/PLACEHOLDER so
// the package compiles; a host template built without real runtime assets is
// rejected at runtime. native/sfx/build-sfx-host.sh replaces both directories
// in a private tmp source copy with the pinned, hash-verified assets and the
// tracked license texts before building.
package assets

import (
	"embed"
	"errors"
	"io/fs"
)

//go:embed all:embed
var embedded embed.FS

//go:embed all:notices
var embeddedNotices embed.FS

// Runtime returns the embedded runtime tree rooted at the module directory.
// Notices are embedded separately and are not part of the runtime resources
// or the engine-build.json artifact set.
func Runtime() fs.FS {
	sub, err := fs.Sub(embedded, "embed")
	if err != nil {
		return nil
	}
	return sub
}

// Notices returns the embedded license/notices tree of the built host.
func Notices() fs.FS {
	sub, err := fs.Sub(embeddedNotices, "notices")
	if err != nil {
		return nil
	}
	return sub
}

// NoticesText returns the generated NOTICES.txt index. A source checkout
// embeds only the notices placeholder, so this returns an error there.
func NoticesText() (string, error) {
	fsys := Notices()
	if fsys == nil {
		return "", errors.New("license notices are not embedded")
	}
	data, err := fs.ReadFile(fsys, "NOTICES.txt")
	if err != nil {
		return "", err
	}
	return string(data), nil
}
