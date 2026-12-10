//go:build windows

package windows

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

type fakeStartupKey struct {
	value                            string
	kind                             uint32
	present                          bool
	approvalValue                    []byte
	approvalKind                     uint32
	approvalPresent                  bool
	readErr, writeErr, closeErr      error
	readbackErr                      error
	approvalReadErr                  error
	mutated, discardWrite            bool
	writes, deletes, opens, closures int
}

func (k *fakeStartupKey) GetStringValue(name string) (string, uint32, error) {
	if name != startupName {
		panic("unrelated startup value")
	}
	if k.mutated && k.readbackErr != nil {
		return "", 0, k.readbackErr
	}
	if k.readErr != nil {
		return "", 0, k.readErr
	}
	if !k.present {
		return "", 0, registry.ErrNotExist
	}
	return k.value, k.kind, nil
}

func (k *fakeStartupKey) GetBinaryValue(name string) ([]byte, uint32, error) {
	if name != startupName {
		panic("unrelated approval value")
	}
	if k.approvalReadErr != nil {
		return nil, 0, k.approvalReadErr
	}
	if !k.approvalPresent {
		return nil, 0, registry.ErrNotExist
	}
	if k.approvalKind != registry.BINARY {
		return nil, k.approvalKind, registry.ErrUnexpectedType
	}
	return append([]byte(nil), k.approvalValue...), k.approvalKind, nil
}

func (k *fakeStartupKey) SetStringValue(name, value string) error {
	if name != startupName {
		panic("unrelated startup write")
	}
	k.writes++
	if k.writeErr == nil && !k.discardWrite {
		k.value, k.kind, k.present = value, registry.SZ, true
	}
	k.mutated = true
	return k.writeErr
}

func (k *fakeStartupKey) DeleteValue(name string) error {
	if name != startupName {
		panic("unrelated startup delete")
	}
	k.deletes++
	if k.writeErr == nil && !k.discardWrite {
		k.present = false
	}
	k.mutated = true
	return k.writeErr
}

func (k *fakeStartupKey) Close() error { k.closures++; return k.closeErr }

func startupExecutable(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "path with spaces")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "snoozap-tray.exe")
	if err := os.WriteFile(path, []byte("test file; never executed"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeStartupEntry(executable func() (string, error), key *fakeStartupKey) startupEntry {
	return fakeStartupEntryWithKeys(executable, key, key)
}

func fakeStartupEntryWithKeys(executable func() (string, error), runKey, approvalKey *fakeStartupKey) startupEntry {
	return startupEntry{executable: executable, open: func(path string, access uint32, create bool) (startupKey, error) {
		if path == startupApprovalPath {
			approvalKey.opens++
			if access != registry.QUERY_VALUE || create {
				panic("startup approval must be opened read-only")
			}
			return approvalKey, nil
		}
		if path != startupPath || access&registry.QUERY_VALUE == 0 || create && access&registry.SET_VALUE == 0 {
			panic("invalid startup registry access")
		}
		runKey.opens++
		return runKey, nil
	}}
}

func TestStartupReadEnableDisableAndExactCommand(t *testing.T) {
	executable := startupExecutable(t)
	key := &fakeStartupKey{}
	entry := fakeStartupEntry(func() (string, error) { return executable, nil }, key)
	for _, action := range []string{"read", "enable", "read", "enable", "disable", "disable", "read"} {
		state, err := entry.apply(action)
		if err != nil || state.Enabled != key.present {
			t.Fatal(action, state, err)
		}
	}
	if key.value != `"`+executable+`"` || key.writes != 1 || key.deletes != 1 || key.closures != key.opens {
		t.Fatal("command, idempotence or handle lifetime", key)
	}
}

func TestStartupFailuresNeverClaimSuccessOrExposeRawErrors(t *testing.T) {
	executable := startupExecutable(t)
	denied := errors.New("private path and native failure")
	for _, name := range []string{"read", "write", "delete", "readback", "discard-enable", "discard-disable", "close", "conflict", "expandable"} {
		t.Run(name, func(t *testing.T) {
			key := &fakeStartupKey{}
			action := "enable"
			switch name {
			case "read":
				key.readErr = denied
			case "write":
				key.writeErr = denied
			case "delete", "discard-disable":
				key.present, key.kind, key.value, action = true, registry.SZ, `"`+executable+`"`, "disable"
				if name == "delete" {
					key.writeErr = denied
				} else {
					key.discardWrite = true
				}
			case "readback":
				key.readbackErr = denied
			case "discard-enable":
				key.discardWrite = true
			case "close":
				key.closeErr = denied
			case "conflict":
				key.present, key.kind, key.value = true, registry.SZ, `"C:\other\program.exe"`
			case "expandable":
				key.present, key.kind, key.value = true, registry.EXPAND_SZ, `"`+executable+`"`
			}
			entry := fakeStartupEntry(func() (string, error) { return executable, nil }, key)
			if state, err := entry.apply(action); err == nil || state.Enabled || strings.Contains(err.Error(), "private") {
				t.Fatal("unconfirmed startup accepted", state, err)
			}
			if (name == "conflict" || name == "expandable") && key.writes+key.deletes != 0 {
				t.Fatal("foreign value changed")
			}
			if key.closures != key.opens {
				t.Fatal("registry handle leaked", key)
			}
		})
	}
	for _, action := range []string{"read", "enable", "disable"} {
		entry := startupEntry{executable: func() (string, error) { return executable, nil }, open: func(string, uint32, bool) (startupKey, error) { return nil, denied }}
		if _, err := entry.apply(action); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal(action, err)
		}
	}
}

func TestStartupRejectsInvalidExecutableAndActionBeforeOpeningRegistry(t *testing.T) {
	valid := startupExecutable(t)
	for _, executable := range []string{"relative.exe", valid + "\r\n", filepath.Dir(valid), filepath.Join(filepath.Dir(valid), "missing-tray.exe"), filepath.Join(filepath.Dir(valid), "other.exe")} {
		entry := startupEntry{executable: func() (string, error) { return executable, nil }, open: func(string, uint32, bool) (startupKey, error) {
			t.Fatal("invalid path reached registry")
			return nil, nil
		}}
		if state, err := entry.apply("enable"); !errors.Is(err, errStartup) || state != (StartupState{}) {
			t.Fatal("invalid path accepted", executable)
		}
	}
	entry := startupEntry{executable: func() (string, error) { t.Fatal("invalid action read executable"); return "", nil }}
	for _, action := range []string{"", "Enable", "launch", "enable;calc.exe"} {
		if _, err := entry.apply(action); err == nil {
			t.Fatal("invalid action accepted")
		}
	}
}

func TestStartupIsolatedCurrentUserRegistryReadback(t *testing.T) {
	// Use one unique direct child of HKCU\Software. The approval source is fake,
	// so this test never opens the real Run or StartupApproved locations.
	path := fmt.Sprintf(`Software\StartupTest-%d`, time.Now().UnixNano())
	if _, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE); !errors.Is(err, registry.ErrNotExist) {
		t.Fatal("test key already exists or cannot be checked", err)
	}
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.SET_VALUE)
		if err == nil {
			_ = key.DeleteValue(startupName)
			_ = key.DeleteValue("Unrelated")
			_ = key.Close()
			if err := registry.DeleteKey(registry.CURRENT_USER, path); err != nil && !errors.Is(err, registry.ErrNotExist) {
				t.Errorf("remove isolated registry key: %v", err)
			}
		} else if !errors.Is(err, registry.ErrNotExist) {
			t.Errorf("open isolated registry key for cleanup: %v", err)
		}
	}
	t.Cleanup(cleanup)
	executable := startupExecutable(t)
	approval := &fakeStartupKey{}
	entry := startupEntry{executable: func() (string, error) { return executable, nil }, open: func(openPath string, access uint32, create bool) (startupKey, error) {
		if openPath == startupApprovalPath {
			return approval, nil
		}
		if openPath != startupPath {
			t.Fatal("unexpected registry path", openPath)
		}
		return openStartupKey(path, access, create)
	}}
	if state, err := entry.apply("read"); err != nil || state.Enabled {
		t.Fatal("absent key", state, err)
	}
	if state, err := entry.apply("enable"); err != nil || !state.Enabled {
		t.Fatal("native enable", state, err)
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	keyOpen := true
	defer func() {
		if keyOpen {
			_ = key.Close()
		}
	}()
	if err := key.SetStringValue("Unrelated", "keep"); err != nil {
		t.Fatal(err)
	}
	if state, err := entry.apply("disable"); err != nil || state.Enabled {
		t.Fatal("native disable", state, err)
	}
	if value, _, err := key.GetStringValue("Unrelated"); err != nil || value != "keep" {
		t.Fatal("unrelated value changed", value, err)
	}
	if err := key.SetStringValue(startupName, `"C:\Portable\old\snoozap-tray.exe"`); err != nil {
		t.Fatal(err)
	}
	if state, err := entry.apply("read"); err != nil || !state.OtherLocation {
		t.Fatal("native relocated read", state, err)
	}
	if state, err := entry.apply("enable"); err != nil || !state.Enabled || state.OtherLocation {
		t.Fatal("native relocated enable", state, err)
	}
	if err := key.SetStringValue(startupName, `"C:\Portable\old\snoozap-tray.exe"`); err != nil {
		t.Fatal(err)
	}
	if state, err := entry.apply("disable"); err != nil || state.Enabled {
		t.Fatal("native relocated disable", state, err)
	}
	if value, _, err := key.GetStringValue("Unrelated"); err != nil || value != "keep" {
		t.Fatal("relocation changed unrelated value", value, err)
	}
	if err := key.SetStringValue(startupName, `"C:\other\program.exe"`); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"read", "enable", "disable"} {
		if _, err := entry.apply(action); err == nil {
			t.Fatal("foreign registration accepted", action)
		}
	}
	if value, _, _ := key.GetStringValue(startupName); value != `"C:\other\program.exe"` {
		t.Fatal("foreign entry modified")
	}
	_ = key.Close()
	keyOpen = false
	cleanup()
	if _, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE); !errors.Is(err, registry.ErrNotExist) {
		t.Fatal("isolated test key remained", err)
	}
}

func TestStartupPortableRelocation(t *testing.T) {
	executable := startupExecutable(t)
	old := `"C:\Portable\old\snoozap-tray.exe"`
	for _, action := range []string{"read", "disable", "enable"} {
		t.Run(action, func(t *testing.T) {
			key := &fakeStartupKey{value: old, kind: registry.SZ, present: true}
			entry := fakeStartupEntry(func() (string, error) { return executable, nil }, key)
			state, err := entry.apply(action)
			if err != nil {
				t.Fatal("portable relocation control unavailable", action, state, err)
			}
			switch action {
			case "read":
				if !state.Enabled || !state.OtherLocation || key.writes+key.deletes != 0 || key.value != old {
					t.Fatal("read changed or hid old entry", state, key)
				}
			case "disable":
				if state.Enabled || key.present || key.deletes != 1 {
					t.Fatal("old entry not removed", state, key)
				}
			case "enable":
				if !state.Enabled || state.OtherLocation || key.value != `"`+executable+`"` || key.writes != 1 {
					t.Fatal("current copy not registered", state, key)
				}
			}
		})
	}
}

func approvalBytes(state byte) []byte { return []byte{state, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0} }

func TestStartupApprovalStatesAreReadOnlyAndFailClosed(t *testing.T) {
	executable := startupExecutable(t)
	for _, test := range []struct {
		name       string
		present    bool
		data       []byte
		kind       uint32
		want       string
		wantEnable bool
	}{
		{name: "absent", want: approvalAbsent, wantEnable: true},
		{name: "enabled", present: true, data: approvalBytes(0x02), kind: registry.BINARY, want: approvalEnabled, wantEnable: true},
		{name: "disabled", present: true, data: approvalBytes(0x03), kind: registry.BINARY, want: approvalDisabled},
		{name: "empty", present: true, kind: registry.BINARY, want: approvalUnknown},
		{name: "short", present: true, data: []byte{0x02}, kind: registry.BINARY, want: approvalUnknown},
		{name: "unknown marker", present: true, data: approvalBytes(0x06), kind: registry.BINARY, want: approvalUnknown},
		{name: "wrong type", present: true, data: approvalBytes(0x02), kind: registry.SZ, want: approvalUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := &fakeStartupKey{value: `"` + executable + `"`, kind: registry.SZ, present: true, approvalPresent: test.present, approvalValue: test.data, approvalKind: test.kind}
			entry := fakeStartupEntry(func() (string, error) { return executable, nil }, key)
			state, err := entry.apply("read")
			if err != nil || state.Approval != test.want || state.Registered != true || state.Enabled != test.wantEnable {
				t.Fatal("approval read state", state, err)
			}
			if key.writes+key.deletes != 0 {
				t.Fatal("read changed startup values", key)
			}
			state, err = entry.apply("enable")
			if err != nil || state.Approval != test.want || state.Registered != true || state.Enabled != test.wantEnable {
				t.Fatal("approval enable state", state, err)
			}
			if key.writes != 0 || key.deletes != 0 {
				t.Fatal("enable wrote StartupApproved or rewrote current entry", key)
			}
			if !test.wantEnable {
				state, err = entry.apply("disable")
				if err != nil || state.Registered || state.Enabled || key.deletes != 1 {
					t.Fatal("disable did not remove Run entry", state, err, key)
				}
				if key.approvalPresent != test.present || string(key.approvalValue) != string(test.data) {
					t.Fatal("disable changed StartupApproved", key)
				}
			}
			if key.closures != key.opens {
				t.Fatal("registry handle leaked", key)
			}
		})
	}
}

func TestStartupEnableRegistersWithoutOverridingDisabledOrUnknownApproval(t *testing.T) {
	executable := startupExecutable(t)
	unknown := approvalBytes(0x02)
	unknown[1] = 1
	for _, test := range []struct {
		name string
		data []byte
		want string
	}{
		{name: "disabled", data: approvalBytes(0x03), want: approvalDisabled},
		{name: "unknown", data: unknown, want: approvalUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			runKey := &fakeStartupKey{}
			approvalKey := &fakeStartupKey{approvalPresent: true, approvalValue: append([]byte(nil), test.data...), approvalKind: registry.BINARY}
			entry := fakeStartupEntryWithKeys(func() (string, error) { return executable, nil }, runKey, approvalKey)
			state, err := entry.apply("enable")
			if err != nil || state.Approval != test.want || state.Enabled || !state.Registered {
				t.Fatal("Enable did not register while reporting approval truthfully", state, err)
			}
			if runKey.writes != 1 || runKey.deletes != 0 || !runKey.present || runKey.value != `"`+executable+`"` {
				t.Fatal("Run value was not written and read back exactly", runKey)
			}
			if approvalKey.writes+approvalKey.deletes != 0 || !approvalKey.approvalPresent || string(approvalKey.approvalValue) != string(test.data) {
				t.Fatal("Enable changed StartupApproved", approvalKey)
			}
			if runKey.opens != 1 || runKey.closures != 1 || approvalKey.opens != 1 || approvalKey.closures != 1 {
				t.Fatal("unexpected registry access or handle lifetime", runKey, approvalKey)
			}
		})
	}
}

func TestStartupCloseFailuresAreCoveredPerRegistryPath(t *testing.T) {
	executable := startupExecutable(t)
	denied := errors.New("private close failure")
	for _, test := range []struct {
		name                    string
		action                  string
		runPresent              bool
		runCloseErr             error
		approvalCloseErr        error
		wantWrites, wantDeletes int
		wantApprovalOpens       int
	}{
		{name: "enable Run close after write", action: "enable", runCloseErr: denied, wantWrites: 1, wantApprovalOpens: 1},
		{name: "read Run close", action: "read", runPresent: true, runCloseErr: denied},
		{name: "disable Run close", action: "disable", runPresent: true, runCloseErr: denied, wantDeletes: 1},
		{name: "read approval close", action: "read", runPresent: true, approvalCloseErr: denied, wantApprovalOpens: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			runKey := &fakeStartupKey{present: test.runPresent, closeErr: test.runCloseErr}
			if test.runPresent {
				runKey.value, runKey.kind = `"`+executable+`"`, registry.SZ
			}
			approvalKey := &fakeStartupKey{closeErr: test.approvalCloseErr}
			entry := fakeStartupEntryWithKeys(func() (string, error) { return executable, nil }, runKey, approvalKey)
			state, err := entry.apply(test.action)
			if !errors.Is(err, errStartup) || state.Enabled {
				t.Fatal("Close failure was not returned as an unconfirmed state", state, err)
			}
			if runKey.writes != test.wantWrites || runKey.deletes != test.wantDeletes {
				t.Fatal("unexpected Run mutation", runKey)
			}
			if test.action == "enable" && (!runKey.present || runKey.value != `"`+executable+`"`) {
				t.Fatal("Run Close failure did not occur after successful exact write", runKey)
			}
			if runKey.opens != 1 || runKey.closures != 1 || approvalKey.opens != test.wantApprovalOpens || approvalKey.closures != test.wantApprovalOpens {
				t.Fatal("registry path was skipped or handle leaked", runKey, approvalKey)
			}
		})
	}
}

func TestStartupIneligibleExecutableStillReadsAndDisablesRecognizedEntry(t *testing.T) {
	valid := startupExecutable(t)
	old := `"C:\Portable\old\snoozap-tray.exe"`
	paths := []struct {
		name string
		path string
	}{
		{name: "renamed", path: filepath.Join(filepath.Dir(valid), "renamed.exe")},
		{name: "overlong", path: filepath.Join(filepath.Dir(valid), strings.Repeat("x", 270), "snoozap-tray.exe")},
	}
	for _, test := range paths {
		t.Run(test.name, func(t *testing.T) {
			key := &fakeStartupKey{value: old, kind: registry.SZ, present: true}
			entry := fakeStartupEntry(func() (string, error) { return test.path, nil }, key)
			state, err := entry.apply("read")
			if err != nil || !state.Ineligible || !state.Registered || !state.Enabled || !state.OtherLocation || key.writes+key.deletes != 0 {
				t.Fatal("ineligible read hid the recognized entry", state, err, key)
			}
			state, err = entry.apply("disable")
			if err != nil || !state.Ineligible || state.Registered || state.Enabled || key.deletes != 1 {
				t.Fatal("ineligible copy could not remove the recognized entry", state, err, key)
			}
			blocked := &fakeStartupKey{value: old, kind: registry.SZ, present: true}
			entry = fakeStartupEntry(func() (string, error) { return test.path, nil }, blocked)
			state, err = entry.apply("enable")
			if !errors.Is(err, errStartup) || state != (StartupState{}) || blocked.opens+blocked.writes+blocked.deletes != 0 {
				t.Fatal("ineligible copy attempted enable", state, err, blocked)
			}
		})
	}
}

func TestStartupApprovalReadFailureDoesNotClaimOrWrite(t *testing.T) {
	executable := startupExecutable(t)
	key := &fakeStartupKey{
		value: `"` + executable + `"`, kind: registry.SZ, present: true,
		approvalReadErr: errors.New("private approval read failure"),
	}
	entry := fakeStartupEntry(func() (string, error) { return executable, nil }, key)
	for _, action := range []string{"read", "enable"} {
		state, err := entry.apply(action)
		if err == nil || state.Enabled || key.writes+key.deletes != 0 || strings.Contains(err.Error(), "private") {
			t.Fatal("approval read failure claimed startup or changed values", action, state, err, key)
		}
	}
}
