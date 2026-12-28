package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mygozip/internal/resourcebudget"
)

func customResourceFields() map[string]any {
	return map[string]any{
		"maxRunBytes":       int64(1 << 20),
		"sharedBytes":       int64(2 << 20),
		"maxConcurrentRuns": 2,
		"maxEntries":        100,
		"maxListingBytes":   int64(1 << 20),
		"perFileBytes":      int64(64 << 10),
	}
}

func customResourcesDoc(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	obj := map[string]any{"mode": "custom"}
	for key, value := range fields {
		obj[key] = value
	}
	raw, err := json.Marshal(map[string]any{"resources": obj})
	if err != nil {
		t.Fatalf("marshal custom resources doc: %v", err)
	}
	return raw
}

func customResources(fields map[string]any) Resources {
	r := Resources{Mode: ResourceModeCustom}
	if v, ok := fields["maxRunBytes"].(int64); ok {
		r.MaxRunBytes = v
	}
	if v, ok := fields["sharedBytes"].(int64); ok {
		r.SharedBytes = v
	}
	if v, ok := fields["maxConcurrentRuns"].(int); ok {
		r.MaxConcurrentRuns = v
	}
	if v, ok := fields["maxEntries"].(int); ok {
		r.MaxEntries = v
	}
	if v, ok := fields["maxListingBytes"].(int64); ok {
		r.MaxListingBytes = v
	}
	if v, ok := fields["perFileBytes"].(int64); ok {
		r.PerFileBytes = v
	}
	return r
}

func TestResourcesDefaultOldDocumentAndAutoRoundTrip(t *testing.T) {
	def := Default()
	if def.Resources != DefaultResources() {
		t.Fatalf("Default().Resources = %+v, want %+v", def.Resources, DefaultResources())
	}
	if def.Resources.Mode != ResourceModeAuto {
		t.Fatalf("default resource mode = %q, want auto", def.Resources.Mode)
	}
	if err := def.Resources.Validate(); err != nil {
		t.Fatalf("default resources invalid: %v", err)
	}
	policy, err := def.Resources.Policy()
	if err != nil || policy != resourcebudget.DefaultPolicy() {
		t.Fatalf("auto policy = %+v, %v; want defaults", policy, err)
	}
	// An old document without resources loads as Auto.
	for _, doc := range []string{`{}`, `{"language":"en"}`, `{"resources":{"mode":"auto"}}`} {
		got, err := Parse([]byte(doc))
		if err != nil {
			t.Fatalf("Parse(%s): %v", doc, err)
		}
		if got.Resources != DefaultResources() {
			t.Fatalf("Parse(%s).Resources = %+v, want Auto", doc, got.Resources)
		}
	}
	// Auto marshals as exactly the mode, including inside the full document.
	raw, err := json.Marshal(Resources{Mode: ResourceModeAuto})
	if err != nil || string(raw) != `{"mode":"auto"}` {
		t.Fatalf("Marshal(auto) = %s, %v; want {\"mode\":\"auto\"}", raw, err)
	}
	doc, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if !strings.Contains(string(doc), `"resources": {`) || !strings.Contains(string(doc), `"mode": "auto"`) {
		t.Fatalf("default document lacks the auto resources object: %s", doc)
	}
	if _, err := Parse(doc); err != nil {
		t.Fatalf("Parse(default document): %v", err)
	}
}

func TestResourcesAutoRejectsNumericFieldsAndUnknownKeys(t *testing.T) {
	for _, doc := range []string{
		`{"resources":{"mode":"auto","maxRunBytes":0}}`,
		`{"resources":{"mode":"auto","maxRunBytes":1048576}}`,
		`{"resources":{"mode":"auto","sharedBytes":0}}`,
		`{"resources":{"mode":"auto","maxConcurrentRuns":0}}`,
		`{"resources":{"mode":"auto","maxEntries":0}}`,
		`{"resources":{"mode":"auto","maxListingBytes":0}}`,
		`{"resources":{"mode":"auto","perFileBytes":0}}`,
		`{"resources":{"mode":"auto","unknown":1}}`,
	} {
		if _, err := Parse([]byte(doc)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Parse(%s) error = %v, want ErrInvalid", doc, err)
		}
	}
	var r Resources
	if err := json.Unmarshal([]byte(`{"mode":"auto","maxRunBytes":0}`), &r); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Unmarshal auto with limits error = %v, want ErrInvalid", err)
	}
}

func TestResourcesCustomRoundTripAndPolicy(t *testing.T) {
	fields := customResourceFields()
	doc := customResourcesDoc(t, fields)
	st, err := Parse(doc)
	if err != nil {
		t.Fatalf("Parse(custom): %v", err)
	}
	want := customResources(fields)
	if st.Resources != want {
		t.Fatalf("custom resources = %+v, want %+v", st.Resources, want)
	}
	policy, err := st.Resources.Policy()
	if err != nil {
		t.Fatalf("custom Policy: %v", err)
	}
	wantPolicy := resourcebudget.Policy{
		MaxRunBytes: 1 << 20, SharedBytes: 2 << 20, MaxConcurrentRuns: 2,
		MaxEntries: 100, MaxListingBytes: 1 << 20, PerFileBytes: 64 << 10,
	}
	if policy != wantPolicy {
		t.Fatalf("custom policy = %+v, want %+v", policy, wantPolicy)
	}
	raw, err := json.Marshal(st.Resources)
	if err != nil {
		t.Fatalf("marshal custom: %v", err)
	}
	again, err := Parse([]byte(`{"resources":` + string(raw) + `}`))
	if err != nil || again.Resources != want {
		t.Fatalf("custom round trip = %+v, %v; want %+v", again.Resources, err, want)
	}
	// perFileBytes is optional: omitted means zero/no extra cap, and a zero
	// optional field is omitted when encoding.
	noPerFile := customResourceFields()
	delete(noPerFile, "perFileBytes")
	noDoc := customResourcesDoc(t, noPerFile)
	st2, err := Parse(noDoc)
	if err != nil {
		t.Fatalf("Parse(custom without perFile): %v", err)
	}
	if st2.Resources.PerFileBytes != 0 {
		t.Fatalf("missing perFileBytes = %d, want 0", st2.Resources.PerFileBytes)
	}
	enc, err := json.Marshal(st2.Resources)
	if err != nil || strings.Contains(string(enc), "perFileBytes") {
		t.Fatalf("zero perFileBytes should be omitted: %s, %v", enc, err)
	}
	// Minimum and maximum schema bounds are accepted.
	for _, bounds := range []map[string]any{
		{"maxRunBytes": int64(1 << 20), "sharedBytes": int64(1 << 20), "maxConcurrentRuns": 1, "maxEntries": 1, "maxListingBytes": int64(1 << 20), "perFileBytes": int64(0)},
		{"maxRunBytes": int64(1 << 40), "sharedBytes": int64(4 << 40), "maxConcurrentRuns": 8, "maxEntries": 10_000_000, "maxListingBytes": int64(2 << 30), "perFileBytes": int64(1 << 40)},
	} {
		got, err := Parse(customResourcesDoc(t, bounds))
		if err != nil {
			t.Fatalf("Parse(bounds %v): %v", bounds, err)
		}
		if got.Resources != customResources(bounds) {
			t.Fatalf("bounds resources = %+v, want %+v", got.Resources, customResources(bounds))
		}
	}
}

func TestResourcesCustomRejectsMissingMalformedAndOutOfRangeWithoutEcho(t *testing.T) {
	// Required fields are each required on their own.
	for _, missing := range []string{"maxRunBytes", "sharedBytes", "maxConcurrentRuns", "maxEntries", "maxListingBytes"} {
		fields := customResourceFields()
		delete(fields, missing)
		if _, err := Parse(customResourcesDoc(t, fields)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("missing %s error = %v, want ErrInvalid", missing, err)
		}
	}
	// Malformed values: strings, fractions, booleans, null, arrays and
	// unknown keys are all rejected, including the optional per-file field.
	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{"string", "maxEntries", "100"},
		{"fraction", "maxEntries", 1.5},
		{"boolean", "maxEntries", true},
		{"null", "maxEntries", nil},
		{"array", "maxEntries", []any{1}},
		{"null-per-file", "perFileBytes", nil},
		{"string-per-file", "perFileBytes", "7"},
		{"string-mode-number", "maxRunBytes", "1048576"},
	} {
		if _, err := Parse(customResourcesDoc(t, map[string]any{tc.field: tc.value})); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s (%s) error = %v, want ErrInvalid", tc.name, tc.field, err)
		}
	}
	for _, doc := range []string{
		`{"resources":{"mode":"custom","maxRunBytes":1048576,"sharedBytes":2097152,"maxConcurrentRuns":1e1,"maxEntries":100,"maxListingBytes":1048576}}`,
		`{"resources":{"mode":"custom","maxRunBytes":1048576,"sharedBytes":2097152,"maxConcurrentRuns":2,"maxEntries":100,"maxListingBytes":1048576,"extra":1}}`,
		`{"resources":{"mode":"manual"}}`,
		`{"resources":{"mode":""}}`,
		`{"resources":{"mode":null}}`,
		`{"resources":{"mode":1}}`,
		`{"resources":{}}`,
		`{"resources":null}`,
		`{"resources":[]}`,
		`{"resources":"auto"}`,
		`{"resources":1}`,
		`{"resources":{"mode":"custom","maxRunBytes":1048576,"sharedBytes":2097152,"maxConcurrentRuns":2,"maxEntries":100,"maxListingBytes":1048576} trailing}`,
	} {
		if _, err := Parse([]byte(doc)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Parse(%s) error = %v, want ErrInvalid", doc, err)
		}
	}
	// Policy bounds are enforced through resourcebudget.Policy.Validate.
	for _, fields := range []map[string]any{
		{"maxRunBytes": int64(1<<20) - 1},
		{"maxRunBytes": int64(1<<40) + 1},
		{"sharedBytes": int64(1<<20) - 1},
		{"sharedBytes": int64(1 << 20)}, // shared below maxRunBytes
		{"maxConcurrentRuns": 0},
		{"maxConcurrentRuns": 9},
		{"maxEntries": 0},
		{"maxEntries": 10_000_001},
		{"maxListingBytes": int64(1<<20) - 1},
		{"maxListingBytes": int64(2<<30) + 1},
		{"perFileBytes": -1},
		{"perFileBytes": int64(1<<20) + 1},
	} {
		if _, err := Parse(customResourcesDoc(t, fields)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("out of range %v error = %v, want ErrInvalid", fields, err)
		}
	}
	// Errors never echo untrusted values or unknown keys.
	untouched := `{"resources":{"mode":"hunter2-mode","maxEntries":9876543210,"zz_secret_key":9876543210}}`
	_, err := Parse([]byte(untouched))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("secret-bearing resources error = %v, want ErrInvalid", err)
	}
	for _, forbidden := range []string{"hunter2-mode", "9876543210", "zz_secret_key"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("resources error echoed %q: %v", forbidden, err)
		}
	}
}

func TestSettingsResourcesValidationAndClone(t *testing.T) {
	bad := Default()
	bad.Resources = Resources{Mode: ResourceModeAuto, MaxRunBytes: 1}
	if err := bad.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Auto with limits Validate error = %v, want ErrInvalid", err)
	}
	missing := Default()
	missing.Resources = Resources{Mode: ResourceModeCustom}
	if err := missing.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Custom missing fields Validate error = %v, want ErrInvalid", err)
	}
	unknown := Default()
	unknown.Resources = Resources{Mode: ResourceMode("manual")}
	if err := unknown.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown mode Validate error = %v, want ErrInvalid", err)
	}
	good := Default()
	good.Resources = customResources(customResourceFields())
	if err := good.Validate(); err != nil {
		t.Fatalf("valid custom settings: %v", err)
	}
	clone := good.Clone()
	clone.Resources.MaxRunBytes = 4 << 20
	if good.Resources.MaxRunBytes != 1<<20 {
		t.Fatalf("resource clone mutated the original: %+v", good.Resources)
	}
}

func TestStorePersistsResourcesPrivatelyAndReopens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "settings.json")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open(missing): %v", err)
	}
	if got := store.Get().Resources; got != DefaultResources() {
		t.Fatalf("initial resources = %+v, want Auto", got)
	}
	if err := store.Set(store.Get()); err != nil {
		t.Fatalf("Set(default): %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"resources"`) || !strings.Contains(string(raw), `"mode": "auto"`) {
		t.Fatalf("saved document does not record the auto resources mode: %s", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("settings file permissions = %o, want private", info.Mode().Perm())
	}
	next := store.Get()
	next.Resources = customResources(customResourceFields())
	if err := store.Set(next); err != nil {
		t.Fatalf("Set(custom): %v", err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"mode": "custom"`, `"maxRunBytes": 1048576`, `"perFileBytes": 65536`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("saved custom resources lack %s: %s", want, raw)
		}
	}
	for _, forbidden := range []string{"password", "passwd", "secret"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("saved document contains %q", forbidden)
		}
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open(reopen): %v", err)
	}
	if got := reopened.Get().Resources; got != next.Resources {
		t.Fatalf("reopened resources = %+v, want %+v", got, next.Resources)
	}
	if _, err := reopened.Get().Resources.Policy(); err != nil {
		t.Fatalf("reopened custom policy: %v", err)
	}
}
