package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/history"
	"github.com/omry/snoozap/internal/model"
)

const (
	statusPage = iota
	probesPage
	historyPage
	computersPage
	pageCount
)

// draft is the configuration text in the editor. Nothing applies it but Ctrl+S.
type draft struct {
	state    string // loading, failed or editing; empty when the editor is closed
	text     string
	cursor   int    // byte offset in text
	revision string // the owner's revision that a save may replace
	check    bool   // the last save failed; read the owner's revision before another
}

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
	config                           draft
	history                          []history.Record
	historyState                     string // loading, failed or loaded; no other reply changes it
	computers                        model.WakeStatus
	computersState                   string // loading, failed or loaded
	computer                         string // the ID of the selected one
	turn                             int    // the latest request for the computers; other replies are old
	asking                           bool   // a list is on its way
	waking                           bool   // a change of the computers waits for its reply
	wakeMessage                      string // the last change of the computers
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
	case wakeReply:
		if v.list {
			m.asking = false
		}
		if m.page != computersPage {
			break
		}
		if v.turn == m.turn {
			m.listed(v)
			return m, m.repeat()
		}
		if v.list && !m.waking { // it held back the list of this page
			return m.askVisible()
		}
	case wakeTick:
		if int(v) != m.turn || m.page != computersPage {
			break
		}
		return m.askVisible()
	case configReply:
		m.busy = false
		m.loaded(v)
	case saveReply:
		m.busy = false
		m.saved(v)
	case tea.PasteMsg:
		if m.editing && m.normalSize() {
			m.addText(v.Content)
		} else if m.config.state == "editing" && !m.busy && m.normalSize() {
			m.insert(v.Content)
		}
	case tea.KeyPressMsg:
		key := v.String()
		if key == "ctrl+c" {
			return m.exit(nil)
		}
		if !m.normalSize() {
			if key == "q" && !m.editing && m.config.state == "" {
				return m.exit(nil)
			}
			return m, nil
		}
		if m.editing {
			return m.edit(key, v.Key().Text)
		}
		if m.config.state != "" {
			return m.editConfig(key, v.Key().Text)
		}
		if m.page == computersPage {
			if next, cmd, used := m.computersKey(key); used {
				return next, cmd
			}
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
		case "o":
			return m.openComputers()
		case "c":
			if !m.busy {
				m.busy, m.message, m.config = true, "", draft{state: "loading"}
				return m, m.loadConfig
			}
		case "tab":
			switch m.page + 1 {
			case historyPage:
				return m.loadHistory()
			case computersPage:
				return m.openComputers()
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

// editConfig handles keys in the configuration editor. Letters are text here.
// The draft is fixed while a request waits, so a reply always describes it.
func (m screen) editConfig(key, text string) (tea.Model, tea.Cmd) {
	d := &m.config
	if key == "esc" && (!m.busy || d.state != "editing") {
		m.config, m.message = draft{}, ""
		return m, nil
	}
	if key == "ctrl+r" && !m.busy && (d.check || d.state == "failed") {
		m.busy, m.message = true, "Reading the current configuration"
		return m, m.loadConfig
	}
	if m.busy || d.state != "editing" {
		return m, nil
	}
	start := strings.LastIndexByte(d.text[:d.cursor], '\n') + 1
	end := len(d.text)
	if n := strings.IndexByte(d.text[d.cursor:], '\n'); n >= 0 {
		end = d.cursor + n
	}
	_, before := utf8.DecodeLastRuneInString(d.text[:d.cursor])
	_, after := utf8.DecodeRuneInString(d.text[d.cursor:])
	switch key {
	case "ctrl+s":
		if d.check {
			m.message = "Ctrl+R first: read the current one"
			break
		}
		cfg, err := config.Parse(strings.NewReader(d.text))
		if err != nil {
			m.message = "Not saved: " + safe(err.Error())
			break
		}
		m.busy, m.message = true, "Saving"
		return m, m.save(cfg, d.revision)
	case "left":
		d.cursor -= before
	case "right":
		d.cursor += after
	case "home":
		d.cursor = start
	case "end":
		d.cursor = end
	case "up":
		d.moveLines(-1)
	case "down":
		d.moveLines(1)
	case "pgup":
		d.moveLines(-m.height / 2)
	case "pgdown":
		d.moveLines(m.height / 2)
	case "backspace":
		d.text = d.text[:d.cursor-before] + d.text[d.cursor:]
		d.cursor -= before
	case "delete":
		d.text = d.text[:d.cursor] + d.text[d.cursor+after:]
	case "enter":
		m.insert("\n")
	default:
		m.insert(text)
	}
	return m, nil
}

// moveLines keeps the column, counted in characters, where the line has it.
func (d *draft) moveLines(n int) {
	start := strings.LastIndexByte(d.text[:d.cursor], '\n') + 1
	column := utf8.RuneCountInString(d.text[start:d.cursor])
	for ; n < 0 && start > 0; n++ {
		start = strings.LastIndexByte(d.text[:start-1], '\n') + 1
	}
	for ; n > 0; n-- {
		next := strings.IndexByte(d.text[start:], '\n')
		if next < 0 {
			break
		}
		start += next + 1
	}
	for d.cursor = start; column > 0 && d.cursor < len(d.text) && d.text[d.cursor] != '\n'; column-- {
		_, size := utf8.DecodeRuneInString(d.text[d.cursor:])
		d.cursor += size
	}
}

func (m *screen) insert(s string) {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "  ").Replace(strings.ToValidUTF8(s, ""))
	s = strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	d := &m.config
	if len(d.text)+len(s) > config.MaxBytes {
		m.message = "Configuration is limited to 1 MiB"
		return
	}
	d.text = d.text[:d.cursor] + s + d.text[d.cursor:]
	d.cursor += len(s)
}

// loaded opens the editor, or compares the owner with a draft whose save failed.
func (m *screen) loaded(v configReply) {
	d := &m.config
	switch {
	case d.state == "editing" && v.err != nil:
		m.message = "Configuration unavailable; Ctrl+R"
	case d.state == "editing":
		d.revision, d.check = v.snapshot.ConfigurationRevision, false
		m.accept(v.snapshot)
		m.uncertain = false
		m.message = "Not saved; Ctrl+S replaces current"
		// With a configuration error, the active configuration is not the stored one.
		if cfg, err := config.Parse(strings.NewReader(d.text)); err == nil && v.snapshot.ConfigurationError == "" {
			if same, err := config.Export(cfg); err == nil && string(same) == v.text {
				m.config, m.message = draft{}, "Configuration saved"
			}
		}
	case d.state != "" && v.err != nil:
		d.state, m.message = "failed", ""
	case d.state != "":
		m.config, m.message = draft{state: "editing", text: v.text, revision: v.snapshot.ConfigurationRevision}, ""
	}
}

func (m *screen) saved(v saveReply) {
	switch {
	case v.err == nil && v.snapshot.SchemaVersion == 1:
		m.accept(v.snapshot)
		m.uncertain = false
		m.config, m.message = draft{}, "Configuration saved"
	case errors.Is(v.err, model.ErrConfigurationChanged):
		m.config.check, m.message = true, "Not saved: it changed; Ctrl+R"
	default:
		m.config.check, m.uncertain, m.message = true, true, "Save unconfirmed; Ctrl+R checks"
	}
}

func (m screen) change(c model.Command) (tea.Model, tea.Cmd) {
	m.busy, m.message = true, "Change pending"
	if !m.waking {
		m.wakeMessage = ""
	}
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

// openComputers is the only way to enter the page. It never shows an old list.
func (m screen) openComputers() (tea.Model, tea.Cmd) {
	m.page, m.offset, m.waking, m.wakeMessage = computersPage, 0, false, ""
	m.computers, m.computersState = model.WakeStatus{}, "loading"
	return m.askList()
}

// A new turn makes every earlier request and its repetition old, so one list
// at most repeats. The owner serves few connections, so no second list starts
// while one is on its way: the old reply starts the new list.
func (m screen) askList() (tea.Model, tea.Cmd) {
	m.turn++
	if m.asking {
		return m, nil
	}
	m.asking = true
	return m, m.wake(model.WakeRequest{Action: "list"})
}

// askVisible only repeats its timer while an editor or a small window hides the page.
func (m screen) askVisible() (tea.Model, tea.Cmd) {
	if m.config.state != "" || !m.normalSize() {
		return m, m.repeat()
	}
	return m.askList()
}
func (m screen) repeat() tea.Cmd {
	turn := m.turn
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return wakeTick(turn) })
}
func (m *screen) listed(v wakeReply) {
	changed := m.waking
	m.waking = false
	if v.err != nil {
		m.computers, m.computersState = model.WakeStatus{}, "failed"
		if changed {
			m.wakeMessage = "Not confirmed; check the list"
		}
		return
	}
	m.computers, m.computersState = v.value, "loaded"
	if changed {
		m.wakeMessage = safe(v.value.Failure)
	}
	// A computer remembered on two networks is one row, with the state on this network.
	m.computers.Computers = nil
	for _, c := range v.value.Computers {
		i := slices.IndexFunc(m.computers.Computers, func(o model.WakeComputer) bool { return o.ID == c.ID })
		if i < 0 {
			m.computers.Computers = append(m.computers.Computers, c)
		} else if m.computers.Computers[i].State == "unavailable" {
			m.computers.Computers[i] = c
		}
	}
	if m.selected() < 0 && len(v.value.Computers) > 0 {
		m.computer = v.value.Computers[0].ID
	}
}
func (m screen) selected() int {
	return slices.IndexFunc(m.computers.Computers, func(c model.WakeComputer) bool { return c.ID == m.computer })
}

// computersKey handles the keys that have their own meaning on the page.
func (m screen) computersKey(key string) (tea.Model, tea.Cmd, bool) {
	onOff := map[bool]string{true: "-off", false: "-on"}
	i, r := m.selected(), model.WakeRequest{}
	switch key {
	case "up", "k", "down", "j":
		step := 1
		if key == "up" || key == "k" {
			step = -1
		}
		if i >= 0 {
			m.computer = m.computers.Computers[max(0, min(len(m.computers.Computers)-1, i+step))].ID
		}
		return m, nil, true
	case "enter", "e", "x":
		r.Action = map[string]string{"enter": "send", "e": "keep", "x": "forget"}[key]
		if i >= 0 {
			r.ID = m.computer
		}
	case "n":
		r.Action = "network" + onOff[m.computers.Enabled]
	case "m":
		r.Action = "allow" + onOff[m.computers.Allowed]
	default:
		return m, nil, false
	}
	if m.waking || m.computersState != "loaded" || !r.Valid() {
		return m, nil, true
	}
	m.waking, m.wakeMessage = true, "Change pending"
	if !m.busy { // an older result must not look like the result of this change
		m.message = ""
	}
	m.turn++
	return m, m.wake(r), true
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
