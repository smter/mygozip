// Command assemble-sfx assembles one unsigned MyGoZip SFX file from a fixed
// host template PE, a 7z payload and a private runtime module directory. It
// only writes the unsigned container layout (template + payload + manifest +
// footer); signing the final assembled EXE is a separate release gate.
//
// It is a build/test helper under native/sfx, not part of the product host.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mygozip/internal/sfxformat"
	"mygozip/internal/sfxruntime"
)

func fileInfo(path string) (uint64, string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return 0, "", fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return uint64(n), hex.EncodeToString(h.Sum(nil)), nil
}

func collectResources(moduleDir string) ([]sfxformat.Resource, []byte, error) {
	eb, err := os.ReadFile(filepath.Join(moduleDir, "engine-build.json"))
	if err != nil {
		return nil, nil, fmt.Errorf("engine-build.json: %w", err)
	}
	add := func(role sfxformat.ResourceRole, name string) (sfxformat.Resource, error) {
		size, sum, err := fileInfo(filepath.Join(moduleDir, filepath.FromSlash(name)))
		if err != nil {
			return sfxformat.Resource{}, err
		}
		return sfxformat.Resource{Role: role, Name: name, Size: size, SHA256: sum}, nil
	}
	var out []sfxformat.Resource
	for _, spec := range []struct {
		role sfxformat.ResourceRole
		name string
	}{
		{sfxformat.RoleWorker, "engine-worker.exe"},
		{sfxformat.RoleCore, "NanaZip.Core.dll"},
	} {
		r, err := add(spec.role, spec.name)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, r)
	}
	entries, err := os.ReadDir(moduleDir)
	if err != nil {
		return nil, nil, err
	}
	var supports []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.EqualFold(name, "NanaZip.Core.dll") || !strings.HasSuffix(strings.ToLower(name), ".dll") {
			continue
		}
		supports = append(supports, name)
	}
	sort.Strings(supports)
	for _, name := range supports {
		r, err := add(sfxformat.RoleSupport, name)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, r)
	}
	var licenses []string
	err = filepath.WalkDir(filepath.Join(moduleDir, "licenses"), func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(moduleDir, p)
		if rerr != nil {
			return rerr
		}
		licenses = append(licenses, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("licenses: %w", err)
	}
	sort.Strings(licenses)
	for _, name := range licenses {
		r, err := add(sfxformat.RoleLicense, name)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, r)
	}
	return out, eb, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "assemble-sfx:", err)
		os.Exit(1)
	}
}

func run() error {
	var templatePath, payloadPath, outPath, moduleDir, arch, appVersion, templateBuildID string
	var describe bool
	flag.BoolVar(&describe, "describe", false, "only print resources and the runtime build id for --module/--arch")
	flag.StringVar(&templatePath, "template", "", "host template PE (no overlay, unsigned)")
	flag.StringVar(&payloadPath, "payload", "", "7z payload file")
	flag.StringVar(&outPath, "out", "", "output SFX path (private temp)")
	flag.StringVar(&moduleDir, "module", "", "module directory with worker/Core/licenses/engine-build.json")
	flag.StringVar(&arch, "arch", "", "amd64 or arm64")
	flag.StringVar(&appVersion, "app-version", "0.1.0-dev", "createdBy.appVersion fact")
	flag.StringVar(&templateBuildID, "template-build-id", sfxruntime.TemplateBuildID, "template.buildId fact")
	flag.Parse()
	if describe {
		if moduleDir == "" || arch == "" {
			return errors.New("--describe requires --module and --arch")
		}
		resources, eb, err := collectResources(moduleDir)
		if err != nil {
			return err
		}
		summary := map[string]any{
			"arch": arch, "engineBuildId": sfxruntime.RuntimeBuildID(resources, eb),
			"resources": len(resources),
		}
		pretty, _ := json.MarshalIndent(summary, "", "  ")
		fmt.Println(string(pretty))
		return nil
	}
	if templatePath == "" || payloadPath == "" || outPath == "" || moduleDir == "" || arch == "" {
		return errors.New("--template, --payload, --out, --module and --arch are required")
	}
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("unsupported --arch %q", arch)
	}
	resources, eb, err := collectResources(moduleDir)
	if err != nil {
		return err
	}
	engineBuildID := sfxruntime.RuntimeBuildID(resources, eb)
	tpl, err := os.Open(templatePath)
	if err != nil {
		return err
	}
	defer tpl.Close()
	tplInfo, err := tpl.Stat()
	if err != nil {
		return err
	}
	payload, err := os.Open(payloadPath)
	if err != nil {
		return err
	}
	defer payload.Close()
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	meta := sfxformat.Metadata{
		TargetArch:      sfxformat.Arch(arch),
		TemplateBuildID: templateBuildID,
		AppVersion:      appVersion,
		EngineBuildID:   engineBuildID,
		Resources:       resources,
	}
	res, werr := sfxformat.WriteContainer(out, tpl, tplInfo.Size(), payload, meta)
	if werr == nil {
		werr = out.Sync()
	}
	cerr := out.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(outPath)
		return errors.Join(werr, cerr)
	}
	// Re-open the assembled file with the strict parser before reporting success.
	f, err := os.Open(outPath)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if _, err := sfxformat.OpenContainer(f, fi.Size()); err != nil {
		f.Close()
		_ = os.Remove(outPath)
		return fmt.Errorf("assembled container did not verify: %w", err)
	}
	f.Close()
	size, sum, err := fileInfo(outPath)
	if err != nil {
		return err
	}
	summary := map[string]any{
		"out": outPath, "bytes": size, "sha256": sum,
		"arch": arch, "templateBuildId": templateBuildID, "appVersion": appVersion,
		"engineBuildId": engineBuildID, "resources": len(resources),
		"payloadOffset": res.PayloadOffset, "payloadSize": res.PayloadSize,
		"manifestOffset": res.ManifestOffset, "manifestSize": res.ManifestSize,
		"footerOffset": res.FooterOffset, "containerSize": res.Size,
	}
	pretty, _ := json.MarshalIndent(summary, "", "  ")
	fmt.Println(string(pretty))
	return nil
}
