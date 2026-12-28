package archive

import "testing"

// The single-stream shape is an explicit per-format source fact. It must never
// be inferred from a format's method count or GUI group: WIM is a container
// with no selectable method and 7z/ZIP are containers with many methods.
func TestCatalogSingleStreamShapeTruth(t *testing.T) {
	cat := DefaultCatalog()
	raw := []Format{
		FormatGZip, FormatBZip2, FormatXZ, FormatZstd,
		FormatBrotli, FormatLZ4, FormatLZ5, FormatLizard,
	}
	rawSet := make(map[Format]bool, len(raw))
	for _, f := range raw {
		rawSet[f] = true
	}
	seenRaw, seenStored := 0, 0
	for _, truth := range cat.FormatSourceTruths() {
		wantRaw := rawSet[truth.Format]
		if truth.SingleStream != wantRaw {
			t.Errorf("%s SingleStream = %v, want %v", truth.Format, truth.SingleStream, wantRaw)
		}
		wantStored := truth.Format == FormatGZip
		if truth.SingleStreamStoresName != wantStored {
			t.Errorf("%s SingleStreamStoresName = %v, want %v", truth.Format, truth.SingleStreamStoresName, wantStored)
		}
		if cat.SingleStream(truth.Format) != truth.SingleStream {
			t.Errorf("Catalog.SingleStream(%s) does not match the source truth", truth.Format)
		}
		if cat.SingleStreamStoresName(truth.Format) != truth.SingleStreamStoresName {
			t.Errorf("Catalog.SingleStreamStoresName(%s) does not match the source truth", truth.Format)
		}
		if truth.SingleStream {
			seenRaw++
			if truth.SingleStreamStoresName {
				seenStored++
			}
		}
	}
	if seenRaw != len(raw) {
		t.Fatalf("raw single-stream formats = %d, want %d", seenRaw, len(raw))
	}
	if seenStored != 1 {
		t.Fatalf("raw formats storing the input name = %d, want 1 (gzip)", seenStored)
	}
	// Containers and read-only handlers are never single-stream, whatever
	// their method count or GUI grouping looks like.
	for _, f := range []Format{Format7z, FormatZip, FormatTar, FormatWim, FormatRar, FormatRar5} {
		if cat.SingleStream(f) {
			t.Errorf("container/read-only format %s must not be single-stream", f)
		}
		if cat.SingleStreamStoresName(f) {
			t.Errorf("container/read-only format %s must not store an input name", f)
		}
	}
	if cat.SingleStream(Format("unknown")) || cat.SingleStreamStoresName(Format("unknown")) {
		t.Error("unknown format must not report single-stream shape")
	}
}
