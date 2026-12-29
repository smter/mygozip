//go:build !windows

package main

import (
	"fmt"
	"os"
)

// The self-extracting archive host is a Windows GUI executable. This stub only
// lets non-Windows hosts compile the package; it is never a product SFX.
func main() {
	fmt.Fprintln(os.Stderr, "MyGoZip SFX host is a Windows executable; this build is not runnable on this platform.")
	os.Exit(2)
}
