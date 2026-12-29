package appui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/command"
	"mygozip/internal/settings"
)

// createForm holds one create dialog's transient state. Passwords live in
// signals here only and are wiped when the dialog closes or submits; they never
// enter a Plan, settings, task record or log.
type createForm struct {
	p         *Pane
	commandID command.ID
	inputs    []string
	dir       string
	// sel is the explicit path selection for a shell-triggered create; nil
	// means the active pane's selection is the source.
	sel *command.Selection

	archivePath      *ui.Signal[string]
	format           *ui.Signal[string]
	level            *ui.Signal[string]
	method           *ui.Signal[string]
	values           map[string]*ui.Signal[string]
	showDefaults     *ui.Signal[bool]
	advanced         *ui.Signal[bool]
	password         *ui.Signal[string]
	confirm          *ui.Signal[string]
	showPw           *ui.Signal[bool]
	encMode          *ui.Signal[string]
	encHeaders       *ui.Signal[bool]
	shareAfter       *ui.Signal[bool]
	existing         *ui.Signal[bool]
	confirmOverwrite *ui.Signal[bool]
	busy             *ui.Signal[bool]
	err              *ui.Signal[string]

	autoPath    bool
	previewOnly bool
	formats     []archive.Format
}

func atoiSafe(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

func (f *createForm) wipe() {
	if f == nil {
		return
	}
	if f.password != nil {
		f.password.Set("")
	}
	if f.confirm != nil {
		f.confirm.Set("")
	}
}

func (f *createForm) value(key string) *ui.Signal[string] {
	if f.values == nil {
		f.values = make(map[string]*ui.Signal[string])
	}
	sig := f.values[key]
	if sig == nil {
		sig = ui.NewSignal("")
		f.values[key] = sig
	}
	return sig
}

// formatValue reads the format signal with Get so helpers used in bindings
// follow changes; handlers may call it too.
func (f *createForm) formatValue() archive.Format { return archive.Format(f.format.Get()) }

func (f *createForm) levelValue() int {
	n, ok := atoiSafe(f.level.Get())
	if !ok {
		return 5
	}
	return n
}

func (f *createForm) levelSelection() archive.LevelSelection {
	sel, err := archive.ExplicitLevel(archive.CompressionLevel(f.levelValue()))
	if err != nil {
		sel = archive.AutoLevel()
	}
	return sel
}

// customProperties returns the non-empty parameter overrides for the current
// schema in canonical key form.
func (c *Controller) customProperties(f *createForm) []archive.Property {
	specs, err := c.specsFor(f.formatValue(), f.method.Get())
	if err != nil {
		return nil
	}
	out := make([]archive.Property, 0, len(specs))
	for _, spec := range specs {
		sig := f.values[spec.Key]
		if sig == nil {
			continue
		}
		if v := strings.TrimSpace(sig.Get()); v != "" {
			out = append(out, archive.Property{Key: spec.Key, Value: v})
		}
	}
	return out
}

// encryptionOf builds the non-secret encryption choice from the form: no
// password means no encryption; with a password the selected mode (defaulting
// to the product default) and header choice apply.
func (c *Controller) encryptionOf(form *createForm) archive.Encryption {
	if strings.TrimSpace(form.password.Get()) == "" {
		return archive.Encryption{Mode: archive.EncryptionNone}
	}
	supports, productDefault, ok := c.encryptionProfile(form.formatValue())
	if !ok || len(supports) == 0 {
		return archive.Encryption{Mode: archive.EncryptionNone}
	}
	mode := archive.EncryptionMode(form.encMode.Get())
	if mode == "" || mode == archive.EncryptionNone {
		mode = productDefault.Mode
	}
	headers := false
	if supportsHeaderEncryption(supports, mode) {
		headers = form.encHeaders.Get()
	}
	return archive.Encryption{Mode: mode, EncryptHeaders: headers}
}

func (c *Controller) createIsStore(form *createForm) bool {
	// Called while building the parameter rows (a view body), so read with
	// Peek; the section is remade by DynamicOn when format or method changes.
	n, ok := atoiSafe(form.level.Peek())
	if !ok {
		n = int(archive.LevelNormal)
	}
	level, err := archive.ExplicitLevel(archive.CompressionLevel(n))
	if err != nil {
		return false
	}
	return archive.DefaultCatalog().IsStoreLevel(archive.Format(form.format.Peek()), level)
}

func (c *Controller) createLevelOptions(form *createForm) []string {
	levels := c.levelsFor(form.formatValue())
	out := make([]string, 0, len(levels))
	for _, l := range levels {
		out = append(out, itoa(int(l)))
	}
	return out
}

func (c *Controller) createMethodOptions(form *createForm) []string {
	methods := c.methodsFor(form.formatValue())
	out := make([]string, 0, len(methods)+1)
	out = append(out, "")
	for _, m := range methods {
		out = append(out, string(m))
	}
	return out
}

// createParamError validates one parameter in isolation through the catalog,
// so each control shows its own inline error. Empty means Auto.
func (c *Controller) createParamError(form *createForm, spec archive.ParameterSpec) string {
	sig := form.values[spec.Key]
	if sig == nil {
		return ""
	}
	raw := strings.TrimSpace(sig.Get())
	if raw == "" {
		return ""
	}
	_, err := archive.DefaultCatalog().Resolve(archive.Choice{
		Format: form.formatValue(),
		Codec:  archive.Codec(form.method.Get()),
		Level:  form.levelSelection(),
		Values: []archive.Property{{Key: spec.Key, Value: raw}},
	})
	if err == nil {
		return ""
	}
	msg := c.paramErrText(err)
	return c.trPeek("param.invalid", msg)
}

// paramErrText shortens a catalog error to the message after the sentinel,
// never echoing an untrusted value.
func (c *Controller) paramErrText(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	for _, prefix := range []string{"archive: invalid request: ", "archive: unsupported: ", "archive: invalid: "} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return msg
}

// createParamHint is the Auto/default/custom hint under a parameter control.
func (c *Controller) createParamHint(form *createForm, spec archive.ParameterSpec) string {
	if sig := form.values[spec.Key]; sig != nil && strings.TrimSpace(sig.Get()) != "" {
		return c.trPeek("create.custom")
	}
	if form.showDefaults.Get() {
		return c.paramAutoText(spec)
	}
	return ""
}

// createSpecsError reports a schema lookup failure for the current format and
// method (for example a method with no parameter table).
func (c *Controller) createSpecsError(form *createForm) string {
	_, err := c.specsFor(form.formatValue(), form.method.Get())
	if err != nil {
		return c.errText(err)
	}
	return ""
}

func (c *Controller) errText(err error) string {
	if err == nil {
		return ""
	}
	return c.paramErrText(err)
}

// createSummaryText builds the live summary and validation line. It reads the
// form signals, so it runs in a binding.
func (c *Controller) createSummaryText(form *createForm) string {
	format := form.formatValue()
	enc := c.encryptionOf(form)
	res, err := archive.DefaultCatalog().Resolve(archive.Choice{
		Format:     format,
		Codec:      archive.Codec(form.method.Get()),
		Level:      form.levelSelection(),
		Encryption: enc,
		Values:     c.customProperties(form),
	})
	if err != nil {
		return c.trPeek("create.planError", c.paramErrText(err))
	}
	parts := []string{
		c.formatName(format),
		c.levelLabelAt(form.levelValue()),
		c.codecName(res.Method),
	}
	custom := 0
	var customParts []string
	for _, p := range res.Parameters {
		if p.State == archive.Custom {
			custom++
			customParts = append(customParts, c.paramLabel(p.Key)+"="+p.Value)
		}
	}
	if custom > 0 {
		parts = append(parts, c.trPeek("create.custom")+" "+itoa(custom)+": "+strings.Join(customParts, ", "))
	} else {
		parts = append(parts, c.trPeek("create.auto"))
	}
	for _, p := range res.Parameters {
		if p.State == archive.AutoSendDefault {
			parts = append(parts, c.paramLabel(p.Key)+" "+c.trPeek("create.default", p.Value))
		}
	}
	if enc.Mode != archive.EncryptionNone {
		encName := c.trPeek("enc." + string(enc.Mode))
		if enc.EncryptHeaders {
			encName += " + " + c.trPeek("create.encryptNames")
		}
		parts = append(parts, encName)
	}
	return strings.Join(parts, " · ")
}

// createWarningsText lists the catalog compatibility warnings plus the target
// existence note. It reads the form signals, so it runs in a binding.
func (c *Controller) createWarningsText(form *createForm) string {
	format := form.formatValue()
	res, err := archive.DefaultCatalog().Resolve(archive.Choice{
		Format:     format,
		Codec:      archive.Codec(form.method.Get()),
		Level:      form.levelSelection(),
		Encryption: c.encryptionOf(form),
		Values:     c.customProperties(form),
	})
	if err != nil {
		return ""
	}
	var lines []string
	seen := map[string]struct{}{}
	add := func(s string) {
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		lines = append(lines, s)
	}
	for _, w := range res.Warnings {
		add(c.warningText(w, format, res.Method))
	}
	if form.existing.Get() && strings.TrimSpace(form.archivePath.Get()) != "" {
		add(c.trPeek("create.pathExists"))
	}
	if form.shareAfter.Get() && form.password.Get() != "" {
		add(c.trPeek("create.shareNote"))
	}
	return strings.Join(lines, "\n")
}

// refreshCreateExisting checks whether the target path already exists and
// requires explicit overwrite confirmation when it does.
func (c *Controller) refreshCreateExisting(form *createForm) {
	path := strings.TrimSpace(form.archivePath.Peek())
	exists := false
	if path != "" && filepath.IsAbs(path) {
		if _, err := os.Stat(path); err == nil {
			exists = true
		}
	}
	form.existing.Set(exists)
	if !exists {
		form.confirmOverwrite.Set(false)
	}
}

// createFormatChanged applies a user's format change: it keeps the automatic
// path extension in step when the path is still automatic and repairs level,
// method and encryption choices so the form never silently keeps an
// inapplicable selection.
func (c *Controller) createFormatChanged(form *createForm) {
	format := form.formatValue()
	if form.autoPath {
		path := form.archivePath.Peek()
		base := strings.TrimSuffix(path, filepath.Ext(path))
		form.archivePath.Set(base + "." + formatExt(format))
		c.refreshCreateExisting(form)
	}
	levels := c.levelsFor(format)
	cur, _ := atoiSafe(form.level.Peek())
	if !levelAllowed(levels, cur) {
		form.level.Set(itoa(c.defaultLevel(format, levels)))
	}
	if !methodAllowed(c.methodsFor(format), form.method.Peek()) {
		form.method.Set("")
	}
	if supports, productDefault, ok := c.encryptionProfile(format); ok && len(supports) > 0 {
		form.encMode.Set(string(productDefault.Mode))
		form.encHeaders.Set(productDefault.EncryptHeaders && supportsHeaderEncryption(supports, productDefault.Mode))
	} else {
		form.encMode.Set("")
		form.encHeaders.Set(false)
	}
	form.err.Set("")
}

func (c *Controller) defaultLevel(format archive.Format, levels []archive.CompressionLevel) int {
	if levelAllowed(levels, int(archive.LevelNormal)) {
		return int(archive.LevelNormal)
	}
	if len(levels) > 0 {
		return int(levels[0])
	}
	return int(archive.LevelNormal)
}

// openCreateDialog builds a fresh create form for the filesystem selection and
// opens the dialog. The target path is editable; the format list comes from the
// live capability snapshot when it publishes writes, otherwise from the static
// catalog for validation only.
func (c *Controller) openCreateDialog(p *Pane, commandID command.ID) {
	chosen := p.chosenItems()
	inputs := make([]string, 0, len(chosen))
	for _, it := range chosen {
		if it.IsDir || !it.IsDir {
			inputs = append(inputs, it.Path)
		}
	}
	dir := p.snapPeek().Loc.fsPath
	if dir == "" && len(inputs) > 0 {
		dir = filepath.Dir(inputs[0])
	}
	c.openCreateDialogWithInputs(p, commandID, inputs, dir, nil)
}

// openCreateDialogWithInputs builds the create dialog for explicit inputs.
// A non-nil sel is used for command resolution so a shell request never
// depends on, or changes, the active pane's selection.
func (c *Controller) openCreateDialogWithInputs(p *Pane, commandID command.ID, inputs []string, dir string, sel *command.Selection) {
	inputs = append([]string(nil), inputs...)
	formats, previewOnly := c.createFormatOptions()
	if len(formats) == 0 {
		formats = []archive.Format{archive.Format7z}
		previewOnly = true
	}
	forced := archive.Format("")
	switch commandID {
	case command.IDArchiveCreate7z, command.IDArchiveCreate7zAndShare:
		forced = archive.Format7z
	case command.IDArchiveCreateZip, command.IDArchiveCreateZipAndShare:
		forced = archive.FormatZip
	}
	form := &createForm{
		p:                p,
		commandID:        commandID,
		inputs:           inputs,
		dir:              dir,
		sel:              sel,
		archivePath:      ui.NewSignal(""),
		format:           ui.NewSignal(""),
		level:            ui.NewSignal(""),
		method:           ui.NewSignal(""),
		values:           map[string]*ui.Signal[string]{},
		showDefaults:     ui.NewSignal(false),
		advanced:         ui.NewSignal(false),
		password:         ui.NewSignal(""),
		confirm:          ui.NewSignal(""),
		showPw:           ui.NewSignal(false),
		encMode:          ui.NewSignal(""),
		encHeaders:       ui.NewSignal(false),
		shareAfter:       ui.NewSignal(isAndShareCommand(commandID)),
		existing:         ui.NewSignal(false),
		confirmOverwrite: ui.NewSignal(false),
		busy:             ui.NewSignal(false),
		err:              ui.NewSignal(""),
		autoPath:         true,
		previewOnly:      previewOnly,
		formats:          formats,
	}
	// First-run defaults: 7z / LZMA2 / Normal (5), or the remembered
	// non-password compression settings when they are still valid. A direct
	// preset (.7z/.zip) pins its format and takes remembered settings only when
	// they were for that same format.
	st := c.svc.Settings().Compression
	format := archive.Format7z
	level := int(archive.LevelNormal)
	method := ""
	values := map[string]string{}
	if forced != "" {
		format = forced
		levels := c.levelsFor(format)
		if lv, ok := st.Level.Level(); ok && st.Format == forced && levelAllowed(levels, int(lv)) {
			level = int(lv)
			method = string(st.Method)
			for _, prop := range st.Parameters {
				values[prop.Key] = prop.Value
			}
		}
	} else if _, err := archive.DefaultCatalog().Resolve(archive.Choice{Format: st.Format, Codec: st.Method, Level: st.Level, Values: st.Parameters}); err == nil && containsFormat(formats, st.Format) {
		format = st.Format
		if lv, ok := st.Level.Level(); ok {
			level = int(lv)
		} else {
			levels := c.levelsFor(format)
			level = c.defaultLevel(format, levels)
		}
		method = string(st.Method)
		for _, prop := range st.Parameters {
			values[prop.Key] = prop.Value
		}
	}
	levels := c.levelsFor(format)
	if !levelAllowed(levels, level) {
		level = c.defaultLevel(format, levels)
	}
	if !methodAllowed(c.methodsFor(format), method) {
		method = ""
	}
	form.format.Set(string(format))
	form.level.Set(itoa(level))
	form.method.Set(method)
	for key, value := range values {
		form.value(key).Set(value)
	}
	base := createBaseNameFromInputs(inputs, dir)
	form.archivePath.Set(filepath.Join(dir, base+"."+formatExt(format)))
	if supports, productDefault, ok := c.encryptionProfile(format); ok && len(supports) > 0 {
		form.encMode.Set(string(productDefault.Mode))
		form.encHeaders.Set(productDefault.EncryptHeaders && supportsHeaderEncryption(supports, productDefault.Mode))
	}
	c.refreshCreateExisting(form)
	c.create = form
	c.createOpen.Set(true)
}

// resetCreateForm restores first-run non-password defaults while keeping the
// archive path and inputs, per the dialog's "Reset" and Q15 rules.
func (c *Controller) resetCreateForm(form *createForm) {
	format := archive.Format7z
	if !containsFormat(form.formats, format) {
		format = form.formats[0]
	}
	form.format.Set(string(format))
	levels := c.levelsFor(format)
	form.level.Set(itoa(c.defaultLevel(format, levels)))
	form.method.Set("")
	for _, sig := range form.values {
		sig.Set("")
	}
	form.password.Set("")
	form.confirm.Set("")
	form.showPw.Set(false)
	if supports, productDefault, ok := c.encryptionProfile(format); ok && len(supports) > 0 {
		form.encMode.Set(string(productDefault.Mode))
		form.encHeaders.Set(productDefault.EncryptHeaders && supportsHeaderEncryption(supports, productDefault.Mode))
	} else {
		form.encMode.Set("")
		form.encHeaders.Set(false)
	}
	form.shareAfter.Set(isAndShareCommand(form.commandID))
	form.confirmOverwrite.Set(false)
	form.err.Set("")
	form.advanced.Set(false)
	form.showDefaults.Set(false)
	c.refreshCreateExisting(form)
}

func containsFormat(list []archive.Format, f archive.Format) bool {
	for _, x := range list {
		if x == f {
			return true
		}
	}
	return false
}

// buildCreateRequest validates the form's local constraints and builds the
// Plan request. It returns the request and a localized error message ("" when
// valid).
func (c *Controller) buildCreateRequest(form *createForm) (archive.Request, string) {
	path := strings.TrimSpace(form.archivePath.Peek())
	if path == "" {
		return archive.Request{}, c.trPeek("create.pathRequired")
	}
	if !filepath.IsAbs(path) {
		return archive.Request{}, c.trPeek("create.pathInvalid")
	}
	path = filepath.Clean(path)
	dir := filepath.Dir(path)
	name := filepath.Base(path)
	if name == "" || name == "." || name == string(filepath.Separator) {
		return archive.Request{}, c.trPeek("create.pathInvalid")
	}
	pw := form.password.Peek()
	cf := form.confirm.Peek()
	if (pw != "" || cf != "") && pw != cf {
		return archive.Request{}, c.trPeek("create.passwordMismatch")
	}
	format := form.formatValue()
	level := form.levelSelection()
	if !levelAllowed(c.levelsFor(format), form.levelValue()) {
		return archive.Request{}, c.trPeek("create.planError", c.trPeek("create.level"))
	}
	if !methodAllowed(c.methodsFor(format), form.method.Peek()) {
		return archive.Request{}, c.trPeek("create.planError", c.trPeek("create.method"))
	}
	enc := c.encryptionOf(form)
	if _, err := archive.DefaultCatalog().Resolve(archive.Choice{
		Format: format, Codec: archive.Codec(form.method.Peek()), Level: level, Encryption: enc,
		Values: c.customProperties(form),
	}); err != nil {
		return archive.Request{}, c.trPeek("create.planError", c.paramErrText(err))
	}
	overwrite := archive.OverwriteAsk
	if form.existing.Peek() {
		if !form.confirmOverwrite.Peek() {
			return archive.Request{}, c.trPeek("create.pathExists")
		}
		overwrite = archive.OverwriteReplace
	}
	req := archive.Request{
		Operation:        archive.OperationCreate,
		Inputs:           append([]string(nil), form.inputs...),
		TargetDir:        dir,
		OutputName:       name,
		Format:           format,
		Codec:            archive.Codec(form.method.Peek()),
		Level:            level,
		Encryption:       enc,
		CustomParameters: c.customProperties(form),
		Overwrite:        overwrite,
	}
	return req, ""
}

// submitCreate is the dialog's primary action: validate locally, then plan
// against the real engine. With no verified write gate the plan still validates
// parameters and the dialog reports the honest unavailable reason; no task is
// submitted and no file is written.
func (c *Controller) submitCreate() {
	form := c.create
	if form == nil || form.busy.Peek() {
		return
	}
	form.err.Set("")
	req, msg := c.buildCreateRequest(form)
	if msg != "" {
		form.err.Set(msg)
		return
	}
	form.busy.Set(true)
	pw := []byte(form.password.Peek())
	share := form.shareAfter.Peek()
	cmdID := createCommandFor(form.commandID, req.Format, share)
	p := form.p
	inputs := append([]string(nil), form.inputs...)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		plan, err := c.svc.Plan(ctx, req)
		c.post(func() {
			form.busy.Set(false)
			if err != nil {
				form.err.Set(c.trPeek("create.planError", c.planErrText(err)))
				return
			}
			if form.previewOnly {
				reason := c.createUnavailableReasonFor(p, form.sel, cmdID)
				form.err.Set(c.trPeek("create.unavailableReason", reason))
				return
			}
			// Resolve the exact command the user's action maps to; an
			// unverified share or create gate must never be bypassed.
			var inv command.Invocation
			var rerr error
			if form.sel != nil {
				inv, rerr = c.resolveSelection(*form.sel, cmdID, command.Params{}, c.baseOptions())
			} else {
				inv, rerr = c.resolve(p, cmdID, command.Params{}, c.baseOptions())
			}
			if rerr != nil || !inv.Present || !inv.Availability.Available {
				reason := c.trPeek("reason.unavailable")
				if rerr == nil {
					reason = c.trPeek(reasonKey(inv.Availability.Reason))
				}
				form.err.Set(c.trPeek("create.unavailableReason", reason))
				return
			}
			var followUps []command.FollowUp
			if share {
				followUps = append(followUps, command.NewShareFollowUp(nil))
			}
			intent := app.JobIntent{
				BatchID:   c.newBatchID(),
				CommandID: cmdID,
				Plan:      plan,
				FollowUps: followUps,
			}
			var opts []app.SubmitOptions
			var cred *app.BatchCredential
			encrypted := len(pw) > 0
			if encrypted {
				cred = app.NewBatchCredential(pw)
				opts = append(opts, app.SubmitOptions{Credential: cred})
			}
			views, serr := c.svc.SubmitBatch([]app.JobIntent{intent}, opts...)
			if serr != nil {
				if cred != nil {
					cred.Destroy()
				}
				form.err.Set(c.errorText(serr))
				return
			}
			ids := make([]string, 0, len(views))
			for _, v := range views {
				ids = append(ids, v.ID)
			}
			c.markEncryptedTasks(ids, encrypted)
			c.rememberCompression(form)
			c.createOpen.Set(false)
			form.wipe()
			c.refreshTasks()
			c.taskOpen.Set(true)
			c.toast("toast.taskQueued", c.trPeek(taskCommandLabelKey(cmdID)))
			_ = inputs
		})
	}()
}

// planErrText renders a Plan error without any secret; catalog errors keep their
// safe explanation, engine errors map through the shared error info.
func (c *Controller) planErrText(err error) string {
	if err == nil {
		return ""
	}
	var ee interface{ Error() string }
	if errors.As(err, &ee) {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "invalid") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "parameter") {
			return c.paramErrText(err)
		}
	}
	key, detail := errorInfo(err)
	if key == "err.unknown" {
		return detail
	}
	return c.trPeek(key)
}

// createUnavailableReason resolves the create command for the current
// selection to name the real reason the gate is not open.
func (c *Controller) createUnavailableReason(p *Pane, cmdID command.ID) string {
	return c.createUnavailableReasonFor(p, nil, cmdID)
}

func (c *Controller) createUnavailableReasonFor(p *Pane, sel *command.Selection, cmdID command.ID) string {
	var inv command.Invocation
	var err error
	if sel != nil {
		inv, err = c.resolveSelection(*sel, cmdID, command.Params{}, c.baseOptions())
	} else {
		inv, err = c.resolve(p, cmdID, command.Params{}, c.baseOptions())
	}
	if err == nil && !inv.Availability.Available {
		return c.trPeek(reasonKey(inv.Availability.Reason))
	}
	return c.trPeek("create.unavailable")
}

// rememberCompression stores the validated non-password compression settings
// (Q15) after a successful submit. Passwords, encryption mode, header
// encryption, share, SFX, volumes and delete-source are never stored.
func (c *Controller) rememberCompression(form *createForm) {
	next := c.svc.Settings()
	next.Compression = settings.Compression{
		Format:     form.formatValue(),
		Level:      form.levelSelection(),
		Method:     archive.Codec(form.method.Peek()),
		Parameters: c.customProperties(form),
	}
	if err := c.svc.SaveSettings(next); err == nil {
		c.bumpSettings()
	}
}

// createParamRow renders one structured parameter control: a labeled input
// (enum select or numeric/size field), its Auto/default/custom hint, a reset
// action and an inline validation message. No parameter is edited through a
// free-form blob.
func (c *Controller) createParamRow(form *createForm, spec archive.ParameterSpec) {
	ui.Column().Style(s.Gap(2)).Children(func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text(c.paramLabel(spec.Key)).Style(s.Width(170), s.NoShrink(true))
			sig := form.value(spec.Key)
			if spec.Kind == archive.ParameterEnum {
				opts := append([]string{""}, spec.Enum...)
				ui.SelectNamed(sig, opts, func(v string) string {
					if v == "" {
						return c.trPeek("create.auto")
					}
					return v
				}).Label(c.paramLabel(spec.Key)).Style(s.Width(150)).Key("param-" + spec.Key)
			} else {
				ui.TextInput(sig).Placeholder(c.trPeek("create.auto") + " · " + c.paramUnitHint(spec)).Label(c.paramLabel(spec.Key)).Style(s.Width(150)).Key("param-" + spec.Key)
			}
			ui.Text(func() string { return c.createParamHint(form, spec) }).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Grow(1))
			ui.Show(func() bool { return strings.TrimSpace(sig.Get()) != "" }, func() {
				ui.Button(c.tf("create.resetAuto")).OnClick(func() { sig.Set("") }).Key("reset-" + spec.Key)
			})
		})
		ui.Show(func() bool { return c.createParamError(form, spec) != "" }, func() {
			ui.Text(func() string { return c.createParamError(form, spec) }).Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
		})
	})
}

// createParamsSection renders the schema parameters grouped as compression
// (format-level), method-specific and expert rows. It is rebuilt when the
// format or method changes via DynamicOn.
func (c *Controller) createParamsSection(form *createForm) {
	specs, err := c.specsFor(archive.Format(form.format.Peek()), form.method.Peek())
	if err != nil {
		ui.Text(c.trPeek("create.planError", c.paramErrText(err))).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		return
	}
	var formatLevel, methodLevel, expert []archive.ParameterSpec
	for _, spec := range specs {
		if spec.Tier == archive.ParameterExpert {
			expert = append(expert, spec)
			continue
		}
		if spec.Codec == "" {
			formatLevel = append(formatLevel, spec)
		} else {
			methodLevel = append(methodLevel, spec)
		}
	}
	if c.createIsStore(form) {
		ui.Text(c.trPeek("create.storeNoParams")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		return
	}
	if len(formatLevel) == 0 && len(methodLevel) == 0 && len(expert) == 0 {
		ui.Text(c.trPeek("create.noSchema")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		return
	}
	if len(formatLevel) > 0 {
		ui.Text(c.trPeek("create.params")).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
		for _, spec := range formatLevel {
			c.createParamRow(form, spec)
		}
	}
	if len(methodLevel) > 0 {
		ui.Text(c.trPeek("create.methodParams")).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
		for _, spec := range methodLevel {
			c.createParamRow(form, spec)
		}
	}
	ui.Text(c.trPeek("create.decompressMem")).Style(s.Width(170), s.TextColor(s.Palette.TextMuted))
	ui.Text(c.trPeek("create.decompressMemAuto")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	if len(expert) > 0 {
		ui.Checkbox(form.advanced, c.trPeek("create.advanced")).Key("param-advanced")
		ui.Show(form.advanced, func() {
			ui.Text(c.trPeek("create.advancedHint")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
			for _, spec := range expert {
				c.createParamRow(form, spec)
			}
		})
	}
}

// createDialog mounts the Add-to-archive dialog. The builder runs each time the
// dialog opens and reads the transient form.
func (c *Controller) createDialog() {
	ui.Dialog(c.createOpen, func(panel ui.Element) {
		form := c.create
		if form == nil {
			return
		}
		ui.OnCleanup(form.wipe)
		panel.Style(s.Width(700), s.MaxHeight(680)).Label(c.trPeek("create.title"))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.trPeek("create.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(func() string {
				if len(form.inputs) == 1 {
					return form.inputs[0]
				}
				return c.trPeek("create.inputsCount", len(form.inputs))
			}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
			if form.previewOnly {
				ui.Text(c.trPeek("create.gateHint")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
			}
			ui.ScrollView().Style(s.MaxHeight(500), s.MinHeight(120)).Children(func() {
				ui.Column().Style(s.Gap(10)).Children(func() {
					// Basic: archive path, format, level, method.
					ui.Column().Style(s.Gap(6)).Children(func() {
						ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
							ui.Text(c.trPeek("create.archive")).Style(s.Width(80), s.NoShrink(true))
							ui.TextInput(form.archivePath).Label(c.trPeek("create.archive")).Placeholder(c.trPeek("create.archivePh")).Key("archive-path").Style(s.Grow(1)).OnChange(func() {
								form.autoPath = false
								c.refreshCreateExisting(form)
							})
							ui.Button(c.tf("dlg.browse")).OnClick(func() {
								path, err := c.opts.PickSave(mygoSaveOptionsFor(c.trPeek("create.title"), form.archivePath.Peek(), formatExt(form.formatValue())))
								if err != nil {
									form.err.Set(c.errorText(err))
									return
								}
								if path != "" {
									form.archivePath.Set(path)
									form.autoPath = false
									c.refreshCreateExisting(form)
								}
							})
						})
						ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
							ui.Column().Style(s.Gap(2)).Children(func() {
								ui.Text(c.trPeek("create.format")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
								opts := make([]string, 0, len(form.formats))
								for _, f := range form.formats {
									opts = append(opts, string(f))
								}
								ui.SelectNamed(form.format, opts, func(v string) string { return c.formatName(archive.Format(v)) }).Label(c.trPeek("create.format")).Key("create-format").Style(s.Width(200)).OnChange(func() { c.createFormatChanged(form) })
							})
							ui.Column().Style(s.Gap(2)).Children(func() {
								ui.Text(c.trPeek("create.level")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
								ui.SelectNamed(form.level, func() []string { return c.createLevelOptions(form) }, func(v string) string {
									n, _ := atoiSafe(v)
									return c.levelLabelAt(n)
								}).Label(c.trPeek("create.level")).Key("create-level").Style(s.Width(220))
							})
							ui.Column().Style(s.Gap(2)).Children(func() {
								ui.Text(c.trPeek("create.method")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
								ui.Show(func() bool { return len(c.methodsFor(form.formatValue())) > 1 }, func() {
									ui.SelectNamed(form.method, func() []string { return c.createMethodOptions(form) }, func(v string) string {
										if v == "" {
											return c.trPeek("create.methodAuto")
										}
										return c.codecName(archive.Codec(v))
									}).Label(c.trPeek("create.method")).Key("create-method").Style(s.Width(200))
								}, func() {
									ui.Text(func() string {
										m := c.autoMethodFor(form.formatValue())
										if m == "" {
											return c.trPeek("create.methodAuto")
										}
										return c.codecName(m)
									}).Style(s.Padding(8, 10), s.Height(32))
								})
							})
						})
					})
					// Parameters: rebuilt on format/method changes.
					ui.Divider()
					ui.Row().Style(s.Align(s.Center)).Children(func() {
						ui.Text(c.trPeek("create.params")).Style(s.FontWeight(s.Semibold))
						ui.Spacer()
						ui.Checkbox(form.showDefaults, c.trPeek("create.showDefaults")).Key("show-defaults")
					})
					ui.DynamicOn(func() string { return form.format.Get() + "|" + form.method.Get() }, func(_ string) {
						c.createParamsSection(form)
					})
					// Encryption.
					ui.Show(func() bool {
						_, _, ok := c.encryptionProfile(form.formatValue())
						return ok
					}, func() {
						ui.Divider()
						ui.Text(c.trPeek("create.encryption")).Style(s.FontWeight(s.Semibold))
						ui.Column().Style(s.Gap(6)).Children(func() {
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Text(c.trPeek("create.password")).Style(s.Width(80), s.NoShrink(true))
								ui.TextInput(form.password).Password(func() bool { return !form.showPw.Get() }).Label(c.trPeek("create.password")).Key("create-password").Style(s.Width(190))
								ui.Text(c.trPeek("create.confirm")).Style(s.Width(80), s.NoShrink(true))
								ui.TextInput(form.confirm).Password(func() bool { return !form.showPw.Get() }).Label(c.trPeek("create.confirm")).Key("create-confirm").Style(s.Width(190))
							})
							ui.Show(func() bool { return form.password.Get() != "" && form.confirm.Get() != form.password.Get() }, func() {
								ui.Text(c.trPeek("create.passwordMismatch")).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
							})
							ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
								ui.Checkbox(form.showPw, c.trPeek("dlg.showPassword")).Key("show-password")
								ui.Text(c.trPeek("create.encryptionMethod")).Style(s.TextColor(s.Palette.TextMuted))
								ui.Show(func() bool {
									supports, _, _ := c.encryptionProfile(form.formatValue())
									return len(supports) > 1
								}, func() {
									ui.SelectNamed(form.encMode, func() []string {
										supports, _, _ := c.encryptionProfile(form.formatValue())
										out := make([]string, 0, len(supports))
										for _, sp := range supports {
											out = append(out, string(sp.Mode))
										}
										return out
									}, func(v string) string { return c.trPeek("enc." + v) }).Label(c.trPeek("create.encryptionMethod")).Key("create-encryption").Style(s.Width(200))
								}, func() {
									ui.Text(func() string {
										supports, productDefault, _ := c.encryptionProfile(form.formatValue())
										if len(supports) > 0 {
											return c.trPeek("enc." + string(productDefault.Mode))
										}
										return c.trPeek("enc.none")
									})
								})
							})
							ui.Show(func() bool {
								supports, _, _ := c.encryptionProfile(form.formatValue())
								return supportsHeaderEncryption(supports, archive.EncryptionMode(form.encMode.Get()))
							}, func() {
								ui.Checkbox(form.encHeaders, c.trPeek("create.encryptNames")).Key("create-headers")
							})
							ui.Show(func() bool { return form.password.Get() != "" }, func() {
								ui.Text(c.trPeek("create.receiverWarning")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
								ui.Show(func() bool {
									return archive.EncryptionMode(form.encMode.Get()) == archive.EncryptionZipCrypto
								}, func() {
									ui.Text(c.trPeek("create.weakEncryption")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
								})
								ui.Show(func() bool {
									supports, _, _ := c.encryptionProfile(form.formatValue())
									return supportsHeaderEncryption(supports, archive.EncryptionMode(form.encMode.Get())) && !form.encHeaders.Get()
								}, func() {
									ui.Text(c.trPeek("create.encryptNamesOff")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
								})
							})
							ui.Text(c.trPeek("create.reuseNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
						})
					})
					// Archive targets the current request model cannot carry:
					// shown disabled with an honest note, never faked.
					ui.Divider()
					ui.Column().Style(s.Gap(6)).Children(func() {
						ui.Text(c.trPeek("create.more")).Style(s.FontWeight(s.Semibold))
						ui.Text(c.trPeek("create.unsupportedTarget")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
							ui.Text(c.trPeek("create.updateMode")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							ui.Text(c.trPeek("upd.addAndReplace")).Style(s.FontSize(12)).Disabled(true)
							ui.Text(c.trPeek("create.pathMode")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							ui.Text(c.trPeek("pathmode.relative")).Style(s.FontSize(12)).Disabled(true)
							ui.Checkbox(ui.NewSignal(false), c.trPeek("create.sfx")).Disabled(true)
							ui.Checkbox(ui.NewSignal(false), c.trPeek("create.deleteSource")).Disabled(true)
						})
						ui.Text(c.trPeek("create.deleteSourceHint")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
					})
					// Share after create: only in the andShare flows.
					if isAndShareCommand(form.commandID) {
						ui.Checkbox(form.shareAfter, c.trPeek("create.shareAfter")).Key("create-share-after")
					}
					// Target exists confirmation.
					ui.Show(func() bool { return form.existing.Get() }, func() {
						ui.Column().Style(s.Gap(4)).Children(func() {
							ui.Text(c.trPeek("create.pathExists")).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
							ui.Checkbox(form.confirmOverwrite, c.trPeek("create.overwriteConfirm")).Key("create-overwrite")
						})
					})
					// Summary and warnings.
					ui.Divider()
					ui.Text(c.trPeek("create.summary")).Style(s.FontWeight(s.Semibold))
					ui.Text(func() string { return c.createSummaryText(form) }).Style(s.FontSize(12))
					ui.Show(func() bool { return c.createWarningsText(form) != "" }, func() {
						ui.Text(func() string { return c.createWarningsText(form) }).Style(s.FontSize(12), s.TextColor(s.Palette.Warning))
					})
					ui.Show(func() bool { return form.err.Get() != "" }, func() {
						ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
					})
				})
			})
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(c.trPeek("create.stageNote")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Grow(1))
				ui.Button(c.tf("dlg.reset")).OnClick(func() { c.resetCreateForm(form) })
				ui.Button(c.tf("dlg.cancel")).OnClick(func() { c.createOpen.Set(false) })
				ui.PrimaryButton(func() string {
					if form.shareAfter.Get() && isAndShareCommand(form.commandID) {
						return c.tr("dlg.share")
					}
					return c.tr("create.submit")
				}).Key("create-submit").Disabled(func() bool { return form.busy.Get() }).OnClick(c.submitCreate)
			})
		})
	})
}

// mygoSaveOptionsFor builds the native save-panel options for a create target.
func mygoSaveOptionsFor(title, defaultPath, ext string) mygo.SaveDialogOptions {
	return mygo.SaveDialogOptions{Title: title, DefaultPath: defaultPath, Filters: []mygo.FileFilter{{Name: ext, Extensions: []string{ext}}}}
}
