package appui

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"mygozip/internal/app"
	"mygozip/internal/archive"
	"mygozip/internal/benchmark"
	"mygozip/internal/enginehost"
)

// benchmarkState is this window's private benchmark dialog state. It is created
// and used on the UI thread and dropped by Controller.Close.
type benchmarkState struct {
	open *ui.Signal[bool]
	form *benchmarkForm
}

// benchmarkForm holds the editable benchmark request fields. Method, levels,
// dictionary sizes and method parameters come from the shared archive catalog
// through app.BenchmarkMethods; there is no second method/parameter table here.
type benchmarkForm struct {
	methods    []app.BenchmarkMethod
	method     *ui.Signal[string]
	level      *ui.Signal[string]
	dict       *ui.Signal[string]
	threads    *ui.Signal[string]
	iterations *ui.Signal[string]
	warmup     *ui.Signal[string]
	samples    *ui.Signal[string]
	memCap     *ui.Signal[string]
	params     map[string]*ui.Signal[string]
	paramOrder []string
	preview    *ui.Signal[string]
	err        *ui.Signal[string]
	busy       *ui.Signal[bool]
}

func (c *Controller) benchmarkState() *benchmarkState {
	if c.closed {
		return nil
	}
	if c.benchmarkUI == nil {
		c.benchmarkUI = &benchmarkState{open: ui.NewSignal(false)}
	}
	return c.benchmarkUI
}

func (c *Controller) closeBenchmarkState() {
	st := c.benchmarkUI
	if st == nil {
		return
	}
	st.form = nil
	st.open = nil
	c.benchmarkUI = nil
}

func (c *Controller) newBenchmarkForm() *benchmarkForm {
	methods := c.svc.BenchmarkMethods()
	defaultMethod := ""
	for _, m := range methods {
		if m.Name == benchmark.DefaultMethod {
			defaultMethod = m.Name
			break
		}
	}
	if defaultMethod == "" && len(methods) > 0 {
		defaultMethod = methods[0].Name
	}
	form := &benchmarkForm{
		methods:    methods,
		method:     ui.NewSignal(defaultMethod),
		level:      ui.NewSignal(""),
		dict:       ui.NewSignal(""),
		threads:    ui.NewSignal(""),
		iterations: ui.NewSignal("1"),
		warmup:     ui.NewSignal("0"),
		samples:    ui.NewSignal("1"),
		memCap:     ui.NewSignal(""),
		params:     make(map[string]*ui.Signal[string]),
		preview:    ui.NewSignal(""),
		err:        ui.NewSignal(""),
		busy:       ui.NewSignal(false),
	}
	seen := make(map[string]bool)
	for _, m := range methods {
		for _, spec := range m.Parameters {
			if seen[spec.Key] {
				continue
			}
			seen[spec.Key] = true
			form.paramOrder = append(form.paramOrder, spec.Key)
			form.params[spec.Key] = ui.NewSignal("")
		}
	}
	return form
}

func (form *benchmarkForm) methodSpec(method string) (app.BenchmarkMethod, bool) {
	for _, m := range form.methods {
		if m.Name == method {
			return m, true
		}
	}
	return app.BenchmarkMethod{}, false
}

func (c *Controller) benchmarkMethodLevels(form *benchmarkForm) []string {
	m, ok := form.methodSpec(form.method.Get())
	if !ok {
		return []string{""}
	}
	out := make([]string, 0, len(m.Levels)+1)
	out = append(out, "")
	for _, level := range m.Levels {
		out = append(out, strconv.Itoa(int(level)))
	}
	return out
}

func (c *Controller) benchmarkLevelLabel(raw string) string {
	if raw == "" {
		return c.trPeek("benchmark.levelAuto")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 255 {
		return raw
	}
	return c.levelLabel(archive.CompressionLevel(n))
}

func (c *Controller) benchmarkDictOptions() []string {
	out := []string{""}
	for size := benchmark.MinDictionaryBytes; size != 0 && size <= benchmark.MaxDictionaryBytes(); size <<= 1 {
		out = append(out, strconv.FormatUint(size, 10))
		if size > benchmark.MaxDictionaryBytes()>>1 {
			break
		}
	}
	return out
}

func (c *Controller) benchmarkDictLabel(raw string) string {
	if raw == "" {
		return c.trPeek("benchmark.dictionaryAuto")
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return raw
	}
	return formatSize(int64(n))
}

func (c *Controller) benchmarkParamApplies(form *benchmarkForm, key string) bool {
	m, ok := form.methodSpec(form.method.Get())
	if !ok {
		return false
	}
	for _, spec := range m.Parameters {
		if spec.Key == key {
			return true
		}
	}
	return false
}

func (c *Controller) benchmarkParseUint(raw, label string, bits int) (uint64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 10, bits)
	if err != nil {
		return 0, fmt.Errorf("%s: %s", label, c.trPeek("benchmark.invalidNumber"))
	}
	return v, nil
}

// benchmarkFormRequest builds the typed benchmark request from the dialog
// fields. Empty numeric fields select their documented automatic/default value;
// malformed input is reported as a localized field error and never guessed.
func (c *Controller) benchmarkFormRequest(form *benchmarkForm) (app.BenchmarkRequest, error) {
	req := app.BenchmarkRequest{Method: form.method.Get(), Level: -1}
	if raw := strings.TrimSpace(form.level.Get()); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return req, fmt.Errorf("%s: %s", c.trPeek("benchmark.level"), c.trPeek("benchmark.invalidNumber"))
		}
		req.Level = int32(n)
	}
	dict, err := c.benchmarkParseUint(form.dict.Get(), c.trPeek("benchmark.dictionary"), 64)
	if err != nil {
		return req, err
	}
	req.DictionaryBytes = dict
	threads, err := c.benchmarkParseUint(form.threads.Get(), c.trPeek("benchmark.threads"), 32)
	if err != nil {
		return req, err
	}
	req.Threads = uint32(threads)
	iterRaw := strings.TrimSpace(form.iterations.Get())
	if iterRaw == "" {
		iterRaw = "1"
	}
	iterations, err := c.benchmarkParseUint(iterRaw, c.trPeek("benchmark.iterations"), 32)
	if err != nil {
		return req, err
	}
	req.Iterations = uint32(iterations)
	warmRaw := strings.TrimSpace(form.warmup.Get())
	if warmRaw == "" {
		warmRaw = "0"
	}
	warmup, err := c.benchmarkParseUint(warmRaw, c.trPeek("benchmark.warmup"), 32)
	if err != nil {
		return req, err
	}
	req.WarmupSamples = uint32(warmup)
	sampleRaw := strings.TrimSpace(form.samples.Get())
	if sampleRaw == "" {
		sampleRaw = "1"
	}
	samples, err := c.benchmarkParseUint(sampleRaw, c.trPeek("benchmark.samples"), 32)
	if err != nil {
		return req, err
	}
	req.Samples = uint32(samples)
	capBytes, err := c.benchmarkParseUint(form.memCap.Get(), c.trPeek("benchmark.memoryCap"), 64)
	if err != nil {
		return req, err
	}
	req.MemoryCapBytes = capBytes
	if m, ok := form.methodSpec(form.method.Get()); ok {
		for _, spec := range m.Parameters {
			sig := form.params[spec.Key]
			if sig == nil {
				continue
			}
			value := strings.TrimSpace(sig.Get())
			if value == "" {
				continue
			}
			req.Properties = append(req.Properties, app.BenchmarkProperty{Name: spec.Key, Value: value})
		}
	}
	return req, nil
}

func (c *Controller) benchmarkPlanText(plan app.BenchmarkPlan) string {
	dict := "—"
	if plan.DictionaryBytes > 0 {
		dict = formatSize(int64(plan.DictionaryBytes))
	}
	level := c.trPeek("benchmark.levelAuto")
	if plan.Request.Level >= 0 {
		level = strconv.Itoa(int(plan.Request.Level))
	}
	planLine := c.trPeek("benchmark.plan", plan.Method, level, dict, plan.Threads,
		plan.Request.Iterations, plan.Request.WarmupSamples, plan.Request.Samples)
	ref := "—"
	if plan.RAMBytes > 0 {
		ref = formatSize(int64(plan.GUIReferenceMemoryLimitBytes))
	}
	memLine := c.trPeek("benchmark.memory", formatSize(int64(plan.MemoryEstimateBytes)), formatSize(int64(plan.MemoryCapBytes)), ref)
	return planLine + " · " + memLine
}

// refreshBenchmarkPreview recomputes the typed plan preview through the real
// app plan function. It never writes from a view body: it is called from
// open and field change handlers.
func (c *Controller) refreshBenchmarkPreview(form *benchmarkForm) {
	if form == nil {
		return
	}
	req, err := c.benchmarkFormRequest(form)
	if err != nil {
		form.preview.Set("")
		form.err.Set(err.Error())
		return
	}
	plan, err := c.svc.PlanBenchmark(req)
	if err != nil {
		form.preview.Set("")
		form.err.Set(c.benchmarkErrorText(err))
		return
	}
	form.err.Set("")
	form.preview.Set(c.benchmarkPlanText(plan))
}

func (c *Controller) benchmarkMethodChanged(form *benchmarkForm) {
	form.level.Set("")
	for _, sig := range form.params {
		sig.Set("")
	}
	c.refreshBenchmarkPreview(form)
}

func (c *Controller) submitBenchmark(form *benchmarkForm) {
	if form == nil {
		return
	}
	req, err := c.benchmarkFormRequest(form)
	if err != nil {
		form.err.Set(err.Error())
		return
	}
	plan, err := c.svc.PlanBenchmark(req)
	if err != nil {
		form.err.Set(c.benchmarkErrorText(err))
		return
	}
	form.busy.Set(true)
	view, err := c.svc.SubmitBenchmark(plan)
	form.busy.Set(false)
	if err != nil {
		form.err.Set(c.benchmarkErrorText(err))
		return
	}
	form.err.Set("")
	form.preview.Set("")
	if st := c.benchmarkState(); st != nil {
		st.open.Set(false)
	}
	c.refreshTasks()
	c.taskOpen.Set(true)
	_ = view
}

func (c *Controller) openBenchmarkDialog() {
	st := c.benchmarkState()
	if st == nil {
		return
	}
	if st.form == nil {
		st.form = c.newBenchmarkForm()
	}
	c.refreshBenchmarkPreview(st.form)
	st.open.Set(true)
}

func (c *Controller) mountBenchmarkDialogs() {
	st := c.benchmarkState()
	if st == nil {
		return
	}
	c.benchmarkDialog(st)
}

func (c *Controller) benchmarkDialog(st *benchmarkState) {
	ui.Dialog(st.open, func(panel ui.Element) {
		form := st.form
		if form == nil {
			return
		}
		panel.Style(s.Width(720), s.MaxHeight(700)).Label(c.trPeek("benchmark.title"))
		ui.Column().Style(s.Gap(10)).Children(func() {
			ui.Text(c.trPeek("benchmark.title")).Style(s.FontSize(17), s.FontWeight(s.Semibold))
			ui.Text(c.trPeek("benchmark.note")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.SelectNamed(form.method, func() []string {
					out := make([]string, 0, len(form.methods))
					for _, m := range form.methods {
						out = append(out, m.Name)
					}
					return out
				}, func(v string) string { return v }).Label(c.trPeek("benchmark.method")).Key("benchmark-method").Style(s.Width(150)).OnChange(func() { c.benchmarkMethodChanged(form) })
				ui.SelectNamed(form.level, func() []string { return c.benchmarkMethodLevels(form) }, func(v string) string { return c.benchmarkLevelLabel(v) }).Label(c.trPeek("benchmark.level")).Key("benchmark-level").Style(s.Width(150)).OnChange(func() { c.refreshBenchmarkPreview(form) })
				ui.SelectNamed(form.dict, func() []string { return c.benchmarkDictOptions() }, func(v string) string { return c.benchmarkDictLabel(v) }).Label(c.trPeek("benchmark.dictionary")).Key("benchmark-dict").Style(s.Width(220)).OnChange(func() { c.refreshBenchmarkPreview(form) })
			})
			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.TextInput(form.threads).Label(c.trPeek("benchmark.threads")).Placeholder(c.trPeek("benchmark.threadsAuto")).Key("benchmark-threads").Style(s.Width(120)).OnChange(func() { c.refreshBenchmarkPreview(form) })
				ui.TextInput(form.iterations).Label(c.trPeek("benchmark.iterations")).Key("benchmark-iterations").Style(s.Width(110)).OnChange(func() { c.refreshBenchmarkPreview(form) })
				ui.TextInput(form.warmup).Label(c.trPeek("benchmark.warmup")).Key("benchmark-warmup").Style(s.Width(110)).OnChange(func() { c.refreshBenchmarkPreview(form) })
				ui.TextInput(form.samples).Label(c.trPeek("benchmark.samples")).Key("benchmark-samples").Style(s.Width(110)).OnChange(func() { c.refreshBenchmarkPreview(form) })
			})
			ui.TextInput(form.memCap).Label(c.trPeek("benchmark.memoryCap")).Placeholder(c.trPeek("benchmark.memoryCapPh")).Key("benchmark-memcap").Style(s.Width(360)).OnChange(func() { c.refreshBenchmarkPreview(form) })
			ui.Text(c.trPeek("benchmark.params")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Gap(8)).Children(func() {
				for _, key := range form.paramOrder {
					key := key
					ui.Show(func() bool { return c.benchmarkParamApplies(form, key) }, func() {
						ui.TextInput(form.params[key]).Label(key).Placeholder(c.trPeek("benchmark.paramPh")).Key("benchmark-param-" + key).Style(s.Width(110)).OnChange(func() { c.refreshBenchmarkPreview(form) })
					})
				}
			})
			ui.Show(func() bool { return form.preview.Get() != "" }, func() {
				ui.Text(func() string { return form.preview.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.Show(func() bool { return form.err.Get() != "" }, func() {
				ui.Text(func() string { return form.err.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(c.tf("dlg.cancel")).Key("benchmark-cancel").OnClick(func() { st.open.Set(false) })
				ui.PrimaryButton(c.tf("benchmark.run")).Key("benchmark-run").Disabled(func() bool { return form.busy.Get() }).OnClick(func() { c.submitBenchmark(form) })
			})
		})
	})
}

func (c *Controller) benchmarkErrorText(err error) string {
	if err == nil {
		return ""
	}
	var ee *enginehost.Error
	if errors.As(err, &ee) {
		msg := c.trPeek(benchmarkErrorKey(ee.Code))
		if ee.Message != "" {
			msg += ": " + ee.Message
		}
		return msg
	}
	return err.Error()
}

func benchmarkErrorKey(code enginehost.ErrorCode) string {
	switch code {
	case enginehost.CodeUnsupported:
		return "benchmark.err.unsupported"
	case enginehost.CodeOutOfMemory:
		return "benchmark.err.outOfMemory"
	case enginehost.CodeInvalidRequest:
		return "benchmark.err.invalidRequest"
	case enginehost.CodeCancelled:
		return "err.cancelled"
	case enginehost.CodeTimeout:
		return "err.timeout"
	case enginehost.CodeEngineCrashed:
		return "err.engineCrashed"
	case enginehost.CodeEngineUnavailable:
		return "benchmark.err.unavailable"
	case enginehost.CodeClosed:
		return "err.closed"
	case enginehost.CodeBenchmarkFailed:
		return "benchmark.err.failed"
	default:
		return "err.unknown"
	}
}

// benchmarkProgressText renders the typed benchmark callback progress in the
// task row. It never invents a total or a combined percentage.
func (c *Controller) benchmarkProgressText(p app.Progress) string {
	b := p.Benchmark
	if b == nil {
		return ""
	}
	phase := c.trPeek("benchmark.phase." + string(b.Phase))
	if b.Total > 0 {
		return c.trPeek("tasks.benchmark.progressBytes", phase, b.Sample+1, formatSize(int64(b.Completed)), formatSize(int64(b.Total)))
	}
	return c.trPeek("tasks.benchmark.progress", phase, b.Sample+1)
}

// benchmarkResultText summarizes a terminal benchmark task from the typed
// result: method, dictionary, threads, samples, median speed and the upstream
// LZMA-normalized reference rating in its display MIPS unit. It never claims a
// hardware MIPS or a rate that no valid sample produced.
func (c *Controller) benchmarkResultText(b *app.BenchmarkResult) string {
	if b == nil {
		return ""
	}
	r := b.Result
	if r.Status == benchmark.StatusCancelled {
		return c.trPeek("tasks.benchmark.cancelled")
	}
	if r.Status != benchmark.StatusOK {
		if b.Error != nil {
			return c.trPeek(benchmarkErrorKey(b.Error.Code))
		}
		return c.trPeek("tasks.benchmark.noSamples")
	}
	var enc, dec benchmark.PhaseSummary
	for _, sum := range benchmark.Summarize(r.Samples) {
		switch sum.Phase {
		case benchmark.PhaseEncode:
			enc = sum
		case benchmark.PhaseDecode:
			dec = sum
		}
	}
	dict := "—"
	if r.Info.DictionaryBytes > 0 {
		dict = formatSize(int64(r.Info.DictionaryBytes))
	}
	speed := func(st benchmark.Stat) string {
		if st.Count == 0 {
			return "—"
		}
		return formatSize(int64(st.Median))
	}
	mips := func(st benchmark.Stat) string {
		if st.Count == 0 {
			return "—"
		}
		return strconv.FormatFloat(st.Median, 'f', 0, 64)
	}
	line := c.trPeek("tasks.benchmark.result", b.Method, dict, r.Info.Threads, r.Info.Samples,
		speed(enc.SpeedBytesPerSec), speed(dec.SpeedBytesPerSec), mips(enc.MIPS), mips(dec.MIPS))
	if r.Info.Verified {
		line += " · " + c.trPeek("tasks.benchmark.verified")
	} else {
		line += " · " + c.trPeek("tasks.benchmark.unverified")
	}
	return line
}
