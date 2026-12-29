//go:build windows

package sfxruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// installTestPrivateSecurity replaces the production DACL gate with a
// no-op for the duration of one test so flow tests can exercise the rest of
// the state machine on platforms that cannot persist SE_DACL_PROTECTED
// (Wine). The production default (winVerifyPrivateSecurity) stays strict and
// fails closed; the gate itself is covered by TestWindowsPrivateDACLVerifier
// and TestWindowsPrivateDirStrictGate.
func installTestPrivateSecurity(t *testing.T) {
	t.Helper()
	old := winVerifyPrivateSecurity
	winVerifyPrivateSecurity = func(windows.Handle, bool) error { return nil }
	t.Cleanup(func() { winVerifyPrivateSecurity = old })
}

func testUserSID(t *testing.T) *windows.SID {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || u.User.Sid == nil {
		t.Fatalf("token user: %v", err)
	}
	return u.User.Sid
}

func testSD(t *testing.T, sddl string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatalf("parse SDDL %q: %v", sddl, err)
	}
	return sd
}

// TestWindowsPrivateDACLVerifier checks every branch of the exact private
// DACL policy with synthetic security descriptors (no real Windows needed).
func TestWindowsPrivateDACLVerifier(t *testing.T) {
	user := testUserSID(t)
	sid := user.String()
	goodDir := "O:" + sid + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")"
	goodFile := "O:" + sid + "D:P(A;;FA;;;SY)(A;;FA;;;" + sid + ")"
	if err := checkPrivateSecurityDescriptor(testSD(t, goodDir), user, true); err != nil {
		t.Fatalf("valid directory SD rejected: %v", err)
	}
	if err := checkPrivateSecurityDescriptor(testSD(t, goodFile), user, false); err != nil {
		t.Fatalf("valid file SD rejected: %v", err)
	}
	cases := []struct {
		name    string
		sddl    string
		inherit bool
		wantErr bool
	}{
		{"dir form on file", goodDir, false, true},
		{"file form on dir", goodFile, true, true},
		{"unprotected dir", "O:" + sid + "D:(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")", true, true},
		{"foreign SID", "O:" + sid + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;S-1-1-0)", true, true},
		{"third ACE", "O:" + sid + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")(A;OICI;FA;;;BA)", true, true},
		{"missing user ACE", "O:" + sid + "D:P(A;OICI;FA;;;SY)", true, true},
		{"missing SYSTEM ACE", "O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")", true, true},
		{"wrong mask", "O:" + sid + "D:P(A;OICI;0x1200a9;;;SY)(A;OICI;FA;;;" + sid + ")", true, true},
		{"deny ACE", "O:" + sid + "D:P(D;;FA;;;SY)(A;OICI;FA;;;" + sid + ")", true, true},
		{"wrong owner", "O:S-1-1-0D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")", true, true},
		{"inherited ACE", "O:" + sid + "D:P(A;OICIID;FA;;;SY)(A;OICI;FA;;;" + sid + ")", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkPrivateSecurityDescriptor(testSD(t, tc.sddl), user, tc.inherit)
			if tc.wantErr && err == nil {
				t.Fatalf("SD accepted, want rejection: %s", tc.sddl)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("SD rejected: %v", err)
			}
		})
	}
	if err := checkPrivateSecurityDescriptor(nil, user, true); err == nil {
		t.Fatal("nil SD accepted")
	}
	if err := checkPrivateSecurityDescriptor(testSD(t, goodDir), nil, true); err == nil {
		t.Fatal("nil user accepted")
	}
}

// TestWindowsPrivateDirStrictGate exercises the production gate on a real
// object. On a platform that cannot persist SE_DACL_PROTECTED (Wine) the
// creation must fail closed; that outcome is recorded as INCONCLUSIVE for
// the protected-DACL gate, never as a pass.
func TestWindowsPrivateDirStrictGate(t *testing.T) {
	root := t.TempDir()
	name := TempPrefix + "dddddddddddddddddddddddddddddddd"
	id, err := platformCreatePrivateDir(root, name)
	if err != nil {
		if errors.Is(err, errPrivateDACL) {
			t.Logf("INCONCLUSIVE: this platform does not persist SE_DACL_PROTECTED; production failed closed: %v", err)
			if _, statErr := os.Stat(filepath.Join(root, name)); statErr == nil {
				t.Fatal("failed creation left the directory behind")
			}
			return
		}
		t.Fatalf("create private dir: %v", err)
	}
	path := filepath.Join(root, name)
	h, herr := openDirByPath(path, winDirAccess|windows.READ_CONTROL)
	if herr != nil {
		t.Fatalf("open created dir: %v", herr)
	}
	verr := verifyPrivateSecurityHandle(h, true)
	_ = windows.CloseHandle(h)
	if verr != nil {
		t.Fatalf("created private dir failed strict verification: %v", verr)
	}
	if _, werr := platformWriteFile(path, "f.txt", strings.NewReader("x"), 1, testHash([]byte("x"))); werr != nil {
		t.Fatalf("write private file: %v", werr)
	}
	if got, gerr := platformIdentityOfDir(path); gerr != nil || got != id {
		t.Fatalf("identity = %v, %v; want %v", got, gerr, id)
	}
}

func TestWindowsProcessAlive(t *testing.T) {
	pid := os.Getpid()
	start, err := platformProcessStart(pid)
	if err != nil {
		t.Fatalf("process start: %v", err)
	}
	alive, err := platformProcessAlive(pid, start)
	if err != nil || !alive {
		t.Fatalf("own process alive = %v, %v", alive, err)
	}
	alive, err = platformProcessAlive(pid, "0")
	if err != nil || alive {
		t.Fatalf("different start token alive = %v, %v; want false", alive, err)
	}
	alive, err = platformProcessAlive(0x7FFFFFFF, "x")
	if err != nil || alive {
		t.Fatalf("nonexistent pid alive = %v, %v; want false", alive, err)
	}
}

func TestWindowsSingleton(t *testing.T) {
	key := strings.Repeat("a", 40)
	release, err := platformAcquireSingleton(key)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if release2, err := platformAcquireSingleton(key); err == nil {
		release2()
		release()
		t.Fatal("second instance was allowed")
	}
	release()
	release3, err := platformAcquireSingleton(key)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	release3()
}

func TestWindowsWriteFileRejectsReparseParent(t *testing.T) {
	installTestPrivateSecurity(t)
	root := t.TempDir()
	name := TempPrefix + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := platformCreatePrivateDir(root, name); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, name)
	outside := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("creating a symlink requires privileges: %v", err)
	}
	if _, err := platformWriteFile(dir, "link/escape.txt", strings.NewReader("x"), 1, testHash([]byte("x"))); err == nil {
		t.Fatal("write through a reparse parent succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "escape.txt")); err == nil {
		t.Fatal("write escaped through the reparse parent")
	}
}

var _ = fmt.Sprintf
