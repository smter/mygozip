package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"mygozip/internal/archive"
)

func TestDefaultsAndRoundTrip(t *testing.T) {
	def := Default()
	if err := def.Validate(); err != nil {
		t.Fatalf("default settings invalid: %v", err)
	}
	if def.Language != LanguageSystem || def.Theme != ThemeSystem {
		t.Fatalf("defaults = language %q theme %q", def.Language, def.Theme)
	}
	if def.Compression.Format != archive.Format7z {
		t.Fatalf("default format = %q, want 7z", def.Compression.Format)
	}
	if level, ok := def.Compression.Level.Level(); !ok || level != archive.LevelNormal {
		t.Fatalf("default level = %v/%v, want Normal 5", level, ok)
	}
	if def.Compression.Method != "" {
		t.Fatalf("default method = %q, want Auto (empty)", def.Compression.Method)
	}
	for i, slot := range def.Bookmarks {
		if slot != "" {
			t.Fatalf("default bookmark %d = %q", i, slot)
		}
	}
	data, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"password", "passwd", "secret", "sfx", "share", "deleteSource", "volumes", "encryption", "batchReuse"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("default JSON contains %q: %s", forbidden, data)
		}
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse(round trip): %v", err)
	}
	if got.Language != def.Language || got.Theme != def.Theme || got.Compression.Format != def.Compression.Format {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if l, ok := got.Compression.Level.Level(); !ok || l != archive.LevelNormal {
		t.Fatalf("round trip level = %v/%v", l, ok)
	}
}

func TestStorePersistsAndReopens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "settings.json")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open(missing): %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Open created a file before save: %v", err)
	}
	level, err := archive.ExplicitLevel(archive.LevelUltra)
	if err != nil {
		t.Fatal(err)
	}
	bookmarks := Bookmarks{}
	for i := range bookmarks {
		bookmarks[i] = filepath.Join(dir, "bookmark", string(rune('a'+i)))
	}
	columns := []Column{{ID: "name", Width: 240}, {ID: "size", Width: 96, Hidden: true}}
	next := Default()
	next.Language = LanguageChinese
	next.Window = Window{X: 40, Y: 80, Width: 1280, Height: 800, Maximized: true}
	next.Columns = columns
	next.Compression = Compression{
		Format: archive.Format7z,
		Level:  level,
		Method: archive.CodecLZMA2,
		Parameters: []archive.Property{
			{Key: "mt", Value: "4"},
		},
	}
	next.Bookmarks = bookmarks
	if err := store.Set(next); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := store.Get(); got.Language != LanguageChinese || got.Window.Width != 1280 || !got.Window.Maximized {
		t.Fatalf("Get after Set = %+v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat saved file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("settings mode = %o, want 600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "settings.json" {
		t.Fatalf("leftover files after save: %v", entries)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), "password") {
		t.Fatalf("saved JSON contains password material: %s", raw)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open(existing): %v", err)
	}
	got := reopened.Get()
	if got.Language != LanguageChinese || got.Theme != ThemeSystem {
		t.Fatalf("reopened language/theme = %q/%q", got.Language, got.Theme)
	}
	if got.Window != next.Window {
		t.Fatalf("reopened window = %+v, want %+v", got.Window, next.Window)
	}
	if len(got.Columns) != 2 || got.Columns[0] != columns[0] || got.Columns[1] != columns[1] {
		t.Fatalf("reopened columns = %+v", got.Columns)
	}
	if got.Compression.Format != archive.Format7z || got.Compression.Method != archive.CodecLZMA2 {
		t.Fatalf("reopened compression = %+v", got.Compression)
	}
	if l, ok := got.Compression.Level.Level(); !ok || l != archive.LevelUltra {
		t.Fatalf("reopened level = %v/%v, want Ultra 9", l, ok)
	}
	if len(got.Compression.Parameters) != 1 || got.Compression.Parameters[0] != (archive.Property{Key: "mt", Value: "4"}) {
		t.Fatalf("reopened parameters = %+v", got.Compression.Parameters)
	}
	for i := range bookmarks {
		if got.Bookmarks[i] != bookmarks[i] {
			t.Fatalf("reopened bookmark %d = %q, want %q", i, got.Bookmarks[i], bookmarks[i])
		}
	}
}

func TestBookmarksTenSlots(t *testing.T) {
	dir := t.TempDir()
	slots := make([]string, 10)
	for i := range slots {
		slots[i] = filepath.Join(dir, "slot", string(rune('0'+i)))
	}
	payload, err := json.Marshal(slots)
	if err != nil {
		t.Fatal(err)
	}
	doc := `{"bookmarks":` + string(payload) + `}`
	got, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse 10 bookmarks: %v", err)
	}
	for i, want := range slots {
		if got.Bookmarks[i] != want {
			t.Fatalf("slot %d = %q, want %q", i, got.Bookmarks[i], want)
		}
	}
	encoded, err := json.Marshal(got.Bookmarks)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []string
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 10 {
		t.Fatalf("encoded bookmarks have %d slots, want 10", len(decoded))
	}

	eleven := append(append([]string(nil), slots...), filepath.Join(dir, "eleven"))
	tooMany, _ := json.Marshal(eleven)
	if _, err := Parse([]byte(`{"bookmarks":` + string(tooMany) + `}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("11 bookmarks error = %v, want ErrInvalid", err)
	}
	if _, err := Parse([]byte(`{"bookmarks":{"0":"/tmp"}}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("object bookmarks error = %v, want ErrInvalid", err)
	}
	if _, err := Parse([]byte(`{"bookmarks":["relative/path"]}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("relative bookmark error = %v, want ErrInvalid", err)
	}
}

func TestRejectsCredentialsAndOneTimeFieldsWithoutEcho(t *testing.T) {
	secret := "hunter2-secret-value"
	cases := []struct {
		name string
		doc  string
		want error
	}{
		{"password", `{"password":"` + secret + `"}`, ErrCredentialField},
		{"passwd", `{"passwd":"` + secret + `"}`, ErrCredentialField},
		{"pwd", `{"pwd":"` + secret + `"}`, ErrCredentialField},
		{"secret", `{"secret":"` + secret + `"}`, ErrCredentialField},
		{"cli password", `{"-p` + secret + `":"x"}`, ErrCredentialField},
		{"batch password", `{"batchPassword":"` + secret + `"}`, ErrCredentialField},
		{"sfx", `{"sfx":true}`, ErrOneTimeField},
		{"share", `{"shareAfterCreate":true}`, ErrOneTimeField},
		{"delete source", `{"deleteSource":true}`, ErrOneTimeField},
		{"volumes", `{"volumes":"10m"}`, ErrOneTimeField},
		{"split", `{"splitVolumes":true}`, ErrOneTimeField},
		{"encryption", `{"encryption":{"mode":"AES256"}}`, ErrOneTimeField},
		{"header encryption", `{"encryptHeaders":true}`, ErrOneTimeField},
		{"batch reuse", `{"batchReuse":true}`, ErrOneTimeField},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.doc))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if err != nil {
				text := err.Error()
				if strings.Contains(text, secret) {
					t.Fatalf("error echoed the secret value: %v", err)
				}
				for _, key := range []string{"password", "passwd", "pwd", "secret", "sfx", "shareAfterCreate", "deleteSource", "volumes", "encryption", "batchReuse"} {
					if strings.Contains(strings.ToLower(text), strings.ToLower(key)) {
						t.Fatalf("error echoed the rejected key %q: %v", key, err)
					}
				}
			}
		})
	}
}

func TestRejectsUnknownFields(t *testing.T) {
	if _, err := Parse([]byte(`{"unknownField":1}`)); !errors.Is(err, ErrUnknownField) {
		t.Fatalf("unknown top-level field error = %v, want ErrUnknownField", err)
	}
	if _, err := Parse([]byte(`{"window":{"transparency":0.5}}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown nested field error = %v, want ErrInvalid", err)
	}
	if _, err := Parse([]byte(`{"language":"fr"}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsupported language error = %v, want ErrInvalid", err)
	}
	if _, err := Parse([]byte(`{"theme":"dark"}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("custom theme error = %v, want ErrInvalid", err)
	}
	if _, err := Parse([]byte(`{"compression":{}}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty compression error = %v, want ErrInvalid", err)
	}
	if _, err := Parse([]byte(`{}`)); err != nil {
		t.Fatalf("empty object should fall back to defaults: %v", err)
	}
}

func TestCompressionSchemaAndCredentialParameters(t *testing.T) {
	secret := "param-secret-77"
	note := `{"compression":{"format":"zip","level":5,"method":"Deflate","parameters":[{"key":"password","value":"` + secret + `"}]}}`
	_, err := Parse([]byte(note))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("password parameter error = %v, want ErrInvalid", err)
	}
	if err != nil && strings.Contains(err.Error(), secret) {
		t.Fatalf("error echoed the credential parameter value: %v", err)
	}
	// "pass" is the Deflate/BZip2 pass count, not a password; it must stay valid.
	passDoc := `{"compression":{"format":"zip","level":5,"method":"Deflate","parameters":[{"key":"pass","value":"2"}]}}`
	got, err := Parse([]byte(passDoc))
	if err != nil {
		t.Fatalf("pass parameter rejected: %v", err)
	}
	if len(got.Compression.Parameters) != 1 || got.Compression.Parameters[0].Key != "pass" {
		t.Fatalf("pass parameter = %+v", got.Compression.Parameters)
	}
	// Read-only and illegal combinations are rejected through the catalog.
	for _, doc := range []string{
		`{"compression":{"format":"rar","level":5}}`,
		`{"compression":{"format":"tar","level":5}}`,
		`{"compression":{"format":"7z","level":5,"method":"Deflate"}}`,
		`{"compression":{"format":"7z","level":9,"method":"LZMA2","parameters":[{"key":"x","value":"3"}]}}`,
	} {
		if _, err := Parse([]byte(doc)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid compression %s error = %v, want ErrInvalid", doc, err)
		}
	}
	// Maximum and Ultra are distinct and survive the boundary as numbers.
	for _, tc := range []struct {
		doc  string
		want archive.CompressionLevel
	}{
		{`{"compression":{"format":"7z","level":7,"method":"LZMA2"}}`, archive.LevelMaximum},
		{`{"compression":{"format":"7z","level":9,"method":"LZMA2"}}`, archive.LevelUltra},
		{`{"compression":{"format":"7z","level":"auto"}}`, 0},
	} {
		got, err := Parse([]byte(tc.doc))
		if err != nil {
			t.Fatalf("Parse(%s): %v", tc.doc, err)
		}
		level, explicit := got.Compression.Level.Level()
		if tc.want == 0 {
			if explicit {
				t.Fatalf("%s: level = %v, want auto", tc.doc, level)
			}
		} else if !explicit || level != tc.want {
			t.Fatalf("%s: level = %v/%v, want %v", tc.doc, level, explicit, tc.want)
		}
	}
}

func TestCorruptLargeAndTrailingDocuments(t *testing.T) {
	for _, doc := range []string{"not json", "[]", `{"language":"en"} trailing`, `{"language":`, string(make([]byte, maxDocumentBytes+1))} {
		if _, err := Parse([]byte(doc)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Parse(%q...) error = %v, want ErrInvalid", doc[:min(len(doc), 20)], err)
		}
	}
	// A corrupt file is an error and is never overwritten by Open.
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	bad := []byte(`{"password":"keep-me"}`)
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatalf("Open accepted a credential document")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(bad) {
		t.Fatalf("Open rewrote the corrupt file: %s", after)
	}
}

func TestSetFailureKeepsPreviousValue(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	before := store.Get()
	bad := before
	bad.Language = Language("fr")
	if err := store.Set(bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Set invalid error = %v, want ErrInvalid", err)
	}
	if got := store.Get(); got.Language != before.Language {
		t.Fatalf("failed Set changed current settings: %q", got.Language)
	}
}

func TestConcurrentGetSetWithRace(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				_ = store.Get()
				next := Default()
				next.Window.Width = 800 + i*10 + j
				next.Window.Height = 600 + i*10 + j
				if err := store.Set(next); err != nil {
					t.Errorf("Set: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
