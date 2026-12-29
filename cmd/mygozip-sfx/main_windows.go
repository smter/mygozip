//go:build windows

package main

import (
	"context"
	"os"
	"runtime"

	"mygozip/cmd/mygozip-sfx/assets"
	"mygozip/internal/sfxruntime"
)

func main() { os.Exit(run()) }

func run() int {
	// The Win32 window and its message loop must stay on one OS thread.
	runtime.LockOSThread()
	if len(os.Args) > 1 {
		// The SFX host accepts no command-line options: no -p/-o/-y, no hidden
		// bypass of the UI, password prompt or overwrite confirmation.
		showFatalMessage(sfxruntime.Text(detectLanguage(), "ui.args"))
		return 2
	}
	ui, err := newWin32UI()
	if err != nil {
		showFatalMessage("MyGoZip SFX: " + err.Error())
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	ui.SetCancel(cancel)
	type outcome struct {
		res sfxruntime.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, rerr := sfxruntime.Run(ctx, sfxruntime.Options{
			Embedded:   assets.Runtime(),
			UI:         ui,
			Language:   ui.Language(),
			OpenEngine: openSfxEngine,
		})
		done <- outcome{res: res, err: rerr}
		ui.Quit()
	}()
	ui.MessageLoop()
	out := <-done
	cancel()
	ui.Close()
	if out.err != nil && !sfxruntime.IsCancelled(out.err) {
		return 1
	}
	return 0
}
