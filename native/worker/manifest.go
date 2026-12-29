package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed manifest_source.json
var sourceManifestJSON []byte

const (
	expectedUpstreamCommit = "b41904d1c7d5ea8401af91b107f8f6c9411d3df5"
	expectedUpstreamTag    = "7.0.1935.0"
)

type sourceManifest struct {
	Name            string `json:"name"`
	ProtocolVersion int    `json:"protocolVersion"`
	ABIVersion      uint32 `json:"abiVersion"`
	Upstream        struct {
		Repository string `json:"repository"`
		Tag        string `json:"tag"`
		TagObject  string `json:"tagObject"`
		Commit     string `json:"commit"`
		Version    string `json:"version"`
	} `json:"upstream"`
	Patches []struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	} `json:"patches"`
}

type buildManifest struct {
	Schema     int    `json:"schema"`
	ABIVersion uint32 `json:"abiVersion"`
	Upstream   struct {
		Tag       string `json:"tag"`
		TagObject string `json:"tagObject"`
		Commit    string `json:"commit"`
	} `json:"upstream"`
}

func loadManifest(moduleDir string) (json.RawMessage, error) {
	var source sourceManifest
	if err := json.Unmarshal(sourceManifestJSON, &source); err != nil {
		return nil, fmt.Errorf("embedded source manifest: %w", err)
	}
	if source.Name != "mygozip-engine-worker" {
		return nil, fmt.Errorf("embedded source manifest names %q", source.Name)
	}
	if source.ProtocolVersion != protocolVersion {
		return nil, fmt.Errorf("embedded protocol %d, worker speaks %d", source.ProtocolVersion, protocolVersion)
	}
	if source.ABIVersion != engineABIVersion() {
		return nil, fmt.Errorf("embedded ABI %d, engine ABI %d", source.ABIVersion, engineABIVersion())
	}
	if source.Upstream.Commit != expectedUpstreamCommit || source.Upstream.Tag != expectedUpstreamTag {
		return nil, fmt.Errorf("embedded source provenance mismatch")
	}

	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(sourceManifestJSON, &merged); err != nil {
		return nil, fmt.Errorf("embedded source manifest: %w", err)
	}

	buildPath := filepath.Join(moduleDir, "engine-build.json")
	buildRaw := json.RawMessage("null")
	data, err := os.ReadFile(buildPath)
	switch {
	case err == nil:
		var build buildManifest
		if err := json.Unmarshal(data, &build); err != nil {
			return nil, fmt.Errorf("engine-build.json: %w", err)
		}
		if build.ABIVersion != source.ABIVersion {
			return nil, fmt.Errorf("engine-build.json ABI %d does not match worker ABI %d", build.ABIVersion, source.ABIVersion)
		}
		if build.Upstream.Commit != source.Upstream.Commit || build.Upstream.Tag != source.Upstream.Tag {
			return nil, fmt.Errorf("engine-build.json upstream %s/%s does not match stable tag source", build.Upstream.Tag, build.Upstream.Commit)
		}
		if build.Upstream.TagObject != source.Upstream.TagObject {
			return nil, fmt.Errorf("engine-build.json tag object does not match")
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 {
			return nil, fmt.Errorf("engine-build.json is empty")
		}
		buildRaw = json.RawMessage(trimmed)
	case os.IsNotExist(err):
		return nil, fmt.Errorf("engine-build.json is missing beside the worker")
	default:
		return nil, fmt.Errorf("engine-build.json: %w", err)
	}
	merged["build"] = buildRaw

	features := advertisedProtocolFeatures()
	features = append(features, rebuildProtocolFeatures()...)
	features = append(features, benchmarkProtocolFeatures()...)
	if len(features) > 0 {
		raw, err := json.Marshal(features)
		if err != nil {
			return nil, fmt.Errorf("protocol features: %w", err)
		}
		merged["protocolFeatures"] = raw
	}

	out, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("merge manifest: %w", err)
	}
	return out, nil
}
