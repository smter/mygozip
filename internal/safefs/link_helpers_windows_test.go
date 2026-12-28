//go:build windows

package safefs

import (
	"fmt"
	"os"
	"os/exec"
)

func platformSymlink(target, link string, dir bool) error {
	err := os.Symlink(target, link)
	if err == nil || !dir {
		return err
	}
	out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if jerr != nil {
		return fmt.Errorf("symlink: %v; junction: %v (%s)", err, jerr, out)
	}
	return nil
}
