package appui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/integration"
	"mygozip/internal/shellbridge"
)

// errShellClosed reports a shell request delivered after the controller was
// closed. Its text is fixed and never contains a token or path.
var errShellClosed = errors.New("appui: window is closed")

// HandleShellToken is the typed UI entry point W3 main will call for a shell
// token. It builds the codec for exactly the receiving surface, strictly
// decodes the token, and queues the request until the first frame is ready or
// posts it to the UI thread. Decode errors are returned unchanged (fixed
// sentinels, never echoing the token or a path).
func (c *Controller) HandleShellToken(surface shellbridge.Surface, token string) error {
	switch surface {
	case shellbridge.SurfaceWin10Legacy, shellbridge.SurfaceWin11Modern, shellbridge.SurfaceMacFinder:
	default:
		return fmt.Errorf("%w: surface is not accepted", shellbridge.ErrInvalidSurface)
	}
	codec, err := shellbridge.NewCodec(surface)
	if err != nil {
		return err
	}
	req, err := codec.Decode(token)
	if err != nil {
		return err
	}
	if c.closedFlag.Load() {
		return errShellClosed
	}
	c.shellMu.Lock()
	if c.closedFlag.Load() {
		c.shellMu.Unlock()
		return errShellClosed
	}
	if !c.started {
		c.pendingShell = append(c.pendingShell, req)
		c.shellMu.Unlock()
		return nil
	}
	c.shellMu.Unlock()
	c.post(func() { c.handleShellRequest(req) })
	return nil
}

// handleShellRequest runs one strictly decoded request on the UI thread. The
// token is not an authorization: the command is resolved through the same
// catalog, live capabilities and gates as every other entry point, and the
// paths are explicit inputs rather than a fabricated pane selection.
func (c *Controller) handleShellRequest(req shellbridge.Request) {
	if c.closed {
		return
	}
	id := command.ID(req.Command)
	if !shellbridge.IsShellCommand(req.Command) {
		c.showAlert("shell.rejected", "")
		return
	}
	legacy := isLegacyShellCommand(id)
	paths := append([]string(nil), req.Paths...)
	reader := c.integrationTrustedPolicy()
	go func() {
		if legacy {
			reason := "shell.legacyPolicyUnavailable"
			if reader == nil {
				c.post(func() {
					if c.closed {
						return
					}
					c.showAlert(reason, "")
				})
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), integrationOpTimeout)
			view, ok, perr := reader(ctx)
			cancel()
			detail := ""
			switch {
			case perr != nil || !ok || view.Policy.Validate() != nil || len(view.Policy.CommandIDs) == 0:
				reason = "shell.legacyPolicyUnavailable"
				if perr == nil && !ok {
					detail = view.Reason
				}
			case !view.Policy.LegacyExtras:
				reason = "shell.legacyPolicyDisabled"
			case !policyContainsCommand(view.Policy, req.Command):
				reason = "shell.legacyPolicyNotAllowed"
			default:
				reason = ""
			}
			if reason != "" {
				c.post(func() {
					if c.closed {
						return
					}
					c.showAlert(reason, c.policyReasonText(detail))
				})
				return
			}
		}
		items, sel, err := shellPathItems(paths)
		if err != nil {
			c.post(func() {
				if c.closed {
					return
				}
				c.showAlert("shell.pathUnavailable", "")
			})
			return
		}
		c.post(func() {
			if c.closed {
				return
			}
			c.dispatchShellRequest(req, id, sel, items)
		})
	}()
}

func isLegacyShellCommand(id command.ID) bool {
	record, ok := command.ShellCommandByID(id)
	return ok && record.LegacyOnly
}

func policyContainsCommand(p integration.Policy, commandID string) bool {
	for _, id := range p.CommandIDs {
		if id == commandID {
			return true
		}
	}
	return false
}

// shellPathItems stats the explicit request paths and classifies them with the
// existing archive catalog. It never normalizes Unicode or rewrites a path.
func shellPathItems(paths []string) ([]item, command.Selection, error) {
	items := make([]item, 0, len(paths))
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, command.Selection{}, err
		}
		name := filepath.Base(p)
		it := item{
			Key:      "f:" + p,
			Name:     name,
			Path:     p,
			Ext:      extensionOf(name),
			IsDir:    info.IsDir(),
			Size:     info.Size(),
			Modified: info.ModTime(),
		}
		if !it.IsDir {
			if format, ok := archiveFormatForName(p); ok {
				it.IsArchive = true
				it.ArchiveFormat = format
			}
		}
		items = append(items, it)
	}
	return items, shellSelectionFromItems(items), nil
}

// shellSelectionFromItems mirrors the filesystem pane selection rules without
// reading or changing any pane.
func shellSelectionFromItems(items []item) command.Selection {
	sel := command.Selection{Location: command.LocationFS, Count: len(items)}
	allFiles := len(items) > 0
	allArchives := len(items) > 0
	var onlyFormat archive.Format
	for _, it := range items {
		if it.IsDir {
			allFiles = false
		}
		if !it.IsArchive {
			allArchives = false
		} else if onlyFormat == "" {
			onlyFormat = it.ArchiveFormat
		} else if onlyFormat != it.ArchiveFormat {
			onlyFormat = ""
		}
	}
	sel.AllFiles = allFiles
	sel.AllArchives = allArchives
	if allArchives && len(items) == 1 {
		sel.ArchiveFormat = onlyFormat
	}
	if len(items) == 1 {
		sel.SingleFileExists = true
		sel.SingleFileIsDir = items[0].IsDir
		sel.SingleFileIsArchive = items[0].IsArchive
		sel.SingleFileSize = items[0].Size
	}
	return sel
}

func shellItemPaths(items []item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Path)
	}
	return out
}

// dispatchShellRequest resolves the command for the explicit selection and
// hands it to the same path-explicit dialog/plan/password/queue flow as the
// corresponding in-app command. It never auto-extracts files, never opens an
// external program, and never changes the pane selection for the archive
// commands.
func (c *Controller) dispatchShellRequest(req shellbridge.Request, id command.ID, sel command.Selection, items []item) {
	params := command.Params{}
	if id == command.IDArchiveOpenWith && req.Params != nil {
		params.OpenType = req.Params.OpenType
	}
	inv, err := c.resolveSelection(sel, id, params, c.baseOptions())
	if err != nil {
		c.showAlert("shell.rejected", "")
		return
	}
	if !inv.Present || !inv.Availability.Available {
		c.showAlert("shell.unavailable", c.trPeek(reasonKey(inv.Availability.Reason)))
		return
	}
	p := c.activePane()
	switch id {
	case command.IDArchiveOpen:
		if len(items) == 0 {
			c.showAlert("shell.pathUnavailable", "")
			return
		}
		c.openShellPath(p, items[0])
		if len(items) > 1 {
			c.showAlert("shell.multiplePaths", "")
		}
	case command.IDArchiveOpenWith:
		if len(items) != 1 || !items[0].IsArchive {
			c.showAlert("shell.unavailable", c.trPeek("reason.selection"))
			return
		}
		c.openArchiveWithPath(p, items[0].Path, inv.Params.OpenType)
	case command.IDArchiveTest:
		c.startTestPaths(shellItemPaths(items), nil)
	case command.IDArchiveExtract:
		c.openExtractDialogPaths(p, shellItemPaths(items), &sel)
	case command.IDArchiveExtractHere:
		c.startDirectExtractPaths(p, id, archive.ExtractHere, shellItemPaths(items), &sel)
	case command.IDArchiveExtractSmart:
		c.startDirectExtractPaths(p, id, archive.ExtractSmart, shellItemPaths(items), &sel)
	case command.IDArchiveExtractTo:
		c.startDirectExtractPaths(p, id, archive.ExtractTo, shellItemPaths(items), &sel)
	case command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip,
		command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare:
		c.executeCreatePaths(p, id, shellItemPaths(items), &sel)
	case command.IDArchiveHashCRC32, command.IDArchiveHashCRC64, command.IDArchiveHashSHA1,
		command.IDArchiveHashSHA256, command.IDArchiveHashAll, command.IDArchiveHashSHA256ToFile,
		command.IDArchiveTestChecksum:
		c.startHashOperationFor(p, id, inv.Params.HashAlgorithm, items, sel)
	default:
		c.showAlert("shell.rejected", "")
	}
}

// openShellPath opens one explicit path in the active pane without re-statting
// or echoing the path in an error.
func (c *Controller) openShellPath(p *Pane, it item) {
	c.setActive(p.idx)
	switch {
	case it.IsDir:
		c.beginLoad(p, fsLocation(it.Path), loadPush)
	case it.IsArchive:
		c.openArchive(p, it.Path)
	default:
		p.pendingSel = "f:" + it.Path
		c.beginLoad(p, fsLocation(filepath.Dir(it.Path)), loadPush)
	}
}
