package tui

import (
	"fmt"
	"strings"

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
	if m.message != "" && !m.uncertain {
		extra = append(extra, m.message)
	}
	extra = append(extra, "Status / limitations")
	var rows []string
	for _, l := range s.Limitations {
		rows = append(rows, safe(l))
	}
	exit := "q detach"
	if m.foreground {
		exit = "q stop/release"
	}
	if m.uncertain {
		lines = append(lines, "State not confirmed; r refresh")
	}
	footer := exit + " | r refresh"
	if full := footer + " | up/down"; ansi.StringWidth(full) <= m.width {
		footer = full
	}
	extra = extra[:min(len(extra), max(0, m.height-len(lines)-2))]
	lines = append(lines, extra...)
	capacity := max(0, m.height-len(lines)-1)
	start := min(m.offset, len(rows))
	lines = append(lines, rows[start:min(len(rows), start+capacity)]...)
	lines = append(lines, footer)
	// Clip by terminal cell width, not bytes; wide/combining characters cannot
	// push output outside the viewport. Very small terminals show a resize hint.
	if !m.normalSize() {
		lines = []string{"Resize to at least 32x10", exit + " | Ctrl+C exits"}
	}
	for n := range lines {
		lines[n] = ansi.Truncate(lines[n], max(1, m.width), "")
	}
	lines = lines[:min(len(lines), max(1, m.height))]
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	return v
}
