//go:build windows

package integrationwin

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const maxRegistryReadBytes = maxRegValueBytes

var procRegSetValueExW = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegSetValueExW")

// windowsRegistry is the production HKCU-only registry implementation. It
// opens only paths supplied by the adapter's fixed self-path constructors and
// never enumerates keys or values of foreign paths.
type windowsRegistry struct{}

func newWindowsRegistry() Registry { return windowsRegistry{} }

func (windowsRegistry) Get(ctx context.Context, keyPath, valueName string) (RegistryValue, bool, error) {
	if err := ctx.Err(); err != nil {
		return RegistryValue{}, false, err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return RegistryValue{}, false, nil
		}
		return RegistryValue{}, false, fmt.Errorf("open own registry key: %w", err)
	}
	defer k.Close()
	buf := make([]byte, 256)
	for {
		n, typ, qerr := k.GetValue(valueName, buf)
		switch {
		case qerr == nil:
			if n < 0 || n > len(buf) {
				return RegistryValue{}, false, fmt.Errorf("registry value size is invalid")
			}
			return RegistryValue{Type: typ, Data: append([]byte(nil), buf[:n]...)}, true, nil
		case errors.Is(qerr, registry.ErrNotExist):
			return RegistryValue{}, false, nil
		case errors.Is(qerr, syscall.ERROR_MORE_DATA):
			if n <= len(buf) {
				return RegistryValue{}, false, fmt.Errorf("registry value size did not grow")
			}
			if n > maxRegistryReadBytes {
				return RegistryValue{}, false, fmt.Errorf("registry value exceeds the self-path bound")
			}
			buf = make([]byte, n)
		default:
			return RegistryValue{}, false, fmt.Errorf("query own registry value: %w", qerr)
		}
	}
}

func (windowsRegistry) Set(ctx context.Context, keyPath, valueName string, value RegistryValue) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(value.Data) > maxRegValueBytes {
		return fmt.Errorf("registry value exceeds the self-path bound")
	}
	if err := procRegSetValueExW.Find(); err != nil {
		return fmt.Errorf("advapi32 RegSetValueExW unavailable: %w", err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("create own registry key: %w", err)
	}
	defer k.Close()
	name, err := windows.UTF16PtrFromString(valueName)
	if err != nil {
		return fmt.Errorf("registry value name: %w", err)
	}
	var dataPtr *byte
	if len(value.Data) > 0 {
		dataPtr = &value.Data[0]
	}
	r1, _, _ := procRegSetValueExW.Call(
		uintptr(k),
		uintptr(unsafe.Pointer(name)),
		0,
		uintptr(value.Type),
		uintptr(unsafe.Pointer(dataPtr)),
		uintptr(len(value.Data)),
	)
	if r1 != 0 {
		return fmt.Errorf("set own registry value: %w", syscall.Errno(r1))
	}
	return nil
}

func (windowsRegistry) Delete(ctx context.Context, keyPath, valueName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open own registry key for delete: %w", err)
	}
	defer k.Close()
	if err := k.DeleteValue(valueName); err != nil {
		return fmt.Errorf("delete own registry value: %w", err)
	}
	return nil
}

// DeleteKeyIfEmpty removes an own key only when the observed key has no values
// and no subkeys. Like every registry read-then-write this is not an atomic
// predicate: a value added between Stat and DeleteKey could be removed with the
// key. That narrow race is inherent to the Windows registry API, is bounded to
// the adapter's own key paths, and is not covered by any OS transaction.
func (windowsRegistry) DeleteKeyIfEmpty(ctx context.Context, keyPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open own registry key for prune: %w", err)
	}
	info, statErr := k.Stat()
	closeErr := k.Close()
	if statErr != nil {
		return fmt.Errorf("inspect own registry key for prune: %w", statErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close own registry key after prune check: %w", closeErr)
	}
	if info.ValueCount != 0 || info.SubKeyCount != 0 {
		return nil
	}
	if err := registry.DeleteKey(registry.CURRENT_USER, keyPath); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("prune own empty registry key: %w", err)
	}
	return nil
}

// ListValues enumerates value names of the single fixed own discovery marker
// key. Any other key path is rejected at runtime so this method can never be
// used to enumerate Software\Classes, an extension key, or any other shared
// or foreign key; the Windows API used here never enumerates subkeys.
func (windowsRegistry) ListValues(ctx context.Context, keyPath string) ([]string, error) {
	if keyPath != markerValuesKey {
		return nil, fmt.Errorf("refusing to enumerate values of non-discovery key")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("open own discovery marker key: %w", err)
	}
	defer k.Close()
	names, err := k.ReadValueNames(-1)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("list own discovery marker values: %w", err)
	}
	if len(names) > maxDiscoveryMarkers+1 {
		return nil, fmt.Errorf("own discovery marker key holds too many values")
	}
	for _, name := range names {
		if len(name) > 64 {
			return nil, fmt.Errorf("own discovery marker name exceeds the bound")
		}
	}
	return names, nil
}
