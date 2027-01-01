//go:build windows

package windows

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/omry/snoozap/internal/wake"
	"golang.org/x/sys/windows"
)

// The callers pass the addresses of Go variables as uintptr. This directive
// keeps those variables in place until the call returns.
//
// comCall runs one method of a COM object by its position in the object's table.
//
//go:uintptrescapes
func comCall(object unsafe.Pointer, method uintptr, args ...uintptr) error {
	table := *(*unsafe.Pointer)(object)
	address := *(*uintptr)(unsafe.Add(table, method*unsafe.Sizeof(uintptr(0))))
	code, _, _ := syscall.SyscallN(address, append([]uintptr{uintptr(object)}, args...)...)
	if int32(code) < 0 {
		return syscall.Errno(code)
	}
	return nil
}
func comRelease(object unsafe.Pointer) { _ = comCall(object, 2) }

type profile struct {
	id, name string
	private  bool
	repeated bool
}

// profiles returns the connected Windows network of each adapter.
func profiles() (map[windows.GUID]profile, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const changedMode = syscall.Errno(0x80010106) // the thread already uses COM
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err == nil || err == syscall.Errno(1) {
		defer windows.CoUninitialize()
	} else if err != changedMode {
		return nil, err
	}
	class := windows.GUID{Data1: 0xdcb00c01, Data2: 0x570f, Data3: 0x4a9b, Data4: [8]byte{0x8d, 0x69, 0x19, 0x9f, 0xdb, 0xa5, 0x72, 0x3b}}
	kind := windows.GUID{Data1: 0xdcb00000, Data2: 0x570f, Data3: 0x4a9b, Data4: [8]byte{0x8d, 0x69, 0x19, 0x9f, 0xdb, 0xa5, 0x72, 0x3b}}
	var manager, connections unsafe.Pointer
	code, _, _ := syscall.NewLazyDLL("ole32.dll").NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&class)), 0, 0x17, uintptr(unsafe.Pointer(&kind)), uintptr(unsafe.Pointer(&manager)))
	if code != 0 || manager == nil {
		return nil, errors.New("network list unavailable")
	}
	defer comRelease(manager)
	if err := comCall(manager, 9, uintptr(unsafe.Pointer(&connections))); err != nil || connections == nil { // GetNetworkConnections
		return nil, errors.New("network list unavailable")
	}
	defer comRelease(connections)
	list := map[windows.GUID]profile{}
	for range 256 {
		var connection unsafe.Pointer
		var count uint32
		if err := comCall(connections, 8, 1, uintptr(unsafe.Pointer(&connection)), uintptr(unsafe.Pointer(&count))); err != nil { // Next
			return nil, err
		}
		if count == 0 || connection == nil {
			break
		}
		adapter, p, err := connectionProfile(connection)
		comRelease(connection)
		if err != nil {
			continue
		}
		if prior, exists := list[adapter]; exists && (prior.repeated || prior.id != p.id) {
			p.repeated = true
		}
		list[adapter] = p
	}
	return list, nil
}

func connectionProfile(connection unsafe.Pointer) (adapter windows.GUID, p profile, err error) {
	var network unsafe.Pointer
	if err = comCall(connection, 12, uintptr(unsafe.Pointer(&adapter))); err != nil { // GetAdapterId
		return adapter, p, err
	}
	if err = comCall(connection, 7, uintptr(unsafe.Pointer(&network))); err != nil || network == nil { // GetNetwork
		return adapter, p, errors.New("network unavailable")
	}
	defer comRelease(network)
	var id windows.GUID
	var category int32
	var name *uint16
	if err = comCall(network, 11, uintptr(unsafe.Pointer(&id))); err != nil { // GetNetworkId
		return adapter, p, err
	}
	if err = comCall(network, 18, uintptr(unsafe.Pointer(&category))); err != nil { // GetCategory
		return adapter, p, err
	}
	if comCall(network, 7, uintptr(unsafe.Pointer(&name))) == nil && name != nil { // GetName
		p.name = windows.UTF16PtrToString(name)
		syscall.NewLazyDLL("oleaut32.dll").NewProc("SysFreeString").Call(uintptr(unsafe.Pointer(name)))
	}
	p.id, p.private = id.String(), category == 1
	return adapter, p, nil
}

// Adapters leaves out loopback, VPN, tunnel, WSL and other virtual adapters:
// Windows marks only a driver for real hardware as a hardware interface.
func (Wake) Adapters() ([]wake.Adapter, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var known map[windows.GUID]profile
	var list []wake.Adapter
	for _, i := range interfaces {
		row := windows.MibIfRow2{InterfaceIndex: uint32(i.Index)}
		if i.Flags&net.FlagRunning == 0 || windows.GetIfEntry2Ex(windows.MibIfTableNormalWithoutStatistics, &row) != nil {
			continue
		}
		const hardware, connector = 1, 4
		wired := row.Type == windows.IF_TYPE_ETHERNET_CSMACD
		if row.InterfaceAndOperStatusFlags&hardware == 0 || row.InterfaceAndOperStatusFlags&connector == 0 || !wired && row.Type != windows.IF_TYPE_IEEE80211 || !hasIPv4(i) {
			continue
		}
		if known == nil {
			if known, err = profiles(); err != nil {
				return nil, err
			}
		}
		a := wake.Adapter{Wired: wired, Network: wake.Network{Interface: uint32(i.Index), Address: wake.FormatAddress(i.HardwareAddr)}}
		if p, exists := known[row.InterfaceGuid]; exists && !p.repeated {
			a.ID, a.Name, a.Private = p.id+row.InterfaceGuid.String(), p.name, p.private
		}
		list = append(list, a)
	}
	return list, nil
}

func hasIPv4(i net.Interface) bool {
	addresses, err := i.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addresses {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
			return true
		}
	}
	return false
}

// recheck finds what Windows does not report here: another profile of the same
// network, and a resume.
const recheck = 5 * time.Second

// One runtime owner watches the network in one process.
var networkSignal = make(chan struct{}, 1)
var networkChanged = sync.OnceValue(func() uintptr {
	return syscall.NewCallback(func(_, _, _ uintptr) uintptr {
		select {
		case networkSignal <- struct{}{}:
		default:
		}
		return 0
	})
})

func (Wake) Watch(changed func(resumed bool)) (func(), error) {
	var notification windows.Handle
	if windows.NotifyUnicastIpAddressChange(windows.AF_UNSPEC, networkChanged(), nil, false, &notification) != nil {
		return nil, errors.New("network changes cannot be observed")
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(recheck)
		defer ticker.Stop()
		slept, _ := Clock{}.SleepTime()
		changed(false)
		for {
			select {
			case <-done:
				return
			case <-networkSignal:
			case <-ticker.C:
			}
			now, err := Clock{}.SleepTime()
			resumed := err == nil && now > slept+time.Second
			if err == nil {
				slept = now
			}
			changed(resumed)
		}
	}()
	return sync.OnceFunc(func() {
		close(done)
		_ = windows.CancelMibChangeNotify2(notification)
	}), nil
}

const wakeFile = "wake.json"

func (w Wake) Load() ([]byte, error) {
	unreadable := errors.New("wake settings cannot be read")
	path := filepath.Join(w.Dir, wakeFile)
	if noRedirect(path) != nil {
		return nil, unreadable
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || protectedDirectory(w.Dir, false) != nil || privateACL(path) != nil {
		return nil, unreadable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, unreadable
	}
	defer file.Close()
	// One byte more than permitted makes an oversized file invalid.
	data, err := io.ReadAll(io.LimitReader(file, wake.MaxState+1))
	if err != nil {
		return nil, unreadable
	}
	return data, nil
}

func (w Wake) Save(data []byte) error {
	failed := errors.New("wake settings cannot be saved")
	path := filepath.Join(w.Dir, wakeFile)
	if protectedDirectory(w.Dir, true) != nil || noRedirect(path) != nil {
		return failed
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || privateACL(path) != nil {
			return failed
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return failed
	}
	file, err := os.CreateTemp(w.Dir, ".snoozap-wake-*")
	if err != nil {
		return failed
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closed := file.Close(); err != nil || closed != nil || privateACL(file.Name()) != nil {
		return failed
	}
	from, fromErr := windows.UTF16PtrFromString(file.Name())
	to, toErr := windows.UTF16PtrFromString(path)
	if fromErr != nil || toErr != nil || windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH) != nil {
		return failed
	}
	return nil
}
