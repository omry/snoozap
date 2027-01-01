package wake

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/omry/snoozap/internal/model"
)

const (
	packets   = 3
	wakeAgain = 5 * time.Second
	early     = 2 * time.Second // an answer before this came from an awake computer
	wakeTime  = 60 * time.Second
	askAgain  = time.Second
)

// Send sends the standard magic packets to UDP port 9 of the subnet broadcast
// address. The source address ties them to the adapter of the network.
func Send(n Network, address string) error {
	failed := errors.New("wake packets cannot be sent")
	target, err := hex.DecodeString(strings.ReplaceAll(address, "-", ""))
	if err != nil || !validAddress(address) {
		return failed
	}
	i, err := net.InterfaceByIndex(int(n.Interface))
	if err != nil || FormatAddress(i.HardwareAddr) != n.Address {
		return failed
	}
	addresses, err := i.Addrs()
	if err != nil {
		return failed
	}
	for _, a := range addresses {
		own, broadcast := subnet(a)
		if own == nil {
			continue
		}
		c, err := net.DialUDP("udp4", &net.UDPAddr{IP: own}, &net.UDPAddr{IP: broadcast, Port: 9})
		if err != nil {
			return failed
		}
		defer c.Close()
		for range packets {
			if _, err := c.Write(magic(target)); err != nil {
				return failed
			}
		}
		return nil
	}
	return failed
}

// subnet returns nil for an address that has no broadcast address.
func subnet(a net.Addr) (own, broadcast net.IP) {
	n, ok := a.(*net.IPNet)
	if !ok || n.IP.To4() == nil || n.IP.IsLinkLocalUnicast() || len(n.Mask) < net.IPv4len {
		return nil, nil
	}
	own, mask := n.IP.To4(), n.Mask[len(n.Mask)-net.IPv4len:]
	if ones, _ := mask.Size(); ones > 30 {
		return nil, nil
	}
	broadcast = slices.Clone(own)
	for i := range broadcast {
		broadcast[i] |= ^mask[i]
	}
	return own, broadcast
}

// magic is six bytes of 0xff and 16 copies of the physical address.
func magic(address []byte) []byte {
	return slices.Concat(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(address, 16))
}

// send starts one wake. The list shows its result. It returns a refusal.
func (m *Memory) send(id string) string {
	if !slices.ContainsFunc(m.state.Computers, func(c Computer) bool { return c.ID == id }) {
		return "No remembered computer has this ID"
	}
	now := time.Now()
	if last := m.wakes[id]; last != nil && now.Sub(last.RequestedAt) < wakeAgain {
		return "A wake of this computer was requested less than five seconds ago"
	}
	attempt := &model.WakeResult{Result: model.WakeSent, RequestedAt: now}
	m.wakes[id] = attempt
	i := find(m.state.Computers, m.network.ID, id)
	if i < 0 || m.active == nil {
		m.finish(id, attempt, model.WakeWrongNetwork)
		return ""
	}
	target := m.state.Computers[i].Record
	if m.system.Send(m.network, target.Address) != nil {
		m.finish(id, attempt, model.WakeSendFailed)
		return ""
	}
	go m.wake(m.active, m.network, target, attempt)
	return ""
}

// wake waits for an answer. Only one that the computer gives now counts.
func (m *Memory) wake(ctx context.Context, n Network, target Record, attempt *model.WakeResult) {
	started := time.Now()
	result := model.WakeUnconfirmed
	if m.awaitAnswer(ctx, n, target) {
		result = model.WakeReachable
		if time.Since(started) < early {
			result = model.WakeAlready
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return // the next owner may already use the saved state
	}
	if result == model.WakeUnconfirmed && ctx.Err() != nil {
		result = model.WakeWrongNetwork
	}
	if result == model.WakeReachable && m.state.Keep(target.ID) {
		m.unsaved = m.save(m.state) != nil
	}
	m.finish(target.ID, attempt, result)
}

func (m *Memory) awaitAnswer(ctx context.Context, n Network, target Record) bool {
	ctx, cancel := context.WithTimeout(ctx, wakeTime)
	defer cancel()
	for {
		if slices.ContainsFunc(m.ask(ctx, n, []string{m.nameOf(n, target)}), func(r Record) bool { return r.ID == target.ID && r.Address == target.Address }) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(askAgain):
		}
	}
}

// nameOf returns the current name: the computer can be found under a new one
// while a wake waits for its answer.
func (m *Memory) nameOf(n Network, target Record) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := find(m.state.Computers, n.ID, target.ID); i >= 0 {
		return m.state.Computers[i].Name
	}
	return target.Name
}

// endWakes ends the wait for answers when the network is changed or not enabled
// any more. A resume of this computer does not end it.
func (m *Memory) endWakes() {
	if m.active != nil {
		m.deactivate()
	}
	m.active, m.deactivate = nil, nil
}

func (m *Memory) finish(id string, attempt *model.WakeResult, result string) {
	// The list may still hold the former value, so replace it.
	if m.wakes[id] == attempt {
		m.wakes[id] = &model.WakeResult{Result: result, RequestedAt: attempt.RequestedAt}
	}
	go m.system.Record(id, result)
}
