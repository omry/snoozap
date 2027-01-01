package tui

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/omry/snoozap/internal/model"
)

type screen struct {
	ctx                              context.Context
	service                          model.Service
	stop                             func()
	size                             func() (int, int, error)
	updates                          <-chan model.Snapshot
	snapshot                         model.Snapshot
	width, height, offset            int
	connected, busy, uncertain, quit bool
	foreground                       bool
	message                          string
	err                              error
}
type sizeCheck struct{ width, height int }

func (m screen) Init() tea.Cmd { return tea.Batch(m.subscribe, m.pollSize()) }

func (m screen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(v.Width, v.Height)
	case sizeCheck:
		if v.width > 0 && v.height > 0 && (v.width != m.width || v.height != m.height) {
			return m, tea.Batch(m.pollSize(), func() tea.Msg {
				return tea.WindowSizeMsg{Width: v.width, Height: v.height}
			})
		}
		return m, m.pollSize()
	case stream:
		if errors.Is(v.err, model.ErrStopped) {
			return m.exit(nil) // another client stopped this runtime first
		}
		if v.err != nil {
			return m.exit(v.err)
		}
		m.updates = v.updates
		return m, m.receive
	case observed:
		if !v.ok {
			if m.ctx.Err() != nil {
				return m.exit(nil)
			}
			ctx, cancel := context.WithTimeout(m.ctx, time.Second)
			_, err := m.service.Snapshot(ctx)
			cancel()
			if errors.Is(err, model.ErrStopped) {
				return m.exit(nil)
			}
			return m.exit(errors.Join(errors.New("Owner disconnected; protection is unconfirmed"), err))
		}
		if v.snapshot.SchemaVersion != 1 {
			return m.exit(errors.New("Invalid owner snapshot"))
		}
		m.accept(v.snapshot)
		return m, m.receive
	case reply:
		m.busy = false
		if v.err != nil || v.snapshot.SchemaVersion != 1 || v.refresh && m.connected && v.snapshot.Sequence < m.snapshot.Sequence {
			m.uncertain = true
		} else {
			m.accept(v.snapshot)
			m.uncertain = false
			m.message = "Observed state refreshed"
		}
	case tea.KeyPressMsg:
		key := v.String()
		if key == "ctrl+c" {
			return m.exit(nil)
		}
		if !m.normalSize() {
			if key == "q" {
				return m.exit(nil)
			}
			return m, nil
		}
		switch key {
		case "q":
			return m.exit(nil)
		case "up", "k":
			m.offset = max(0, m.offset-1)
		case "down", "j":
			m.offset = min(max(0, m.rows()-1), m.offset+1)
		case "r":
			if !m.busy {
				m.busy = true
				return m, m.command(model.Command{}, true)
			}
		}
	}
	return m, nil
}

func (m screen) normalSize() bool { return m.width >= 32 && m.height >= 10 }

func (m *screen) resize(width, height int) {
	width, height = max(1, width), max(1, height)
	if m.width != width || m.height != height {
		m.width, m.height = width, height
		m.offset = 0
	}
}

func (m screen) pollSize() tea.Cmd {
	if m.size == nil {
		return nil
	}
	return func() tea.Msg {
		timer := time.NewTimer(100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-m.ctx.Done():
			return nil
		case <-timer.C:
		}
		width, height, err := m.size()
		if err != nil {
			return sizeCheck{}
		}
		return sizeCheck{width: width, height: height}
	}
}

func (m *screen) accept(s model.Snapshot) {
	if s.SchemaVersion == 1 && (!m.connected || s.Sequence >= m.snapshot.Sequence) {
		m.snapshot, m.connected = s, true
	}
}
func (m screen) exit(err error) (tea.Model, tea.Cmd) {
	m.quit, m.err = err == nil, err
	m.stop()
	return m, tea.Quit
}
func (m screen) rows() int {
	return len(m.snapshot.Limitations)
}

// External text is bounded and strips terminal controls, including OSC/CSI
// introducers. Layout is added separately and is never supplied by the owner.
func safe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			r = ' '
		}
		b.WriteRune(r)
		if b.Len() >= 240 {
			break
		}
	}
	return b.String()
}
