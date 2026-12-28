package integrationwin

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"unicode/utf16"
)

// The fixed PowerShell scripts below are compiled constants. They are passed
// to powershell.exe with -EncodedCommand (UTF-16LE base64) and read their
// request as strict JSON from stdin. No caller string is ever concatenated
// into script text or a command line. The scripts validate the request shape
// again and only call the fixed Appx cmdlets with bound variables.
const powerShellPrologue = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$utf8 = New-Object System.Text.UTF8Encoding($false)
[Console]::InputEncoding = $utf8
[Console]::OutputEncoding = $utf8
function Require-Keys($obj, [string[]]$expected) {
  if ($null -eq $obj) { throw 'invalid request' }
  $names = @($obj.PSObject.Properties | ForEach-Object { $_.Name })
  if ($names.Count -ne $expected.Count) { throw 'invalid request' }
  foreach ($n in $expected) { if ($names -notcontains $n) { throw 'invalid request' } }
}
function Assert-Text([string]$value) {
  if ([string]::IsNullOrEmpty($value) -or $value.Length -gt 256) { throw 'invalid request' }
  foreach ($ch in $value.ToCharArray()) { if ([int]$ch -lt 32 -or [int]$ch -eq 127) { throw 'invalid request' } }
  return $value
}
function Assert-WinPath([string]$value) {
  if ([string]::IsNullOrEmpty($value) -or $value.Length -gt 260) { throw 'invalid path' }
  if ($value -notmatch '^[A-Za-z]:\\[^\\/:*?"<>|]+(\\[^\\/:*?"<>|]+)*$') { throw 'invalid path' }
  $segments = $value.Substring(3).Split('\')
  foreach ($seg in $segments) {
    if ($seg -eq '.' -or $seg -eq '..' -or $seg.EndsWith('.') -or $seg.EndsWith(' ')) { throw 'invalid path' }
  }
  return $value
}
function Read-Request {
  $raw = [Console]::In.ReadToEnd()
  if ([string]::IsNullOrWhiteSpace($raw) -or $raw.Length -gt 4096) { throw 'invalid request' }
  return ($raw | ConvertFrom-Json)
}
`

const powerShellQueryPackage = powerShellPrologue + `
try {
  $req = Read-Request
  Require-Keys $req @('name')
  $name = Assert-Text ([string]$req.name)
  if ($name -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]{2,49}$') { throw 'invalid name' }
  $rows = @(Get-AppxPackage -Name $name -ErrorAction SilentlyContinue | ForEach-Object {
    [pscustomobject]@{
      name = [string]$_.Name
      publisher = [string]$_.Publisher
      version = [string]$_.Version
      architecture = [string]$_.Architecture
      installLocation = [string]$_.InstallLocation
      status = [string]$_.Status
      signatureKind = [string]$_.SignatureKind
      packageFullName = [string]$_.PackageFullName
    }
  })
  $rows = @($rows)
  if ($rows.Count -eq 0) {
    [Console]::Out.Write('[]')
  } elseif ($rows.Count -eq 1) {
    [Console]::Out.Write('[' + (ConvertTo-Json -InputObject $rows[0] -Compress -Depth 4) + ']')
  } else {
    [Console]::Out.Write((ConvertTo-Json -InputObject ([object[]]$rows) -Compress -Depth 4))
  }
} catch {
  [Console]::Error.Write('integration request failed')
  exit 1
}
`

const powerShellSignature = powerShellPrologue + `
try {
  $req = Read-Request
  Require-Keys $req @('path')
  $path = Assert-WinPath ([string]$req.path)
  $sig = Get-AuthenticodeSignature -LiteralPath $path -ErrorAction Stop
  $subject = ''
  if ($null -ne $sig.SignerCertificate) { $subject = [string]$sig.SignerCertificate.Subject }
  $out = [pscustomobject]@{ status = [string]$sig.Status; subject = $subject }
  [Console]::Out.Write((ConvertTo-Json -InputObject $out -Compress -Depth 3))
} catch {
  [Console]::Error.Write('integration request failed')
  exit 1
}
`

const powerShellAddPackage = powerShellPrologue + `
try {
  $req = Read-Request
  Require-Keys $req @('path','externalLocation','name','publisher','version')
  $path = Assert-WinPath ([string]$req.path)
  $ext = Assert-WinPath ([string]$req.externalLocation)
  $name = Assert-Text ([string]$req.name)
  if ($name -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]{2,49}$') { throw 'invalid name' }
  $publisher = Assert-Text ([string]$req.publisher)
  if (-not $publisher.StartsWith('CN=')) { throw 'invalid publisher' }
  $version = Assert-Text ([string]$req.version)
  if ($version -notmatch '^(0|[1-9][0-9]{0,4})[.](0|[1-9][0-9]{0,4})[.](0|[1-9][0-9]{0,4})[.](0|[1-9][0-9]{0,4})$') { throw 'invalid version' }
  Add-AppxPackage -Path $path -ExternalLocation $ext -ErrorAction Stop
  [Console]::Out.Write('{"ok":true}')
} catch {
  [Console]::Error.Write('integration request failed')
  exit 1
}
`

const powerShellRemovePackage = powerShellPrologue + `
try {
  $req = Read-Request
  Require-Keys $req @('name','publisher','version','externalLocation')
  $name = Assert-Text ([string]$req.name)
  if ($name -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]{2,49}$') { throw 'invalid name' }
  $publisher = Assert-Text ([string]$req.publisher)
  if (-not $publisher.StartsWith('CN=')) { throw 'invalid publisher' }
  $version = Assert-Text ([string]$req.version)
  if ($version -notmatch '^(0|[1-9][0-9]{0,4})[.](0|[1-9][0-9]{0,4})[.](0|[1-9][0-9]{0,4})[.](0|[1-9][0-9]{0,4})$') { throw 'invalid version' }
  $ext = Assert-WinPath ([string]$req.externalLocation)
  $norm = ([string]$ext).TrimEnd([char]92)
  $rows = @(Get-AppxPackage -Name $name -ErrorAction SilentlyContinue | Where-Object {
    ([string]$_.Publisher -eq $publisher) -and
    ([string]$_.Version -eq $version) -and
    (([string]$_.InstallLocation).TrimEnd([char]92) -ieq $norm)
  })
  $rows = @($rows)
  if ($rows.Count -eq 0) {
    [Console]::Out.Write('{"ok":true,"removed":0}')
  } else {
    foreach ($r in $rows) { Remove-AppxPackage -Package ([string]$r.PackageFullName) -ErrorAction Stop }
    [Console]::Out.Write('{"ok":true,"removed":' + $rows.Count + '}')
  }
} catch {
  [Console]::Error.Write('integration request failed')
  exit 1
}
`

// utf16LEPlain encodes s as UTF-16LE without a terminator, as required by
// powershell.exe -EncodedCommand.
func utf16LEPlain(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:], u)
	}
	return out
}

func encodePowerShellScript(script string) string {
	return base64.StdEncoding.EncodeToString(utf16LEPlain(script))
}

func (a *Adapter) runScript(ctx context.Context, script string, request any) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, fmt.Errorf("integrationwin: %w", err)
	}
	var stdin []byte
	if request != nil {
		var err error
		stdin, err = json.Marshal(request)
		if err != nil {
			return CommandResult{}, fmt.Errorf("integrationwin: encode fixed script request: %w", err)
		}
	}
	cmd := Command{
		Exe:       a.cfg.powershellExe,
		Args:      []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePowerShellScript(script)},
		Stdin:     stdin,
		MaxStdout: maxPSOutputBytes,
		MaxStderr: maxPSErrorBytes,
	}
	res, err := a.deps.Processes.Run(ctx, cmd)
	if err != nil {
		return CommandResult{}, fmt.Errorf("integrationwin: run fixed PowerShell script: %w", err)
	}
	return res, nil
}

func (a *Adapter) runScriptForOutput(ctx context.Context, label, script string, request any) ([]byte, error) {
	res, err := a.runScript(ctx, script, request)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("integrationwin: %s failed (exit code %d)", label, res.ExitCode)
	}
	if len(res.Stdout) > maxPSOutputBytes {
		return nil, fmt.Errorf("integrationwin: %s output is too large", label)
	}
	return res.Stdout, nil
}

type packageQueryRequest struct {
	Name string `json:"name"`
}

func (a *Adapter) queryPackages(ctx context.Context) ([]packageRow, error) {
	out, err := a.runScriptForOutput(ctx, "package query", powerShellQueryPackage, packageQueryRequest{Name: a.cfg.packageSpec.Name})
	if err != nil {
		return nil, err
	}
	rows, err := decodePackageRows(out)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Name != a.cfg.packageSpec.Name {
			return nil, fmt.Errorf("%w: package query returned an unexpected package name", ErrUnexpectedState)
		}
	}
	return rows, nil
}

type signatureQueryRequest struct {
	Path string `json:"path"`
}

func (a *Adapter) readMSIXSignature(ctx context.Context) (signatureResult, error) {
	out, err := a.runScriptForOutput(ctx, "MSIX signature query", powerShellSignature, signatureQueryRequest{Path: a.cfg.msixPath})
	if err != nil {
		return signatureResult{}, err
	}
	return decodeSignatureResult(out)
}

type addPackageRequest struct {
	Path             string `json:"path"`
	ExternalLocation string `json:"externalLocation"`
	Name             string `json:"name"`
	Publisher        string `json:"publisher"`
	Version          string `json:"version"`
}

func (a *Adapter) addPackage(ctx context.Context, spec packageSpec) error {
	req := addPackageRequest{
		Path:             a.cfg.msixPath,
		ExternalLocation: a.cfg.installDir,
		Name:             spec.Name,
		Publisher:        spec.Publisher,
		Version:          spec.Version,
	}
	_, err := a.runScriptForOutput(ctx, "package deployment", powerShellAddPackage, req)
	return err
}

type removePackageRequest struct {
	Name             string `json:"name"`
	Publisher        string `json:"publisher"`
	Version          string `json:"version"`
	ExternalLocation string `json:"externalLocation"`
}

func (a *Adapter) removePackage(ctx context.Context, spec packageSpec) error {
	req := removePackageRequest{
		Name:             spec.Name,
		Publisher:        spec.Publisher,
		Version:          spec.Version,
		ExternalLocation: spec.ExternalLocation,
	}
	_, err := a.runScriptForOutput(ctx, "package removal", powerShellRemovePackage, req)
	return err
}
