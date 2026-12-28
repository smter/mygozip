package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedSourceManifestMatchesFiles(t *testing.T) {
	var source sourceManifest
	if err := json.Unmarshal(sourceManifestJSON, &source); err != nil {
		t.Fatalf("embedded manifest: %v", err)
	}
	if source.ProtocolVersion != protocolVersion {
		t.Fatalf("protocol = %d, want %d", source.ProtocolVersion, protocolVersion)
	}
	if source.ABIVersion != engineABIVersion() {
		t.Fatalf("abi = %d, engine abi = %d", source.ABIVersion, engineABIVersion())
	}
	if source.Upstream.Tag != expectedUpstreamTag || source.Upstream.Commit != expectedUpstreamCommit {
		t.Fatalf("upstream = %+v", source.Upstream)
	}
	if len(source.Patches) != 2 {
		t.Fatalf("patches = %d, want 2", len(source.Patches))
	}
	for _, p := range source.Patches {
		data, err := os.ReadFile(filepath.Join("..", p.File))
		if err != nil {
			t.Fatalf("read %s: %v", p.File, err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != p.SHA256 {
			t.Fatalf("%s sha256 = %s, manifest says %s", p.File, got, p.SHA256)
		}
	}
}
