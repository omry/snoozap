package tui

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/omry/snoozap/internal/history"
	"github.com/omry/snoozap/internal/model"
)

const (
	statusPage = iota
	probesPage
	historyPage
	pageCount
)

const durationLabel = "Stay awake for: "

type screen struct {
	ctx                              context.Context
	service                          model.Service
	stop                             func()
	size                             func() (int, int, error)
	updates                          <-chan model.Snapshot
	snapshot                         model.Snapshot
	width, height, offset, page      int
	connected, busy, uncertain, quit bool
	foreground, editing              bool
	duration, message                string
	history                          []history.Record
	historyState                     string // loading, failed or loaded; no other reply changes it
	err                              error
}
type sizeCheck struct{ width, height int }
type historyReply struct {
	value history.Snapshot
	err   error
}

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
			m.message = "Change confirmed"
			if v.refresh {
				m.message = "Observed state refreshed"
			}
		}
	case historyReply:
		// Only this reply clears busy, so no second load can be outstanding.
		m.busy = false
		if m.page != historyPage {
			break // the user left; the next entry starts a new load
		}
		m.historyState = "failed"
		if v.err == nil && v.value.SchemaVersion == 1 {
			m.history, m.historyState = v.value.Records, "loaded"
		}
	case tea.PasteMsg:
		if m.editing && m.normalSize() {
			m.addText(v.Content)
		}
	case tea.KeyPressMsg:
		key := v.String()
		if key == "ctrl+c" {
			return m.exit(nil)
		}
		if !m.normalSize() {
			if key == "q" && !m.editing {
				return m.exit(nil)
			}
			return m, nil
		}
		if m.editing {
			return m.edit(key, v.Key().Text)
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
		case "p":
			m.page, m.offset = probesPage, 0
		case "h":
			return m.loadHistory()
		case "tab":
			if m.page+1 == historyPage {
				return m.loadHistory()
			}
			m.page, m.offset = (m.page+1)%pageCount, 0
		case "w", "t", "a", "s":
			if !m.connected || m.busy || m.uncertain {
				break
			}
			if key == "t" {
				m.editing, m.duration, m.message = true, "", ""
				break
			}
			return m.change(model.Command{Operation: "mode", Mode: map[string]model.Mode{"w": model.Awake, "a": model.Auto, "s": model.AllowSleep}[key]})
		}
	}
	return m, nil
}

// edit handles keys during timer entry. Shortcut letters are text here.
func (m screen) edit(key, text string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc":
		m.editing, m.message = false, ""
	case "backspace":
		_, n := utf8.DecodeLastRuneInString(m.duration)
		m.duration = m.duration[:len(m.duration)-n]
	case "enter":
		d, err := time.ParseDuration(m.duration)
		switch {
		case ansi.StringWidth(durationLabel+m.duration) > m.width:
			m.message = "Resize to see full duration"
		case err != nil || d <= 0:
			m.message = "Use a duration like 15m or 1h"
		default:
			m.editing = false
			return m.change(model.Command{Operation: "mode", Mode: model.Awake, Duration: d})
		}
	default:
		m.addText(text)
	}
	return m, nil
}

func (m *screen) addText(s string) {
	for _, r := range s {
		if unicode.IsPrint(r) && len(m.duration)+utf8.RuneLen(r) <= 64 {
			m.duration += string(r)
		}
	}
}

func (m screen) change(c model.Command) (tea.Model, tea.Cmd) {
	m.busy, m.message = true, "Change pending"
	return m, m.command(c, false)
}

// loadHistory is the only way to enter History. It never shows old records.
func (m screen) loadHistory() (tea.Model, tea.Cmd) {
	if m.busy {
		return m, nil
	}
	m.busy, m.page, m.offset, m.history, m.historyState = true, historyPage, 0, nil, "loading"
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		value, err := m.service.History(ctx)
		return historyReply{value, err}
	}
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
		m.offset = min(m.offset, max(0, m.rows()-1)) // the probe list can shrink
	}
}
func (m screen) exit(err error) (tea.Model, tea.Cmd) {
	m.quit, m.err = err == nil, err
	m.stop()
	return m, tea.Quit
}
func (m screen) rows() int {
	switch m.page {
	case probesPage:
		return len(m.snapshot.Probes)
	case historyPage:
		return 2 * len(m.history)
	}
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
