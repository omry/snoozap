//go:build windows

package windows

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows/registry"
)

const startupPath = `Software\Microsoft\Windows\CurrentVersion\Run`
const startupApprovalPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
const startupName = "SnooZap"

const (
	approvalAbsent   = "absent"
	approvalEnabled  = "enabled"
	approvalDisabled = "disabled"
	approvalUnknown  = "unknown"
)

var errStartup = errors.New("Startup registration unavailable; refresh before trying again")

type StartupState struct {
	Enabled       bool   `json:"enabled"`
	Registered    bool   `json:"registered"`
	OtherLocation bool   `json:"other_location,omitempty"`
	Ineligible    bool   `json:"ineligible,omitempty"`
	Approval      string `json:"approval,omitempty"`
}

type startupKey interface {
	GetStringValue(string) (string, uint32, error)
	GetBinaryValue(string) ([]byte, uint32, error)
	SetStringValue(string, string) error
	DeleteValue(string) error
	Close() error
}

type startupEntry struct {
	executable func() (string, error)
	open       func(path string, access uint32, create bool) (startupKey, error)
}

func openStartupKey(path string, access uint32, create bool) (startupKey, error) {
	if create {
		key, _, err := registry.CreateKey(registry.CURRENT_USER, path, access)
		return key, err
	}
	return registry.OpenKey(registry.CURRENT_USER, path, access)
}

// Startup changes only this user's named Run value. It never launches a process.
func Startup(action string) (StartupState, error) {
	entry := startupEntry{executable: os.Executable, open: openStartupKey}
	return entry.apply(action)
}

func startupCommand(executable string) string {
	if !filepath.IsAbs(executable) || !strings.EqualFold(filepath.Base(executable), "snoozap-tray.exe") || strings.ContainsAny(executable, "\x00\r\n\"") {
		return ""
	}
	info, err := os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	// Always quote the complete executable. No shell or extra arguments are used.
	command := `"` + executable + `"`
	if len(utf16.Encode([]rune(command))) > 260 {
		return ""
	}
	return command
}

func startupCurrentPath(executable string, err error) string {
	if err != nil || !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\x00\r\n\"") {
		return ""
	}
	return filepath.Clean(executable)
}

func sameStartupPath(left, right string) bool {
	return left != "" && right != "" && strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
}

func readStartup(key startupKey, currentPath string) (StartupState, error) {
	value, kind, err := key.GetStringValue(startupName)
	if errors.Is(err, registry.ErrNotExist) {
		return StartupState{}, nil
	}
	if err != nil || kind != registry.SZ {
		return StartupState{}, errStartup
	}
	if !strings.HasPrefix(value, `"`) || !strings.HasSuffix(value, `"`) || len(value) < 3 {
		return StartupState{}, errStartup
	}
	path := value[1 : len(value)-1]
	if value != `"`+path+`"` || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), "snoozap-tray.exe") || strings.ContainsAny(path, "\x00\r\n\"") {
		return StartupState{}, errStartup
	}
	return StartupState{Registered: true, OtherLocation: !sameStartupPath(path, currentPath)}, nil
}

func startupApproval(data []byte, kind uint32) string {
	// StartupApproved is undocumented. Recognize only the commonly observed
	// 12-byte REG_BINARY form with a DWORD state marker and opaque trailing bytes.
	// Any other shape or marker remains unknown and cannot confirm startup.
	if kind != registry.BINARY || len(data) != 12 || data[1] != 0 || data[2] != 0 || data[3] != 0 {
		return approvalUnknown
	}
	switch data[0] {
	case 0x02:
		return approvalEnabled
	case 0x03:
		return approvalDisabled
	default:
		return approvalUnknown
	}
}

func readStartupApproval(open func(path string, access uint32, create bool) (startupKey, error)) (string, error) {
	key, err := open(startupApprovalPath, registry.QUERY_VALUE, false)
	if errors.Is(err, registry.ErrNotExist) {
		return approvalAbsent, nil
	}
	if err != nil {
		return "", errStartup
	}
	data, kind, readErr := key.GetBinaryValue(startupName)
	closeErr := key.Close()
	if closeErr != nil {
		return "", errStartup
	}
	if errors.Is(readErr, registry.ErrNotExist) {
		return approvalAbsent, nil
	}
	if errors.Is(readErr, registry.ErrUnexpectedType) {
		return approvalUnknown, nil
	}
	if readErr != nil {
		return "", errStartup
	}
	return startupApproval(data, kind), nil
}

func applyApproval(state StartupState, approval string) StartupState {
	state.Approval = approval
	state.Enabled = state.Registered && (approval == approvalAbsent || approval == approvalEnabled) && (!state.Ineligible || state.OtherLocation)
	return state
}

func (s startupEntry) readExisting(currentPath string, ineligible bool) (state StartupState, err error) {
	key, err := s.open(startupPath, registry.QUERY_VALUE, false)
	if errors.Is(err, registry.ErrNotExist) {
		return StartupState{Ineligible: ineligible}, nil
	}
	if err != nil {
		return StartupState{}, errStartup
	}
	state, err = readStartup(key, currentPath)
	if key.Close() != nil {
		return StartupState{}, errStartup
	}
	if err != nil {
		return StartupState{}, errStartup
	}
	state.Ineligible = ineligible
	return state, nil
}

func (s startupEntry) apply(action string) (state StartupState, err error) {
	if action != "read" && action != "enable" && action != "disable" {
		return StartupState{}, errStartup
	}
	executable, executableErr := s.executable()
	currentPath := startupCurrentPath(executable, executableErr)
	command := ""
	if executableErr == nil {
		command = startupCommand(executable)
	}
	ineligible := command == ""
	if action == "enable" && ineligible {
		return StartupState{}, errStartup
	}
	if action == "read" {
		state, err = s.readExisting(currentPath, ineligible)
		if err != nil || !state.Registered {
			return state, err
		}
		approval, approvalErr := readStartupApproval(s.open)
		if approvalErr != nil {
			return StartupState{}, approvalErr
		}
		return applyApproval(state, approval), nil
	}
	access := uint32(registry.QUERY_VALUE)
	if action != "read" {
		access |= registry.SET_VALUE
	}
	key, err := s.open(startupPath, access, action == "enable")
	if errors.Is(err, registry.ErrNotExist) && action != "enable" {
		return StartupState{Ineligible: ineligible}, nil
	}
	if err != nil {
		return StartupState{}, errStartup
	}
	defer func() {
		if key.Close() != nil {
			state, err = StartupState{}, errStartup
		}
	}()
	state, err = readStartup(key, currentPath)
	if err != nil {
		return StartupState{}, errStartup
	}
	state.Ineligible = ineligible
	if action == "disable" {
		if state.Registered {
			if err := key.DeleteValue(startupName); err != nil {
				return StartupState{}, errStartup
			}
			state, err = readStartup(key, currentPath)
			if err != nil || state.Registered {
				return StartupState{}, errStartup
			}
		}
		state.Ineligible = ineligible
		return state, nil
	}
	if state.OtherLocation || !state.Registered {
		if err := key.SetStringValue(startupName, command); err != nil {
			return StartupState{}, errStartup
		}
	}
	state, err = readStartup(key, currentPath)
	if err != nil || !state.Registered || state.OtherLocation {
		return StartupState{}, errStartup
	}
	state.Ineligible = false
	approval, approvalErr := readStartupApproval(s.open)
	if approvalErr != nil {
		return StartupState{}, approvalErr
	}
	return applyApproval(state, approval), nil
}
