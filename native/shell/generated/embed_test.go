package generated

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"mygozip/internal/integrationmac"
	"mygozip/internal/integrationwin"
)

func TestEmbeddedShellMenuMatchesCommittedFile(t *testing.T) {
	onDisk, err := os.ReadFile("shell-menu.json")
	if err != nil {
		t.Fatalf("read committed shell-menu.json: %v", err)
	}
	if !bytes.Equal(ShellMenuJSON(), onDisk) {
		t.Fatalf("embedded shell menu differs from the committed shell-menu.json")
	}
	mutated := ShellMenuJSON()
	mutated[0] ^= 0xff
	if bytes.Equal(ShellMenuJSON(), mutated) {
		t.Fatalf("ShellMenuJSON returned shared backing bytes")
	}
}

func TestEmbeddedShellMenuParsesForWindowsAdapter(t *testing.T) {
	if _, err := integrationwin.ParseGeneratedManifest(ShellMenuJSON()); err != nil {
		t.Fatalf("embedded shell menu is not a valid generated manifest: %v", err)
	}
}

func TestEmbeddedShellMenuParsesForMacAdapter(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "MyGoZip.app")
	if _, err := integrationmac.New(integrationmac.Config{
		BundlePath: bundle,
		Manifest:   ShellMenuJSON(),
	}, integrationmac.Deps{HomeDir: t.TempDir()}); err != nil {
		t.Fatalf("embedded shell menu is not a valid generated manifest for the macOS adapter: %v", err)
	}
}
