package tui

import (
	"fmt"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/omry/snoozap/internal/model"
)

func (m screen) View() tea.View {
	s := m.snapshot
	title, reason := "Activity unconfirmed", safe(s.Reason)
	if !m.connected {
		title, reason = "Owner unavailable", "Protection is unconfirmed"
	} else {
		switch {
		case s.NativeError != "":
			title = "Sleep prevention failed"
		case s.Battery.Blocked:
			title, reason = "Sleep prevention paused", safe(s.Battery.Reason)
		case s.Hold.OSAccepted && s.NativeRequestAccepted && s.NativeRequestActive && s.Hold.Requested:
			title = "Keeping awake"
			if s.Mode == model.Auto && s.Activity == model.Unknown {
				reason = "Activity unconfirmed; retained or startup protection applied. " + reason
			}
		case s.DesiredHold || s.Hold.Requested:
			title, reason = "Protection unconfirmed", "Sleep-prevention request is not accepted"
		case s.Mode == model.AllowSleep || s.Activity != model.Unknown && s.ConfigurationError == "":
			title = "Normal sleep allowed"
		}
	}
	if m.uncertain {
		title = "Protection unconfirmed"
	}
	selected := "Mode unavailable"
	if m.connected {
		selected = "Selected: " + safe(string(s.Mode))
		if s.Deadline != nil {
			seconds := max(int64(0), (s.RemainingMS+999)/1000)
			full := fmt.Sprintf("%s | %dm %02ds remaining; then Auto", selected, seconds/60, seconds%60)
			if minutes := (seconds + 59) / 60; ansi.StringWidth(full) <= m.width {
				selected = full
			} else if minutes > 99999 {
				selected += " | >99999m"
			} else {
				selected += fmt.Sprintf(" | %dm", minutes)
			}
		}
	}
	// These lines always stay visible. The extra lines yield first.
	if heading := "SnooZap | " + title; ansi.StringWidth(heading) <= m.width {
		title = heading
	}
	lines := []string{title}
	if m.connected && s.NativeError != "" {
		lines = append(lines, "Native failure: "+safe(s.NativeError))
	}
	if m.connected && s.ConfigurationError != "" {
		lines = append(lines, "Configuration: "+safe(s.ConfigurationError))
	}
	lines = append(lines, selected)
	request := "No owner observation yet"
	if m.connected {
		request = "No accepted sleep-prevention request"
		if s.Hold.OSAccepted && s.NativeRequestAccepted && s.NativeRequestActive && s.Hold.Requested {
			request = "OS accepted the request; Sleep and lid policies still apply"
		} else if s.NativeRequestActive {
			request = "Earlier request is still active"
		}
	}
	if m.uncertain && m.connected {
		request = "Last observed: " + request
	}
	extra := []string{reason, request, fmt.Sprintf("Activity: %s | Monitoring: %t | Battery: %s", safe(string(s.Activity)), s.Monitoring, safe(s.Battery.Source))}
	if m.message != "" && !m.uncertain && !m.editing {
		extra = append(extra, m.message)
	}
	var rows []string
	switch m.page {
	case probesPage:
		extra = append(extra, "Probes")
		for _, p := range s.Probes {
			rows = append(rows, strings.TrimSpace(fmt.Sprintf("%s: %s %s", safe(p.ID), safe(string(p.State)), safe(p.ErrorCode))))
		}
	case historyPage:
		extra = append(extra, "History, newest first")
		switch {
		case m.historyState == "loading":
			rows = []string{"History loading"}
		case m.historyState == "failed":
			rows = []string{"History unavailable; h retry"}
		case len(m.history) == 0:
			rows = []string{"History empty"}
		}
		for n := len(m.history) - 1; n >= 0; n-- {
			r := m.history[n]
			detail := fmt.Sprintf("  %d ms", r.DurationMS)
			if r.StatusCode != 0 {
				detail += fmt.Sprintf(" | HTTP %d", r.StatusCode)
			}
			rows = append(rows, strings.TrimSpace(fmt.Sprintf("%s %s %s %s", r.Time.Local().Format("15:04:05"), safe(r.Operation), safe(r.Result), safe(r.ProbeID))), detail)
		}
	default:
		extra = append(extra, "Status / limitations")
		for _, l := range s.Limitations {
			rows = append(rows, safe(l))
		}
	}
	exit := "q detach"
	if m.foreground {
		exit = "q stop/release"
	}
	if m.uncertain && m.config.state == "" {
		lines = append(lines, "Mode changes locked; r refresh")
	}
	pages := "c config | p/h/Tab | r refresh"
	if full := pages + " | up/down"; ansi.StringWidth(full) <= m.width {
		pages = full
	}
	footer := []string{"s releases hold; no Sleep cmd", "w stay awake | t timed | a auto", "s allow sleep | " + exit, pages}
	if m.editing {
		footer = []string{durationLabel + safe(m.duration), "Enter confirms | Esc cancels"}
		if m.message != "" {
			footer = append([]string{m.message}, footer...)
		}
	}
	if m.config.state != "" {
		extra, rows, footer = []string{"Configuration editor"}, nil, []string{"Ctrl+S save | Esc cancel"}
		if m.config.state != "editing" {
			rows = []string{map[string]string{"loading": "Configuration loading", "failed": "Unavailable; Ctrl+R retry"}[m.config.state]}
			footer = []string{"Esc cancel"}
		}
		if m.message != "" {
			text := strings.Split(ansi.Wrap(m.message, m.width, ""), "\n")
			footer = append(text[:min(2, len(text))], footer...)
		}
	}
	extra = extra[:min(len(extra), max(0, m.height-len(lines)-len(footer)-1))]
	lines = append(lines, extra...)
	capacity := max(0, m.height-len(lines)-len(footer))
	start := min(m.offset, len(rows))
	var cursor *tea.Cursor
	if m.config.state != "" {
		start = 0 // the offset belongs to the page behind the editor
	}
	if m.config.state == "editing" {
		var x, y int
		rows, x, y = m.config.view(m.width, capacity)
		cursor = tea.NewCursor(x, len(lines)+y)
	}
	lines = append(lines, rows[start:min(len(rows), start+capacity)]...)
	lines = append(lines, footer...)
	// Clip by terminal cell width, not bytes; wide/combining characters cannot
	// push output outside the viewport. Very small terminals show a resize hint.
	if !m.normalSize() {
		lines = []string{"Resize to at least 32x10", exit + " | Ctrl+C exits"}
		if m.editing {
			lines = []string{"Resize to continue timer entry", "Draft kept | Ctrl+C exits"}
		} else if m.config.state != "" {
			lines, cursor = []string{"Resize to continue editing", "Draft kept | Ctrl+C exits"}, nil
		}
	}
	for n := range lines {
		lines[n] = ansi.Truncate(lines[n], max(1, m.width), "")
	}
	lines = lines[:min(len(lines), max(1, m.height))]
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.Cursor = cursor
	return v
}

// view returns the draft lines around the cursor and the cursor's cell.
func (d draft) view(width, height int) (rows []string, x, y int) {
	top := strings.LastIndexByte(d.text[:d.cursor], '\n') + 1
	prefix := visible(d.text[top:d.cursor])
	before := ansi.StringWidth(prefix)
	for ; top > 0 && y < height/2; y++ {
		top = strings.LastIndexByte(d.text[:top-1], '\n') + 1
	}
	left := max(0, before-width+1)
	if ansi.StringWidth(ansi.Cut(prefix, left, before)) > before-left {
		left++ // the cut would keep a wide character that starts one cell earlier
	}
	for text, more := d.text[top:], true; more && len(rows) < height; {
		var line string
		line, text, more = strings.Cut(text, "\n")
		line = ansi.Cut(visible(line), left, left+width)
		// Some characters use no cell, so a limit on cells does not limit bytes.
		rows = append(rows, strings.ToValidUTF8(line[:min(len(line), 4*width)], ""))
	}
	return rows, before - left, y
}

// visible marks characters that a terminal would hide or act on. It also marks
// each character that joins the one before it: terminals differ in the cells
// that they use for such a pair, and the cursor must stop at each character.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.M, unicode.Zl, unicode.Zp) ||
			strings.ContainsRune("\u0e33\u0eb3\uff9e\uff9f", r) || r >= 0x1f3fb && r <= 0x1f3ff || r >= 0x1f1e6 && r <= 0x1f1ff {
			return '\ufffd'
		}
		return r
	}, s)
}
