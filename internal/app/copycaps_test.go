package app

import (
	"testing"

	"mygozip/internal/archive"
)

// The capability snapshot returned by the app service must own its Hashers
// slice; callers mutate their copy without changing the service cache.
func TestCapabilitiesHashersAreCopied(t *testing.T) {
	caps := readableZipCaps(t)
	caps.Hashers = []archive.RuntimeHasher{{Name: "SHA256", DigestSize: 32}, {Name: "CRC32", DigestSize: 4}}
	if err := caps.Validate(); err != nil {
		t.Fatalf("capabilities with hashers: %v", err)
	}
	svc := newService(t, &fakeEngine{caps: caps}, &fakePlatform{}, nil)
	got := svc.Capabilities()
	if len(got.Hashers) != 2 || got.Hashers[0].Name != "SHA256" {
		t.Fatalf("Capabilities().Hashers = %+v", got.Hashers)
	}
	got.Hashers[0].Name = "MUTATED-BY-CALLER"
	got.Hashers = append(got.Hashers[:1], archive.RuntimeHasher{Name: "FAKE", DigestSize: 1})
	again := svc.Capabilities()
	if len(again.Hashers) != 2 || again.Hashers[0].Name != "SHA256" || again.Hashers[1].Name != "CRC32" {
		t.Fatalf("service cache was mutated through returned Hashers: %+v", again.Hashers)
	}
}
