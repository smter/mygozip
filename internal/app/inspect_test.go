package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mygozip/internal/archive"
	"mygozip/internal/enginehost"
)

func realArchiveRef(t *testing.T, path string) archive.ArchiveRef {
	t.Helper()
	ref, err := archive.NewArchiveRef(path)
	if err != nil {
		t.Fatalf("NewArchiveRef: %v", err)
	}
	return ref
}

// TestServiceInspectRealPlainArchive reads a real ZIP through the live
// worker via the AppService wrapper and checks the entries match what the
// test wrote, without ever writing to the archive.
func TestServiceInspectRealPlainArchive(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "plain.zip")
	writeTestZip(t, archivePath, 3)
	before, err := os.Stat(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, nil)
	listing, err := svc.Inspect(context.Background(), realArchiveRef(t, archivePath), archive.InspectOptions{})
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if listing.Format != archive.FormatZip {
		t.Fatalf("format = %q, want zip", listing.Format)
	}
	if len(listing.Entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(listing.Entries), listing.Entries)
	}
	for i, entry := range listing.Entries {
		want := "dir" + zeroPad3(i%50) + "/file" + zeroPad5(i) + ".txt"
		if entry.Path != want || entry.Directory {
			t.Errorf("entry %d = %+v, want file %q", i, entry, want)
		}
	}
	after, err := os.Stat(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("Inspect changed the archive: before %d/%v after %d/%v", before.Size(), before.ModTime(), after.Size(), after.ModTime())
	}
	if share, reveal, trash, open := plat.counts(); share+reveal+trash+open != 0 {
		t.Fatalf("Inspect touched the platform adapter: share=%d reveal=%d trash=%d open=%d", share, reveal, trash, open)
	}
}

func zeroPad3(n int) string {
	s := "000" + itoa(n)
	return s[len(s)-3:]
}

func zeroPad5(n int) string {
	s := "00000" + itoa(n)
	return s[len(s)-5:]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// TestServiceInspectRealEncryptedHeader proves the explicit batch credential
// reaches the engine prompt path for a header-encrypted 7z, and that without
// it no listing is invented and the password is never echoed.
func TestServiceInspectRealEncryptedHeader(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	password := "inspect-header-secret-72"
	archivePath := writeEncrypted7z(t, dir, password)
	plat := &fakePlatform{}
	svc := newService(t, engine, plat, nil)
	ref := realArchiveRef(t, archivePath)

	// No credential: the wrapper surfaces the stable engine error and an empty
	// listing; it never guesses an empty password.
	listing, err := svc.Inspect(context.Background(), ref, archive.InspectOptions{})
	if err == nil {
		t.Fatalf("Inspect(encrypted header) succeeded without a credential: %+v", listing)
	}
	var ee *enginehost.Error
	if !errors.As(err, &ee) || ee.Code != enginehost.CodePasswordRequired {
		t.Fatalf("Inspect error = %v, want CodePasswordRequired", err)
	}
	if strings.Contains(err.Error(), password) {
		t.Fatalf("Inspect error leaked the password: %v", err)
	}
	if len(listing.Entries) != 0 {
		t.Fatalf("Inspect without credential returned entries: %+v", listing.Entries)
	}

	// One explicit in-memory credential answers the prompt; the listing is real.
	cred := NewBatchCredential([]byte(password))
	defer cred.Destroy()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	listing, err = svc.Inspect(ctx, ref, archive.InspectOptions{}, cred)
	if err != nil {
		t.Fatalf("Inspect with credential: %v", err)
	}
	if listing.Format != archive.Format7z {
		t.Fatalf("format = %q, want 7z", listing.Format)
	}
	found := false
	for _, entry := range listing.Entries {
		if entry.Path == "secret.txt" && !entry.Directory {
			found = true
		}
	}
	if !found {
		t.Fatalf("encrypted listing has no secret.txt: %+v", listing.Entries)
	}

	// A destroyed credential is refused before reaching the engine.
	cred.Destroy()
	if _, err := svc.Inspect(ctx, ref, archive.InspectOptions{}, cred); !errors.Is(err, ErrCredentialDestroyed) {
		t.Fatalf("Inspect with destroyed credential = %v, want ErrCredentialDestroyed", err)
	}
}

// TestServiceInspectClosedCanceledAndTwoCredentials covers the service
// contract around the read-only wrapper: closed service, cancelled context and
// more than one credential.
func TestServiceInspectClosedCanceledAndTwoCredentials(t *testing.T) {
	engine := openRealEngine(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "plain.zip")
	writeTestZip(t, archivePath, 1)
	ref := realArchiveRef(t, archivePath)

	plat := &fakePlatform{}
	svc := newService(t, engine, plat, nil)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Inspect(canceled, ref, archive.InspectOptions{}); err == nil {
		t.Fatal("Inspect with canceled context succeeded")
	} else {
		var ee *enginehost.Error
		if !errors.As(err, &ee) || ee.Code != enginehost.CodeCancelled {
			t.Fatalf("Inspect canceled error = %v, want CodeCancelled", err)
		}
	}

	credA := NewBatchCredential([]byte("a"))
	credB := NewBatchCredential([]byte("b"))
	defer credA.Destroy()
	defer credB.Destroy()
	if _, err := svc.Inspect(context.Background(), ref, archive.InspectOptions{}, credA, credB); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("Inspect with two credentials = %v, want ErrInvalidIntent", err)
	}

	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.Inspect(context.Background(), ref, archive.InspectOptions{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Inspect after Close = %v, want ErrClosed", err)
	}
	// Closing is safe to repeat and keeps reporting the same contract.
	if err := svc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
