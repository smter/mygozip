//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"

	"mygozip/cmd/mygozip-sfx/assets"
	"mygozip/internal/sfxruntime"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	comctl32 = syscall.NewLazyDLL("comctl32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	registerClassExW         = user32.NewProc("RegisterClassExW")
	createWindowExW          = user32.NewProc("CreateWindowExW")
	defWindowProcW           = user32.NewProc("DefWindowProcW")
	showWindowW              = user32.NewProc("ShowWindow")
	updateWindowW            = user32.NewProc("UpdateWindow")
	getMessageW              = user32.NewProc("GetMessageW")
	translateMessageW        = user32.NewProc("TranslateMessage")
	dispatchMessageW         = user32.NewProc("DispatchMessageW")
	postQuitMessage          = user32.NewProc("PostQuitMessage")
	postMessageW             = user32.NewProc("PostMessageW")
	destroyWindowW           = user32.NewProc("DestroyWindow")
	enableWindowW            = user32.NewProc("EnableWindow")
	setFocusW                = user32.NewProc("SetFocus")
	setWindowTextW           = user32.NewProc("SetWindowTextW")
	getWindowTextW           = user32.NewProc("GetWindowTextW")
	getWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	sendMessageW             = user32.NewProc("SendMessageW")
	loadCursorW              = user32.NewProc("LoadCursorW")
	setForegroundWindowW     = user32.NewProc("SetForegroundWindow")
	isWindowW                = user32.NewProc("IsWindow")
	messageBoxW              = user32.NewProc("MessageBoxW")
	getStockObject           = gdi32.NewProc("GetStockObject")
	initCommonControlsExProc = comctl32.NewProc("InitCommonControlsEx")
	shBrowseForFolderW       = shell32.NewProc("SHBrowseForFolderW")
	shGetPathFromIDListW     = shell32.NewProc("SHGetPathFromIDListW")
	coInitializeEx           = ole32.NewProc("CoInitializeEx")
	coUninitialize           = ole32.NewProc("CoUninitialize")
	coTaskMemFree            = ole32.NewProc("CoTaskMemFree")
	getModuleHandleW         = kernel32.NewProc("GetModuleHandleW")
	getUserDefaultUILang     = kernel32.NewProc("GetUserDefaultUILanguage")
)

const (
	wmDestroy = 0x0002
	wmClose   = 0x0010
	wmCommand = 0x0111
	wmSetFont = 0x0030
	wmApp     = 0x8000

	wmAppChoose   = wmApp + 1
	wmAppPassword = wmApp + 2
	wmAppConflict = wmApp + 3
	wmAppProgress = wmApp + 4
	wmAppResult   = wmApp + 5
	wmAppError    = wmApp + 6
	wmAppQuit     = wmApp + 7

	wsOverlapped      = 0x00000000
	wsPopup           = 0x80000000
	wsVisible         = 0x10000000
	wsCaption         = 0x00C00000
	wsSysMenu         = 0x00080000
	wsMinimizeBox     = 0x00020000
	wsChild           = 0x40000000
	wsBorder          = 0x00800000
	wsTabStop         = 0x00010000
	wsExDlgModal      = 0x00000001
	bsPushButton      = 0x00000000
	bsDefPush         = 0x00000001
	esAutoHScroll     = 0x0080
	esPassword        = 0x0020
	ssLeft            = 0x00000000
	ssNoPrefix        = 0x00000080
	swShow            = 5
	cwUseDefault      = int32(-2147483648)
	iccProgress       = 0x00000020
	pbmSetPos         = 0x0402
	pbmSetRange32     = 0x0406
	vkReturn          = 0x0D
	vkEscape          = 0x1B
	bifReturnOnly     = 0x0001
	bifNewDialog      = 0x0040
	coInitApt         = 0x2
	mbOK              = 0x0
	mbIconError       = 0x10
	mbIconInformation = 0x40
	mbTopmost         = 0x40000
	defaultGuiFont    = 17
)

const (
	idInfo = 101 + iota
	idTargetEdit
	idBrowse
	idExtract
	idCancel
	idStatus
	idProgress
	idLicenses
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type browseInfoW struct {
	hwndOwner      windows.Handle
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
}

type initCommonControlsEx struct {
	dwSize uint32
	dwICC  uint32
}

type pointW struct {
	X int32
	Y int32
}

// msgW mirrors the Win32 MSG layout (48 bytes on 64-bit) so GetMessageW can
// write into it safely. The final lPrivate field occupies the trailing padding.
type msgW struct {
	Hwnd     windows.Handle
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       pointW
	LPrivate uint32
}

type dialogResult struct {
	index  int
	secret sfxruntime.Secret
	err    error
}

type uiReply struct {
	target string
	dialog dialogResult
	err    error
}

type uiRequest struct {
	choose   *sfxruntime.TargetRequest
	password *sfxruntime.PasswordPrompt
	conflict *sfxruntime.ConflictInfo
	progress *sfxruntime.ProgressInfo
	result   *sfxruntime.ResultInfo
	errInfo  *sfxruntime.ErrorInfo
	reply    chan uiReply
}

type modalDialog struct {
	ui           *win32UI
	hwnd         windows.Handle
	parent       windows.Handle
	message      string
	buttons      []string
	defaultIndex int
	password     bool
	edit         windows.Handle
	done         bool
	result       dialogResult
}

type win32UI struct {
	lang         string
	hwnd         windows.Handle
	hInst        windows.Handle
	infoHwnd     windows.Handle
	editHwnd     windows.Handle
	browseHwnd   windows.Handle
	extractHwnd  windows.Handle
	cancelHwnd   windows.Handle
	statusHwnd   windows.Handle
	progressHwnd windows.Handle
	font         windows.Handle

	mu           sync.Mutex
	pending      map[uintptr]*uiRequest
	nextID       uintptr
	choosing     bool
	activeChoose *uiRequest
	dialogHwnd   windows.Handle
	cancel       context.CancelFunc
	closed       bool
	coInit       bool
}

var (
	currentUI     *win32UI
	currentDialog *modalDialog
)

func mainWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	if currentUI == nil {
		return defWindowProc(windows.Handle(hwnd), uint32(msg), wParam, lParam)
	}
	return currentUI.mainProc(windows.Handle(hwnd), uint32(msg), wParam, lParam)
}

func dialogWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	if currentDialog == nil {
		return defWindowProc(windows.Handle(hwnd), uint32(msg), wParam, lParam)
	}
	return currentDialog.proc(windows.Handle(hwnd), uint32(msg), wParam, lParam)
}

var (
	mainProcCallback   = syscall.NewCallback(mainWndProc)
	dialogProcCallback = syscall.NewCallback(dialogWndProc)
)

func defWindowProc(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	r, _, _ := defWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return r
}

func (d *modalDialog) proc(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmCommand:
		id := int(wParam & 0xffff)
		if id >= 1000 && id < 1000+len(d.buttons) {
			d.finish(id - 1000)
			return 0
		}
		return 0
	case wmClose:
		d.finish(len(d.buttons) - 1)
		return 0
	case wmDestroy:
		d.done = true
		return 0
	}
	return defWindowProc(hwnd, msg, wParam, lParam)
}

func (d *modalDialog) finish(index int) {
	if d.done {
		return
	}
	if index < 0 || index >= len(d.buttons) {
		index = len(d.buttons) - 1
	}
	if d.password {
		if index == 0 {
			n, _, _ := getWindowTextLengthW.Call(uintptr(d.edit))
			buf := make([]uint16, int(n)+2)
			getWindowTextW.Call(uintptr(d.edit), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			raw := utf16ToUTF8Bytes(buf)
			zeroUTF16(buf)
			setText(d.edit, "")
			d.result.secret = sfxruntime.NewSecret(raw)
			// NewSecret copies; clear the temporary copy as well.
			clearByteSlice(raw)
		} else {
			setText(d.edit, "")
			d.result.err = sfxruntime.ErrCancelled
		}
	}
	d.result.index = index
	d.done = true
	destroyWindowW.Call(uintptr(d.hwnd))
}

func (u *win32UI) mainProc(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmCommand:
		id := int(wParam & 0xffff)
		switch id {
		case idExtract:
			u.onExtract()
		case idCancel:
			u.onCancel()
		case idBrowse:
			u.onBrowse()
		case idLicenses:
			u.onLicenses()
		}
		return 0
	case wmClose:
		u.onCancel()
		return 0
	case wmAppChoose, wmAppPassword, wmAppConflict, wmAppProgress, wmAppResult, wmAppError:
		u.handleMessage(msg, wParam)
		return 0
	case wmAppQuit:
		destroyWindowW.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		postQuitMessage.Call(0)
		return 0
	}
	return defWindowProc(hwnd, msg, wParam, lParam)
}

func (u *win32UI) onExtract() {
	u.mu.Lock()
	if !u.choosing || u.activeChoose == nil {
		u.mu.Unlock()
		return
	}
	req := u.activeChoose
	u.mu.Unlock()
	target := getText(u.editHwnd)
	if strings.TrimSpace(target) == "" {
		setText(u.statusHwnd, sfxruntime.Text(u.lang, "ui.targetInvalid"))
		return
	}
	u.mu.Lock()
	u.choosing = false
	u.activeChoose = nil
	u.mu.Unlock()
	setText(u.statusHwnd, sfxruntime.Text(u.lang, "phase.prepare"))
	enableWindowW.Call(uintptr(u.editHwnd), 0)
	enableWindowW.Call(uintptr(u.browseHwnd), 0)
	enableWindowW.Call(uintptr(u.extractHwnd), 0)
	req.reply <- uiReply{target: target}
}

func (u *win32UI) onCancel() {
	u.mu.Lock()
	req := u.activeChoose
	u.activeChoose = nil
	u.choosing = false
	cancel := u.cancel
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	setText(u.statusHwnd, sfxruntime.Text(u.lang, "ui.cancelling"))
	if req != nil {
		req.reply <- uiReply{err: sfxruntime.ErrCancelled}
	}
}

func (u *win32UI) onBrowse() {
	cur := getText(u.editHwnd)
	dir := browseFolder(u.hwnd, cur)
	if dir != "" {
		setText(u.editHwnd, dir)
	}
}

// onLicenses shows the embedded license/notices index of the built host.
func (u *win32UI) onLicenses() {
	text, err := assets.NoticesText()
	if err != nil {
		text = sfxruntime.Text(u.lang, "ui.licensesMissing")
	}
	title := utf16Ptr(sfxruntime.Text(u.lang, "ui.licensesTitle"))
	body := utf16Ptr(text)
	messageBoxW.Call(uintptr(u.hwnd), uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(title)), mbOK|mbIconInformation)
}

func (u *win32UI) handleMessage(kind uint32, id uintptr) {
	u.mu.Lock()
	req := u.pending[id]
	delete(u.pending, id)
	u.mu.Unlock()
	if req == nil {
		return
	}
	switch kind {
	case wmAppChoose:
		u.mu.Lock()
		u.activeChoose = req
		u.choosing = true
		u.mu.Unlock()
		u.showChoose(req.choose)
	case wmAppPassword:
		prompt := req.password
		msg := sfxruntime.Text(u.lang, "ui.passwordMessage")
		if prompt != nil && prompt.Retry {
			msg = sfxruntime.Text(u.lang, "ui.passwordRetry")
		}
		d := showDialog(u, u.hwnd, msg, []string{sfxruntime.Text(u.lang, "ui.ok"), sfxruntime.Text(u.lang, "ui.cancel")}, 0, true)
		req.reply <- uiReply{dialog: d}
	case wmAppConflict:
		info := req.conflict
		msg := sfxruntime.Text(u.lang, "ui.conflictChanged")
		if info != nil && info.Message != "" {
			msg = info.Message
		}
		buttons := []string{
			sfxruntime.Text(u.lang, "ui.chooseAnother"),
			sfxruntime.Text(u.lang, "ui.replace"),
			sfxruntime.Text(u.lang, "ui.cancel"),
		}
		d := showDialog(u, u.hwnd, msg, buttons, 0, false)
		req.reply <- uiReply{dialog: d}
	case wmAppProgress:
		if req.progress != nil {
			u.applyProgress(*req.progress)
		}
	case wmAppResult:
		msg := formatResult(u.lang, req.result)
		showDialog(u, u.hwnd, msg, []string{sfxruntime.Text(u.lang, "ui.close")}, 0, false)
		req.reply <- uiReply{}
	case wmAppError:
		msg := formatError(u.lang, req.errInfo)
		showDialog(u, u.hwnd, msg, []string{sfxruntime.Text(u.lang, "ui.close")}, 0, false)
		req.reply <- uiReply{}
	}
}

func (u *win32UI) showChoose(req *sfxruntime.TargetRequest) {
	if req == nil {
		return
	}
	setText(u.infoHwnd, formatInfo(u.lang, req.Info))
	setText(u.editHwnd, req.DefaultDir)
	setText(u.statusHwnd, sfxruntime.Text(u.lang, "phase.target"))
	enableWindowW.Call(uintptr(u.editHwnd), 1)
	enableWindowW.Call(uintptr(u.browseHwnd), 1)
	enableWindowW.Call(uintptr(u.extractHwnd), 1)
	showWindowW.Call(uintptr(u.hwnd), swShow)
	updateWindowW.Call(uintptr(u.hwnd))
	setForegroundWindowW.Call(uintptr(u.hwnd))
	setFocusW.Call(uintptr(u.extractHwnd))
}

func (u *win32UI) applyProgress(p sfxruntime.ProgressInfo) {
	msg := p.Message
	if msg == "" {
		msg = sfxruntime.Text(u.lang, "phase."+p.Phase)
	}
	if p.Path != "" {
		msg += "  " + p.Path
	}
	setText(u.statusHwnd, msg)
	if p.Total > 0 {
		sendMessageW.Call(uintptr(u.progressHwnd), pbmSetRange32, 0, 1000)
		pos := int64(0)
		if p.Done > 0 {
			pos = p.Done * 1000 / p.Total
			if pos > 1000 {
				pos = 1000
			}
		}
		sendMessageW.Call(uintptr(u.progressHwnd), pbmSetPos, uintptr(pos), 0)
	}
}

// --- UI interface ---

func (u *win32UI) Language() string { return u.lang }

func (u *win32UI) SetCancel(cancel context.CancelFunc) {
	u.mu.Lock()
	u.cancel = cancel
	u.mu.Unlock()
}

func (u *win32UI) post(kind uint32, req *uiRequest) bool {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return false
	}
	id := u.nextID
	u.nextID++
	u.pending[id] = req
	u.mu.Unlock()
	r, _, _ := postMessageW.Call(uintptr(u.hwnd), uintptr(kind), id, 0)
	if r == 0 {
		u.mu.Lock()
		delete(u.pending, id)
		u.mu.Unlock()
		return false
	}
	return true
}

func (u *win32UI) ChooseTarget(ctx context.Context, req sfxruntime.TargetRequest) (string, error) {
	reqCopy := req
	r := &uiRequest{choose: &reqCopy, reply: make(chan uiReply, 1)}
	if !u.post(wmAppChoose, r) {
		return "", errors.New("the SFX window is closed")
	}
	select {
	case rep := <-r.reply:
		if rep.err != nil {
			return "", rep.err
		}
		return rep.target, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (u *win32UI) Password(ctx context.Context, prompt sfxruntime.PasswordPrompt) (sfxruntime.Secret, error) {
	p := prompt
	r := &uiRequest{password: &p, reply: make(chan uiReply, 1)}
	if !u.post(wmAppPassword, r) {
		return sfxruntime.Secret{}, errors.New("the SFX window is closed")
	}
	select {
	case rep := <-r.reply:
		if rep.dialog.err != nil {
			return sfxruntime.Secret{}, rep.dialog.err
		}
		if rep.dialog.index != 0 {
			return sfxruntime.Secret{}, sfxruntime.ErrCancelled
		}
		return rep.dialog.secret, nil
	case <-ctx.Done():
		u.closeDialog()
		return sfxruntime.Secret{}, ctx.Err()
	}
}

func (u *win32UI) AskConflict(ctx context.Context, info sfxruntime.ConflictInfo) (sfxruntime.ConflictChoice, error) {
	ci := info
	r := &uiRequest{conflict: &ci, reply: make(chan uiReply, 1)}
	if !u.post(wmAppConflict, r) {
		return sfxruntime.ConflictCancel, errors.New("the SFX window is closed")
	}
	select {
	case rep := <-r.reply:
		if rep.dialog.err != nil {
			return sfxruntime.ConflictCancel, nil
		}
		switch rep.dialog.index {
		case 0:
			return sfxruntime.ConflictChooseAnotherFolder, nil
		case 1:
			return sfxruntime.ConflictReplace, nil
		default:
			return sfxruntime.ConflictCancel, nil
		}
	case <-ctx.Done():
		u.closeDialog()
		return sfxruntime.ConflictCancel, nil
	}
}

func (u *win32UI) Progress(p sfxruntime.ProgressInfo) {
	pc := p
	r := &uiRequest{progress: &pc}
	if !u.post(wmAppProgress, r) {
		// The window is gone; progress is advisory.
		return
	}
}

func (u *win32UI) ShowResult(ctx context.Context, info sfxruntime.ResultInfo) {
	ri := info
	r := &uiRequest{result: &ri, reply: make(chan uiReply, 1)}
	if !u.post(wmAppResult, r) {
		return
	}
	<-r.reply
}

func (u *win32UI) ShowError(ctx context.Context, info sfxruntime.ErrorInfo) {
	ei := info
	r := &uiRequest{errInfo: &ei, reply: make(chan uiReply, 1)}
	if !u.post(wmAppError, r) {
		return
	}
	<-r.reply
}

func (u *win32UI) closeDialog() {
	u.mu.Lock()
	h := u.dialogHwnd
	u.mu.Unlock()
	if h != 0 {
		postMessageW.Call(uintptr(h), wmClose, 0, 0)
	}
}

func (u *win32UI) Quit() {
	if u == nil || u.hwnd == 0 {
		return
	}
	postMessageW.Call(uintptr(u.hwnd), wmAppQuit, 0, 0)
}

func (u *win32UI) MessageLoop() {
	var m msgW
	for {
		r, _, _ := getMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		translateMessageW.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (u *win32UI) Close() {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	if u.hwnd != 0 {
		r, _, _ := isWindowW.Call(uintptr(u.hwnd))
		if r != 0 {
			destroyWindowW.Call(uintptr(u.hwnd))
		}
	}
	if currentUI == u {
		currentUI = nil
	}
	if u.coInit {
		coUninitialize.Call()
	}
}

// --- Win32 helpers ---

func utf16Ptr(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

func setText(h windows.Handle, s string) {
	p := utf16Ptr(s)
	if p == nil {
		return
	}
	setWindowTextW.Call(uintptr(h), uintptr(unsafe.Pointer(p)))
}

func getText(h windows.Handle) string {
	n, _, _ := getWindowTextLengthW.Call(uintptr(h))
	if n == 0 {
		return ""
	}
	buf := make([]uint16, int(n)+2)
	getWindowTextW.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

func zeroUTF16(b []uint16) {
	for i := range b {
		b[i] = 0
	}
}

func clearByteSlice(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// utf16ToUTF8Bytes converts NUL-terminated UTF-16 to UTF-8 bytes without an
// intermediate immutable Go string, so the caller can clear both buffers.
func utf16ToUTF8Bytes(u []uint16) []byte {
	var out []byte
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c == 0 {
			break
		}
		var r rune
		switch {
		case c >= 0xD800 && c <= 0xDBFF && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] <= 0xDFFF:
			r = rune(0x10000 + (uint32(c-0xD800) << 10) + uint32(u[i+1]-0xDC00))
			i++
		case c >= 0xD800 && c <= 0xDFFF:
			r = 0xFFFD
		default:
			r = rune(c)
		}
		out = utf8.AppendRune(out, r)
	}
	return out
}

func registerClass(name string, proc uintptr, hInst windows.Handle) error {
	cls := utf16Ptr(name)
	if cls == nil {
		return errors.New("bad class name")
	}
	cursor, _, _ := loadCursorW.Call(0, 32512)
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		style:         0x0003,
		lpfnWndProc:   proc,
		hInstance:     hInst,
		hCursor:       windows.Handle(cursor),
		hbrBackground: windows.Handle(6),
		lpszClassName: cls,
	}
	atom, _, err := registerClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		return fmt.Errorf("RegisterClassExW(%s): %v", name, err)
	}
	return nil
}

func createWindow(exStyle uint32, class, title *uint16, style uint32, x, y, w, h int32, parent, menu, inst windows.Handle, param uintptr) windows.Handle {
	res, _, _ := createWindowExW.Call(
		uintptr(exStyle),
		uintptr(unsafe.Pointer(class)),
		uintptr(unsafe.Pointer(title)),
		uintptr(style),
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		uintptr(parent), uintptr(menu), uintptr(inst), param)
	return windows.Handle(res)
}

func setFont(h windows.Handle, font windows.Handle) {
	sendMessageW.Call(uintptr(h), wmSetFont, uintptr(font), 1)
}

func browseFolder(owner windows.Handle, title string) string {
	disp := make([]uint16, 260)
	bi := browseInfoW{
		hwndOwner:      owner,
		pszDisplayName: &disp[0],
		lpszTitle:      utf16Ptr(title),
		ulFlags:        bifReturnOnly | bifNewDialog,
	}
	pidl, _, _ := shBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return ""
	}
	defer coTaskMemFree.Call(pidl)
	buf := make([]uint16, 260)
	ok, _, _ := shGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
	if ok == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

// showDialog creates a modal dialog on the UI thread and runs a nested message
// loop until the user chooses a button. It returns the chosen button index.
func showDialog(u *win32UI, parent windows.Handle, message string, buttons []string, defaultIndex int, password bool) dialogResult {
	d := &modalDialog{ui: u, parent: parent, message: message, buttons: buttons, defaultIndex: defaultIndex, password: password}
	currentDialog = d
	h := int32(470)
	if len(buttons) > 0 {
		h = 190
	}
	if password {
		h = 200
	}
	w, _, _ := getSystemMetrics.Call(0)
	ht, _, _ := getSystemMetrics.Call(1)
	x := (int32(w) - 500) / 2
	y := (int32(ht) - h) / 2
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	title := utf16Ptr(sfxruntime.Text(u.lang, "ui.title"))
	d.hwnd = createWindow(wsExDlgModal, utf16Ptr("MyGoZipSfxDialog"), title, wsPopup|wsCaption|wsSysMenu|wsVisible, x, y, 500, h, parent, 0, u.hInst, 0)
	if d.hwnd == 0 {
		currentDialog = nil
		return dialogResult{index: len(buttons) - 1, err: errors.New("can't create a dialog window")}
	}
	if parent != 0 {
		enableWindowW.Call(uintptr(parent), 0)
	}
	label := createWindow(0, utf16Ptr("STATIC"), utf16Ptr(message), wsChild|wsVisible|ssLeft|ssNoPrefix, 16, 14, 460, 100, d.hwnd, 0, u.hInst, 0)
	setFont(label, u.font)
	if password {
		d.edit = createWindow(0, utf16Ptr("EDIT"), nil, wsChild|wsVisible|wsBorder|wsTabStop|esPassword|esAutoHScroll, 16, 96, 460, 24, d.hwnd, 0, u.hInst, 0)
		setFont(d.edit, u.font)
		setFocusW.Call(uintptr(d.edit))
	}
	btnW := int32(140)
	btnH := int32(28)
	gap := int32(10)
	totalW := int32(len(buttons))*btnW + int32(len(buttons)-1)*gap
	startX := (500 - totalW) / 2
	if startX < 8 {
		startX = 8
	}
	btnHandles := make([]windows.Handle, 0, len(buttons))
	for i, b := range buttons {
		style := uint32(wsChild | wsVisible | wsTabStop | bsPushButton)
		if i == defaultIndex {
			style = wsChild | wsVisible | wsTabStop | bsDefPush
		}
		bx := startX + int32(i)*(btnW+gap)
		bh := createWindow(0, utf16Ptr("BUTTON"), utf16Ptr(b), style, bx, 140, btnW, btnH, d.hwnd, windows.Handle(1000+i), u.hInst, 0)
		setFont(bh, u.font)
		btnHandles = append(btnHandles, bh)
	}
	if d.edit == 0 && defaultIndex >= 0 && defaultIndex < len(btnHandles) {
		// Focus the default button so Enter/Space work; Enter/Escape are also
		// intercepted in the nested loop below.
		setFocusW.Call(uintptr(btnHandles[defaultIndex]))
	}
	u.mu.Lock()
	u.dialogHwnd = d.hwnd
	u.mu.Unlock()
	showWindowW.Call(uintptr(d.hwnd), swShow)
	updateWindowW.Call(uintptr(d.hwnd))
	setForegroundWindowW.Call(uintptr(d.hwnd))

	var m msgW
	for !d.done {
		r, _, _ := getMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		if m.Message == 0x0100 { // WM_KEYDOWN
			if m.WParam == vkReturn {
				d.finish(d.defaultIndex)
				continue
			}
			if m.WParam == vkEscape {
				d.finish(len(d.buttons) - 1)
				continue
			}
		}
		translateMessageW.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	if parent != 0 {
		enableWindowW.Call(uintptr(parent), 1)
		setForegroundWindowW.Call(uintptr(parent))
	}
	u.mu.Lock()
	if u.dialogHwnd == d.hwnd {
		u.dialogHwnd = 0
	}
	u.mu.Unlock()
	currentDialog = nil
	return d.result
}

func newWin32UI() (*win32UI, error) {
	u := &win32UI{lang: detectLanguage(), pending: make(map[uintptr]*uiRequest), nextID: 1}
	inst, _, _ := getModuleHandleW.Call(0)
	u.hInst = windows.Handle(inst)
	if hr, _, _ := coInitializeEx.Call(0, coInitApt); int32(hr) == 0 || int32(hr) == 1 {
		u.coInit = true
	}
	icc := initCommonControlsEx{dwSize: uint32(unsafe.Sizeof(initCommonControlsEx{})), dwICC: iccProgress}
	initCommonControlsExProc.Call(uintptr(unsafe.Pointer(&icc)))
	if err := registerClass("MyGoZipSfxMain", mainProcCallback, u.hInst); err != nil {
		return nil, err
	}
	if err := registerClass("MyGoZipSfxDialog", dialogProcCallback, u.hInst); err != nil {
		return nil, err
	}
	font, _, _ := getStockObject.Call(defaultGuiFont)
	u.font = windows.Handle(font)
	title := utf16Ptr(sfxruntime.Text(u.lang, "ui.title"))
	u.hwnd = createWindow(0, utf16Ptr("MyGoZipSfxMain"), title, wsOverlapped|wsCaption|wsSysMenu|wsMinimizeBox, cwUseDefault, cwUseDefault, 640, 440, 0, 0, u.hInst, 0)
	if u.hwnd == 0 {
		return nil, errors.New("can't create the main window")
	}
	u.infoHwnd = createWindow(0, utf16Ptr("STATIC"), nil, wsChild|wsVisible|ssLeft|ssNoPrefix, 20, 16, 590, 100, u.hwnd, 0, u.hInst, 0)
	setFont(u.infoHwnd, u.font)
	label := createWindow(0, utf16Ptr("STATIC"), utf16Ptr(sfxruntime.Text(u.lang, "ui.target")), wsChild|wsVisible|ssLeft, 20, 128, 100, 20, u.hwnd, 0, u.hInst, 0)
	setFont(label, u.font)
	u.editHwnd = createWindow(0, utf16Ptr("EDIT"), nil, wsChild|wsVisible|wsBorder|wsTabStop|esAutoHScroll, 120, 124, 380, 24, u.hwnd, windows.Handle(idTargetEdit), u.hInst, 0)
	setFont(u.editHwnd, u.font)
	u.browseHwnd = createWindow(0, utf16Ptr("BUTTON"), utf16Ptr(sfxruntime.Text(u.lang, "ui.browse")), wsChild|wsVisible|wsTabStop|bsPushButton, 510, 123, 100, 26, u.hwnd, windows.Handle(idBrowse), u.hInst, 0)
	setFont(u.browseHwnd, u.font)
	licensesBtn := createWindow(0, utf16Ptr("BUTTON"), utf16Ptr(sfxruntime.Text(u.lang, "ui.licenses")), wsChild|wsVisible|wsTabStop|bsPushButton, 20, 170, 120, 28, u.hwnd, windows.Handle(idLicenses), u.hInst, 0)
	setFont(licensesBtn, u.font)
	u.extractHwnd = createWindow(0, utf16Ptr("BUTTON"), utf16Ptr(sfxruntime.Text(u.lang, "ui.extract")), wsChild|wsVisible|wsTabStop|bsDefPush, 410, 170, 100, 28, u.hwnd, windows.Handle(idExtract), u.hInst, 0)
	setFont(u.extractHwnd, u.font)
	u.cancelHwnd = createWindow(0, utf16Ptr("BUTTON"), utf16Ptr(sfxruntime.Text(u.lang, "ui.cancel")), wsChild|wsVisible|wsTabStop|bsPushButton, 520, 170, 90, 28, u.hwnd, windows.Handle(idCancel), u.hInst, 0)
	setFont(u.cancelHwnd, u.font)
	u.statusHwnd = createWindow(0, utf16Ptr("STATIC"), nil, wsChild|wsVisible|ssLeft|ssNoPrefix, 20, 220, 590, 22, u.hwnd, 0, u.hInst, 0)
	setFont(u.statusHwnd, u.font)
	u.progressHwnd = createWindow(0, utf16Ptr("msctls_progress32"), nil, wsChild|wsVisible, 20, 252, 590, 20, u.hwnd, windows.Handle(idProgress), u.hInst, 0)
	sendMessageW.Call(uintptr(u.progressHwnd), pbmSetRange32, 0, 1000)
	currentUI = u
	return u, nil
}

var getSystemMetrics = user32.NewProc("GetSystemMetrics")

func detectLanguage() string {
	lang, _, _ := getUserDefaultUILang.Call()
	if uint16(lang)&0x3ff == 0x04 {
		return "zh"
	}
	return "en"
}

func showFatalMessage(bodyText string) {
	lang := detectLanguage()
	title := utf16Ptr(sfxruntime.Text(lang, "ui.errorTitle"))
	body := utf16Ptr(bodyText)
	messageBoxW.Call(0, uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(title)), mbOK|mbIconError|mbTopmost)
}

func formatInfo(lang string, info sfxruntime.ArchiveInfo) string {
	entries := sfxruntime.Text(lang, "ui.entryUnknown")
	if info.EntryCount >= 0 {
		entries = fmt.Sprintf("%d", info.EntryCount)
	}
	s := sfxruntime.Text(lang, "ui.info", info.Name, info.Format, info.TargetArch, info.PayloadSize, entries)
	if info.Encrypted {
		s += "\n" + sfxruntime.Text(lang, "ui.encrypted")
	}
	if info.EmbeddedCertificate {
		s += "\n" + sfxruntime.Text(lang, "ui.certPresent")
	} else {
		s += "\n" + sfxruntime.Text(lang, "ui.certAbsent")
	}
	return s
}

func formatResult(lang string, info *sfxruntime.ResultInfo) string {
	if info == nil {
		return ""
	}
	var b strings.Builder
	switch info.Status {
	case sfxruntime.StatusCompleted:
		b.WriteString(sfxruntime.Text(lang, "ui.resultCompleted", info.Files, info.Directories, info.Bytes, info.TargetDir))
	case sfxruntime.StatusCompletedWithFailures:
		b.WriteString(sfxruntime.Text(lang, "ui.resultPartial", info.Files, info.Directories, info.Bytes, info.TargetDir))
	case sfxruntime.StatusCancelled:
		b.WriteString(sfxruntime.Text(lang, "ui.resultCancelled"))
	default:
		b.WriteString(info.Status)
	}
	if len(info.Artifacts) > 0 {
		b.WriteString("\n\n" + sfxruntime.Text(lang, "ui.partialArtifacts") + "\n" + strings.Join(info.Artifacts, "\n"))
	}
	if len(info.Failures) > 0 {
		b.WriteString("\n\n" + sfxruntime.Text(lang, "ui.failures"))
		for _, f := range info.Failures {
			b.WriteString("\n" + f.Path + ": " + f.Code + " " + f.Message)
		}
	}
	if len(info.Warnings) > 0 {
		b.WriteString("\n\n" + sfxruntime.Text(lang, "ui.warnings") + "\n" + strings.Join(info.Warnings, "\n"))
	}
	if len(info.CleanupWarnings) > 0 {
		b.WriteString("\n\n" + sfxruntime.Text(lang, "ui.cleanupWarn") + "\n" + strings.Join(info.CleanupWarnings, "\n"))
	}
	if len(info.Notes) > 0 {
		b.WriteString("\n\n" + sfxruntime.Text(lang, "ui.notes") + "\n" + strings.Join(info.Notes, "\n"))
	}
	s := b.String()
	if len(s) > 4000 {
		s = s[:4000] + "…"
	}
	return s
}

func formatError(lang string, info *sfxruntime.ErrorInfo) string {
	if info == nil {
		return ""
	}
	s := info.Message
	if info.Code != "" {
		s += "\n\n[" + info.Code + "]"
	}
	if len(info.Details) > 0 {
		s += "\n" + strings.Join(info.Details, "\n")
	}
	if len(s) > 2000 {
		s = s[:2000] + "…"
	}
	return s
}
