package appui

import "github.com/egoist/mygo/ui"

func svgIcon(shapes string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">` + shapes + `</svg>`))
}

// appIcons is the app's own small icon set, drawn in the text color by ui.Icon.
// None of these are NanaZip or Lobe assets.
var appIcons = struct {
	Folder    *ui.SVG
	File      *ui.SVG
	Archive   *ui.SVG
	Home      *ui.SVG
	Desktop   *ui.SVG
	Documents *ui.SVG
	Downloads *ui.SVG
	Disk      *ui.SVG
	Back      *ui.SVG
	Forward   *ui.SVG
	Up        *ui.SVG
	Refresh   *ui.SVG
	Open      *ui.SVG
	Add       *ui.SVG
	Extract   *ui.SVG
	Test      *ui.SVG
	Info      *ui.SVG
	Trash     *ui.SVG
	Share     *ui.SVG
	Settings  *ui.SVG
	Task      *ui.SVG
	More      *ui.SVG
	Close     *ui.SVG
	Check     *ui.SVG
	Warning   *ui.SVG
	Error     *ui.SVG
	Bookmark  *ui.SVG
	Chevron   *ui.SVG
	Copy      *ui.SVG
	Move      *ui.SVG
	Sidebar   *ui.SVG
	System    *ui.SVG
	Plus      *ui.SVG
}{
	Folder:    svgIcon(`<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`),
	File:      svgIcon(`<path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/>`),
	Archive:   svgIcon(`<rect x="3" y="4" width="18" height="5" rx="1"/><path d="M5 9v9a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V9"/><path d="M10 13h4"/>`),
	Home:      svgIcon(`<path d="M3 11.5 12 4l9 7.5"/><path d="M5 10v9a1 1 0 0 0 1 1h4v-6h4v6h4a1 1 0 0 0 1-1v-9"/>`),
	Desktop:   svgIcon(`<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>`),
	Documents: svgIcon(`<path d="M6 2h8l4 4v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2z"/><path d="M14 2v4h4M8 12h8M8 16h8M8 8h2"/>`),
	Downloads: svgIcon(`<path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M4 19h16"/>`),
	Disk:      svgIcon(`<rect x="3" y="5" width="18" height="14" rx="2"/><path d="M7 15h.01M11 15h.01M3 9h18"/>`),
	Back:      svgIcon(`<path d="m15 18-6-6 6-6"/>`),
	Forward:   svgIcon(`<path d="m9 18 6-6-6-6"/>`),
	Up:        svgIcon(`<path d="m18 15-6-6-6 6"/>`),
	Refresh:   svgIcon(`<path d="M20 11a8 8 0 0 0-14.5-4M4 5v4h4"/><path d="M4 13a8 8 0 0 0 14.5 4M20 19v-4h-4"/>`),
	Open:      svgIcon(`<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><path d="M12 10v6M9 13h6"/>`),
	Add:       svgIcon(`<path d="M12 5v14M5 12h14"/>`),
	Extract:   svgIcon(`<path d="M12 3v11"/><path d="m8 11 4 4 4-4"/><path d="M4 19h16"/>`),
	Test:      svgIcon(`<path d="m5 12 4 4L19 6"/>`),
	Info:      svgIcon(`<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/>`),
	Trash:     svgIcon(`<path d="M4 7h16M9 7V5a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12M10 11v6M14 11v6"/>`),
	Share:     svgIcon(`<circle cx="18" cy="5" r="2.5"/><circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="19" r="2.5"/><path d="m8.2 10.8 7.6-4.4M8.2 13.2l7.6 4.4"/>`),
	Settings:  svgIcon(`<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .34 1.87l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.7 1.7 0 0 0-1.87-.34 1.7 1.7 0 0 0-1 1.55V21a2 2 0 1 1-4 0v-.09a1.7 1.7 0 0 0-1.11-1.55 1.7 1.7 0 0 0-1.87.34l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06A1.7 1.7 0 0 0 4.6 15a1.7 1.7 0 0 0-1.55-1H3a2 2 0 1 1 0-4h.09A1.7 1.7 0 0 0 4.6 8.9a1.7 1.7 0 0 0-.34-1.87l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06A1.7 1.7 0 0 0 9 4.6a1.7 1.7 0 0 0 1-1.55V3a2 2 0 1 1 4 0v.09a1.7 1.7 0 0 0 1 1.55 1.7 1.7 0 0 0 1.87-.34l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06A1.7 1.7 0 0 0 19.4 9c.15.36.44.65.8.8H21a2 2 0 1 1 0 4h-.09a1.7 1.7 0 0 0-1.51 1.2z"/>`),
	Task:      svgIcon(`<path d="M4 6h16M4 12h16M4 18h10"/>`),
	More:      svgIcon(`<circle cx="5" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.4" fill="currentColor" stroke="none"/>`),
	Close:     svgIcon(`<path d="m6 6 12 12M18 6 6 18"/>`),
	Check:     svgIcon(`<path d="m5 12 4 4L19 6"/>`),
	Warning:   svgIcon(`<path d="M12 3 2.7 19a1 1 0 0 0 .87 1.5h16.86a1 1 0 0 0 .87-1.5z"/><path d="M12 9v4M12 16.5h.01"/>`),
	Error:     svgIcon(`<circle cx="12" cy="12" r="9"/><path d="m9 9 6 6M15 9l-6 6"/>`),
	Bookmark:  svgIcon(`<path d="M6 4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v18l-6-4-6 4z"/>`),
	Chevron:   svgIcon(`<path d="m9 6 6 6-6 6"/>`),
	Copy:      svgIcon(`<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>`),
	Move:      svgIcon(`<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><path d="M12 10v6m-3-3 3 3 3-3"/>`),
	Sidebar:   svgIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>`),
	System:    svgIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 9h18M8 9v11"/>`),
	Plus:      svgIcon(`<path d="M12 5v14M5 12h14"/>`),
}
