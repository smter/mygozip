package sfxformat

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func mustEncodeManifest(t *testing.T, m Manifest) []byte {
	t.Helper()
	b, err := EncodeManifest(m)
	if err != nil {
		t.Fatalf("EncodeManifest: %v", err)
	}
	return b
}

func TestManifestRoundTripAndDeterminism(t *testing.T) {
	m := baseTestManifest(ArchAMD64)
	b1 := mustEncodeManifest(t, m)
	b2 := mustEncodeManifest(t, m)
	if !bytes.Equal(b1, b2) {
		t.Fatal("EncodeManifest is not deterministic")
	}
	if bytes.HasSuffix(b1, []byte("\n")) {
		t.Fatal("manifest encoding has a trailing newline")
	}
	if len(b1) > MaxManifestBytes {
		t.Fatalf("test manifest size %d exceeds 64 KiB", len(b1))
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b1, &raw); err != nil {
		t.Fatalf("encoding is not JSON: %v", err)
	}
	if string(raw["format"]) != `"7z"` {
		t.Fatalf("format JSON = %s", raw["format"])
	}
	got, err := ParseManifest(b1)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("round trip manifest differs:\n got %+v\nwant %+v", got, m)
	}
	for _, arch := range []Arch{ArchAMD64, ArchARM64} {
		mm := baseTestManifest(arch)
		if _, err := ParseManifest(mustEncodeManifest(t, mm)); err != nil {
			t.Fatalf("arch %s round trip: %v", arch, err)
		}
	}
}

func TestManifestWhitespaceBoundary(t *testing.T) {
	m := baseTestManifest(ArchAMD64)
	raw := mustEncodeManifest(t, m)
	if _, err := ParseManifest(append([]byte(" \n\t"), raw...)); err != nil {
		t.Fatalf("leading whitespace: %v", err)
	}
	pad := bytes.Repeat([]byte(" "), MaxManifestBytes-len(raw))
	exact := append(append([]byte(nil), raw...), pad...)
	if len(exact) != MaxManifestBytes {
		t.Fatalf("test manifest len = %d", len(exact))
	}
	got, err := ParseManifest(exact)
	if err != nil {
		t.Fatalf("64 KiB manifest boundary rejected: %v", err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Fatal("64 KiB manifest did not round trip")
	}
	over := append(append([]byte(nil), exact...), ' ')
	if _, err := ParseManifest(over); !errors.Is(err, ErrLimit) {
		t.Fatalf("64 KiB+1 manifest error = %v, want ErrLimit", err)
	}
	oneMiB := append(append([]byte(nil), raw...), bytes.Repeat([]byte(" "), (1<<20)-len(raw))...)
	if _, err := ParseManifest(oneMiB); !errors.Is(err, ErrLimit) {
		t.Fatalf("1 MiB manifest error = %v, want ErrLimit", err)
	}
	if _, err := EncodeManifest(func() Manifest { mm := m; mm.Resources = nil; return mm }()); err == nil {
		t.Fatal("empty resources accepted")
	}
}

func TestManifestAcceptsCaseInsensitiveExtensionsAndUnicodeNames(t *testing.T) {
	m := baseTestManifest(ArchAMD64)
	m.Resources[0].Name = "ENGINE-WORKER.EXE"
	m.Resources[1].Name = "NanaZip.Core.DLL"
	m.Resources[3].Name = "licenses/Caf\u00e9.md"
	got, err := ParseManifest(mustEncodeManifest(t, m))
	if err != nil {
		t.Fatalf("valid names rejected: %v", err)
	}
	if !reflect.DeepEqual(got.Resources, m.Resources) {
		t.Fatal("valid names did not round trip")
	}
}

func TestManifestValidationRejectsInvalidFacts(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Manifest)
		want error
	}{
		{"schema", func(m *Manifest) { m.Schema = "mygozip.sfx.manifest.v2" }, ErrManifest},
		{"format zip", func(m *Manifest) { m.Format = "zip" }, ErrManifest},
		{"format codec", func(m *Manifest) { m.Format = "lzma2" }, ErrManifest},
		{"format empty", func(m *Manifest) { m.Format = "" }, ErrManifest},
		{"arch", func(m *Manifest) { m.TargetArch = "386" }, ErrArch},
		{"payload zero", func(m *Manifest) { m.Payload.Size = 0 }, ErrManifest},
		{"payload too large", func(m *Manifest) { m.Payload.Size = maxFileBytes + 1 }, ErrManifest},
		{"payload digest uppercase", func(m *Manifest) { m.Payload.SHA256 = strings.ToUpper(m.Payload.SHA256) }, ErrManifest},
		{"payload digest zero", func(m *Manifest) { m.Payload.SHA256 = strings.Repeat("0", 64) }, ErrManifest},
		{"payload digest short", func(m *Manifest) { m.Payload.SHA256 = "abc" }, ErrManifest},
		{"template digest invalid", func(m *Manifest) { m.Template.SHA256 = "zz" }, ErrManifest},
		{"template build empty", func(m *Manifest) { m.Template.BuildID = "" }, ErrManifest},
		{"template build long", func(m *Manifest) { m.Template.BuildID = strings.Repeat("a", MaxTextBytes+1) }, ErrManifest},
		{"template build non-ascii", func(m *Manifest) { m.Template.BuildID = "build-\u00e9" }, ErrManifest},
		{"template build control", func(m *Manifest) { m.Template.BuildID = "build\n1" }, ErrManifest},
		{"template build slash", func(m *Manifest) { m.Template.BuildID = "a/b" }, ErrManifest},
		{"template build leading space", func(m *Manifest) { m.Template.BuildID = " build" }, ErrManifest},
		{"template build trailing space", func(m *Manifest) { m.Template.BuildID = "build " }, ErrManifest},
		{"app version empty", func(m *Manifest) { m.CreatedBy.AppVersion = "" }, ErrManifest},
		{"engine build empty", func(m *Manifest) { m.CreatedBy.EngineBuildID = "" }, ErrManifest},
		{"engine build backslash", func(m *Manifest) { m.CreatedBy.EngineBuildID = "a\\b" }, ErrManifest},
		{"no resources", func(m *Manifest) { m.Resources = nil }, ErrResource},
		{"invalid role", func(m *Manifest) { m.Resources[0].Role = "executable" }, ErrResource},
		{"worker wrong extension", func(m *Manifest) { m.Resources[0].Name = "engine-worker.dll" }, ErrResource},
		{"core wrong extension", func(m *Manifest) { m.Resources[1].Name = "NanaZip.Core.exe" }, ErrResource},
		{"support wrong extension", func(m *Manifest) { m.Resources[2].Name = "K7Base.txt" }, ErrResource},
		{"resource size zero", func(m *Manifest) { m.Resources[0].Size = 0 }, ErrResource},
		{"resource size too large", func(m *Manifest) { m.Resources[0].Size = MaxResourceBytes + 1 }, ErrResource},
		{"resource total too large", func(m *Manifest) {
			m.Resources[0].Size = MaxResourceBytes
			m.Resources[1].Size = MaxResourceBytes
			m.Resources[3].Size = 1
		}, ErrLimit},
		{"resource digest uppercase", func(m *Manifest) { m.Resources[0].SHA256 = strings.ToUpper(m.Resources[0].SHA256) }, ErrResource},
		{"resource digest zero", func(m *Manifest) { m.Resources[0].SHA256 = strings.Repeat("0", 64) }, ErrResource},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := baseTestManifest(ArchAMD64)
			tc.mut(&m)
			if err := m.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate error = %v, want %v", err, tc.want)
			}
			if _, err := EncodeManifest(m); err == nil {
				t.Fatal("EncodeManifest accepted an invalid manifest")
			}
		})
	}
}

func TestResourceNameAndCountValidation(t *testing.T) {
	base := baseTestResources()
	badNames := []string{
		"../evil.exe", "/evil.exe", "C:evil.exe", "C:/evil.exe", "//server/share/evil.exe",
		"dir\\evil.exe", "dir/../../evil.exe", ".", "..", "licenses//x.md", "licenses/",
		"CON.exe", "com1.exe", "NUL.exe", "CLOCK$.dll", "CONOUT$.md", "evil.exe.", "evil.exe ",
		"evil.exe:stream", "evil?.exe", "evil\x01.exe", "evil*.exe", "evil<.exe", "evil>.exe", "evil|.exe",
		strings.Repeat("a", MaxResourceNameBytes+1) + ".exe",
		"a/b/c/d/e/f/g/h/i.md",
	}
	for _, name := range badNames {
		t.Run("bad name "+name, func(t *testing.T) {
			m := baseTestManifest(ArchAMD64)
			m.Resources[0].Name = name
			if err := m.Validate(); !errors.Is(err, ErrResource) {
				t.Fatalf("Validate error = %v, want ErrResource", err)
			}
		})
	}

	t.Run("worker count", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = append(m.Resources, testResource(RoleWorker, "second-worker.exe", "x"))
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("missing core", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{m.Resources[0], m.Resources[3]}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("too many support", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{
			testResource(RoleWorker, "engine-worker.exe", "w"),
			testResource(RoleCore, "NanaZip.Core.dll", "c"),
			testResource(RoleLicense, "NOTICE.md", "l"),
		}
		for i := 0; i < MaxSupportResources+1; i++ {
			m.Resources = append(m.Resources, testResource(RoleSupport, "Support"+string(rune('A'+i))+".dll", "s"))
		}
		if err := m.Validate(); !errors.Is(err, ErrLimit) {
			t.Fatalf("error = %v, want ErrLimit", err)
		}
	})
	t.Run("no license", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{m.Resources[0], m.Resources[1]}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("too many licenses", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{m.Resources[0], m.Resources[1]}
		for i := 0; i < MaxLicenseResources+1; i++ {
			m.Resources = append(m.Resources, testResource(RoleLicense, "L"+string(rune('A'+i%26))+string(rune('a'+i/26))+".md", "x"))
		}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("too many resources", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{m.Resources[0], m.Resources[1]}
		for i := 0; i < MaxResources-1; i++ {
			m.Resources = append(m.Resources, testResource(RoleLicense, "L"+string(rune('A'+i%26))+string(rune('a'+i/26))+".md", "x"))
		}
		if err := m.Validate(); !errors.Is(err, ErrLimit) {
			t.Fatalf("error = %v, want ErrLimit", err)
		}
	})
	t.Run("casefold duplicate", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{base[0], base[1],
			testResource(RoleLicense, "licenses/A.md", "a"),
			testResource(RoleLicense, "licenses/a.md", "b"),
		}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("unicode casefold duplicate", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{base[0], base[1],
			testResource(RoleLicense, "licenses/caf\u00e9.md", "a"),
			testResource(RoleLicense, "licenses/cafe\u0301.md", "b"),
		}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("directory prefix collision", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{base[0], base[1],
			testResource(RoleLicense, "licenses", "a"),
			testResource(RoleLicense, "licenses/NanaZip-License.md", "b"),
		}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("duplicate across roles", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{
			testResource(RoleWorker, "same.exe", "w"),
			testResource(RoleCore, "NanaZip.Core.dll", "c"),
			testResource(RoleLicense, "same.exe", "l"),
		}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
	t.Run("duplicate across roles with wrong extension", func(t *testing.T) {
		m := baseTestManifest(ArchAMD64)
		m.Resources = []Resource{
			testResource(RoleWorker, "same.exe", "w"),
			testResource(RoleCore, "NanaZip.Core.dll", "c"),
			testResource(RoleLicense, "licenses/engine-worker.exe", "l"),
			testResource(RoleSupport, "engine-worker.exe", "s"), // .exe is not a valid support DLL, also name collision
		}
		if err := m.Validate(); !errors.Is(err, ErrResource) {
			t.Fatalf("error = %v, want ErrResource", err)
		}
	})
}

func TestParseManifestRejectsStrictJSONViolations(t *testing.T) {
	m := baseTestManifest(ArchAMD64)
	valid := mustEncodeManifest(t, m)
	mutate := func(fn func(map[string]any)) []byte {
		raw := append([]byte(nil), valid...)
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("test fixture is not JSON: %v", err)
		}
		fn(v)
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal fixture: %v", err)
		}
		return out
	}
	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, ErrManifest},
		{"array root", []byte("[]"), ErrManifest},
		{"null root", []byte("null"), ErrManifest},
		{"trailing object", append(append([]byte(nil), valid...), []byte("{}")...), ErrManifest},
		{"trailing garbage", append(append([]byte(nil), valid...), []byte("x")...), ErrManifest},
		{"invalid utf8", append(append([]byte(nil), valid...), 0xff), ErrManifest},
		{"unknown top field", mutate(func(v map[string]any) { v["publisher"] = "Acme" }), ErrManifest},
		{"publisher trust field", mutate(func(v map[string]any) { v["signed"] = true }), ErrManifest},
		{"wrong-case field", []byte(strings.Replace(string(valid), `"format"`, `"Format"`, 1)), ErrManifest},
		{"duplicate top key", []byte(strings.Replace(string(valid), `"format":"7z",`, `"format":"7z","format":"7z",`, 1)), ErrManifest},
		{"duplicate nested key", []byte(strings.Replace(string(valid), `"size":123`, `"size":123,"size":123`, 1)), ErrManifest},
		{"format zip", mutate(func(v map[string]any) { v["format"] = "zip" }), ErrManifest},
		{"format codec", mutate(func(v map[string]any) { v["format"] = "LZMA2" }), ErrManifest},
		{"missing schema", mutate(func(v map[string]any) { delete(v, "schema") }), ErrManifest},
		{"null payload", mutate(func(v map[string]any) { v["payload"] = nil }), ErrManifest},
		{"null buildId", []byte(strings.Replace(string(valid), `"buildId":"build-1"`, `"buildId":null`, 1)), ErrManifest},
		{"null resources", mutate(func(v map[string]any) { v["resources"] = nil }), ErrManifest},
		{"resources object", mutate(func(v map[string]any) { v["resources"] = map[string]any{} }), ErrManifest},
		{"payload size string", mutate(func(v map[string]any) { v["payload"].(map[string]any)["size"] = "123" }), ErrManifest},
		{"payload size float", mutate(func(v map[string]any) { v["payload"].(map[string]any)["size"] = 1.5 }), ErrManifest},
		{"payload size negative", mutate(func(v map[string]any) { v["payload"].(map[string]any)["size"] = -1 }), ErrManifest},
		{"payload size overflow", mutate(func(v map[string]any) { v["payload"].(map[string]any)["size"] = "18446744073709551616" }), ErrManifest},
		{"target arch type", mutate(func(v map[string]any) { v["targetArch"] = 64 }), ErrManifest},
		{"wrong arch", mutate(func(v map[string]any) { v["targetArch"] = "386" }), ErrArch},
		{"resource extra field", mutate(func(v map[string]any) { v["resources"].([]any)[0].(map[string]any)["x"] = 1 }), ErrManifest},
		{"resource name unsafe", mutate(func(v map[string]any) { v["resources"].([]any)[0].(map[string]any)["name"] = "../evil.exe" }), ErrResource},
		{"resource null", mutate(func(v map[string]any) { v["resources"].([]any)[0] = nil }), ErrManifest},
		{"resource size null", mutate(func(v map[string]any) { v["resources"].([]any)[0].(map[string]any)["size"] = nil }), ErrManifest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest(tc.data)
			if err == nil {
				t.Fatal("ParseManifest accepted invalid JSON")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("ParseManifest error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestParseManifestRejectsCredentialFields(t *testing.T) {
	m := baseTestManifest(ArchAMD64)
	valid := mustEncodeManifest(t, m)
	const secret = "SFX-TOPSECRET-DO-NOT-ECHO"
	cases := []struct {
		name string
		mut  func(map[string]any)
	}{
		{"top password", func(v map[string]any) { v["password"] = secret }},
		{"top Password", func(v map[string]any) { v["Password"] = secret }},
		{"top passwd", func(v map[string]any) { v["passwd"] = secret }},
		{"top pwd", func(v map[string]any) { v["pwd"] = secret }},
		{"top pass", func(v map[string]any) { v["pass"] = secret }},
		{"top passphrase", func(v map[string]any) { v["passphrase"] = secret }},
		{"top secret", func(v map[string]any) { v["secret"] = secret }},
		{"top authorization", func(v map[string]any) { v["authorization"] = secret }},
		{"top credentials", func(v map[string]any) { v["credentials"] = map[string]any{"user": "x", "pass": secret} }},
		{"nested resource token", func(v map[string]any) {
			v["resources"].([]any)[0].(map[string]any)["token"] = secret
		}},
		{"nested resource apiKey", func(v map[string]any) {
			v["resources"].([]any)[0].(map[string]any)["apiKey"] = secret
		}},
		{"nested resource api-key", func(v map[string]any) {
			v["resources"].([]any)[0].(map[string]any)["api-key"] = secret
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var v map[string]any
			if err := json.Unmarshal(valid, &v); err != nil {
				t.Fatal(err)
			}
			tc.mut(v)
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseManifest(data)
			if !errors.Is(err, ErrCredential) {
				t.Fatalf("ParseManifest error = %v, want ErrCredential", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("credential value leaked in error")
			}
		})
	}
}
