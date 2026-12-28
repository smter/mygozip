package enginehost

import (
	"errors"

	"mygozip/internal/resourcebudget"
)

// inspectPagedFeature is advertised by a worker in its verified manifest
// protocolFeatures list. Old workers lack it and keep receiving the legacy
// single-frame inspect request; the host never sends an inspect message an old
// worker cannot decode.
const inspectPagedFeature = "inspectPaged"

// errInspectListingQuota is the resident-reader sentinel for an incremental
// listing meter refusal. It is not a protocol violation: route records the
// structured quota error and roundTrip cancels cooperatively.
var errInspectListingQuota = errors.New("inspect listing exceeds the resource budget")

// inspectPageWire is one page of an inspectPaged response. Pointer fields make
// required protocol fields distinguishable from their zero values.
type inspectPageWire struct {
	Type     string            `json:"type"`
	ID       *uint64           `json:"id"`
	Seq      *uint64           `json:"seq"`
	Count    *int              `json:"count"`
	Terminal *bool             `json:"terminal"`
	Items    []archiveItemWire `json:"items"`
}

type inspectPagedRequest struct {
	Type string `json:"type"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

// inspectPages is the per-request accumulator for paged inspection. The
// resident reader validates and appends each page; it never calls a consumer.
// The host still assembles the complete listing because IndexedListing carries
// every item; only the frame and worker-side memory are bounded per page.
type inspectPages struct {
	nextSeq  uint64
	terminal bool
	items    []archiveItemWire
	meter    *resourcebudget.ListingMeter
	// quota is the raw resourcebudget refusal for this listing, if any.
	quota error
}

func newInspectPages(limits *resourcebudget.ListingLimits) *inspectPages {
	p := &inspectPages{}
	if limits == nil {
		return p
	}
	meter, err := resourcebudget.NewListingMeter(*limits)
	if err != nil {
		// Invalid limits cannot happen for a validated policy; fail the
		// listing rather than silently dropping enforcement.
		p.quota = err
		return p
	}
	p.meter = meter
	return p
}

// add validates ordering and count fields and appends one page. Errors are
// fixed protocol messages and never echo frame values.
func (p *inspectPages) add(page *inspectPageWire) error {
	if p.quota != nil {
		return errInspectListingQuota
	}
	if p.terminal {
		return errors.New("worker sent an inspect page after the terminal page")
	}
	if *page.Seq != p.nextSeq {
		return errors.New("worker sent an inspect page with an unexpected sequence number")
	}
	if *page.Count != len(page.Items) {
		return errors.New("worker sent an inspect page whose count does not match its entries")
	}
	base := len(p.items)
	for i, it := range page.Items {
		if it.Index != uint32(base+i) {
			return errors.New("worker sent an inspect page with a non-sequential archive index")
		}
		if it.Size > uint64(maxInt64) || it.PackedSize > uint64(maxInt64) {
			return errors.New("worker sent an inspect page with an out-of-range entry size")
		}
		if p.meter != nil {
			if err := p.meter.Add(it.Path, it.SymlinkTarget, it.Method); err != nil {
				p.quota = err
				return errInspectListingQuota
			}
		}
	}
	p.items = append(p.items, page.Items...)
	p.nextSeq++
	if *page.Terminal {
		p.terminal = true
	}
	return nil
}

type exchangeOption func(*exchange)

// pagedInspectMode enables strict page handling for one inspect exchange and
// attaches the listing meter limits when non-nil.
func pagedInspectMode(on bool, limits *resourcebudget.ListingLimits) exchangeOption {
	return func(e *exchange) {
		if on {
			e.pages = newInspectPages(limits)
		}
	}
}

func supportsInspectPaged(features []string) bool {
	for _, f := range features {
		if f == inspectPagedFeature {
			return true
		}
	}
	return false
}

// finishPagedInspect validates the terminal frames of a paged exchange. A
// non-ok status, missing terminal page, inline items or mismatched item count
// is an error: partial listings are never returned as success.
func (c *Client) finishPagedInspect(src FileSource, stage string, res *roundResult) (*archiveWire, []archiveItemWire, IndexedListing, *Error) {
	t := res.term
	if t.kind != termDone {
		if e := c.terminalError(t, stage, src.path, res.answered); e != nil {
			return nil, nil, IndexedListing{}, e
		}
		return nil, nil, IndexedListing{}, c.protocolFailure(stage, src.path, "unexpected inspect response")
	}
	if e := c.statusError(RawStatus(*t.done.Status), t.done.Message, stage, src.path, res.answered); e != nil {
		return nil, nil, IndexedListing{}, e
	}
	if t.done.Archive == nil {
		return nil, nil, IndexedListing{}, c.protocolFailure(stage, src.path, "inspect response is missing archive metadata")
	}
	if len(t.done.Archive.Items) != 0 {
		return nil, nil, IndexedListing{}, c.protocolFailure(stage, src.path, "paged inspect returned inline archive items")
	}
	if res.pages == nil || !res.pages.terminal {
		return nil, nil, IndexedListing{}, c.protocolFailure(stage, src.path, "paged inspect ended without a terminal page")
	}
	col := &v1Collector{}
	if err := col.addTerminalItems(res.pages.items); err != nil {
		return nil, nil, IndexedListing{}, c.protocolFailure(stage, src.path, "inspect archive metadata is invalid")
	}
	listing, err := col.finish(t.done.Archive)
	if err != nil {
		return nil, nil, IndexedListing{}, c.protocolFailure(stage, src.path, "inspect archive metadata is invalid")
	}
	return t.done.Archive, res.pages.items, listing, nil
}
