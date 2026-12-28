package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	os.Exit(run())
}

// engineLibHash is set by the build script so a changed static engine library
// forces a relink (Go does not track external archive contents in its cache).
var engineLibHash = "unset"

func parseArgs(args []string) (moduleDir string, dumpCapabilities bool, err error) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--module-dir":
			if i+1 >= len(args) || args[i+1] == "" {
				return "", false, fmt.Errorf("--module-dir needs a value")
			}
			moduleDir = args[i+1]
			i++
		case "--dump-capabilities":
			dumpCapabilities = true
		default:
			// Never echo arbitrary arguments; a mistaken caller could have put
			// sensitive data there by accident.
			return "", false, fmt.Errorf("unsupported argument")
		}
	}
	return moduleDir, dumpCapabilities, nil
}

func run() int {
	moduleDir, dump, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "engine-worker:", err)
		return 2
	}
	if moduleDir == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "engine-worker: can't locate executable")
			return 2
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		moduleDir = filepath.Dir(exe)
	}

	if dump {
		if err := Init(moduleDir); err != nil {
			fmt.Fprintln(os.Stderr, "engine-worker:", err)
			return 1
		}
		payload, err := json.MarshalIndent(CapabilitiesSnapshot(), "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "engine-worker:", err)
			return 1
		}
		payload = append(payload, '\n')
		if _, err := os.Stdout.Write(payload); err != nil {
			return 1
		}
		return 0
	}

	manifest, err := loadManifest(moduleDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "engine-worker:", err)
		return 2
	}

	in := bufio.NewReaderSize(os.Stdin, 64<<10)
	out := bufio.NewWriterSize(os.Stdout, 64<<10)
	fw := &frameWriter{w: out}

	if err := Init(moduleDir); err != nil {
		fw.writeJSON(errorMsg{Type: "error", Code: "engineUnavailable", Message: err.Error()})
		return 1
	}
	caps := CapabilitiesSnapshot()

	payload, err := ReadFrame(in, maxFrameBytes)
	if err != nil {
		fw.writeJSON(errorMsg{Type: "error", Code: frameErrorCode(err), Message: "can't read hello frame"})
		return 2
	}
	msg, perr := decodeInbound(payload)
	if perr != nil {
		fw.writeJSON(errorMsg{Type: "error", Code: perr.Code, Message: perr.Message})
		return 2
	}
	hello, ok := msg.(*helloMsg)
	if !ok {
		fw.writeJSON(errorMsg{Type: "error", Code: "badHandshake", Message: "first message must be hello"})
		return 2
	}
	if hello.Protocol != protocolVersion {
		fw.writeJSON(errorMsg{Type: "error", Code: "protocolMismatch", Message: fmt.Sprintf("worker speaks protocol %d, host asked for %d", protocolVersion, hello.Protocol)})
		return 2
	}
	ack := helloAckMsg{
		Type:         "helloAck",
		Protocol:     protocolVersion,
		ABIVersion:   engineABIVersion(),
		Manifest:     manifest,
		Capabilities: &caps,
		Limits:       limitsMsg{MaxFrameBytes: maxFrameBytes},
	}
	if err := fw.writeJSON(ack); err != nil {
		return 2
	}

	srv := newServer(fw, in, caps)
	return srv.serve()
}
