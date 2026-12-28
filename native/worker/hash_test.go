package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashDisplayHex(t *testing.T) {
	if got := hashDisplayHex([]byte{0xc2, 0x41, 0x24, 0x35}); got != "352441C2" {
		t.Errorf("<=8 byte display = %q, want 352441C2", got)
	}
	if got := hashDisplayHex([]byte{0x27, 0x76, 0x27, 0x1a, 0x4a, 0x09, 0xd8, 0x2c}); got != "2CD8094A1A277627" {
		t.Errorf("8 byte display = %q, want 2CD8094A1A277627", got)
	}
	long := []byte{0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xaa}
	if got := hashDisplayHex(long); got != "abcdef0123456789aa" {
		t.Errorf(">8 byte display = %q, want lowercase original order", got)
	}
	if got := hashDisplayHex(nil); got != "" {
		t.Errorf("empty display = %q", got)
	}
}

func TestResolveHashAlgorithms(t *testing.T) {
	caps := Capabilities{Hashers: []hasherInfo{{Name: "SHA256", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}, {Name: "BROKEN", DigestSize: 0}}}
	got, err := resolveHashAlgorithms(caps, []string{"sha256", "CRC32"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got) != 2 || got[0].Name != "SHA256" || got[0].DigestSize != 32 || got[1].Name != "CRC32" || got[1].DigestSize != 4 {
		t.Fatalf("resolved = %+v", got)
	}
	for _, tc := range []struct {
		name      string
		requested []string
		want      error
	}{
		{"empty", nil, errHashInvalid},
		{"duplicate", []string{"SHA256", "sha256"}, errHashInvalid},
		{"unknown", []string{"MD5"}, errHashUnsupported},
		{"broken hasher", []string{"BROKEN"}, errHashUnsupported},
	} {
		if _, err := resolveHashAlgorithms(caps, tc.requested); !errors.Is(err, tc.want) {
			t.Errorf("%s error = %v, want %v", tc.name, err, tc.want)
		}
	}
}

type hashVectors map[string]map[string]string

func loadHashVectors(t *testing.T) hashVectors {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "native", "hash", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var out hashVectors
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	return out
}

func TestHashProtocolVectorsAndFailures(t *testing.T) {
	w := startWorker(t)
	ack := handshake(t, w)
	for _, name := range []string{"BLAKE2sp", "CRC32", "CRC64", "SHA1", "SHA256", "SHA3-224", "SHA3-256", "SHA3-384", "SHA3-512", "SHAKE128", "SHAKE256", "SHAKE128-256", "SHAKE256-512", "SHA384", "SHA512", "SHA512-224", "SHA512-256"} {
		if hasHasher(ack.m.Capabilities, name) == nil {
			t.Fatalf("runtime hasher %s missing from hello capabilities: %+v", name, ack.m.Capabilities.Hashers)
		}
	}
	vectors := loadHashVectors(t)
	dir := t.TempDir()
	large := make([]byte, 0, 1048593)
	for i := 0; i < 4096; i++ {
		for b := 0; b < 256; b++ {
			large = append(large, byte(b))
		}
	}
	for b := 0; b < 17; b++ {
		large = append(large, byte(b))
	}
	inputs := map[string]string{}
	for _, label := range []string{"abc", "empty", "large"} {
		p := filepath.Join(dir, label+".bin")
		var data []byte
		switch label {
		case "abc":
			data = []byte("abc")
		case "large":
			data = large
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		inputs[label] = p
	}
	id := uint64(1)
	w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{inputs["abc"], inputs["empty"], inputs["large"]}, Algorithms: []string{"SHA256", "SHA1", "CRC32", "CRC64"}})
	res := w.finish(t, nil)
	if res.done.m.Type != "done" || res.done.m.Status != "ok" {
		t.Fatalf("vector response = %s", res.done.raw)
	}
	var done doneMsg
	if err := json.Unmarshal(res.done.raw, &done); err != nil {
		t.Fatalf("decode done: %v", err)
	}
	if len(done.Hashes) != 3 || len(done.HashFailures) != 0 {
		t.Fatalf("hashes=%d failures=%d", len(done.Hashes), len(done.HashFailures))
	}
	byPath := map[string]hashFileResult{}
	for _, f := range done.Hashes {
		byPath[f.Path] = f
	}
	for _, label := range []string{"abc", "empty", "large"} {
		f, ok := byPath[inputs[label]]
		if !ok {
			t.Fatalf("%s result missing", label)
		}
		for _, d := range f.Digests {
			if want := vectors[label][d.Algorithm]; d.Hex != want {
				t.Errorf("%s/%s = %q, want %q", label, d.Algorithm, d.Hex, want)
			}
		}
	}

	// Empty algorithms and unknown algorithms reject the request, never
	// substituting a default; the worker stays alive.
	id++
	w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{inputs["abc"]}})
	res = w.finish(t, nil)
	if res.done.m.Type != "error" || res.done.m.Code != "invalidRequest" {
		t.Fatalf("empty algorithms = %s", res.done.raw)
	}
	requireAlive(t, w, &id)
	id++
	w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{inputs["abc"]}, Algorithms: []string{"NO-SUCH-HASH"}})
	res = w.finish(t, nil)
	if res.done.m.Type != "error" || res.done.m.Code != "unsupported" {
		t.Fatalf("unknown algorithm = %s", res.done.raw)
	}
	requireAlive(t, w, &id)
	// MD5 is supplied by the extra hasher module. A live runtime must execute
	// it; a runtime without it keeps MD5 unsupported.
	if hasHasher(ack.m.Capabilities, "MD5") != nil {
		id++
		w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{inputs["abc"]}, Algorithms: []string{"MD5"}})
		res = w.finish(t, nil)
		if res.done.m.Type != "done" || res.done.m.Status != "ok" {
			t.Fatalf("MD5 response = %s", res.done.raw)
		}
		done = doneMsg{}
		if err := json.Unmarshal(res.done.raw, &done); err != nil {
			t.Fatalf("decode MD5 done: %v", err)
		}
		if len(done.Hashes) != 1 || len(done.HashFailures) != 0 || len(done.Hashes[0].Digests) != 1 {
			t.Fatalf("MD5 hashes = %+v", done)
		}
		// MD5("abc") known vector from the independent 47-hasher oracle.
		if got := done.Hashes[0].Digests[0]; got.Algorithm != "MD5" || got.DigestSize != 16 || got.Hex != "900150983cd24fb0d6963f7d28e17f72" {
			t.Fatalf("MD5 digest = %+v", got)
		}
		requireAlive(t, w, &id)
	} else {
		id++
		w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{inputs["abc"]}, Algorithms: []string{"MD5"}})
		res = w.finish(t, nil)
		if res.done.m.Type != "error" || res.done.m.Code != "unsupported" {
			t.Fatalf("deferred MD5 = %s", res.done.raw)
		}
		requireAlive(t, w, &id)
	}

	// Recursive walk: real files are hashed; symlinks are per-item failures and
	// never followed; results are deterministic sorted walk order.
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(tree, "a.txt"), filepath.Join(tree, "sub", "b.txt"), filepath.Join(outside, "secret.txt")} {
		if err := os.WriteFile(p, []byte("hash-test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(tree, "link.txt")); err != nil {
		t.Fatal(err)
	}
	id++
	w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{tree}, Algorithms: []string{"SHA256"}, Recursive: true})
	res = w.finish(t, nil)
	if res.done.m.Type != "done" || res.done.m.Status != "ok" {
		t.Fatalf("recursive response = %s", res.done.raw)
	}
	done = doneMsg{}
	if err := json.Unmarshal(res.done.raw, &done); err != nil {
		t.Fatalf("decode recursive: %v", err)
	}
	var gotPaths []string
	for _, f := range done.Hashes {
		gotPaths = append(gotPaths, f.Path)
		if strings.Contains(f.Path, "secret") || strings.Contains(f.Path, "link") {
			t.Errorf("symlinked target was hashed: %s", f.Path)
		}
	}
	wantPaths := []string{filepath.Join(tree, "a.txt"), filepath.Join(tree, "sub", "b.txt")}
	if strings.Join(gotPaths, "|") != strings.Join(wantPaths, "|") {
		t.Errorf("recursive hash order = %v, want %v", gotPaths, wantPaths)
	}
	if len(done.HashFailures) != 1 || done.HashFailures[0].Path != filepath.Join(tree, "link.txt") || done.HashFailures[0].Code != "unsafePath" {
		t.Errorf("recursive hash failures = %+v", done.HashFailures)
	}
	// A directory without recursive mode is a per-item failure, not a walk.
	id++
	w.send(t, hashMsg{Type: "hash", ID: id, Inputs: []string{tree}, Algorithms: []string{"SHA256"}})
	res = w.finish(t, nil)
	if res.done.m.Type != "done" || res.done.m.Status != "ok" {
		t.Fatalf("non-recursive directory response = %s", res.done.raw)
	}
	done = doneMsg{}
	if err := json.Unmarshal(res.done.raw, &done); err != nil {
		t.Fatalf("decode non-recursive: %v", err)
	}
	if len(done.Hashes) != 0 || len(done.HashFailures) != 1 || done.HashFailures[0].Code != "invalidInput" {
		t.Errorf("non-recursive directory result = hashes %+v failures %+v", done.Hashes, done.HashFailures)
	}
}
