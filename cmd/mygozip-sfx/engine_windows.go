//go:build windows

package main

import (
	"context"
	"errors"

	"mygozip/internal/enginehost"
	"mygozip/internal/sfxruntime"
)

// openSfxEngine wires the SFX-only enginehost entry point (task-208).
// workerPath and moduleDir are the absolute, hash-verified private per-run
// temp paths supplied by the runtime; there is no fallback to a shared worker,
// PATH or the app resources.
func openSfxEngine(ctx context.Context, workerPath, moduleDir string) (sfxruntime.Engine, error) {
	if workerPath == "" || moduleDir == "" {
		return nil, errors.New("the SFX engine requires explicit private worker and module paths")
	}
	return enginehost.OpenSfxEngine(ctx, enginehost.SfxEngineOptions{WorkerPath: workerPath, ModuleDir: moduleDir})
}
