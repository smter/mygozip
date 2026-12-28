package integrationwin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestSourcePolicySelfScopeAndNoOSBypass locks in the source-level policy that
// backs the security claims: only self-scoped item paths, HKCU-only registry
// code, no shell, no execution-policy bypass, no certificate installation, no
// foreign-path enumeration, and no real OS access outside the Windows
// production files.
func TestSourcePolicySelfScopeAndNoOSBypass(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	allowedImports := map[string]bool{
		"bytes": true, "context": true, "crypto/sha256": true, "encoding/base64": true,
		"encoding/binary": true, "encoding/hex": true, "encoding/json": true, "errors": true,
		"fmt": true, "io": true, "os": true, "os/exec": true, "regexp": true, "sort": true,
		"strconv": true, "strings": true, "sync": true, "syscall": true, "time": true,
		"unicode": true, "unicode/utf16": true, "unicode/utf8": true, "unsafe": true,
		"golang.org/x/sys/windows": true, "golang.org/x/sys/windows/registry": true,
		"mygozip/internal/integration": true,
	}
	forbiddenLiterals := []string{
		"ExecutionPolicy", "Bypass", "certutil", "Import-Certificate", "New-SelfSignedCertificate",
		"Set-ExecutionPolicy", "UserChoice", "SetAppAsDefault", "DllRegisterServer", "DllUnregisterServer",
		"reg add", "regsvr32", "ReadSubKeyNames", "EnumValue", "Invoke-Expression",
		"Start-Process", "cmd.exe", "ShellExecute", "powershell.exe -Command",
	}
	appxCmdlets := []string{"Add-AppxPackage", "Remove-AppxPackage", "Get-AppxPackage", "Get-AuthenticodeSignature"}
	forbiddenOSWrites := map[string]bool{
		"WriteFile": true, "Create": true, "Remove": true, "RemoveAll": true, "Mkdir": true,
		"MkdirAll": true, "Chmod": true, "Chtimes": true, "Rename": true, "Truncate": true,
		"OpenFile": true, "Symlink": true, "Link": true,
	}
	seenProduction := map[string]bool{}
	seenRegistryCreate := false
	seenExecCommand := false
	seenShellScript := false
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		seenProduction[name] = true
		path := name
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		windowsFile := strings.HasSuffix(name, "_windows.go")
		for _, imp := range file.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s import %q: %v", name, imp.Path.Value, err)
			}
			if !allowedImports[ip] {
				t.Errorf("%s imports disallowed package %q", name, ip)
			}
			if strings.HasPrefix(ip, "net") || strings.HasPrefix(ip, "os/user") || (strings.HasPrefix(ip, "mygozip/") && ip != "mygozip/internal/integration") {
				t.Errorf("%s imports forbidden network/user/UI package %q", name, ip)
			}
			switch ip {
			case "os/exec":
				if name != "process_windows.go" {
					t.Errorf("os/exec imported outside process_windows.go: %s", name)
				}
			case "golang.org/x/sys/windows", "golang.org/x/sys/windows/registry":
				if !windowsFile {
					t.Errorf("Windows-only package %q imported by non-Windows file %s", ip, name)
				}
			case "syscall", "unsafe":
				if name != "registry_windows.go" && name != "process_windows.go" {
					t.Errorf("%q imported outside Windows production files: %s", ip, name)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BasicLit:
				if node.Kind != token.STRING {
					return true
				}
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				for _, bad := range forbiddenLiterals {
					if strings.Contains(val, bad) {
						t.Errorf("%s contains forbidden string literal %q", name, bad)
					}
				}
				// Value-name enumeration is allowed only in the Windows registry
				// implementation and only for the single fixed own marker key (see
				// the runtime guard asserted below). No subkey enumeration exists.
				if strings.Contains(val, "ReadValueNames") && name != "registry_windows.go" {
					t.Errorf("%s enumerates registry value names outside registry_windows.go", name)
				}
				for _, cmd := range appxCmdlets {
					if strings.Contains(val, cmd) {
						if name != "scripts.go" {
							t.Errorf("%s embeds Appx/Authenticode cmdlet outside the fixed script constants: %q", name, cmd)
						}
						if name == "scripts.go" {
							seenShellScript = true
						}
					}
				}
				if strings.Contains(val, "Add-AppxPackage") && !strings.Contains(val, "-ExternalLocation $ext") {
					t.Errorf("scripts.go add command is not the fixed variable form")
				}
				if strings.Contains(val, "Get-AuthenticodeSignature") && !strings.Contains(val, "-LiteralPath $path") {
					t.Errorf("scripts.go signature query is not the fixed variable form")
				}
			case *ast.SelectorExpr:
				if id, ok := node.X.(*ast.Ident); ok {
					switch id.Name {
					case "os":
						if forbiddenOSWrites[node.Sel.Name] {
							t.Errorf("%s calls os.%s (production code must be read-only)", name, node.Sel.Name)
						}
					case "exec":
						if node.Sel.Name == "Command" || node.Sel.Name == "CommandContext" {
							if name != "process_windows.go" {
								t.Errorf("%s calls exec.%s outside process_windows.go", name, node.Sel.Name)
							}
							seenExecCommand = true
						}
					case "registry":
						if node.Sel.Name == "LOCAL_MACHINE" || node.Sel.Name == "CLASSES_ROOT" || node.Sel.Name == "USERS" || node.Sel.Name == "CURRENT_CONFIG" {
							t.Errorf("%s references forbidden registry root registry.%s", name, node.Sel.Name)
						}
						if node.Sel.Name == "CreateKey" || node.Sel.Name == "DeleteKey" {
							if name != "registry_windows.go" {
								t.Errorf("%s calls registry.%s outside registry_windows.go", name, node.Sel.Name)
							}
							seenRegistryCreate = true
						}
						if node.Sel.Name == "CURRENT_USER" && name != "registry_windows.go" {
							t.Errorf("%s references registry.CURRENT_USER outside registry_windows.go", name)
						}
					case "windows":
						if node.Sel.Name == "RegOpenKeyEx" || node.Sel.Name == "RegQueryValueEx" {
							t.Errorf("%s bypasses the Registry abstraction with windows.%s", name, node.Sel.Name)
						}
					}
				}
			}
			return true
		})
	}
	for _, required := range []string{"adapter.go", "items.go", "mutate.go", "scripts.go", "doc.go", "deps.go", "errors.go", "registry_windows.go", "process_windows.go", "files_windows.go", "system_windows.go", "system_other.go"} {
		if !seenProduction[required] {
			t.Errorf("expected production file %s is missing", required)
		}
	}
	if !seenRegistryCreate {
		t.Error("expected registry_windows.go to own CreateKey/DeleteKey calls")
	}
	if !seenExecCommand {
		t.Error("expected process_windows.go to own exec.CommandContext")
	}
	if !seenShellScript {
		t.Error("expected the fixed scripts in scripts.go to contain the Appx/Authenticode cmdlets")
	}
	// No file may import the Windows-only packages under a non-Windows name.
	for name := range seenProduction {
		if strings.HasPrefix(name, "system_") && !strings.HasSuffix(name, "_windows.go") && name != "system_other.go" {
			t.Errorf("unexpected system file %s", name)
		}
	}
	regSource, err := os.ReadFile("registry_windows.go")
	if err != nil {
		t.Fatalf("read registry_windows.go: %v", err)
	}
	regText := string(regSource)
	if !strings.Contains(regText, "if keyPath != markerValuesKey {") {
		t.Error("registry value-name enumeration lacks the fixed marker-key runtime guard")
	}
	if strings.Contains(regText, "ReadSubKeyNames") {
		t.Error("registry_windows.go must not enumerate subkeys")
	}
}
