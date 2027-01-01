//go:build windows

package windows

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/omry/snoozap/internal/wake"
	"golang.org/x/sys/windows"
)

// Windows sends and receives for these functions. SnooZap opens no socket and
// needs no firewall rule.
var dnsLibrary = syscall.NewLazyDLL("dnsapi.dll")

const (
	dnsPending   = 9506 // DNS_REQUEST_PENDING
	dnsCancelled = 1223 // ERROR_CANCELLED
	dnsSuffix    = "." + wake.Service + ".local"
	announceTime = 10 * time.Second
	callbackTime = time.Minute // nothing waits for it, except the next announcement
)

type dnsInstance struct {
	name, host         *uint16
	ip4, ip6           uintptr
	port, prio, weight uint16
	count              uint32
	keys, values       **uint16
	iface              uint32
}
type dnsRegister struct {
	version, iface                 uint32
	instance                       uintptr
	callback, context, credentials uintptr
	unicast                        int32
}

// dnsSearch is both the browse and the resolve request.
type dnsSearch struct {
	version, iface    uint32
	query             *uint16
	callback, context uintptr
}
type dnsRecord struct {
	next          *dnsRecord
	name          *uint16
	kind, length  uint16
	flags         uint32
	ttl, reserved uint32
	data          *uint16 // the target name of a PTR record
}

// Windows calls back with the number of a call, never with a Go pointer. An
// entry keeps its request alive until the last call for it.
var dnsCalls = struct {
	sync.Mutex
	last uintptr
	list map[uintptr]*dnsCall
}{list: map[uintptr]*dnsCall{}}

type dnsCall struct {
	id       uintptr
	register dnsRegister
	search   dnsSearch
	cancel   uintptr // DNS_SERVICE_CANCEL
	status   chan uint32
	text     chan []string
	found    func(string)
	ended    func() // the search failed by itself
}

func newDNSCall() *dnsCall {
	c := &dnsCall{status: make(chan uint32, 1), text: make(chan []string, 1)}
	dnsCalls.Lock()
	defer dnsCalls.Unlock()
	dnsCalls.last++
	c.id = dnsCalls.last
	dnsCalls.list[c.id] = c
	return c
}
func (c *dnsCall) end() {
	dnsCalls.Lock()
	defer dnsCalls.Unlock()
	delete(dnsCalls.list, c.id)
}
func dnsCallOf(id uintptr) *dnsCall {
	dnsCalls.Lock()
	defer dnsCalls.Unlock()
	return dnsCalls.list[id]
}
func (c *dnsCall) wait(limit time.Duration) (uint32, bool) {
	select {
	case status := <-c.status:
		return status, true
	case <-time.After(limit):
		return 0, false
	}
}

// Go never frees a callback, so each kind is created once.
var registered = sync.OnceValue(func() uintptr {
	return syscall.NewCallback(func(status uint32, id uintptr, instance uintptr) uintptr {
		if instance != 0 {
			dnsLibrary.NewProc("DnsServiceFreeInstance").Call(instance)
		}
		if c := dnsCallOf(id); c != nil {
			select {
			case c.status <- status:
			default:
			}
		}
		return 0
	})
})
var resolved = sync.OnceValue(func() uintptr {
	return syscall.NewCallback(func(status uint32, id uintptr, instance *dnsInstance) uintptr {
		var text []string
		if instance != nil {
			if status == 0 && instance.count <= 64 && instance.keys != nil && instance.values != nil {
				keys, values := unsafe.Slice(instance.keys, instance.count), unsafe.Slice(instance.values, instance.count)
				for i := range keys {
					text = append(text, dnsText(keys[i])+"="+dnsText(values[i]))
				}
			}
			dnsLibrary.NewProc("DnsServiceFreeInstance").Call(uintptr(unsafe.Pointer(instance)))
		}
		if c := dnsCallOf(id); c != nil {
			c.end()
			c.text <- text
		}
		return 0
	})
})
var browsed = sync.OnceValue(func() uintptr {
	return syscall.NewCallback(func(status uint32, id uintptr, records *dnsRecord) uintptr {
		c := dnsCallOf(id)
		for r := records; r != nil && c != nil; r = r.next {
			if r.kind != syscall.DNS_TYPE_PTR || r.ttl == 0 {
				continue
			}
			name := dnsText(r.data)
			if i := len(name) - len(dnsSuffix); i > 0 && strings.EqualFold(name[i:], dnsSuffix) {
				c.found(name[:i])
			}
		}
		if c != nil && status != 0 {
			c.end() // cancelled or failed
			if status != dnsCancelled && c.ended != nil {
				c.ended()
			}
		}
		if records != nil {
			dnsLibrary.NewProc("DnsFree").Call(uintptr(unsafe.Pointer(records)), 1)
		}
		return 0
	})
})

// dnsText copies a received string. A DNS name or TXT entry is shorter than this.
func dnsText(p *uint16) string {
	if p == nil {
		return ""
	}
	var text []uint16
	for i := 0; i < 1024; i++ {
		c := *(*uint16)(unsafe.Add(unsafe.Pointer(p), 2*i))
		if c == 0 {
			break
		}
		text = append(text, c)
	}
	return windows.UTF16ToString(text)
}

// Wake supplies the native operations for waking other SnooZap computers.
type Wake struct{ Dir string }

var _ wake.System = Wake{}

// One announcement at a time: a late withdrawal of an earlier one cannot end a
// newer one with the same name.
var announceTurn = make(chan struct{}, 1)

// Announce returns at once. Windows can take seconds for each step, so one
// goroutine owns the registration until it is withdrawn.
func (Wake) Announce(n wake.Network, r wake.Record, done func(error)) func() {
	stopped := make(chan struct{})
	go func() {
		announceTurn <- struct{}{}
		defer func() { <-announceTurn }()
		select {
		case <-stopped:
			return
		default:
		}
		failed := errors.New("DNS-SD announcement failed")
		c, instance := register(n, r)
		if c == nil {
			done(failed)
			return
		}
		status, arrived := uint32(0), false
		select {
		case status = <-c.status:
			arrived = true
		case <-stopped:
		case <-time.After(announceTime):
		}
		if arrived && status == 0 {
			done(nil)
			<-stopped
		} else {
			done(failed)
		}
		if !arrived {
			dnsLibrary.NewProc("DnsServiceRegisterCancel").Call(uintptr(unsafe.Pointer(&c.cancel)))
			if status, arrived = c.wait(callbackTime); !arrived {
				return // Windows still owns the request
			}
		}
		release(c, instance, status == 0) // it can succeed just before the cancel
	}()
	return sync.OnceFunc(func() { close(stopped) })
}

// register starts a registration. It returns nil if Windows refused it at once.
func register(n wake.Network, r wake.Record) (*dnsCall, uintptr) {
	name, err := syscall.UTF16PtrFromString(r.Name + dnsSuffix)
	host, hostErr := syscall.UTF16PtrFromString(r.Name + ".local")
	if err != nil || hostErr != nil {
		return nil, 0
	}
	var keys, values []*uint16
	for _, entry := range r.Text() {
		key, value, _ := strings.Cut(entry, "=")
		k, keyErr := syscall.UTF16PtrFromString(key)
		v, valueErr := syscall.UTF16PtrFromString(value)
		if keyErr != nil || valueErr != nil {
			return nil, 0
		}
		keys, values = append(keys, k), append(values, v)
	}
	// Port 9 is the discard port that wake packets name. Nothing listens there.
	instance, _, _ := dnsLibrary.NewProc("DnsServiceConstructInstance").Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(host)), 0, 0, 9, 0, 0, uintptr(len(keys)), uintptr(unsafe.Pointer(&keys[0])), uintptr(unsafe.Pointer(&values[0])))
	runtime.KeepAlive(keys)
	runtime.KeepAlive(values)
	if instance == 0 {
		return nil, 0
	}
	c := newDNSCall()
	c.register = dnsRegister{version: 1, iface: n.Interface, instance: instance, callback: registered(), context: c.id}
	code, _, _ := dnsLibrary.NewProc("DnsServiceRegister").Call(uintptr(unsafe.Pointer(&c.register)), uintptr(unsafe.Pointer(&c.cancel)))
	if code != dnsPending {
		release(c, instance, false)
		return nil, 0
	}
	return c, instance
}

// release ends a registration after its callback arrived. It withdraws only a
// registration that succeeded. Windows owns the requests until their callbacks
// arrive, so after a time-out both entries and the instance stay.
func release(c *dnsCall, instance uintptr, withdraw bool) {
	if withdraw {
		w := newDNSCall()
		w.register = c.register
		w.register.context = w.id
		code, _, _ := dnsLibrary.NewProc("DnsServiceDeRegister").Call(uintptr(unsafe.Pointer(&w.register)), 0)
		if code == dnsPending {
			if _, done := w.wait(callbackTime); !done {
				return
			}
		}
		w.end()
	}
	c.end()
	dnsLibrary.NewProc("DnsServiceFreeInstance").Call(instance)
}

func (Wake) Browse(n wake.Network, found func(string), ended func()) (func(), error) {
	c := newDNSCall()
	c.found, c.ended = found, ended
	query, _ := syscall.UTF16PtrFromString(dnsSuffix[1:])
	c.search = dnsSearch{version: 1, iface: n.Interface, query: query, callback: browsed(), context: c.id}
	code, _, _ := dnsLibrary.NewProc("DnsServiceBrowse").Call(uintptr(unsafe.Pointer(&c.search)), uintptr(unsafe.Pointer(&c.cancel)))
	if code != dnsPending {
		c.end()
		return nil, errors.New("DNS-SD search failed")
	}
	return func() {
		if dnsCallOf(c.id) != nil { // not ended by itself
			dnsLibrary.NewProc("DnsServiceBrowseCancel").Call(uintptr(unsafe.Pointer(&c.cancel)))
		}
	}, nil
}

// Ask sends a new query. Windows completes it only when the computer answers,
// also while an older record of that computer is still in its cache.
func (Wake) Ask(ctx context.Context, n wake.Network, name string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query, err := syscall.UTF16PtrFromString(name + dnsSuffix)
	if err != nil {
		return nil, err
	}
	c := newDNSCall()
	c.search = dnsSearch{version: 1, iface: n.Interface, query: query, callback: resolved(), context: c.id}
	code, _, _ := dnsLibrary.NewProc("DnsServiceResolve").Call(uintptr(unsafe.Pointer(&c.search)), uintptr(unsafe.Pointer(&c.cancel)))
	if code != dnsPending {
		c.end()
		return nil, errors.New("DNS-SD query failed")
	}
	select {
	case text := <-c.text:
		return text, nil
	case <-ctx.Done():
		if dnsCallOf(c.id) != nil { // not answered in the meantime
			dnsLibrary.NewProc("DnsServiceResolveCancel").Call(uintptr(unsafe.Pointer(&c.cancel)))
		}
		return nil, ctx.Err()
	}
}
