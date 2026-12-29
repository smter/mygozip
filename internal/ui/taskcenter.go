package appui

import (
	"errors"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/command"
	"mygozip/internal/task"
)

// Task center looks: a bottom panel separated from the body, with a compact
// header and rows that follow the theme's surfaces.
var (
	taskPanelStyle    = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background), s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border))
	taskHeaderStyle   = s.Of(s.Width(s.Fill), s.Padding(6, 10), s.Gap(8), s.Align(s.Center), s.Background(s.Palette.Surface), s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border))
	taskRowStyle      = s.Of(s.Width(s.Fill), s.Padding(8, 10), s.Gap(8), s.Background(s.Palette.Background), s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border))
	taskHeadStyle     = s.Of(s.Width(s.Fill), s.Gap(8), s.Align(s.Center))
	taskProgressStyle = s.Of(s.Width(s.Fill), s.Gap(10), s.Align(s.Center), s.Padding(0, 0, 0, 2))
	taskMutedStyle    = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
)

// shareState is the UI's honest record of one explicit or follow-up system
// share: shown means the share sheet opened (not that anything was sent).
type shareState struct {
	Preparing bool
	Shown     bool
	Error     string
}

func (c *Controller) setShareState(taskID string, st shareState) {
	c.shareMu.Lock()
	if st.Preparing || st.Shown || st.Error != "" {
		c.shares[taskID] = st
	} else {
		delete(c.shares, taskID)
	}
	c.shareMu.Unlock()
	c.taskMetaRev.Set(c.taskMetaRev.Peek() + 1)
}

func (c *Controller) shareStateOf(taskID string) shareState {
	c.taskMetaRev.Peek()
	c.shareMu.Lock()
	defer c.shareMu.Unlock()
	return c.shares[taskID]
}

// markEncryptedTasks records which submitted create tasks produced encrypted
// archives, so the task row can show the fixed "sharing excludes the password"
// hint. It never stores the password itself.
func (c *Controller) markEncryptedTasks(ids []string, encrypted bool) {
	if !encrypted {
		return
	}
	c.encMu.Lock()
	for _, id := range ids {
		c.encrypted[id] = true
	}
	c.encMu.Unlock()
	c.taskMetaRev.Set(c.taskMetaRev.Peek() + 1)
}

func (c *Controller) isEncryptedTask(taskID string) bool {
	c.taskMetaRev.Peek()
	c.encMu.Lock()
	defer c.encMu.Unlock()
	return c.encrypted[taskID]
}

func taskStateKey(st task.TaskState) string {
	switch st {
	case task.Queued:
		return "tasks.state.queued"
	case task.Running:
		return "tasks.state.running"
	case task.WaitingForConflict:
		return "tasks.state.waitingForConflict"
	case task.WaitingForPassword:
		return "tasks.state.waitingForPassword"
	case task.Cancelling:
		return "tasks.state.cancelling"
	case task.Completed:
		return "tasks.state.completed"
	case task.CompletedWithFailures:
		return "tasks.state.completedWithFailures"
	case task.Failed:
		return "tasks.state.failed"
	case task.Cancelled:
		return "tasks.state.cancelled"
	}
	return "tasks.state.failed"
}

func taskStateIcon(st task.TaskState) *ui.SVG {
	switch st {
	case task.Completed:
		return appIcons.Check
	case task.CompletedWithFailures, task.WaitingForConflict, task.WaitingForPassword:
		return appIcons.Warning
	case task.Failed:
		return appIcons.Error
	case task.Cancelled:
		return appIcons.Close
	}
	return appIcons.Task
}

func taskStateColor(st task.TaskState) s.Color {
	switch st {
	case task.Completed:
		return s.Palette.Success
	case task.CompletedWithFailures, task.WaitingForConflict, task.WaitingForPassword:
		return s.Palette.Warning
	case task.Failed:
		return s.Palette.Danger
	case task.Cancelled:
		return s.Palette.TextMuted
	}
	return s.Palette.Accent
}

func isCreateCommandID(id command.ID) bool {
	switch id {
	case command.IDArchiveCreate, command.IDArchiveCreate7z, command.IDArchiveCreateZip,
		command.IDArchiveCreateAndShare, command.IDArchiveCreate7zAndShare, command.IDArchiveCreateZipAndShare:
		return true
	}
	return false
}

// taskCommandLabelKey returns a static label key for a task row. Dynamic menu
// labels (which embed a selection name) are not used here.
func taskCommandLabelKey(id command.ID) string {
	switch id {
	case command.IDArchiveCreate7z:
		return "tasks.cmd.create7z"
	case command.IDArchiveCreateZip:
		return "tasks.cmd.createZip"
	case command.IDArchiveCreate7zAndShare:
		return "tasks.cmd.create7zShare"
	case command.IDArchiveCreateZipAndShare:
		return "tasks.cmd.createZipShare"
	case command.IDArchiveExtractTo:
		return "tasks.cmd.extractTo"
	case command.IDArchiveExtractHere:
		return "tasks.cmd.extractHere"
	case command.IDArchiveExtractSmart:
		return "tasks.cmd.extractSmart"
	}
	return cmdLabelKey(string(id))
}

// taskCenter is the bottom task panel: active and finished tasks, their
// progress, prompts, cancellation, artifacts and explicit share/reveal.
func (c *Controller) taskCenter() {
	ui.Column().Style(taskPanelStyle).Children(func() {
		ui.Row().Style(taskHeaderStyle).Children(func() {
			ui.Icon(appIcons.Task).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.TextMuted))
			ui.Text(func() string { return c.tr("tasks.count", len(c.tasks.Get())) }).Style(s.FontWeight(s.Semibold))
			ui.Spacer()
			ui.Button(c.tf("tasks.cancelAll")).Disabled(func() bool {
				inv, err := c.resolveActive(command.IDTaskCancelAll, command.Params{}, c.baseOptions())
				return err != nil || !inv.Present || !inv.Availability.Available
			}).OnClick(func() { c.perform(command.IDTaskCancelAll, command.Params{}) })
			ui.Button(c.tf("tasks.clearFinished")).Disabled(func() bool {
				inv, err := c.resolveActive(command.IDTaskClearFinished, command.Params{}, c.baseOptions())
				return err != nil || !inv.Present || !inv.Availability.Available
			}).OnClick(func() { c.perform(command.IDTaskClearFinished, command.Params{}) })
			ui.Button(c.tf("tasks.collapse")).OnClick(func() { c.taskOpen.Set(false) })
		})
		ui.Show(func() bool { return len(c.tasks.Get()) == 0 }, func() {
			ui.Text(c.tf("tasks.empty")).Style(taskMutedStyle)
		}, func() {
			ui.ScrollView().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
				ui.Column().Style(s.Gap(0)).Children(func() {
					ui.For(c.tasks, func(v app.TaskView) string { return v.ID }, func(v app.TaskView) {
						ui.DynamicOn(func() string { return itoa(c.taskMetaRev.Get()) }, func(_ string) {
							c.taskRow(v)
						})
					})
				})
			})
		})
	})
}

func (c *Controller) taskRow(v app.TaskView) {
	ui.Column().Style(taskRowStyle).Key("task-" + v.ID).Children(func() {
		// Top line: state icon, command name, state, actions.
		ui.Row().Style(taskHeadStyle).Children(func() {
			ui.Icon(taskStateIcon(v.State)).Style(s.Width(16), s.Height(16), s.TextColor(func() s.Color { return s.Palette.TextMuted }))
			ui.Text(func() string { return c.tr(taskCommandLabelKey(v.CommandID)) }).Style(s.FontWeight(s.Medium), s.NoWrap(true))
			ui.Text(func() string { return c.tr(taskStateKey(v.State)) }).Style(s.FontSize(12), s.TextColor(func() s.Color { return s.Palette.TextMuted }))
			ui.Spacer()
			switch v.State {
			case task.Queued, task.Running, task.WaitingForPassword, task.WaitingForConflict:
				ui.Button(c.tf("tasks.cancel")).Key("cancel-" + v.ID).OnClick(func() { c.cancelTask(v.ID) })
			case task.Cancelling:
				ui.Button(c.tf("tasks.cancelling")).Disabled(true)
			}
			if v.State == task.WaitingForPassword && v.Prompt != nil {
				ui.Button(c.tf("tasks.enterPassword")).Key("password-" + v.ID).OnClick(func() { c.openTaskPassword(v) })
			}
			revealable := (v.Result != nil && len(v.Result.Artifacts) > 0) ||
				(v.FileResult != nil && len(v.FileResult.Artifacts) > 0)
			if revealable {
				ui.Button(c.tf("tasks.reveal")).OnClick(func() { c.revealTask(v) })
				if v.Result != nil && isCreateCommandID(v.CommandID) {
					sh := c.shareStateOf(v.ID)
					switch {
					case sh.Preparing:
						ui.Button(c.tf("tasks.preparingShare")).Disabled(true)
					default:
						ui.Button(c.tf("tasks.share")).Key("share-" + v.ID).Disabled(func() bool {
							inv, err := c.resolveActive(command.IDSharePresent, command.Params{}, c.baseOptions())
							return err != nil || !inv.Availability.Available
						}).OnClick(func() { c.shareTask(v) })
					}
				}
			}
			if v.State == task.Failed {
				if v.Error != nil && v.Error.Path != "" {
					ui.Button(c.tf("tasks.reveal")).OnClick(func() { c.revealTask(v) })
				}
				ui.Button(c.tf("tasks.copyDetails")).OnClick(func() { c.copyTaskError(v) })
			}
		})

		// Progress line, honest about unknown totals.
		if v.State == task.Running || v.State == task.Cancelling || v.State == task.Queued ||
			(v.State == task.WaitingForPassword || v.State == task.WaitingForConflict) {
			ui.Row().Style(taskProgressStyle).Children(func() {
				if v.Progress.Total > 0 && v.Progress.Phase != app.Phase("queued") {
					ui.ProgressBar(func() float64 {
						total := c.progressFor(v.ID).Total
						if total <= 0 {
							return 0
						}
						return float64(c.progressFor(v.ID).Done) / float64(total)
					}).Label(func() string { return c.tr(taskStateKey(v.State)) }).Style(s.Width(220), s.Height(8))
					ui.Text(func() string {
						p := c.progressFor(v.ID)
						if p.Total > 0 {
							pct := int(float64(p.Done) * 100 / float64(p.Total))
							if pct > 100 {
								pct = 100
							}
							text := fmt.Sprintf("%s · %s", c.tr("tasks.progress", pct), c.tr("tasks.progressCount", p.Done, p.Total))
							if extra := c.fileOpProgressText(p); extra != "" {
								text += " · " + extra
							}
							if extra := c.benchmarkProgressText(p); extra != "" {
								text += " · " + extra
							}
							return text
						}
						text := c.tr("tasks.progressUnknown")
						if extra := c.fileOpProgressText(p); extra != "" {
							text += " · " + extra
						}
						if extra := c.benchmarkProgressText(p); extra != "" {
							text += " · " + extra
						}
						return text
					}).Style(taskMutedStyle)
				} else if v.State == task.Running || v.State == task.Cancelling {
					ui.ProgressBar(-1.0).Label(func() string { return c.tr(taskStateKey(v.State)) }).Style(s.Width(220), s.Height(8))
					ui.Text(func() string {
						text := c.tr("tasks.progressUnknown")
						if extra := c.fileOpProgressText(c.progressFor(v.ID)); extra != "" {
							text += " · " + extra
						}
						if extra := c.benchmarkProgressText(c.progressFor(v.ID)); extra != "" {
							text += " · " + extra
						}
						return text
					}).Style(taskMutedStyle)
				} else if v.State == task.Queued {
					ui.Text(c.tf("tasks.state.queued")).Style(taskMutedStyle)
				}
			})
		}

		// Prompt context.
		if v.Prompt != nil {
			ui.Text(func() string { return c.tr("tasks.enterPassword") + ": " + v.Prompt.Message }).Style(taskMutedStyle)
		}

		// Terminal summary.
		if v.Result != nil {
			ui.Text(func() string {
				parts := []string{c.tr("tasks.resultFiles", v.Result.Files, v.Result.Directories, formatSize(v.Result.Bytes))}
				if len(v.Result.Failures) > 0 {
					parts = append(parts, c.tr("tasks.resultFailures", len(v.Result.Failures)))
				}
				if len(v.Result.Artifacts) > 0 {
					parts = append(parts, c.tr("tasks.resultArtifacts", strings.Join(v.Result.Artifacts, ", ")))
				}
				return strings.Join(parts, " · ")
			}).Style(taskMutedStyle)
		}
		// Hash and checksum tasks show their own compact terminal summary, the
		// weak-checksum security note when relevant, and explicit copy/view
		// actions. The full digests, entries, failures and artifacts live in the
		// hash results dialog; nothing here mutates the task snapshot.
		if v.Result != nil && isHashCommand(v.CommandID) {
			ui.Text(func() string { return c.hashSummaryText(v) }).Style(taskMutedStyle)
			ui.Show(func() bool { return c.hashWeakHint(v.Result) != "" }, func() {
				ui.Text(func() string { return c.hashWeakHint(v.Result) }).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
			})
			if v.State.IsTerminal() {
				ui.Row().Style(s.Gap(6)).Children(func() {
					ui.Button(func() string { return c.hiTr("hash.results.view") }).Key("hash-results-" + v.ID).OnClick(func() { c.openHashResults(v.ID) })
					ui.Button(func() string { return c.hiTr("hash.results.copy") }).Key("hash-copy-" + v.ID).OnClick(func() { c.copyHashTaskByID(v.ID) })
				})
			}
		}
		if v.FileResult != nil {
			ui.Text(func() string { return c.fileOpResultText(v.FileResult) }).Style(taskMutedStyle)
		}
		// Benchmark tasks show their typed terminal result, verified state and
		// stable host error in the row; cancellation and ClearFinished follow
		// the shared task lifecycle above.
		if v.Benchmark != nil {
			ui.Text(func() string { return c.benchmarkResultText(v.Benchmark) }).Style(taskMutedStyle)
			if v.Benchmark.Error != nil {
				ui.Text(func() string { return c.tr(benchmarkErrorKey(v.Benchmark.Error.Code)) }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				if v.Benchmark.Error.Message != "" {
					ui.Text(func() string { return c.tr("err.details", v.Benchmark.Error.Message) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
				}
			}
		}
		if v.State == task.Cancelled {
			ui.Text(c.tf("tasks.partialNote")).Style(taskMutedStyle)
		}
		if v.Error != nil {
			key, detail := errorInfo(taskError(v))
			ui.Text(func() string {
				msg := c.tr(key)
				if v.Error != nil && v.Error.Path != "" {
					msg += " (" + v.Error.Path + ")"
				}
				return msg
			}).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			if detail != "" && detail != key {
				ui.Text(func() string { return c.tr("err.details", detail) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
			}
		}
		if v.FileResult != nil && v.FileResult.Error != nil {
			ui.Text(func() string { return c.fileOpTaskErrorLabel(v.FileResult.Error.Code) }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			if v.FileResult.Error.Message != "" {
				ui.Text(func() string { return c.tr("err.details", v.FileResult.Error.Message) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
			}
		}
		if v.FollowUp != nil {
			switch {
			case v.FollowUp.Error != "":
				ui.Text(func() string { return c.tr("tasks.followUp.shareFailed", v.FollowUp.Error) }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			case v.FollowUp.SheetShown:
				ui.Text(c.tf("tasks.followUp.shareShown")).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
			}
		}
		if sh := c.shareStateOf(v.ID); sh.Error != "" {
			ui.Text(func() string { return c.tr("tasks.followUp.shareFailed", sh.Error) }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		} else if sh.Shown {
			ui.Text(c.tf("tasks.followUp.shareShown")).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
		} else if sh.Preparing {
			ui.Text(c.tf("tasks.preparingShare")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		}
		if c.isEncryptedTask(v.ID) && v.Result != nil && len(v.Result.Artifacts) > 0 {
			ui.Text(c.tf("create.shareNote")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
		}
	})
}

// progressFor returns the freshest progress for a task from the current task
// snapshot, so bars follow the coalesced updates.
func (c *Controller) progressFor(taskID string) app.Progress {
	for _, v := range c.tasks.Get() {
		if v.ID == taskID {
			return v.Progress
		}
	}
	return app.Progress{}
}

// taskError turns an enginehost.Error into an error for the shared errorInfo
// mapping without inventing text.
func taskError(v app.TaskView) error {
	if v.Error == nil {
		return nil
	}
	return v.Error
}

// copyTaskError copies a redacted error summary (no password) for the user's
// own bug report.
func (c *Controller) copyTaskError(v app.TaskView) {
	var b strings.Builder
	b.WriteString(c.trPeek(taskCommandLabelKey(v.CommandID)))
	b.WriteString(" · ")
	b.WriteString(string(v.State))
	if v.Error != nil {
		b.WriteString(" · ")
		b.WriteString(string(v.Error.Code))
		if v.Error.Stage != "" {
			b.WriteString(" at " + v.Error.Stage)
		}
		if v.Error.Path != "" {
			b.WriteString(" for " + v.Error.Path)
		}
		if v.Error.Message != "" {
			b.WriteString(": " + v.Error.Message)
		}
	}
	if v.FileResult != nil && v.FileResult.Error != nil {
		b.WriteString(" · ")
		b.WriteString(string(v.FileResult.Error.Code))
		if v.FileResult.Error.Message != "" {
			b.WriteString(": " + v.FileResult.Error.Message)
		}
	}
	if v.Benchmark != nil && v.Benchmark.Error != nil {
		b.WriteString(" · ")
		b.WriteString(string(v.Benchmark.Error.Code))
		if v.Benchmark.Error.Message != "" {
			b.WriteString(": " + v.Benchmark.Error.Message)
		}
	}
	c.copyToClipboard(b.String())
	c.toast("toast.copied")
}

// openTaskPassword opens the password prompt for a task waiting for one.
func (c *Controller) openTaskPassword(v app.TaskView) {
	if v.Prompt == nil {
		return
	}
	batchSize := 0
	for _, t := range c.tasks.Peek() {
		if t.BatchID == v.BatchID {
			batchSize++
		}
	}
	taskID := v.ID
	promptID := v.Prompt.ID
	batch := v.BatchID
	c.askPassword("password.title", "password.message", batchSize > 1, "", func(pw []byte, reuse bool) error {
		if err := c.svc.AnswerPrompt(taskID, promptID, pw); err != nil {
			if errors.Is(err, app.ErrNoPendingPrompt) {
				return errors.New("the prompt is no longer pending")
			}
			return err
		}
		if reuse && batchSize > 1 {
			c.setBatchPassword(batch, pw)
		}
		c.refreshTasks()
		return nil
	})
}
