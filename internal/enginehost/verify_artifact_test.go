package enginehost

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"mygozip/internal/archive"
	"mygozip/internal/safefs"
)

func vRel(t *testing.T, raw string) safefs.RelativePath {
	t.Helper()
	rel, err := safefs.ParseRelativePath(raw)
	if err != nil {
		t.Fatalf("ParseRelativePath(%q): %v", raw, err)
	}
	return rel
}

func vApproved(t *testing.T, index uint32, path string, kind safefs.OutputKind, link string) guardedEntry {
	t.Helper()
	return guardedEntry{Index: index, Path: vRel(t, path), Kind: kind, LinkTarget: link}
}

func vRaw(index uint32, path string, dir bool, size uint64, crc uint32, hasCRC, hasSize bool, link string) rawItem {
	return rawItem{Index: index, Path: path, IsDirectory: dir, Size: size, CRC: crc, HasCRC: hasCRC, HasSize: hasSize, LinkTarget: link}
}

func vTree(entries ...stagedEntry) *stagedTree {
	tree := &stagedTree{Entries: make(map[string]stagedEntry, len(entries))}
	for _, e := range entries {
		tree.Entries[e.Path] = e
		switch e.Kind {
		case safefs.OutputFile:
			tree.Files++
		case safefs.OutputSymlink:
			tree.Links++
		case safefs.OutputDir:
			tree.Dirs++
		}
	}
	return tree
}

func TestVerifyExtractTreeAcceptsVerifiedTree(t *testing.T) {
	approved := []guardedEntry{
		vApproved(t, 0, "in", safefs.OutputDir, ""),
		vApproved(t, 1, "in/file.txt", safefs.OutputFile, ""),
		vApproved(t, 2, "in/link.txt", safefs.OutputSymlink, "file.txt"),
	}
	raw := map[uint32]rawItem{
		0: vRaw(0, "in/", true, 0, 0, false, true, ""),
		1: vRaw(1, "in/file.txt", false, 5, 0x3610a686, true, true, ""),
		2: vRaw(2, "in/link.txt", false, 8, 0, false, true, "file.txt"),
	}
	tree := vTree(
		stagedEntry{Path: "in", Kind: safefs.OutputDir},
		stagedEntry{Path: "in/file.txt", Kind: safefs.OutputFile, Size: 5, CRC32: 0x3610a686},
		stagedEntry{Path: "in/link.txt", Kind: safefs.OutputSymlink, LinkTarget: "file.txt"},
	)
	bytes, needTest, err := verifyExtractTree(approved, raw, tree)
	if err != nil {
		t.Fatalf("verifyExtractTree: %v", err)
	}
	if bytes != 5 || needTest {
		t.Fatalf("bytes=%d needTest=%v", bytes, needTest)
	}
}

func TestVerifyExtractTreeWithoutCRCRequiresArchiveTest(t *testing.T) {
	approved := []guardedEntry{vApproved(t, 0, "file.txt", safefs.OutputFile, "")}
	raw := map[uint32]rawItem{0: vRaw(0, "file.txt", false, 5, 0, false, true, "")}
	tree := vTree(stagedEntry{Path: "file.txt", Kind: safefs.OutputFile, Size: 5, CRC32: 0x11111111})
	bytes, needTest, err := verifyExtractTree(approved, raw, tree)
	if err != nil || bytes != 5 || !needTest {
		t.Fatalf("verifyExtractTree = %d %v %v, want 5 true nil", bytes, needTest, err)
	}
}

func TestVerifyExtractTreeRejectsMismatches(t *testing.T) {
	baseApproved := func() []guardedEntry {
		return []guardedEntry{
			vApproved(t, 0, "in", safefs.OutputDir, ""),
			vApproved(t, 1, "in/file.txt", safefs.OutputFile, ""),
			vApproved(t, 2, "in/link.txt", safefs.OutputSymlink, "file.txt"),
		}
	}
	baseRaw := func() map[uint32]rawItem {
		return map[uint32]rawItem{
			0: vRaw(0, "in/", true, 0, 0, false, true, ""),
			1: vRaw(1, "in/file.txt", false, 5, 0x3610a686, true, true, ""),
			2: vRaw(2, "in/link.txt", false, 8, 0, false, true, "file.txt"),
		}
	}
	baseTree := func() *stagedTree {
		return vTree(
			stagedEntry{Path: "in", Kind: safefs.OutputDir},
			stagedEntry{Path: "in/file.txt", Kind: safefs.OutputFile, Size: 5, CRC32: 0x3610a686},
			stagedEntry{Path: "in/link.txt", Kind: safefs.OutputSymlink, LinkTarget: "file.txt"},
		)
	}
	cases := []struct {
		name   string
		mutate func([]guardedEntry, map[uint32]rawItem, *stagedTree)
		want   string
	}{
		{"size", func(_ []guardedEntry, _ map[uint32]rawItem, tr *stagedTree) {
			tr.Entries["in/file.txt"] = stagedEntry{Path: "in/file.txt", Kind: safefs.OutputFile, Size: 6, CRC32: 0x3610a686}
		}, "size"},
		{"crc", func(_ []guardedEntry, _ map[uint32]rawItem, tr *stagedTree) {
			tr.Entries["in/file.txt"] = stagedEntry{Path: "in/file.txt", Kind: safefs.OutputFile, Size: 5, CRC32: 0xdeadbeef}
		}, "CRC"},
		{"missing file", func(_ []guardedEntry, _ map[uint32]rawItem, tr *stagedTree) {
			delete(tr.Entries, "in/file.txt")
		}, "missing"},
		{"extra entry", func(_ []guardedEntry, _ map[uint32]rawItem, tr *stagedTree) {
			tr.Entries["in/extra.txt"] = stagedEntry{Path: "in/extra.txt", Kind: safefs.OutputFile, Size: 1}
			tr.Files++
		}, "unapproved"},
		{"kind", func(_ []guardedEntry, _ map[uint32]rawItem, tr *stagedTree) {
			tr.Entries["in/file.txt"] = stagedEntry{Path: "in/file.txt", Kind: safefs.OutputSymlink, LinkTarget: "x"}
		}, "regular file"},
		{"link target", func(_ []guardedEntry, _ map[uint32]rawItem, tr *stagedTree) {
			tr.Entries["in/link.txt"] = stagedEntry{Path: "in/link.txt", Kind: safefs.OutputSymlink, LinkTarget: "other.txt"}
		}, "symbolic link"},
		{"raw mismatch", func(_ []guardedEntry, raw map[uint32]rawItem, _ *stagedTree) {
			raw[1] = vRaw(1, "in/file.txt", false, 5, 0x3610a686, true, true, "strange")
		}, "regular file"},
		{"no metadata", func(_ []guardedEntry, raw map[uint32]rawItem, _ *stagedTree) {
			raw[1] = vRaw(1, "in/file.txt", false, 5, 0, false, false, "")
		}, "neither size nor CRC"},
		{"missing raw index", func(_ []guardedEntry, raw map[uint32]rawItem, _ *stagedTree) {
			delete(raw, 1)
		}, "no approved item index"},
		{"unexpected parent kind", func(app []guardedEntry, _ map[uint32]rawItem, _ *stagedTree) {
			app[0] = vApproved(t, 0, "in", safefs.OutputFile, "")
		}, "parent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			approved, raw, tree := baseApproved(), baseRaw(), baseTree()
			tc.mutate(approved, raw, tree)
			_, _, err := verifyExtractTree(approved, raw, tree)
			if err == nil {
				t.Fatalf("verifyExtractTree accepted mutated tree")
			}
			ee := err
			if ee.Code != CodeVerification {
				t.Fatalf("error = %v, want VerificationFailed", err)
			}
			if tc.want != "" && !strings.Contains(strings.ToLower(ee.Message), strings.ToLower(tc.want)) {
				t.Fatalf("message %q does not mention %q", ee.Message, tc.want)
			}
		})
	}
}

func TestVerifyCreatedArchiveAcceptsAndRejects(t *testing.T) {
	expected := map[string]expectedCreateEntry{
		"in":       {Path: "in", Directory: true},
		"in/a.txt": {Path: "in/a.txt", Size: 5, CRC32: 0x3610a686},
	}
	raw := rawListing{
		Listing: IndexedListing{Format: archive.Format7z},
		Items: []rawItem{
			{Index: 0, Path: "in", IsDirectory: true, HasSize: true},
			{Index: 1, Path: "in/a.txt", Size: 5, CRC: 0x3610a686, HasCRC: true, HasSize: true, Method: "LZMA2:6k 7zAES:19", IsEncrypted: true},
		},
	}
	receipt := StageItemCounts{Files: 1, Folders: 1, Failures: 0}
	test := TestResult{Files: 1, Folders: 1, Failures: 0}
	spec := createdArchiveSpec{
		Format: archive.Format7z, Expected: expected, Receipt: receipt,
		ExplicitCodec: archive.CodecLZMA2, AllowedCodecs: []archive.Codec{archive.CodecLZMA2, archive.CodecStore},
		Encrypted: true,
	}
	if files, err := verifyCreatedArchive(raw, test, spec); err != nil || files != 1 {
		t.Fatalf("verifyCreatedArchive = %d, %v", files, err)
	}
	clone := func() (rawListing, TestResult) {
		r := raw
		r.Items = append([]rawItem(nil), raw.Items...)
		return r, test
	}
	cases := []struct {
		name   string
		mutate func(*rawListing, *TestResult, *createdArchiveSpec)
	}{
		{"format", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Listing.Format = archive.FormatZip }},
		{"count", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items = r.Items[:1] }},
		{"unexpected", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].Path = "in/other.txt" }},
		{"duplicate", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) {
			r.Items = append(r.Items, rawItem{Index: 2, Path: "in/a.txt", Size: 5, CRC: 0x3610a686, HasCRC: true, HasSize: true, Method: "LZMA2:6k", IsEncrypted: true})
		}},
		{"kind", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].IsDirectory = true }},
		{"size", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].Size = 6 }},
		{"crc", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].CRC = 0x12345678 }},
		{"unencrypted leak", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].IsEncrypted = false }},
		{"method", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].Method = "Mystery" }},
		{"method not offered", func(r *rawListing, _ *TestResult, _ *createdArchiveSpec) { r.Items[1].Method = "BZip2" }},
		{"test failure", func(_ *rawListing, tr *TestResult, _ *createdArchiveSpec) { tr.Failures = 1 }},
		{"test counts", func(_ *rawListing, tr *TestResult, _ *createdArchiveSpec) { tr.Files = 2 }},
		{"receipt counts", func(_ *rawListing, _ *TestResult, sp *createdArchiveSpec) { sp.Receipt.Files = 2 }},
		{"explicit codec", func(r *rawListing, _ *TestResult, sp *createdArchiveSpec) {
			r.Items[1].Method = "LZMA"
			sp.ExplicitCodec = archive.CodecLZMA2
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, tr := clone()
			sp := spec
			tc.mutate(&r, &tr, &sp)
			if _, err := verifyCreatedArchive(r, tr, sp); err == nil {
				t.Fatalf("verifyCreatedArchive accepted mutated archive")
			}
		})
	}
	// Plain output must reject every encrypted flag.
	t.Run("plain encrypted entry", func(t *testing.T) {
		r, tr := clone()
		sp := spec
		sp.Encrypted = false
		if _, err := verifyCreatedArchive(r, tr, sp); err == nil {
			t.Fatalf("plain archive with encrypted entry accepted")
		}
	})
}

func TestVerificationMethodCodecParsesEncryptionDecorators(t *testing.T) {
	cases := []struct {
		raw  string
		want archive.Codec
		ok   bool
	}{
		{"", "", true},
		{"LZMA2:6k", archive.CodecLZMA2, true},
		{"LZMA2:6k 7zAES:19", archive.CodecLZMA2, true},
		{"AES-256 Store", archive.CodecStore, true},
		{"AES-256 Deflate", archive.CodecDeflate, true},
		{"ZipCrypto Deflate", archive.CodecDeflate, true},
		{"Deflate", archive.CodecDeflate, true},
		{"Store", archive.CodecStore, true},
		{"Copy", archive.CodecStore, true},
		{"Mystery", "", false},
		{"AES-256 Mystery", "", false},
	}
	for _, tc := range cases {
		got, ok := verificationMethodCodec(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("verificationMethodCodec(%q) = %q,%v want %q,%v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestPrivateBatchPrompterPromptsOnceAndWipes(t *testing.T) {
	calls := 0
	inner := promptFunc(func(ctx context.Context, p Prompt) (Secret, error) {
		calls++
		return NewSecret([]byte("batch-secret-9")), nil
	})
	ctx := WithPrompter(context.Background(), inner)
	wrapped, batch := withBatchPrompter(ctx)
	if batch == nil {
		t.Fatal("withBatchPrompter returned no batch prompter for a supplied prompter")
	}
	s1, err := prompterFromContext(wrapped).Password(wrapped, Prompt{Kind: "password"})
	if err != nil {
		t.Fatal(err)
	}
	got1 := s1.box.read()
	if string(got1) != "batch-secret-9" {
		t.Fatalf("first answer = %q", got1)
	}
	s1.clear()
	s2, err := prompterFromContext(wrapped).Password(wrapped, Prompt{Kind: "password"})
	if err != nil {
		t.Fatal(err)
	}
	got2 := s2.box.read()
	if string(got2) != "batch-secret-9" {
		t.Fatalf("second answer = %q", got2)
	}
	if calls != 1 {
		t.Fatalf("inner prompter calls = %d, want 1", calls)
	}
	leakText := fmt.Sprintf("%v|%+v|%#v|%q", batch, batch, batch, fmt.Sprint(batch))
	if strings.Contains(leakText, "batch-secret-9") {
		t.Fatalf("batch prompter format leaked the cached password: %s", leakText)
	}
	s2.clear()
	batch.wipe()
	if batch.cached != nil {
		t.Fatalf("batch prompter retained state after wipe: %+v", batch)
	}
	if _, err := prompterFromContext(wrapped).Password(wrapped, Prompt{Kind: "password"}); err == nil {
		t.Fatal("batch prompter answered after wipe")
	}
	if calls != 1 {
		t.Fatalf("inner prompter calls after wipe = %d, want 1", calls)
	}
	if c, b := withBatchPrompter(context.Background()); c == nil || b != nil {
		t.Fatalf("withBatchPrompter(no prompter) = %v, %v", c, b)
	}
}
