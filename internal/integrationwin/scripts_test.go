package integrationwin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"mygozip/internal/integration"
)

func TestFixedPowerShellScriptsAreConstantAndShellFree(t *testing.T) {
	scripts := map[string]string{
		"query":     powerShellQueryPackage,
		"signature": powerShellSignature,
		"add":       powerShellAddPackage,
		"remove":    powerShellRemovePackage,
	}
	forbidden := []string{
		"ExecutionPolicy", "Bypass", "certutil", "Import-Certificate", "New-SelfSignedCertificate",
		"Set-ExecutionPolicy", "Invoke-Expression", "iex ", "Start-Process", "cmd.exe", "ShellExecute",
		"SetAppAsDefault", "UserChoice", "reg add", "regsvr32",
	}
	for name, script := range scripts {
		for _, bad := range forbidden {
			if strings.Contains(script, bad) {
				t.Errorf("%s script contains forbidden token %q", name, bad)
			}
		}
		if !strings.Contains(script, "Read-Request") || !strings.Contains(script, "Require-Keys") {
			t.Errorf("%s script lacks strict request validation", name)
		}
		if !strings.Contains(script, "ConvertFrom-Json") {
			t.Errorf("%s script does not parse stdin JSON", name)
		}
		if got := decodeMustPowerShell(t, encodePowerShellScript(script)); got != script {
			t.Errorf("%s script encoded command does not round-trip as UTF-16LE", name)
		}
		raw, err := base64.StdEncoding.DecodeString(encodePowerShellScript(script))
		if err != nil || string(raw) != string(utf16LEPlain(script)) {
			t.Errorf("%s script encoded command is not plain UTF-16LE base64: %v", name, err)
		}
	}
	if !strings.Contains(powerShellQueryPackage, "Get-AppxPackage -Name $name") || !strings.Contains(powerShellQueryPackage, "packageFullName") {
		t.Error("query script must query by bound variable and return strict fields")
	}
	if !strings.Contains(powerShellSignature, "Get-AuthenticodeSignature -LiteralPath $path") || !strings.Contains(powerShellSignature, "SignerCertificate") {
		t.Error("signature script must use bound path and read SignerCertificate")
	}
	if !strings.Contains(powerShellAddPackage, "Add-AppxPackage -Path $path -ExternalLocation $ext -ErrorAction Stop") {
		t.Error("add script must use bound variables for path and external location")
	}
	if !strings.Contains(powerShellRemovePackage, "Remove-AppxPackage -Package ([string]$r.PackageFullName)") ||
		!strings.Contains(powerShellRemovePackage, "Publisher -eq $publisher") ||
		!strings.Contains(powerShellRemovePackage, "Version -eq $version") ||
		!strings.Contains(powerShellRemovePackage, "InstallLocation") {
		t.Error("remove script must match publisher/version/location before removing the package")
	}
	// Each script requires an exact set of request keys.
	checks := []struct {
		script string
		want   string
	}{
		{powerShellQueryPackage, "Require-Keys $req @('name')"},
		{powerShellSignature, "Require-Keys $req @('path')"},
		{powerShellAddPackage, "Require-Keys $req @('path','externalLocation','name','publisher','version')"},
		{powerShellRemovePackage, "Require-Keys $req @('name','publisher','version','externalLocation')"},
	}
	for _, c := range checks {
		if !strings.Contains(c.script, c.want) {
			t.Errorf("script missing exact key check %q", c.want)
		}
	}
	// The encoded command is one base64 token with no whitespace; the fixed
	// arguments contain no shell and no policy bypass.
	for name, script := range scripts {
		encoded := encodePowerShellScript(script)
		if encoded == "" || strings.ContainsAny(encoded, " \t\r\n") {
			t.Errorf("%s encoded script is not a single token", name)
		}
	}
}

func decodeMustPowerShell(t *testing.T, encoded string) string {
	t.Helper()
	script, err := decodePowerShellForTest(encoded)
	if err != nil {
		t.Fatalf("decode encoded script: %v", err)
	}
	return script
}

func decodeFixedArgv(t *testing.T, argv []string) string {
	t.Helper()
	if len(argv) != 5 || argv[0] != "-NoLogo" || argv[1] != "-NoProfile" || argv[2] != "-NonInteractive" || argv[3] != "-EncodedCommand" {
		t.Fatalf("unexpected fixed argv: %v", argv)
	}
	for _, a := range argv {
		if strings.Contains(a, "ExecutionPolicy") || strings.Contains(a, "Bypass") {
			t.Fatalf("argv bypasses execution policy: %v", argv)
		}
	}
	return decodeMustPowerShell(t, argv[4])
}

func TestFixedScriptInvocationShape(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)

	// Query command: fixed exe, fixed argv, JSON stdin with exactly the name.
	if _, err := env.a.queryPackages(ctx); err != nil {
		t.Fatalf("queryPackages: %v", err)
	}
	cmds := env.proc.commands()
	if len(cmds) != 1 {
		t.Fatalf("commands = %d, want 1", len(cmds))
	}
	cmd := cmds[0]
	if cmd.Exe != testPowerShell {
		t.Fatalf("exe = %q", cmd.Exe)
	}
	if script := decodeFixedArgv(t, cmd.Args); script != powerShellQueryPackage {
		t.Fatal("query invoked the wrong script")
	}
	if len(cmd.Stdin) > 4096 {
		t.Fatalf("stdin too large: %d", len(cmd.Stdin))
	}
	var q map[string]any
	dec := json.NewDecoder(strings.NewReader(string(cmd.Stdin)))
	if err := dec.Decode(&q); err != nil || len(q) != 1 || q["name"] != testPackageName {
		t.Fatalf("query stdin = %s err=%v", cmd.Stdin, err)
	}

	// Signature query: path is the fixed artifact under the trusted install root.
	if _, err := env.a.readMSIXSignature(ctx); err != nil {
		t.Fatalf("readMSIXSignature: %v", err)
	}
	cmds = env.proc.commands()
	sigCmd := cmds[len(cmds)-1]
	if script := decodeFixedArgv(t, sigCmd.Args); script != powerShellSignature {
		t.Fatal("signature invoked the wrong script")
	}
	var sigReq struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(sigCmd.Stdin, &sigReq); err != nil || sigReq.Path != testMSIXPath() {
		t.Fatalf("signature stdin = %s err=%v, want fixed path %q", sigCmd.Stdin, err, testMSIXPath())
	}

	// Add and remove requests carry only the expected keys; the package path is
	// always the fixed path, never caller-controlled.
	item := testPackageItem(t)
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()}); err != nil {
		t.Fatalf("package create: %v", err)
	}
	cmds = env.proc.commands()
	addCmd := cmds[len(cmds)-2] // last is post-deploy query
	if script := decodeFixedArgv(t, addCmd.Args); script != powerShellAddPackage {
		t.Fatal("add invoked the wrong script")
	}
	var addReq map[string]any
	if err := json.Unmarshal(addCmd.Stdin, &addReq); err != nil {
		t.Fatalf("add stdin: %v", err)
	}
	if len(addReq) != 5 || addReq["path"] != testMSIXPath() || addReq["externalLocation"] != testInstallDir ||
		addReq["name"] != testPackageName || addReq["publisher"] != testPublisher || addReq["version"] != testPackageVersion {
		t.Fatalf("add request = %#v", addReq)
	}
	if err := env.a.Mutate(ctx, integration.Mutation{Op: integration.MutationDelete, Item: item, Expect: expectValue(item)}); err != nil {
		t.Fatalf("package delete: %v", err)
	}
	cmds = env.proc.commands()
	removeCmd := cmds[len(cmds)-2]
	if script := decodeFixedArgv(t, removeCmd.Args); script != powerShellRemovePackage {
		t.Fatal("remove invoked the wrong script")
	}
	var removeReq map[string]any
	if err := json.Unmarshal(removeCmd.Stdin, &removeReq); err != nil {
		t.Fatalf("remove stdin: %v", err)
	}
	if len(removeReq) != 4 || removeReq["name"] != testPackageName || removeReq["publisher"] != testPublisher ||
		removeReq["version"] != testPackageVersion || removeReq["externalLocation"] != canonicalWindowsPath(testInstallDir) {
		t.Fatalf("remove request = %#v", removeReq)
	}
}

func TestCallerDataIsOnlyCarriedInStdinJSON(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, testManifest("7z"), 22631, ArchAMD64)
	pkg := testPackageConfig()
	pkg.Publisher = "CN=MyGoZip $(Start-Process calc) & ; 'quote'"
	env.proc.sig.Subject = pkg.Publisher
	spec := packageSpec{
		Name:             pkg.IdentityName,
		Publisher:        pkg.Publisher,
		Version:          pkg.Version,
		ExternalLocation: canonicalWindowsPath(testInstallDir),
	}
	value, err := encodePackageItem(spec)
	if err != nil {
		t.Fatalf("encode package item with special-character publisher: %v", err)
	}
	item := integration.Item{Component: integration.ComponentContextMenu, ID: integration.ItemID(msixItemPrefix + spec.Name), Value: value}
	adapter := newAdapterWith(t, env, testManifest("7z"), pkg)
	if err := adapter.Mutate(ctx, integration.Mutation{Op: integration.MutationCreate, Item: item, Expect: expectAbsent()}); err != nil {
		t.Fatalf("create with special-character publisher: %v", err)
	}
	foundAdd := false
	for _, cmd := range env.proc.commands() {
		if len(cmd.Args) != 5 {
			continue
		}
		script, err := decodePowerShellForTest(cmd.Args[4])
		if err != nil {
			continue
		}
		for _, arg := range cmd.Args {
			if strings.Contains(arg, "Start-Process") || strings.Contains(arg, "$(Start-Process") || strings.Contains(arg, "calc") {
				t.Fatalf("caller data leaked into process arguments: %q", arg)
			}
		}
		if strings.Contains(script, "Start-Process") || strings.Contains(script, "$(Start-Process") {
			t.Fatal("caller data was concatenated into the fixed script")
		}
		if script == powerShellAddPackage {
			foundAdd = true
			var req map[string]any
			if err := json.Unmarshal(cmd.Stdin, &req); err != nil {
				t.Fatalf("add stdin: %v", err)
			}
			if req["publisher"] != pkg.Publisher {
				t.Fatalf("publisher not carried via stdin JSON: %#v", req["publisher"])
			}
		}
	}
	if !foundAdd {
		t.Fatal("expected a fixed add invocation")
	}
}
