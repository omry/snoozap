package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/engine"
	"github.com/omry/snoozap/internal/history"
	"github.com/omry/snoozap/internal/model"
)

type fakeService struct {
	model.Service
	snapshot      model.Snapshot
	commands      []model.Command
	err           error
	closeErr      error
	closed        atomic.Int32
	snapshotCalls atomic.Int32
	records       []history.Record
	historyCalls  int
	wakes         []model.WakeRequest
	computers     model.WakeStatus
	wakeErr       error
	ready         chan struct{}
	updates       chan model.Snapshot
	closedCh      chan struct{}
	closedOnce    sync.Once
}

func (s *fakeService) Snapshot(context.Context) (model.Snapshot, error) {
	s.snapshotCalls.Add(1)
	return s.snapshot, s.err
}
func (s *fakeService) Execute(_ context.Context, c model.Command) (model.Snapshot, error) {
	s.commands = append(s.commands, c)
	return s.snapshot, s.err
}
func (s *fakeService) History(context.Context) (history.Snapshot, error) {
	s.historyCalls++
	return history.Snapshot{SchemaVersion: 1, Records: s.records}, s.err
}
func (s *fakeService) Wake(ctx context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	if _, limited := ctx.Deadline(); !limited {
		return model.WakeStatus{}, errors.New("no time limit")
	}
	s.wakes = append(s.wakes, r)
	return s.computers, s.wakeErr
}
func (s *fakeService) Close(ctx context.Context) error {
	s.closed.Add(1)
	err := s.closeErr
	if s.Service != nil {
		err = errors.Join(err, s.Service.Close(ctx))
	}
	if s.closedCh != nil {
		s.closedOnce.Do(func() { close(s.closedCh) })
	}
	return err
}
func (s *fakeService) Subscribe(context.Context) (<-chan model.Snapshot, error) {
	if s.ready != nil {
		close(s.ready)
	}
	return s.updates, s.err
}
func fresh() screen {
	return screen{ctx: context.Background(), service: &fakeService{snapshot: model.Snapshot{SchemaVersion: 1, Sequence: 1}}, stop: func() {}, width: 100, height: 24}
}
func update(m screen, msg tea.Msg) (screen, tea.Cmd) {
	result, cmd := m.Update(msg)
	return result.(screen), cmd
}
func key(s string) tea.KeyPressMsg {
	k := tea.Key{Text: s}
	if len(s) == 1 {
		k.Code = rune(s[0])
	} else {
		k.Code = map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "backspace": tea.KeyBackspace, "tab": tea.KeyTab, "up": tea.KeyUp, "down": tea.KeyDown}[s]
		k.Text = ""
	}
	return tea.KeyPressMsg(k)
}

func TestObservedProtectionAndSharedSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      model.Snapshot
		want   string
		reject bool
	}{
		{"unaccepted", model.Snapshot{SchemaVersion: 1, DesiredHold: true, Hold: model.Hold{Requested: true}}, "Protection unconfirmed", true},
		{"failed", model.Snapshot{SchemaVersion: 1, NativeError: "denied", Mode: model.Awake}, "Sleep prevention failed", true},
		{"battery", model.Snapshot{SchemaVersion: 1, Battery: model.Battery{Blocked: true, Reason: "cutoff"}}, "Sleep prevention paused", true},
		{"unknown", model.Snapshot{SchemaVersion: 1, Activity: model.Unknown, Mode: model.Auto}, "Activity unconfirmed", true},
		{"accepted", model.Snapshot{SchemaVersion: 1, NativeRequestActive: true, NativeRequestAccepted: true, Hold: model.Hold{Requested: true, OSAccepted: true}}, "Keeping awake", false},
		{"allow", model.Snapshot{SchemaVersion: 1, Mode: model.AllowSleep}, "Normal sleep allowed", true},
		{"release failed", model.Snapshot{SchemaVersion: 1, Mode: model.AllowSleep, NativeRequestActive: true, NativeError: "denied"}, "Earlier request is still active", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fresh()
			m, _ = update(m, observed{tc.s, true})
			v := m.View().Content
			if !strings.Contains(v, tc.want) || tc.reject && strings.Contains(v, "Keeping awake") {
				t.Fatal(v)
			}
		})
	}
	m := fresh()
	deadline := time.Now().Add(time.Minute)
	s := model.Snapshot{SchemaVersion: 1, Sequence: 4, Mode: model.Awake, Deadline: &deadline, RemainingMS: 61000, Reason: "manual", Probes: []model.ProbeStatus{{ID: "one", State: model.Unknown}}}
	m, _ = update(m, observed{s, true})
	if m.snapshot.Sequence != 4 || m.snapshot.Probes[0].State != model.Unknown || !strings.Contains(m.View().Content, "1m 01s remaining; then Auto") {
		t.Fatal(m.View().Content)
	}
	m, _ = update(m, observed{model.Snapshot{SchemaVersion: 1, Sequence: 3, Mode: model.Auto}, true})
	if m.snapshot.Mode != model.Awake {
		t.Fatal("stale observation replaced state")
	}
}

// held is an accepted state of one owner. Each mode has its own hold result.
func held(sequence uint64, mode model.Mode) model.Snapshot {
	on := mode == model.Awake
	s := model.Snapshot{SchemaVersion: 1, Sequence: sequence, Mode: mode, NativeRequestActive: on, NativeRequestAccepted: on, Hold: model.Hold{Requested: on, OSAccepted: on},
		Limitations: []string{"a limitation"}, Probes: []model.ProbeStatus{{ID: "a-probe", State: model.Inactive}}}
	if on {
		deadline := time.Now().Add(time.Hour)
		s.Deadline, s.RemainingMS = &deadline, 3600000
	}
	return s
}

// open shows one page through its own key.
func open(t *testing.T, m screen, page int) screen {
	t.Helper()
	var cmd tea.Cmd
	if page == probesPage {
		m, _ = update(m, key("p"))
	} else if page == historyPage {
		if m, cmd = update(m, key("h")); cmd == nil {
			t.Fatal("History was not requested")
		}
		m, _ = update(m, cmd())
	} else if page == computersPage {
		m, cmd = update(m, key("o"))
		m, _ = update(m, cmd())
	}
	if m.page != page || m.busy {
		t.Fatal("page did not open", page, m.page, m.busy)
	}
	return m
}

const desk, laptop, id3 = "ABCDEFGHIJKLMNOPQRSTUVWXY2", "ABCDEFGHIJKLMNOPQRSTUVWXY3", "ABCDEFGHIJKLMNOPQRSTUVWXY4"

func TestComputersPageShowsTheListAndSendsItsKeys(t *testing.T) {
	m := fresh()
	s := m.service.(*fakeService)
	m, _ = update(m, observed{held(1, model.Auto), true})
	s.computers = model.WakeStatus{Network: "Ho\ame", Reason: "a\areason", Enabled: true, Full: true, Computers: []model.WakeComputer{
		{ID: desk, Name: "DESK\x1b]0;x\a", State: "not-seen", Kept: true, OtherAddress: "02-00-5e-10-00-02"}, {ID: laptop, Name: "LAPTOP", State: "answers"}, {ID: id3, Name: "OLD", State: "unavailable"}}}
	m, cmd := update(m, key("o"))
	if v := m.View().Content; !strings.Contains(v, "Computers loading") || strings.Contains(v, "DESK") || !strings.Contains(v, "n network ? | m this PC ?") {
		t.Fatal(v)
	}
	for _, k := range []string{"enter", "n"} {
		if _, early := update(m, key(k)); early != nil {
			t.Fatal("a change was sent before the list arrived")
		}
	}
	m, _ = update(m, cmd())
	for _, text := range []string{"a reason", "The list is full", "Computers on Ho me", "its name is announced. Any device on the network can", "> DESK ]0;x : not seen, kept\n  New address; x forgets the old\n  LAPTOP: answers\n  OLD: unavailable now\n", "n network on | m this PC off"} {
		if v := m.View().Content; !strings.Contains(v, text) || strings.Contains(v, "asleep") || strings.Contains(v, "\a") {
			t.Fatalf("%q is not in %s", text, v)
		}
	}
	s.wakes = nil
	for _, step := range []struct {
		key  string
		want model.WakeRequest
	}{
		{"enter", model.WakeRequest{Action: "send", ID: desk}}, {"down", model.WakeRequest{}}, {"e", model.WakeRequest{Action: "keep", ID: laptop}},
		{"j", model.WakeRequest{}}, {"down", model.WakeRequest{}}, {"x", model.WakeRequest{Action: "forget", ID: id3}}, {"k", model.WakeRequest{}}, {"up", model.WakeRequest{}}, {"up", model.WakeRequest{}},
		{"n", model.WakeRequest{Action: "network-off"}}, {"m", model.WakeRequest{Action: "allow-on"}}, {"enter", model.WakeRequest{Action: "send", ID: desk}},
	} {
		s.wakes = nil
		m, cmd = update(m, key(step.key))
		if step.want.Action == "" {
			if cmd != nil {
				t.Fatal(step.key, "sent a request")
			}
			continue
		}
		// A second change waits for the reply of the first one.
		if next, again := update(m, key("e")); again != nil || !strings.Contains(next.View().Content, "Change pending") {
			t.Fatal("a second request was sent, or nothing says why it was not")
		}
		m, _ = update(m, cmd())
		if !slices.Equal(s.wakes, []model.WakeRequest{step.want}) || len(s.commands) != 0 {
			t.Fatal(step.key, s.wakes, s.commands)
		}
	}
	// The selection follows its computer, also when the list changes.
	s.computers.Computers = []model.WakeComputer{{ID: laptop, Name: "LAPTOP"}, {ID: desk, Name: "DESK"}}
	m, cmd = update(m, wakeTick(m.turn))
	if m, _ = update(m, cmd()); !strings.Contains(m.View().Content, "> DESK") {
		t.Fatal(m.View().Content)
	}
	s.computers.Computers, s.computers.Failure = s.computers.Computers[:1], "ref\aused"
	m, cmd = update(m, key("x"))
	if m, _ = update(m, cmd()); !strings.Contains(m.View().Content, "> LAPTOP") || !strings.Contains(m.View().Content, "ref used") {
		t.Fatal(m.View().Content)
	}
	s.computers.Computers = nil
	m, cmd = update(m, wakeTick(m.turn))
	if m, _ = update(m, cmd()); !strings.Contains(m.View().Content, "No computers remembered") {
		t.Fatal(m.View().Content)
	}
	if _, cmd = update(m, key("enter")); cmd != nil {
		t.Fatal("a wake was sent without a computer")
	}
}

// A computer that is remembered on two networks is one row.
func TestComputerOnTwoNetworksIsOneRow(t *testing.T) {
	m := fresh()
	m.service.(*fakeService).computers = model.WakeStatus{Network: "Home", Computers: []model.WakeComputer{{ID: desk, Name: "OLD", State: "unavailable"}, {ID: desk, Name: "DESK", State: "answers"}, {ID: desk, Name: "OLD", State: "unavailable"}, {ID: laptop, Name: "LAPTOP", State: "not-seen"}}}
	m = open(t, m, computersPage)
	if v := m.View().Content; !strings.Contains(v, "> DESK: answers\n  LAPTOP: not seen\n") || strings.Contains(v, "OLD") {
		t.Fatal(v)
	}
	if m, _ = update(m, key("down")); !strings.Contains(m.View().Content, "  DESK: answers\n> LAPTOP: not seen\n") {
		t.Fatal(m.View().Content)
	}
	m.width, m.computers.Computers[0].Name, m.computers.Computers[0].Kept = 32, "living-room-media-computer-upstairs", true
	if v := m.View().Content; !strings.Contains(v, "  living-room-me…: answers, kept\n") {
		t.Fatal(v)
	}
}

// A refusal belongs to the page, not to an editor or an uncertain mode change.
func TestWakeRefusalIsShownOnlyOnItsPage(t *testing.T) {
	m := fresh()
	s := m.service.(*fakeService)
	s.computers = model.WakeStatus{Reason: "a reason", Computers: []model.WakeComputer{{ID: desk, Name: "DESK"}}}
	m = open(t, m, computersPage)
	m.width, m.height, m.uncertain = 32, 10, true
	s.computers.Failure = "refused"
	m, cmd := update(m, key("enter"))
	for _, k := range []string{"c", "t"} {
		m := m
		m.uncertain = false
		m, _ = update(m, key(k))
		m, _ = update(m, cmd())
		if v := m.View().Content; k == "c" && strings.Contains(v, "refused") || strings.Contains(m.message, "refused") {
			t.Fatal(k, v)
		}
	}
	m, _ = update(m, cmd())
	if v := m.View().Content; !strings.Contains(v, "refused\na reason\n> DESK") {
		t.Fatal(v)
	}
	m.width, m.height, m.uncertain, m.message, m.wakeMessage = 80, 24, false, "Change confirmed", "a reason"
	if v := m.View().Content; !strings.Contains(v, "a reason\nChange confirmed\n") || strings.Count(v, "a reason") != 1 || strings.Index(v, "a reason") > strings.Index(v, "Activity: ") {
		t.Fatal(v)
	}
}

// An older result never stands beside the result of a newer change.
func TestModeAndComputerMessagesReplaceEachOther(t *testing.T) {
	m := fresh()
	s := m.service.(*fakeService)
	s.computers.Computers = []model.WakeComputer{{ID: desk, Name: "DESK"}}
	m, _ = update(m, observed{held(1, model.Auto), true})
	m = open(t, m, computersPage)
	m.message = "Change confirmed"
	s.computers.Failure = "refused"
	m, cmd := update(m, key("m"))
	if v := m.View().Content; !strings.Contains(v, "Change pending") || strings.Contains(v, "Change confirmed") {
		t.Fatal(v)
	}
	busy := m
	busy.waking, busy.busy, busy.message = false, true, "Change pending"
	if busy, _ = update(busy, key("m")); busy.message == "" {
		t.Fatal("the message of a waiting mode change was lost")
	}
	m, _ = update(m, cmd())
	if v := m.View().Content; !strings.Contains(v, "refused") || strings.Contains(v, "Change confirmed") {
		t.Fatal(v)
	}
	if next, _ := update(m, key("w")); !next.busy || strings.Contains(next.View().Content, "refused") {
		t.Fatal(next.View().Content)
	}
	m.waking, m.wakeMessage = true, "Change pending"
	if next, _ := update(m, key("w")); next.wakeMessage == "" {
		t.Fatal("the message of a waiting computer change was lost")
	}
}

func TestEveryWakeResultIsDistinctAndClaimsNoCause(t *testing.T) {
	shown := map[string]bool{}
	for _, result := range []string{model.WakeSent, model.WakeAlready, model.WakeReachable, model.WakeUnconfirmed, model.WakeSendFailed, model.WakeWrongNetwork} {
		m := fresh()
		m.width = 32
		m.service.(*fakeService).computers.Computers = []model.WakeComputer{{ID: desk, Name: "DESK", Wake: &model.WakeResult{Result: result}}}
		m = open(t, m, computersPage)
		_, text, _ := strings.Cut(m.View().Content, "  Wake: ")
		text, _, _ = strings.Cut(text, "\n")
		if text == "" || shown[text] || strings.Contains(text, "woke") || ansi.StringWidth("  Wake: "+text) > 32 || text != wakeText[result] {
			t.Error(result, text)
		}
		shown[text] = true
	}
}

// Only the page that is shown asks, one request at a time.
func TestComputersPageAsksOnlyWhileItIsShown(t *testing.T) {
	m := fresh()
	s := m.service.(*fakeService)
	m, _ = update(m, observed{held(1, model.Auto), true})
	s.computers.Reason, s.computers.Computers = "a reason", []model.WakeComputer{{ID: desk, Name: "DESK"}}
	// Tab opens the page in the same way as its key.
	if tab, cmd := update(open(t, m, historyPage), key("tab")); cmd == nil || tab.page != computersPage || tab.computersState != "loading" {
		t.Fatal("Tab did not ask for the list")
	}
	m, slow := update(m, key("o"))
	if m, cmd := update(m, key("w")); cmd == nil || !m.busy {
		t.Fatal("a slow list blocked the mode keys")
	}
	late := slow()
	away, _ := update(m, key("p"))
	if next, cmd := update(away, late); cmd != nil || next.computersState != "loading" {
		t.Fatal("a late list was used or repeated on another page")
	}
	if _, cmd := update(away, wakeTick(away.turn)); cmd != nil {
		t.Fatal("another page asked")
	}
	// A return starts no second list while the first one is on its way.
	back, _ := update(m, key("p"))
	for range 20 {
		var second tea.Cmd
		if back, second = update(back, key("o")); second != nil {
			t.Fatal("two lists are on their way")
		}
	}
	back, cmd := update(back, late)
	if cmd == nil || back.computersState != "loading" {
		t.Fatal("an old list was used after the return, or no new one was requested")
	}
	back, repeat := update(back, cmd())
	if repeat == nil || back.computersState != "loaded" {
		t.Fatal("the list was not repeated")
	}
	if other, _ := update(back, key("p")); !other.asking {
		if _, cmd := update(other, wakeTick(other.turn)); cmd != nil {
			t.Fatal("another page asked")
		}
	}
	// A change makes the waiting repetition old.
	changed, _ := update(back, key("e"))
	if _, cmd := update(changed, wakeTick(back.turn)); cmd != nil {
		t.Fatal("two lists repeat")
	}
	// An editor or a small window hides the page; the repetition waits without a request.
	hidden := back
	hidden.config.state = "editing"
	small := back
	small.height = 9
	for _, m := range []screen{hidden, small} {
		for _, msg := range []tea.Msg{wakeTick(m.turn), wakeReply{turn: m.turn - 1, list: true}} {
			asked := len(s.wakes)
			next, repeat := update(m, msg)
			if tick, ok := repeat().(wakeTick); !ok || int(tick) != next.turn || next.asking || len(s.wakes) != asked {
				t.Fatal("a hidden page asked")
			}
		}
	}
	// A lost answer shows no old state and is asked again.
	s.wakeErr = errors.New("lost")
	back, cmd = update(back, wakeTick(back.turn))
	back, repeat = update(back, cmd())
	if v := back.View().Content; repeat == nil || strings.Contains(v, "DESK") || strings.Contains(v, "a reason") || !strings.Contains(v, "Computers unavailable; retrying") || !strings.Contains(v, "n network ? | m this PC ?") || strings.Contains(v, "Not confirmed") {
		t.Fatal(v)
	}
	// A lost change says so, also after the next list.
	s.wakeErr = nil
	back, _ = update(back, wakeReply{turn: back.turn, list: true, value: s.computers})
	s.wakeErr = errors.New("lost")
	back, cmd = update(back, key("enter"))
	back, _ = update(back, cmd())
	s.wakeErr = nil
	back, cmd = update(back, wakeTick(back.turn))
	back, _ = update(back, cmd())
	if v := back.View().Content; !strings.Contains(v, "Not confirmed; check the list") || !strings.Contains(v, "> DESK") {
		t.Fatal(v)
	}
	back.service = struct{ model.Service }{s}
	if reply := back.wake(model.WakeRequest{Action: "list"})().(wakeReply); reply.err == nil {
		t.Fatal("a service without wake answered")
	}
}

func TestEachControlSendsOneRequestAndShowsTheOwnerState(t *testing.T) {
	for page, detail := range []string{"a limitation", "a-probe: inactive", "mode awake"} {
		for control, want := range map[string]model.Command{
			"w": {Operation: "mode", Mode: model.Awake}, "a": {Operation: "mode", Mode: model.Auto}, "s": {Operation: "mode", Mode: model.AllowSleep},
			"t": {Operation: "mode", Mode: model.Awake, Duration: time.Hour},
		} {
			m := fresh()
			s := m.service.(*fakeService)
			s.records = []history.Record{{Operation: "mode", Result: "awake"}}
			m, _ = update(m, observed{held(1, model.Auto), true})
			m = open(t, m, page)
			m, cmd := update(m, key(control))
			if control == "t" {
				if cmd != nil || !m.editing {
					t.Fatal("timer entry sent a request")
				}
				m, _ = update(m, tea.PasteMsg{Content: "1h"})
				m, cmd = update(m, key("enter"))
			}
			if cmd == nil || !m.busy || len(s.commands) != 0 {
				t.Fatal(page, control, "did not request its mode")
			}
			for _, k := range []string{"w", "t", "a", "s", "r", "h"} {
				if next, again := update(m, key(k)); again != nil || next.editing || next.page != page {
					t.Fatal(page, control, "allowed a second request", k)
				}
			}
			s.snapshot = held(2, want.Mode)
			m, _ = update(m, cmd())
			if len(s.commands) != 1 || s.commands[0].Operation != want.Operation || s.commands[0].Mode != want.Mode || s.commands[0].Duration != want.Duration {
				t.Fatal(page, control, s.commands)
			}
			expected := []string{"Selected: " + string(want.Mode), "Change confirmed", "s releases hold; no Sleep cmd", detail}
			if want.Mode == model.Awake {
				expected = append(expected, "Keeping awake", "OS accepted the request", "60m 00s remaining")
			} else {
				expected = append(expected, "No accepted sleep-prevention request")
			}
			v := m.View().Content
			for _, text := range expected {
				if !strings.Contains(v, text) {
					t.Errorf("page %d after %s does not show %q: %q", page, control, text, v)
				}
			}
			if m.busy || want.Mode != model.Awake && strings.Contains(v, "remaining") {
				t.Error(page, control, "kept an old state", v)
			}
		}
	}
	m := fresh()
	for _, k := range []string{"w", "t", "a", "s"} {
		if next, cmd := update(m, key(k)); cmd != nil || next.editing {
			t.Fatal("mode change without an owner observation", k)
		}
	}
}

func TestConfirmedChangeKeepsNewerSnapshot(t *testing.T) {
	m := fresh()
	m, _ = update(m, observed{held(1, model.Auto), true})
	m, _ = update(m, key("w"))
	m, _ = update(m, observed{held(5, model.Auto), true})
	if !m.busy {
		t.Fatal("a pushed snapshot cleared the request")
	}
	m, _ = update(m, reply{snapshot: held(4, model.Awake)})
	if m.uncertain || m.busy || m.snapshot.Sequence != 5 || m.snapshot.Mode != model.Auto {
		t.Fatal("older reply changed the confirmation or the displayed state", m.snapshot)
	}
}

func TestUnconfirmedChangeLocksModesUntilRefresh(t *testing.T) {
	failed := held(9, model.Awake)
	failed.NativeError = "denied"
	for _, foreground := range []bool{false, true} {
		for name, result := range map[string]struct {
			snapshot model.Snapshot
			err      error
		}{
			"lost reply": {err: context.DeadlineExceeded}, "invalid snapshot": {}, "native error with snapshot": {failed, errors.New("denied")},
		} {
			for page := range pageCount {
				m := fresh()
				m.foreground = foreground
				s := m.service.(*fakeService)
				m, _ = update(m, observed{held(1, model.Auto), true})
				m = open(t, m, page)
				s.snapshot, s.err = result.snapshot, result.err
				m, cmd := update(m, key("w"))
				m, _ = update(m, cmd())
				if v := m.View().Content; !m.uncertain || m.busy || m.snapshot.Sequence != 1 || !strings.Contains(v, "Mode changes locked; r refresh") || !strings.Contains(v, "Protection unconfirmed") || !strings.Contains(v, "Last observed: No accepted") || strings.Contains(v, "State not confirmed") {
					t.Fatal(name, page, "was shown as confirmed or used its snapshot", v)
				}
				locked := func(when string) {
					t.Helper()
					for _, k := range []string{"w", "t", "a", "s"} {
						if next, again := update(m, key(k)); again != nil || next.editing || next.busy {
							t.Fatal(name, page, when, "did not lock", k)
						}
					}
				}
				locked("unconfirmed change")
				// A pushed snapshot shows the native failure and does not unlock.
				m, _ = update(m, observed{failed, true})
				if v := m.View().Content; !strings.Contains(v, "Native failure: denied") || !strings.Contains(v, "Mode changes locked; r refresh") {
					t.Fatal(name, page, v)
				}
				locked("pushed snapshot")
				s.err = errors.New("unavailable")
				m, cmd = update(m, key("r"))
				m, _ = update(m, cmd())
				locked("failed refresh")
				s.snapshot, s.err = held(10, model.Awake), nil
				m, cmd = update(m, key("r"))
				m, _ = update(m, cmd())
				if m.uncertain || m.snapshot.Sequence != 10 || len(s.commands) != 1 {
					t.Fatal(name, page, "refresh did not unlock, or the change was sent again", s.commands)
				}
				if _, cmd = update(m, key("a")); cmd == nil {
					t.Fatal(name, page, "modes stayed locked after a successful refresh")
				}
			}
		}
	}
}

func TestTimerEntryConfirmsOnlyAVisiblePositiveDuration(t *testing.T) {
	m := fresh()
	m.width, m.height = 32, 10
	s := m.service.(*fakeService)
	m, _ = update(m, observed{held(1, model.Auto), true})
	refused := func(want string) {
		t.Helper()
		draft := m.duration
		var cmd tea.Cmd
		if m, cmd = update(m, key("enter")); cmd != nil || !m.editing || m.busy || m.duration != draft || len(s.commands) != 0 || !strings.Contains(m.View().Content, want) {
			t.Fatalf("draft %q was sent, lost or not explained: %q", draft, m.View().Content)
		}
	}
	m, _ = update(m, key("t"))
	refused("Use a duration like 15m or 1h")
	for _, k := range []string{"w", "t", "a", "s", "q", "p", "h", "r", "j", "k"} {
		var cmd tea.Cmd
		if m, cmd = update(m, key(k)); cmd != nil || m.quit || m.page != statusPage {
			t.Fatal("shortcut acted while typing", k)
		}
	}
	if m, _ = update(m, key("tab")); m.page != statusPage || m.duration != "wtasqphrjk" {
		t.Fatal("typed letters were not kept as text", m.duration)
	}
	for _, draft := range []string{"", "0s", "-5m", "15", "1h 5m", "15m\u754c"} {
		m.duration = ""
		m, _ = update(m, tea.PasteMsg{Content: draft})
		refused("Use a duration like 15m or 1h")
	}
	m, _ = update(m, key("backspace"))
	if m.duration != "15m" {
		t.Fatal("backspace split a character", m.duration)
	}
	m, _ = update(m, tea.PasteMsg{Content: "\x1b[2J\n" + strings.Repeat("x", 100)})
	if len(m.duration) != 64 || strings.ContainsAny(m.duration, "\x1b\n") {
		t.Fatalf("unbounded or unsafe draft: %q", m.duration)
	}
	m, cmd := update(m, key("esc"))
	if cmd != nil || m.editing || len(s.commands) != 0 {
		t.Fatal("Esc did not cancel")
	}
	m, _ = update(m, key("t"))
	if m.duration != "" {
		t.Fatal("a cancelled draft came back", m.duration)
	}
	// The end of this draft does not fit in 32 columns.
	m, _ = update(m, tea.PasteMsg{Content: "1h00m00.000000000s48h"})
	refused("Resize to see full duration")
	m, _ = update(m, tea.WindowSizeMsg{Width: 31, Height: 9})
	if v := m.View().Content; !strings.Contains(v, "Draft kept") {
		t.Fatal("small terminal does not explain the draft", v)
	}
	refused("Draft kept")
	if m, cmd = update(m, key("q")); cmd != nil || m.quit {
		t.Fatal("q left a hidden draft")
	}
	m, _ = update(m, tea.PasteMsg{Content: "9"})
	m, _ = update(m, observed{held(2, model.Auto), true})
	m, _ = update(m, tea.WindowSizeMsg{Width: 37, Height: 10})
	if v := m.View().Content; !strings.Contains(v, "Stay awake for: 1h00m00.000000000s48h") {
		t.Fatal("resize or a pushed snapshot changed the draft", v)
	}
	m, cmd = update(m, key("enter"))
	if cmd == nil || m.editing || !m.busy {
		t.Fatal("complete duration was not accepted")
	}
	cmd()
	if len(s.commands) != 1 || s.commands[0].Mode != model.Awake || s.commands[0].Duration != 49*time.Hour {
		t.Fatal(s.commands)
	}
}

func TestHistoryShowsOnlyItsLatestLoad(t *testing.T) {
	for _, failed := range []bool{false, true} {
		m := fresh()
		s := m.service.(*fakeService)
		m, _ = update(m, observed{held(1, model.Auto), true})
		s.records = []history.Record{{Operation: "mode", Result: "awake"}}
		m, load := update(m, key("h"))
		if load == nil || m.page != historyPage || !strings.Contains(m.View().Content, "History loading") {
			t.Fatal("History did not open at once", m.View().Content)
		}
		if failed {
			s.err = errors.New("unavailable")
		}
		first := load()
		// Leave History. The first load is still the one request.
		m, _ = update(m, key("tab"))
		m, _ = update(m, key("p"))
		for _, k := range []string{"h", "tab"} {
			var cmd tea.Cmd
			if m, cmd = update(m, key(k)); cmd != nil || m.page != probesPage || !m.busy {
				t.Fatal(k, "started a load or changed the page while busy")
			}
		}
		m, _ = update(m, observed{held(2, model.Auto), true})
		if !m.busy || s.historyCalls != 1 {
			t.Fatal("a pushed snapshot ended the load", s.historyCalls)
		}
		before := m.View().Content
		m, _ = update(m, first)
		if m.busy || m.page != probesPage || len(m.history) != 0 || m.View().Content != before {
			t.Fatal("a late reply changed the page or its records", m.View().Content)
		}
		s.records, s.err = []history.Record{{Operation: "mode", Result: "auto"}}, nil
		m, load = update(m, key("tab"))
		if v := m.View().Content; load == nil || m.page != historyPage || !strings.Contains(v, "History loading") || strings.Contains(v, "mode awake") {
			t.Fatal("the next entry did not start a new load", v)
		}
		m, _ = update(m, load())
		if v := m.View().Content; s.historyCalls != 2 || !strings.Contains(v, "mode auto") || strings.Contains(v, "mode awake") || strings.Contains(v, "History loading") {
			t.Fatal("History does not show only its latest load", v)
		}
	}
	m := fresh()
	s := m.service.(*fakeService)
	m, _ = update(m, observed{held(1, model.Auto), true})
	for _, step := range []struct {
		err     error
		records []history.Record
		want    string
	}{
		{errors.New("unavailable"), nil, "History unavailable; h retry"}, {nil, nil, "History empty"},
		{nil, []history.Record{{Operation: "hold", Result: "released"}}, "hold released"}, {errors.New("unavailable"), nil, "History unavailable; h retry"},
	} {
		s.err, s.records = step.err, step.records
		var cmd tea.Cmd
		m, cmd = update(m, key("h"))
		if v := m.View().Content; !strings.Contains(v, "History loading") || strings.Contains(v, "hold released") {
			t.Fatal("old records stayed visible", v)
		}
		m, _ = update(m, cmd())
		m, _ = update(m, reply{snapshot: held(2, model.Awake)})
		m, _ = update(m, reply{snapshot: held(3, model.Awake), refresh: true})
		m, _ = update(m, reply{err: errors.New("lost")})
		if v := m.View().Content; !strings.Contains(v, step.want) || strings.Contains(v, "History loading") || step.err != nil && strings.Contains(v, "History empty") {
			t.Fatalf("History state is not %q: %q", step.want, v)
		}
	}
	m = open(t, fresh(), historyPage)
	if m, _ = update(m, historyReply{}); m.historyState != "failed" {
		t.Fatal("an invalid History reply was accepted")
	}
}

// configOwner is a real engine with stored configuration. It can lose one
// save reply, or refuse one save before it reaches the engine.
type configOwner struct {
	*engine.Engine
	saved             []config.Config
	saves, exports    int
	lose, refuse, off bool
	during            func() // another client acts after each export
	hang              bool   // a save waits until its session ends
	started           chan struct{}
}

func (o *configOwner) Execute(ctx context.Context, c model.Command) (model.Snapshot, error) {
	if c.Operation != "config" {
		return o.Engine.Execute(ctx, c)
	}
	o.saves++
	if o.hang {
		close(o.started)
		<-ctx.Done()
		return model.Snapshot{}, ctx.Err()
	}
	if o.refuse {
		return model.Snapshot{}, errors.New("owner operation failed")
	}
	s, err := o.Engine.Execute(ctx, c)
	if o.lose {
		return model.Snapshot{}, context.DeadlineExceeded
	}
	return s, err
}
func (o *configOwner) ExportConfig(ctx context.Context) ([]byte, error) {
	o.exports++
	if o.off {
		return nil, errors.New("unavailable")
	}
	data, err := o.Engine.ExportConfig(ctx)
	var compact bytes.Buffer // like local IPC
	err = errors.Join(err, json.Compact(&compact, data))
	if o.during != nil {
		o.during()
	}
	return compact.Bytes(), err
}

// editor opens the configuration of an owner that has a one-hour timer.
func editor(t *testing.T) (screen, *configOwner, model.Snapshot) {
	t.Helper()
	o := &configOwner{}
	e, _, before := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour}, func(c config.Config) error { o.saved = append(o.saved, c); return nil })
	t.Cleanup(func() { _ = e.Close(context.Background()) })
	o.Engine = e
	m := fresh()
	m.service = o
	m, _ = update(m, observed{before, true})
	m = send(m, key("c"))
	if m.config.state != "editing" || m.busy || o.saves != 0 || !strings.Contains(m.config.text, "\n  \"settings\": {") {
		t.Fatal("editor did not open with readable configuration", m.config, o.saves)
	}
	return m, o, before
}

// change saves another configuration as a different client does.
func change(t *testing.T, o *configOwner, floor int) {
	t.Helper()
	other := config.Empty()
	other.Settings.Battery.FloorPercent, other.Settings.Battery.ResumePercent = floor, 90
	if _, err := o.Engine.Execute(context.Background(), model.Command{Operation: "config", Configuration: &other}); err != nil {
		t.Fatal(err)
	}
}

// send delivers a message and the reply to the request that it starts.
func send(m screen, msg tea.Msg) screen {
	m, cmd := update(m, msg)
	if cmd != nil {
		m, _ = update(m, cmd())
	}
	return m
}
func ctrl(r rune) tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: r, Mod: tea.ModCtrl}) }
func replaceDraft(t *testing.T, m screen, old, new string) screen {
	t.Helper()
	i := strings.Index(m.config.text, old)
	if i < 0 {
		t.Fatalf("%q is not in %q", old, m.config.text)
	}
	m.config.cursor = i + len(old)
	for range old {
		m, _ = update(m, key("backspace"))
	}
	m, _ = update(m, tea.PasteMsg{Content: new})
	return m
}

func TestConfigurationEditorSavesOnlyTheExplicitValidDraft(t *testing.T) {
	m, o, before := editor(t)
	m = replaceDraft(t, m, `"floor_percent": 20`, `"floor_percent": 15`)
	for _, k := range []string{"w", "t", "a", "s", "q", "p", "h", "r", "c", "j", "k"} {
		var cmd tea.Cmd
		if m, cmd = update(m, key(k)); cmd != nil || m.quit || m.page != statusPage || m.editing {
			t.Fatal("shortcut acted in the editor", k)
		}
	}
	draft := m.config
	if !strings.Contains(draft.text, `"floor_percent": 15wtasqphrcjk`) {
		t.Fatal("letters are not text", draft.text)
	}
	m = send(m, ctrl('s'))
	if v := m.View().Content; o.saves != 0 || m.config.text != draft.text || !strings.Contains(v, "Not saved: ") || m.uncertain {
		t.Fatal("invalid draft was sent, lost or not explained", v)
	}
	// A pushed snapshot and a resize change neither the text nor the cursor.
	pushed := m.snapshot
	pushed.Sequence++
	m, _ = update(m, observed{pushed, true})
	m, _ = update(m, tea.WindowSizeMsg{Width: 20, Height: 5})
	for _, msg := range []tea.Msg{key("x"), key("q"), key("esc"), ctrl('s'), tea.PasteMsg{Content: "x"}} {
		var cmd tea.Cmd
		if m, cmd = update(m, msg); cmd != nil || m.quit {
			t.Fatal("a hidden editor acted", msg)
		}
	}
	if v := m.View(); !strings.Contains(v.Content, "Draft kept") || v.Cursor != nil {
		t.Fatal("small terminal does not explain the draft", v.Content)
	}
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	if m.config != draft {
		t.Fatal("draft or cursor changed", m.config)
	}
	for range "wtasqphrcjk" {
		m, _ = update(m, key("backspace"))
	}
	m, cmd := update(m, ctrl('s'))
	if cmd == nil || !m.busy {
		t.Fatal("valid draft was not sent")
	}
	// The draft is fixed while the save waits.
	for _, msg := range []tea.Msg{key("x"), key("esc"), ctrl('s'), ctrl('r'), tea.PasteMsg{Content: "x"}} {
		var again tea.Cmd
		if m, again = update(m, msg); again != nil || m.config.state != "editing" || strings.Contains(m.config.text, "x") {
			t.Fatal("the editor acted during a save", msg)
		}
	}
	m, _ = update(m, cmd())
	after, err := o.Snapshot(context.Background())
	if err != nil || o.saves != 1 || len(o.saved) != 1 || o.saved[0].Settings.Battery.FloorPercent != 15 || after.ConfigurationRevision == before.ConfigurationRevision || after.Mode != model.Awake || !after.Deadline.Equal(*before.Deadline) {
		t.Fatal("save did not apply once, or changed the timer", o.saves, o.saved, after, err)
	}
	if v := m.View().Content; m.config.state != "" || m.busy || m.uncertain || !strings.Contains(v, "Configuration saved") {
		t.Fatal(v)
	}
}

func TestConfigurationEditorCancelAndLoadFailureSaveNothing(t *testing.T) {
	m, o, before := editor(t)
	m = replaceDraft(t, m, `"floor_percent": 20`, `"floor_percent": 15`)
	m = send(m, key("esc"))
	after, err := o.Snapshot(context.Background())
	if m.config.state != "" || o.saves != 0 || err != nil || after.ConfigurationRevision != before.ConfigurationRevision {
		t.Fatal("cancel saved the draft", o.saves, err)
	}
	if m = send(m, key("c")); strings.Contains(m.config.text, `"floor_percent": 15`) {
		t.Fatal("a cancelled draft came back")
	}
	m = send(m, key("esc"))
	// A reply after Esc does not open the editor.
	m, cmd := update(m, key("c"))
	if v := m.View().Content; cmd == nil || !strings.Contains(v, "Configuration loading") {
		t.Fatal(v)
	}
	m, _ = update(m, key("esc"))
	if _, again := update(m, key("c")); again != nil {
		t.Fatal("a second load started before the first reply")
	}
	if m, _ = update(m, cmd()); m.config.state != "" || m.busy {
		t.Fatal("a late reply opened the editor")
	}
	o.off = true
	m = send(m, key("c"))
	if v := m.View().Content; !strings.Contains(v, "Unavailable; Ctrl+R retry") || m.uncertain {
		t.Fatal("failed load is not explained", v)
	}
	if m = send(m, ctrl('s')); o.saves != 0 {
		t.Fatal("saved without a configuration")
	}
	// The scroll position of the page behind does not hide these messages.
	m = send(m, key("esc"))
	m, _ = update(m, key("down"))
	m, cmd = update(m, key("c"))
	if v := m.View().Content; m.offset != 1 || !strings.Contains(v, "Configuration loading") {
		t.Fatal("a scrolled page hides the loading message", m.offset, v)
	}
	m, _ = update(m, cmd())
	if v := m.View().Content; !strings.Contains(v, "Unavailable; Ctrl+R retry") {
		t.Fatal("a scrolled page hides the failed load", v)
	}
	retry, pending := update(m, ctrl('r'))
	if retry, _ = update(retry, key("esc")); pending == nil || retry.config.state != "" {
		t.Fatal("Esc did not cancel a waiting retry")
	}
	o.off = false
	if m = send(m, ctrl('r')); m.config.state != "editing" || m.config.text == "" {
		t.Fatal("retry did not load the configuration", m.config)
	}
}

func TestConfigurationEditorNeverOverwritesAnUnseenRevision(t *testing.T) {
	m, o, before := editor(t)
	m = replaceDraft(t, m, `"floor_percent": 20`, `"floor_percent": 15`)
	change(t, o, 10)
	draft := m.config.text
	m = send(m, ctrl('s'))
	if v := m.View().Content; len(o.saved) != 1 || m.config.text != draft || m.uncertain || !strings.Contains(v, "Not saved: it changed; Ctrl+R") {
		t.Fatal("stale save replaced the configuration or lost the draft", o.saved, v)
	}
	if m = send(m, ctrl('s')); o.saves != 1 || !strings.Contains(m.View().Content, "Ctrl+R first") {
		t.Fatal("a stale save was sent again", o.saves)
	}
	m = send(m, ctrl('r'))
	if v := m.View().Content; o.saves != 1 || m.config.text != draft || !strings.Contains(v, "Not saved; Ctrl+S replaces current") {
		t.Fatal("reading the revision saved or lost the draft", v)
	}
	m = send(m, ctrl('s'))
	after, err := o.Snapshot(context.Background())
	if err != nil || len(o.saved) != 2 || o.saved[1].Settings.Battery.FloorPercent != 15 || m.config.state != "" || !after.Deadline.Equal(*before.Deadline) {
		t.Fatal("explicit retry did not save once, or changed the timer", o.saved, err)
	}
}

func TestConfigurationEditorPairsTextWithItsRevision(t *testing.T) {
	m, o, _ := editor(t)
	m = send(m, key("esc"))
	floor := 30
	o.during = func() {
		floor++
		if change(t, o, floor); floor == 32 {
			o.during = nil
		}
	}
	m = send(m, key("c"))
	after, err := o.Snapshot(context.Background())
	if err != nil || m.config.revision != after.ConfigurationRevision || !strings.Contains(m.config.text, `"floor_percent": 32`) {
		t.Fatal("the editor shows text of another revision", m.config, err)
	}
	m = send(m, key("esc"))
	o.during = func() { floor++; change(t, o, floor) }
	o.exports = 0
	if m = send(m, key("c")); m.config.state != "failed" || o.exports != 3 {
		t.Fatal("a configuration that keeps changing was opened", m.config.state, o.exports)
	}
}

func TestUnconfirmedSaveIsCheckedAndNeverRepeated(t *testing.T) {
	for _, committed := range []bool{true, false} {
		m, o, before := editor(t)
		m = replaceDraft(t, m, `"floor_percent": 20`, `"floor_percent": 15`)
		draft := m.config.text
		o.lose, o.refuse = committed, !committed
		m = send(m, ctrl('s'))
		if v := m.View().Content; m.config.text != draft || !m.uncertain || !strings.Contains(v, "Save unconfirmed; Ctrl+R checks") || strings.Contains(v, "r refresh") {
			t.Fatal("unconfirmed save lost the draft or is not explained", v)
		}
		o.off = true
		m = send(m, ctrl('r'))
		if m = send(m, ctrl('s')); o.saves != 1 || !m.uncertain || m.config.text != draft {
			t.Fatal("a failed check allowed another save", o.saves)
		}
		o.off, o.lose, o.refuse = false, false, false
		m = send(m, ctrl('r'))
		after, err := o.Snapshot(context.Background())
		if err != nil || o.saves != 1 || m.uncertain || !after.Deadline.Equal(*before.Deadline) {
			t.Fatal("the check saved again, rolled back or changed the timer", o.saves, err)
		}
		if committed {
			if v := m.View().Content; m.config.state != "" || !strings.Contains(v, "Configuration saved") || after.ConfigurationRevision == before.ConfigurationRevision {
				t.Fatal("a committed save is not shown as saved", v)
			}
			continue
		}
		if m.config.text != draft || after.ConfigurationRevision != before.ConfigurationRevision {
			t.Fatal("a save that was not applied lost its draft", m.config)
		}
		if m = send(m, ctrl('s')); o.saves != 2 || len(o.saved) != 1 || m.config.state != "" {
			t.Fatal("explicit retry did not save once", o.saves, o.saved)
		}
	}
	// Without a stored configuration, equal text does not prove a save.
	broken, o, _ := editor(t)
	s := broken.snapshot
	s.Sequence, s.ConfigurationError = s.Sequence+1, "Invalid startup configuration"
	o.refuse = true
	broken = send(broken, ctrl('s'))
	broken, _ = update(broken, configReply{snapshot: s, text: broken.config.text})
	if v := broken.View().Content; broken.config.state != "editing" || strings.Contains(v, "Configuration saved") || !strings.Contains(v, "Not saved; Ctrl+S replaces current") {
		t.Fatal("a rejected repair is shown as saved", v)
	}
	// A confirmed save also ends the uncertainty of an earlier one.
	again, o, _ := editor(t)
	o.refuse = true
	again = send(again, ctrl('s'))
	again = send(again, key("esc"))
	o.refuse = false
	again = send(again, key("c"))
	again = send(again, ctrl('s'))
	if v := again.View().Content; again.uncertain || len(o.saved) != 1 || !strings.Contains(v, "Configuration saved") {
		t.Fatal("a confirmed save is not shown", v)
	}
	// Leaving the editor keeps the modes locked until an explicit refresh.
	m, o, _ := editor(t)
	o.refuse = true
	m = send(m, ctrl('s'))
	m = send(m, key("esc"))
	if _, cmd := update(m, key("w")); cmd != nil || !strings.Contains(m.View().Content, "Mode changes locked; r refresh") {
		t.Fatal("an unconfirmed save did not lock the modes", m.View().Content)
	}
	if m = send(m, key("r")); m.uncertain {
		t.Fatal("refresh did not unlock the modes")
	}
}

func TestConfigurationEditorTextAndCursor(t *testing.T) {
	m := fresh()
	m, _ = update(m, observed{held(1, model.Auto), true})
	m.config = draft{state: "editing", text: "ab\n\u754c\u00e9x\n\nlast"}
	for _, step := range []struct {
		key    tea.Key
		cursor int
	}{
		{tea.Key{Code: tea.KeyLeft}, 0}, {tea.Key{Code: tea.KeyUp}, 0}, {tea.Key{Code: tea.KeyEnd}, 2}, {tea.Key{Code: tea.KeyDown}, 8}, {tea.Key{Code: tea.KeyLeft}, 6},
		{tea.Key{Code: tea.KeyRight}, 8}, {tea.Key{Code: tea.KeyDown}, 10}, {tea.Key{Code: tea.KeyDown}, 11}, {tea.Key{Code: tea.KeyEnd}, 15}, {tea.Key{Code: tea.KeyRight}, 15},
		{tea.Key{Code: tea.KeyDown}, 15}, {tea.Key{Code: tea.KeyHome}, 11}, {tea.Key{Code: tea.KeyPgUp}, 0}, {tea.Key{Code: tea.KeyPgDown}, 11},
	} {
		if m, _ = update(m, tea.KeyPressMsg(step.key)); m.config.cursor != step.cursor {
			t.Fatalf("%s moved to %d, not %d", step.key, m.config.cursor, step.cursor)
		}
	}
	m, _ = update(m, tea.KeyPressMsg(tea.Key{Code: tea.KeyDelete}))
	m, _ = update(m, key("backspace"))
	m, _ = update(m, key("enter"))
	m, _ = update(m, tea.PasteMsg{Content: "1\r\n\t2\x1b[2J\x00\xff\r3"})
	if want := "ab\n\u754c\u00e9x\n\n1\n  2[2J\n3ast"; m.config.text != want {
		t.Fatalf("draft is %q, not %q", m.config.text, want)
	}
	full := m.config
	m, _ = update(m, tea.PasteMsg{Content: strings.Repeat("x", config.MaxBytes)})
	if m.config != full || !strings.Contains(m.View().Content, "limited to 1 MiB") {
		t.Fatal("draft passed the size limit or was cut")
	}
	// The cursor stays visible, and owner text cannot control the terminal.
	m.message = ""
	m.config.text = strings.Repeat("line\n", 40) + strings.Repeat("\u754c", 60) + "\u202e\u009bend\nnext"
	for _, size := range [][2]int{{32, 10}, {33, 11}, {100, 24}} {
		m, _ = update(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, cursor := range []int{0, 7, 200, 260, strings.Index(m.config.text, "end"), len(m.config.text)} {
			m.config.cursor = cursor
			v := m.View()
			lines := strings.Split(v.Content, "\n")
			if len(lines) > size[1] || strings.ContainsAny(v.Content, "\u202e\u009b\x1b") || v.Cursor == nil || v.Cursor.Y >= len(lines) || v.Cursor.X >= size[0] || !strings.Contains(v.Content, "Ctrl+S save | Esc cancel") {
				t.Fatalf("%v at %d: cursor %v in %q", size, cursor, v.Cursor, lines)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > size[0] {
					t.Fatalf("line is wider than the terminal: %q", line)
				}
			}
			under := ansi.Cut(lines[v.Cursor.Y], v.Cursor.X, v.Cursor.X+2)
			if want := map[int]string{0: "li", 7: "ne", 200: "\u754c", len(m.config.text): ""}; cursor <= 200 || cursor == len(m.config.text) {
				if under != want[cursor] {
					t.Fatalf("%v at %d: the cursor is on %q, not %q: %q", size, cursor, under, want[cursor], lines)
				}
			}
		}
	}
}

func TestEditorCursorIsOnItsCharacter(t *testing.T) {
	// Some characters use no cell. They must not make one row unlimited.
	for _, r := range "\u0301\u2028\u093e\u1160\uff9e" {
		rows, _, _ := draft{text: "e" + strings.Repeat(string(r), 40000)}.view(100, 3)
		if len(rows[0]) > 400 || !utf8.ValidString(rows[0]) {
			t.Fatalf("a row of %U has %d bytes", r, len(rows[0]))
		}
	}
	// Terminals count either whole clusters or single characters. Both must give
	// the same cell, also for characters that join the one before them.
	for _, s := range []string{"\uff76\uff9e\uff76\uff9fX", "\u0e01\u0e33\u0ea5\u0eb3X", "\u0915\u093fX", "\U0001f44d\U0001f3fdX", "\U0001f1ee\U0001f1f1X", "e\u0301\u2028X"} {
		if v := visible(s); ansi.StringWidth(v) != ansi.StringWidthWc(v) || ansi.StringWidth(v) < utf8.RuneCountInString(s) {
			t.Fatalf("%q has %d or %d cells", s, ansi.StringWidth(v), ansi.StringWidthWc(v))
		}
	}
	text := strings.Repeat("\u754c", 20) + "abc" + strings.Repeat("x\u754c", 30) + "e\u0301\u0301end"
	for cursor, r := range text {
		for _, width := range []int{32, 33} {
			rows, x, y := draft{text: text, cursor: cursor}.view(width, 3)
			if ansi.StringWidth(rows[y]) > width {
				t.Fatalf("row at %d is wider than the terminal: %q", cursor, rows[y])
			}
			if x == width-1 && ansi.StringWidth(string(r)) == 2 {
				continue // the second cell of this character is off the screen
			}
			want := visible(string(r))
			if under := ansi.Cut(rows[y], x, x+ansi.StringWidth(want)); under != want {
				t.Fatalf("width %d: the cursor at %d is on %q, not %q: %q", width, cursor, under, want, rows[y])
			}
		}
	}
}

func TestLargestEditorFrameKeepsTheSession(t *testing.T) {
	// Each character has four bytes and one cell. The paste and Page Up each
	// redraw about half of the screen, which is far above the old 64 KiB limit.
	line := strings.Repeat("\U0001d538", 700) + "\n"
	loaded := make(chan struct{})
	filter := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		if _, ok := msg.(configReply); ok {
			close(loaded)
		}
		return msg
	})
	o := &configOwner{}
	o.Engine, _, _ = acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake}, func(config.Config) error { return nil })
	defer o.Engine.Close(context.Background())
	in, input := io.Pipe()
	defer input.Close()
	out := &notifyWriter{ready: make(chan struct{}), blocked: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- runOwned(context.Background(), o, in, out, true, filter, tea.WithWindowSize(640, 180))
	}()
	_, _ = io.WriteString(input, "c")
	select {
	case <-loaded:
	case <-time.After(5 * time.Second):
		t.Fatal("editor did not open")
	}
	_, _ = io.WriteString(input, "\x1b[200~"+strings.Repeat(line, 200)+"\x1b[201~\x1b[5~")
	deadline := time.Now().Add(10 * time.Second)
	for len(out.output()) < 4*640*170 {
		select {
		case err := <-done:
			t.Fatal("a large frame ended the session", err)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("the large frame was not drawn", len(out.output()))
		}
	}
	_, _ = io.WriteString(input, "\x03")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session did not end")
	}
}

func TestSessionEndsCleanlyWithTheEditorOpen(t *testing.T) {
	for _, tc := range []struct {
		name               string
		foreground, saving bool
		stoppedElsewhere   bool
	}{{"foreground", true, false, false}, {"attached", false, false, false}, {"attached save waits", false, true, false}, {"owner stopped", false, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, p, before := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour}, func(config.Config) error { return nil })
			defer e.Close(context.Background())
			o := &configOwner{Engine: e, started: make(chan struct{}), hang: tc.saving}
			session := &detached{Service: o}
			opened := make(chan struct{}, 1)
			filter := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if _, ok := msg.(configReply); ok {
					opened <- struct{}{}
				}
				return msg
			})
			in, input := io.Pipe()
			defer input.Close()
			done := make(chan error, 1)
			var service model.Service = session
			if tc.foreground {
				service = o
			}
			go func() {
				done <- runOwned(context.Background(), service, in, io.Discard, tc.foreground, filter, tea.WithWindowSize(80, 24))
			}()
			wait := func(c <-chan struct{}, what string) {
				t.Helper()
				select {
				case <-c:
				case <-time.After(5 * time.Second):
					t.Fatal(what)
				}
			}
			_, _ = io.WriteString(input, "c")
			wait(opened, "editor did not open")
			if tc.saving {
				_, _ = io.WriteString(input, "\x13")
				wait(o.started, "save was not sent")
			}
			if tc.stoppedElsewhere {
				_ = e.Close(context.Background())
			} else {
				_, _ = io.WriteString(input, "\x03")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal("session failed", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("session did not end")
			}
			if tc.foreground {
				if p.active.Load() || !p.closed.Load() {
					t.Fatal("foreground exit kept its hold")
				}
				return
			}
			if session.closed.Load() != 1 {
				t.Fatal("session did not detach once", session.closed.Load())
			}
			if tc.stoppedElsewhere {
				return
			}
			after, err := e.Snapshot(context.Background())
			if err != nil || after.ConfigurationRevision != before.ConfigurationRevision || !after.Deadline.Equal(*before.Deadline) {
				t.Fatal("detach changed the owner", after, err)
			}
			assertHoldActive(t, after, p)
		})
	}
}

func TestMinimumEditorKeepsFailuresMessageAndKeys(t *testing.T) {
	m, _, _ := editor(t)
	s := m.snapshot
	s.Sequence, s.NativeError, s.ConfigurationError = s.Sequence+1, "denied", "bad file"
	m, _ = update(m, observed{s, true})
	m, _ = update(m, tea.WindowSizeMsg{Width: 32, Height: 10})
	m = replaceDraft(t, m, `"floor_percent": 20`, `"floor_percent": 900`)
	m = send(m, ctrl('s'))
	v := m.View().Content
	for _, want := range []string{"Native failure: denied", "Configuration: bad file", "Selected: awake", "Not saved: ", `"floor_percent": 900`, "Ctrl+S save | Esc cancel"} {
		if !strings.Contains(v, want) {
			t.Errorf("minimum editor hides %q: %q", want, v)
		}
	}
}

func TestProbesAndHistoryScrollUntrustedRows(t *testing.T) {
	hostile := "bad\x1b]52;c;secret\a\n\r\u009b\u202etext\u754c"
	m := fresh()
	s := m.service.(*fakeService)
	snapshot := held(1, model.Auto)
	snapshot.Probes = nil
	for range 20 {
		snapshot.Probes = append(snapshot.Probes, model.ProbeStatus{ID: hostile, State: model.State(hostile), ErrorCode: hostile})
		s.records = append(s.records, history.Record{Operation: hostile, Result: hostile, ProbeID: hostile, DurationMS: 8})
	}
	snapshot.Probes[19].ID, s.records[0].StatusCode, s.records[0].DurationMS = "last-probe", 503, 125
	m, _ = update(m, observed{snapshot, true})
	for page, last := range map[int]string{probesPage: "last-probe", historyPage: "125 ms | HTTP 503"} {
		m = open(t, m, page)
		m, _ = update(m, tea.WindowSizeMsg{Width: 32, Height: 10 + page})
		for range 60 {
			lines := strings.Split(m.View().Content, "\n")
			if text := strings.Join(lines, ""); len(lines) > m.height || strings.ContainsAny(text, "\x1b\a\r\u009b\u202e") || strings.Contains(text, "HTTP 0") {
				t.Fatalf("%q", lines)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > 32 {
					t.Fatalf("line is wider than the terminal: %q", line)
				}
			}
			m, _ = update(m, key("down"))
		}
		if v := m.View().Content; !strings.Contains(v, last) {
			t.Fatalf("scrolling did not reach %q: %q", last, v)
		}
	}
	// A shorter probe list keeps its last row in view.
	m = open(t, m, probesPage)
	m.offset = 19
	snapshot.Sequence, snapshot.Probes = 2, snapshot.Probes[18:]
	if m, _ = update(m, observed{snapshot, true}); !strings.Contains(m.View().Content, "last-probe") {
		t.Fatal("a shorter list hid every row", m.View().Content)
	}
}

func TestRefreshConfirmsOnlyCurrentState(t *testing.T) {
	m := fresh()
	s := m.service.(*fakeService)
	s.err = context.DeadlineExceeded
	m, cmd := update(m, key("r"))
	if cmd == nil || !m.busy {
		t.Fatal("refresh was not sent")
	}
	if _, again := update(m, key("r")); again != nil {
		t.Fatal("a second refresh was sent while one was pending")
	}
	m, _ = update(m, cmd())
	if v := m.View().Content; !strings.Contains(v, "No owner observation yet") || strings.Contains(v, "Last observed") || !strings.Contains(v, "Mode unavailable") || strings.Contains(v, "Selected: ") {
		t.Fatal("failed first refresh claimed an owner observation", v)
	}
	accepted := model.Snapshot{SchemaVersion: 1, Sequence: 5, Mode: model.Awake, NativeRequestActive: true, NativeRequestAccepted: true, Hold: model.Hold{Requested: true, OSAccepted: true}}
	m, _ = update(m, observed{accepted, true})
	if v := m.View().Content; !m.uncertain || strings.Count(v, "Mode changes locked; r refresh") != 1 || !strings.Contains(v, "Last observed: OS accepted") || !strings.Contains(v, "Selected: awake") || !strings.Contains(v, "Protection unconfirmed") || strings.Contains(v, "Keeping awake") {
		t.Fatal("a stream update hid the unconfirmed refresh or the last observation", v)
	}
	for name, r := range map[string]reply{
		"invalid": {refresh: true},
		"stale":   {snapshot: model.Snapshot{SchemaVersion: 1, Sequence: 4, Mode: model.Auto}, refresh: true},
	} {
		if m, _ = update(m, r); !m.uncertain || m.snapshot.Sequence != 5 || m.snapshot.Mode != model.Awake {
			t.Fatal(name, "refresh was accepted")
		}
	}
	accepted.Sequence = 6
	s.snapshot, s.err = accepted, nil
	m, cmd = update(m, key("r"))
	m, _ = update(m, cmd())
	if v := m.View().Content; m.uncertain || m.busy || m.snapshot.Sequence != 6 || !strings.Contains(v, "Observed state refreshed") || !strings.Contains(v, "Keeping awake") || strings.Contains(v, "not confirmed") {
		t.Fatal("later refresh did not confirm the state", v)
	}
	if s.snapshotCalls.Load() != 2 || len(s.commands) != 0 {
		t.Fatal("refresh was replayed or sent a command", s.snapshotCalls.Load(), s.commands)
	}
}

func TestMinimumLayoutKeepsRequiredLines(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	long := strings.Repeat("reason ", 40)
	rows := [][2]string{{"detail one", "detail two"}, {"probe-one: unknown", "probe-two: unknown"}, {"probe ok work", "  7 ms | HTTP 200"}, {"> DESK: not seen", "> LAPTOP: answers"}}
	for _, foreground := range []bool{false, true} {
		for page := range pageCount {
			m := fresh()
			s := m.service.(*fakeService)
			s.records = []history.Record{{Operation: "probe", Result: "ok", ProbeID: "work", DurationMS: 7, StatusCode: 200}}
			s.computers = model.WakeStatus{Reason: long, Full: true, Computers: []model.WakeComputer{{ID: desk, Name: "DESK", State: "not-seen"}, {ID: laptop, Name: "LAPTOP", State: "answers"}}}
			m.width, m.height, m.foreground = 32, 10, foreground
			m, _ = update(m, observed{model.Snapshot{SchemaVersion: 1, Sequence: 2, Mode: model.AllowSleep, Deadline: &deadline, RemainingMS: 3599001,
				NativeError: long, ConfigurationError: long, Reason: long, Limitations: []string{"detail one", "detail two", "detail three"},
				Probes: []model.ProbeStatus{{ID: "probe-one", State: model.Unknown}, {ID: "probe-two", State: model.Unknown}}}, true})
			m = open(t, m, page)
			m, _ = update(m, reply{err: errors.New("lost")})
			lines := strings.Split(m.View().Content, "\n")
			exit := map[bool]string{false: "q detach", true: "q stop/release"}[foreground]
			if len(lines) != 10 {
				t.Fatalf("%d rows: %q", len(lines), lines)
			}
			footer := []string{"s releases hold; no Sleep cmd", "w stay awake | t timed | a auto", "s allow sleep | " + exit}
			if page == computersPage {
				footer = []string{"Enter wake | e keep | x forget", "n network off | m this PC off", "w/t/a/s mode | " + exit}
			}
			for i, want := range append([]string{"SnooZap | Protection unconfirmed", "Native failure: reason", "Configuration: reason", "Selected: allow-sleep | 60m", "Mode changes locked; r refresh", ""},
				append(footer, "c config | p/h/o/Tab | r refresh")...) {
				if !strings.HasPrefix(lines[i], want) {
					t.Fatalf("page %d line %d is %q, not %q: %q", page, i, lines[i], want, lines)
				}
				if ansi.StringWidth(lines[i]) > 32 {
					t.Fatalf("line is wider than the terminal: %q", lines[i])
				}
			}
			if !strings.Contains(lines[5], rows[page][0]) {
				t.Fatalf("page %d lost its detail row: %q", page, lines)
			}
			if m, _ = update(m, key("down")); !strings.Contains(strings.Split(m.View().Content, "\n")[5], rows[page][1]) {
				t.Fatal("scrolling did not show the next detail", m.View().Content)
			}
		}
	}
	// Timer entry keeps both failures, its own error, the draft and its keys.
	m := fresh()
	m.width, m.height = 32, 10
	m, _ = update(m, observed{model.Snapshot{SchemaVersion: 1, NativeError: long, ConfigurationError: long, Mode: model.Auto, Limitations: []string{"detail"}}, true})
	m, _ = update(m, key("t"))
	m, _ = update(m, key("x"))
	m, _ = update(m, key("enter"))
	for _, want := range []string{"Native failure: ", "Configuration: ", "Selected: auto", "Use a duration like 15m or 1h", "Stay awake for: x", "Enter confirms | Esc cancels"} {
		if v := m.View().Content; !strings.Contains(v, want) {
			t.Errorf("timer entry hides %q: %q", want, v)
		}
	}
	// Without failures the same size leaves room for the explanation.
	m = fresh()
	m.width, m.height = 32, 10
	m, _ = update(m, observed{model.Snapshot{SchemaVersion: 1, Mode: model.Auto, Activity: model.Inactive, Reason: "idle", Limitations: []string{"detail one"}}, true})
	if v := m.View().Content; !strings.Contains(v, "idle") || !strings.Contains(v, "detail one") || strings.Contains(v, "Native failure") || strings.Contains(v, "Configuration") {
		t.Fatal(v)
	}
	// The general lines leave room for all three rows of the selected computer, and alerts for two.
	m.service.(*fakeService).computers = model.WakeStatus{Computers: []model.WakeComputer{{ID: id3, Name: "OLD"}, {ID: desk, Name: "DESK", OtherAddress: "02-00-5e-10-00-02", Wake: &model.WakeResult{Result: model.WakeUnconfirmed}}}}
	m, _ = update(open(t, m, computersPage), key("down"))
	if v := m.View().Content; !strings.Contains(v, "> DESK: unavailable now\n  Wake: no answer in 60 s\n  New address; x forgets the old\n") || len(strings.Split(v, "\n")) != 10 {
		t.Fatal(v)
	}
	m.wakeMessage, m.computers.Reason, m.computers.Full = "This network is not set as a private network", long, true
	if v := m.View().Content; !strings.Contains(v, "This network is not set as a\nprivate network\n> DESK: unavailable now\n  Wake: no answer in 60 s\n") || len(strings.Split(v, "\n")) != 10 {
		t.Fatal(v)
	}
}

func TestRemainingTimeUsesTheWidthThatFits(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		ms          int64
		full, short string
	}{
		{0, "0m 00s", "0m"}, {-5, "0m 00s", "0m"}, {1, "0m 01s", "1m"}, {59000, "0m 59s", "1m"}, {60001, "1m 01s", "2m"}, {61000, "1m 01s", "2m"},
		{5999940000, "99999m 00s", "99999m"}, {6000000000, "100000m 00s", ">99999m"},
	} {
		for _, mode := range []model.Mode{model.Awake, model.AllowSleep} {
			m := fresh()
			m, _ = update(m, observed{model.Snapshot{SchemaVersion: 1, Mode: mode, Deadline: &deadline, RemainingMS: tc.ms}, true})
			full := "Selected: " + string(mode) + " | " + tc.full + " remaining; then Auto"
			for width, want := range map[int]string{len(full): full, len(full) - 1: "Selected: " + string(mode) + " | " + tc.short, 32: "Selected: " + string(mode) + " | " + tc.short} {
				m, _ = update(m, tea.WindowSizeMsg{Width: width, Height: 10})
				if line := strings.Split(m.View().Content, "\n")[1]; line != want {
					t.Errorf("%d ms at %d columns is %q, not %q", tc.ms, width, line, want)
				}
			}
		}
	}
	m := fresh()
	m, _ = update(m, observed{model.Snapshot{SchemaVersion: 1, Mode: model.Awake, RemainingMS: 5000}, true})
	if v := m.View().Content; strings.Contains(v, "remaining") {
		t.Fatal("a mode without a deadline shows remaining time", v)
	}
}

func TestFixedLabelsFitTheMinimumWidth(t *testing.T) {
	for title, s := range map[string]model.Snapshot{
		"SnooZap | Keeping awake":          {NativeRequestActive: true, NativeRequestAccepted: true, Hold: model.Hold{Requested: true, OSAccepted: true}},
		"SnooZap | Protection unconfirmed": {DesiredHold: true},
		"SnooZap | Activity unconfirmed":   {Activity: model.Unknown, Mode: model.Auto},
		"SnooZap | Normal sleep allowed":   {Mode: model.AllowSleep},
		"Sleep prevention failed":          {NativeError: "denied"},
		"Sleep prevention paused":          {Battery: model.Battery{Blocked: true}},
	} {
		s.SchemaVersion = 1
		m := fresh()
		m.width, m.height = 32, 10
		m, _ = update(m, observed{s, true})
		if line := strings.Split(m.View().Content, "\n")[0]; line != title || ansi.StringWidth(line) > 32 {
			t.Errorf("heading at 32 columns is %q, not %q", line, title)
		}
		m.width = 33
		if line := strings.Split(m.View().Content, "\n")[0]; !strings.HasPrefix(line, "SnooZap | ") {
			t.Errorf("heading that fits lost its prefix: %q", line)
		}
	}
	m := fresh()
	m.width, m.height = 32, 10
	if v := m.View().Content; !strings.HasPrefix(v, "SnooZap | Owner unavailable\n") || !strings.Contains(v, "Protection is unconfirmed") {
		t.Fatal(v)
	}
	for _, label := range []string{"Native failure: ", "Configuration: ", "Selected: allow-sleep | >99999m", "Mode unavailable", "Mode changes locked; r refresh", "s releases hold; no Sleep cmd", "w stay awake | t timed | a auto", "s allow sleep | q stop/release", "c config | p/h/o/Tab | r refresh", "Enter confirms | Esc cancels",
		"Use a duration like 15m or 1h", "Resize to see full duration", "Resize to at least 32x10", "Resize to continue timer entry", "Resize to continue editing", "Draft kept | Ctrl+C exits", "Ctrl+S save | Esc cancel", "Unavailable; Ctrl+R retry", "Save unconfirmed; Ctrl+R checks", "Status / limitations", "History unavailable; h retry", "Enter wake | e keep | x forget", "n network off | m this PC off", "w/t/a/s mode | q stop/release", "Computers unavailable; retrying", "  New address; x forgets the old"} {
		if w := ansi.StringWidth(label); w > 32 {
			t.Errorf("%q needs %d cells", label, w)
		}
	}
}

func TestViewportScrollResizeAndUntrustedText(t *testing.T) {
	m := fresh()
	hostile := "bad\x1b]52;c;secret\a\n\r\u009b\u202etext\u754c\u754c"
	s := model.Snapshot{SchemaVersion: 1, Mode: model.Mode("auto\x1b[2J"), Activity: model.State(hostile), Reason: hostile, NativeError: hostile, ConfigurationError: hostile, Battery: model.Battery{Source: hostile, Reason: hostile, Blocked: true}}
	for range 50 {
		s.Limitations = append(s.Limitations, hostile)
	}
	m, _ = update(m, observed{s, true})
	m, _ = update(m, key("up"))
	if m.offset != 0 {
		t.Fatal("scrolled above the first line", m.offset)
	}
	for range 60 {
		m, _ = update(m, key("down"))
	}
	if m.offset != 49 {
		t.Fatal("scrolled past the last line", m.offset)
	}
	for _, size := range []tea.WindowSizeMsg{{Width: 200, Height: 60}, {Width: 40, Height: 12}, {Width: 33, Height: 10}, {Width: 10, Height: 2}, {Width: 0, Height: 0}} {
		m, _ = update(m, size)
		if m.offset != 0 {
			t.Fatal("resize did not reset the viewport")
		}
		v := m.View().Content
		lines := strings.Split(v, "\n")
		if len(lines) > max(1, size.Height) || strings.ContainsAny(v, "\x1b\a\r\u009b\u202e") {
			t.Fatalf("%v: %q", size, v)
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > max(1, size.Width) {
				t.Fatalf("%v: %q", size, line)
			}
		}
	}
}

func TestTerminalRestoreErrorJoinsSessionResult(t *testing.T) {
	prior := errors.New("owner cleanup failed")
	state := &term.State{}
	if err := restoreTerminal(nil, ^uintptr(0), state); err == nil {
		t.Fatal("invalid terminal restore was reported as successful")
	}
	err := restoreTerminal(prior, ^uintptr(0), state)
	if !errors.Is(err, prior) || err.Error() == prior.Error() {
		t.Fatal("terminal restore failure was not joined with the session result", err)
	}
}

func TestSmallViewportKeepsAdvertisedQuitAvailable(t *testing.T) {
	m := fresh()
	m.width, m.height, m.foreground = 30, 8, true
	if !strings.Contains(m.View().Content, "q stop/release") {
		t.Fatal("small-screen hint does not explain foreground exit", m.View().Content)
	}
	m, cmd := update(m, key("q"))
	if cmd == nil || !m.quit {
		t.Fatal("advertised small-screen quit was ignored", cmd, m)
	}
}

func TestTerminalSizePollNotifiesRendererOnlyWhenSizeChanges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	m := fresh()
	m.ctx = ctx
	m.offset = 2
	m.size = func() (int, int, error) { return 30, 8, nil }
	probe := m.pollSize()()
	if _, ok := probe.(sizeCheck); !ok {
		t.Fatalf("size poll returned %T", probe)
	}
	_, cmd := update(m, probe)
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatalf("changed size did not notify Bubble Tea renderer: %T", batch)
	}
	var resize tea.WindowSizeMsg
	foundResize := false
	for _, next := range batch {
		if msg, ok := next().(tea.WindowSizeMsg); ok {
			resize, foundResize = msg, true
		}
	}
	if !foundResize {
		t.Fatal("size poll did not emit tea.WindowSizeMsg")
	}
	m, _ = update(m, resize)
	if m.width != 30 || m.height != 8 || m.offset != 0 {
		t.Fatal("resize was not applied to the viewport", m.width, m.height, m.offset)
	}
	_, next := update(m, sizeCheck{width: 30, height: 8})
	if msg := next(); msg == nil {
		t.Fatal("unchanged size stopped polling")
	} else if _, ok := msg.(tea.WindowSizeMsg); ok {
		t.Fatal("unchanged size emitted a renderer resize")
	}
	cancel()
	if msg := m.pollSize()(); msg != nil {
		t.Fatal("size polling continued after session cancellation", msg)
	}
}

type nativePower struct {
	closed atomic.Bool
	active atomic.Bool
}

func knownAC(context.Context) (model.Battery, error) {
	return model.Battery{Known: true, Source: "ac"}, nil
}

func assertHoldActive(t *testing.T, snapshot model.Snapshot, p *nativePower) {
	t.Helper()
	if !p.active.Load() || !snapshot.NativeRequestActive || !snapshot.NativeRequestAccepted || !snapshot.Hold.Requested || !snapshot.Hold.OSAccepted {
		t.Fatal("test fixture did not establish an accepted active hold", snapshot, p.active.Load())
	}
}

func acceptedOwner(t *testing.T, command model.Command, save ...func(config.Config) error) (*engine.Engine, *nativePower, model.Snapshot) {
	t.Helper()
	opts := engine.Options{Configuration: config.Empty(), ReadPower: knownAC}
	if len(save) > 0 {
		opts.Save = save[0]
	}
	p := &nativePower{}
	e := engine.New(context.Background(), p, nil, "", opts)
	s, err := e.Execute(context.Background(), command)
	if err != nil {
		_ = e.Close(context.Background())
		t.Fatal("could not establish accepted owner", err)
	}
	assertHoldActive(t, s, p)
	return e, p, s
}

func (p *nativePower) SetRequired(_ context.Context, on bool) error { p.active.Store(on); return nil }
func (p *nativePower) Close() error                                 { p.closed.Store(true); p.active.Store(false); return nil }

type detached struct {
	model.Service
	closed atomic.Int32
}

func (s *detached) Close(context.Context) error { s.closed.Add(1); return nil }

type notifyWriter struct {
	mu          sync.Mutex
	written     []byte
	blockOn     []byte
	ready       chan struct{}
	blocked     chan struct{}
	finished    chan struct{}
	once        sync.Once
	blockedOnce sync.Once
	finishOnce  sync.Once
	blockMin    int
	blockAfter  int32
	calls       atomic.Int32
	err         error
	errOn       []byte
	block       <-chan struct{}
}

func (w *notifyWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	w.written = append(w.written, b...)
	w.mu.Unlock()
	calls := w.calls.Add(1)
	block := w.block != nil && len(b) >= w.blockMin && ((len(w.blockOn) > 0 && bytes.Contains(b, w.blockOn)) || (len(w.blockOn) == 0 && (w.blockAfter == 0 || calls >= w.blockAfter)))
	if block || w.block == nil {
		w.once.Do(func() { close(w.ready) })
	}
	if block {
		if w.blocked != nil {
			w.blockedOnce.Do(func() { close(w.blocked) })
		}
		if w.finished != nil {
			defer w.finishOnce.Do(func() { close(w.finished) })
		}
		<-w.block
	}
	if w.err != nil && (len(w.errOn) == 0 || bytes.Contains(b, w.errOn)) {
		return 0, w.err
	}
	return len(b), nil
}

func (w *notifyWriter) output() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.written...)
}

func TestTerminalIOOutputQueueOverflowFailsSession(t *testing.T) {
	gate := make(chan struct{})
	writer := &notifyWriter{ready: make(chan struct{}), blocked: make(chan struct{}), block: gate}
	failures := make(chan error, 1)
	output := &terminalIO{
		writer: writer, output: make(chan terminalOutput, 1), outputStop: make(chan struct{}),
		outputDone: make(chan struct{}),
		fail:       func(err error) { failures <- err },
	}
	go output.writeOutput()
	chunk := make([]byte, terminalOutputMaxWrite)
	if n, err := output.Write(chunk); err != nil || n != len(chunk) {
		t.Fatal("first queued write failed", n, err)
	}
	select {
	case <-writer.blocked:
	case <-time.After(3 * time.Second):
		t.Fatal("output worker did not block")
	}
	if n, err := output.Write(chunk); err != nil || n != len(chunk) {
		t.Fatal("bounded queue rejected available capacity", n, err)
	}
	if n, err := output.Write([]byte("overflow")); n != 0 || !errors.Is(err, errTerminalOutputQueueFull) {
		t.Fatal("queue overflow was not reported", n, err)
	}
	select {
	case err := <-failures:
		if !errors.Is(err, errTerminalOutputQueueFull) {
			t.Fatal("queue overflow did not use the session failure path", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queue overflow did not notify failIO")
	}
	close(gate)
	output.finishOutput()
}

func TestTerminalOutputFailureIsRecordedBeforeAcknowledgment(t *testing.T) {
	wantErr := errors.New("restore write failed")
	ack := make(chan error, 1)
	ackBeforeFailure := false
	output := &terminalIO{
		writer: &notifyWriter{ready: make(chan struct{}), err: wantErr},
		fail: func(err error) {
			ackBeforeFailure = len(ack) != 0
			if !errors.Is(err, wantErr) {
				t.Errorf("failure callback received %v, want original error %v", err, wantErr)
			}
		},
	}
	if output.writeOutputChunk(terminalOutput{data: []byte("restore"), done: ack}) {
		t.Fatal("failed terminal write was reported as successful")
	}
	if ackBeforeFailure {
		t.Fatal("write failure was acknowledged before fail recorded it")
	}
	if err := <-ack; !errors.Is(err, wantErr) {
		t.Fatalf("acknowledgment lost original write error: %v", err)
	}
}

func TestRunReportsRestoreOnlyOutputFailureAfterOwnerRelease(t *testing.T) {
	wantErr := errors.New("restore write failed")
	e, p, _ := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake})
	defer e.Close(context.Background())
	service := &fakeService{closedCh: make(chan struct{}), ready: make(chan struct{}), updates: make(chan model.Snapshot)}
	service.Service = e
	in, input := io.Pipe()
	defer in.Close()
	defer input.Close()
	gate := make(chan struct{})
	close(gate)
	out := &notifyWriter{
		ready: make(chan struct{}), blockOn: []byte(ansi.SetModeAltScreenSaveCursor), block: gate,
		err: wantErr, errOn: []byte(ansi.ResetModeAltScreenSaveCursor),
	}
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), service, in, out) }()
	select {
	case <-out.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("renderer did not write its initial frame")
	}
	if !bytes.Contains(out.output(), []byte(ansi.SetModeAltScreenSaveCursor)) {
		t.Fatal("initial alternate-screen frame was not written successfully")
	}
	select {
	case <-service.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not subscribe")
	}
	go func() { _, _ = io.WriteString(input, "q") }()
	select {
	case <-service.closedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("q did not release the owner before terminal restoration")
	}
	if p.active.Load() {
		t.Fatal("owner remained active after q")
	}
	select {
	case err := <-done:
		if !errors.Is(err, wantErr) {
			t.Fatalf("Run lost the original restore failure: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not finish after restore failure")
	}
	if !p.closed.Load() || p.active.Load() {
		t.Fatal("restore failure did not leave the owner released", p.closed.Load(), p.active.Load())
	}
}

func TestFinishOutputStopsStartingWritesAfterDeadline(t *testing.T) {
	gate := make(chan struct{})
	writer := &notifyWriter{ready: make(chan struct{}), blocked: make(chan struct{}), block: gate}
	output := &terminalIO{
		writer: writer, output: make(chan terminalOutput, 2), outputStop: make(chan struct{}), outputDone: make(chan struct{}),
		fail: func(error) {},
	}
	go output.writeOutput()
	if _, err := output.Write([]byte("active")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer.blocked:
	case <-time.After(3 * time.Second):
		t.Fatal("output worker did not block")
	}
	if _, err := output.Write([]byte("queued")); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	output.finishOutput()
	if time.Since(started) > terminalOutputDrainTime+2*time.Second {
		t.Fatal("finishOutput exceeded its drain deadline")
	}
	close(gate)
	select {
	case <-output.outputDone:
	case <-time.After(time.Second):
		t.Fatal("output worker did not stop after the active write returned")
	}
	if calls := writer.calls.Load(); calls != 1 {
		t.Fatal("queued terminal output started after the shutdown deadline", calls)
	}
}

func TestNormalQuitWritesRendererRestoreBeforeReturning(t *testing.T) {
	s := &fakeService{snapshot: model.Snapshot{SchemaVersion: 1}, ready: make(chan struct{}), updates: make(chan model.Snapshot)}
	in, input := io.Pipe()
	defer in.Close()
	defer input.Close()
	out := &notifyWriter{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), s, in, out) }()
	select {
	case <-out.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("renderer did not write its initial frame")
	}
	select {
	case <-s.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not subscribe")
	}
	go func() { _, _ = io.WriteString(input, "q") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("normal q returned an error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("normal q did not finish")
	}
	written := out.output()
	if len(written) == 0 {
		t.Fatal("renderer wrote no terminal bytes")
	}
	position := 0
	for _, seq := range []string{ansi.ResetModifyOtherKeys, ansi.PopKittyKeyboard(1), ansi.ResetModeAltScreenSaveCursor, ansi.ShowCursor, ansi.ResetModeBracketedPaste} {
		n := bytes.Index(written[position:], []byte(seq))
		if n < 0 {
			t.Errorf("normal q omitted or reordered terminal restore sequence %q", seq)
			continue
		}
		position += n + len(seq)
	}
}

type slowWriter struct{}

func (slowWriter) Write(b []byte) (int, error) {
	time.Sleep(100 * time.Millisecond)
	return len(b), nil
}

// A busy Windows console can need more than 50 ms for one write.
func TestSlowTerminalStillExitsCleanly(t *testing.T) {
	for _, stoppedElsewhere := range []bool{false, true} {
		fake := &fakeService{ready: make(chan struct{}), updates: make(chan model.Snapshot, 1)}
		fake.updates <- held(1, model.Auto)
		var service model.Service = fake
		if stoppedElsewhere {
			service = &snapshotErrorService{fakeService: fake, snapshotErr: model.ErrStopped}
		}
		in, input := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- Run(context.Background(), service, in, slowWriter{}, true) }()
		<-fake.ready
		if stoppedElsewhere {
			close(fake.updates)
		} else if _, err := io.WriteString(input, "q"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil || fake.closed.Load() != 1 {
				t.Fatal("a slow terminal turned a clean exit into a failure", stoppedElsewhere, err, fake.closed.Load())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("slow terminal blocked the exit")
		}
		input.Close()
	}
}

func TestQuitRestoresTerminalBeforeReturningOrReportsFailure(t *testing.T) {
	for _, resume := range []bool{true, false} {
		t.Run(map[bool]string{true: "drains", false: "reports-stall"}[resume], func(t *testing.T) {
			e, p, _ := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake})
			defer e.Close(context.Background())
			service := &fakeService{closedCh: make(chan struct{}), ready: make(chan struct{}), updates: make(chan model.Snapshot)}
			service.Service = e
			in, input := io.Pipe()
			defer in.Close()
			defer input.Close()
			gate := make(chan struct{})
			out := &notifyWriter{ready: make(chan struct{}), blocked: make(chan struct{}), finished: make(chan struct{}), blockOn: []byte(ansi.SetModeAltScreenSaveCursor), block: gate}
			done := make(chan error, 1)
			go func() { done <- run(context.Background(), service, in, out) }()
			select {
			case <-out.blocked:
			case <-time.After(3 * time.Second):
				close(gate)
				t.Fatalf("alternate-screen write did not block: %q", out.output())
			}
			if !bytes.Contains(out.output(), []byte(ansi.SetModeAltScreenSaveCursor)) {
				close(gate)
				t.Fatalf("output gate started before alternate screen entry: %q", out.output())
			}
			select {
			case <-service.ready:
			case <-time.After(3 * time.Second):
				close(gate)
				t.Fatal("TUI did not subscribe")
			}
			go func() { _, _ = io.WriteString(input, "q") }()
			select {
			case <-service.closedCh:
			case <-time.After(3 * time.Second):
				close(gate)
				t.Fatal("q did not release the owner while output was blocked")
			}
			if p.active.Load() {
				close(gate)
				t.Fatal("owner remained active after q")
			}
			if resume {
				close(gate)
			}
			select {
			case err := <-done:
				if resume && err != nil {
					t.Fatal("restored terminal returned an error", err)
				}
				if !resume && !errors.Is(err, context.DeadlineExceeded) {
					close(gate)
					t.Fatal("stalled terminal was reported as successful", err)
				}
				if resume {
					written := out.output()
					position := 0
					for _, seq := range []string{ansi.ResetModifyOtherKeys, ansi.PopKittyKeyboard(1), ansi.ResetModeAltScreenSaveCursor, ansi.ShowCursor, ansi.ResetModeBracketedPaste} {
						n := bytes.Index(written[position:], []byte(seq))
						if n < 0 {
							t.Fatalf("Run returned before ordered terminal restoration %q: %q", seq, written)
						}
						position += n + len(seq)
					}
				}
			case <-time.After(3 * time.Second):
				close(gate)
				t.Fatal("TUI shutdown did not finish within its bound")
			}
			if !resume {
				close(gate)
				select {
				case <-out.finished:
				case <-time.After(time.Second):
					t.Fatal("blocked output writer did not return after release")
				}
			}
		})
	}
}

func TestSessionCancellationReleasesOwnerDespiteBlockedOutput(t *testing.T) {
	e, p, _ := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake})
	defer e.Close(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	release := make(chan struct{})
	out := &notifyWriter{ready: make(chan struct{}), blocked: make(chan struct{}), block: release}
	done := make(chan error, 1)
	go func() { done <- run(ctx, e, in, out) }()
	select {
	case <-out.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("renderer did not start")
	}
	select {
	case <-out.blocked:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("terminal writer did not block")
	}
	cancel()
	deadline := time.After(3 * time.Second)
	for !p.closed.Load() {
		select {
		case <-deadline:
			close(release)
			t.Fatal("terminal blocked native cleanup")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("session did not exit")
	}
}

func TestForegroundKeyboardQuitReleasesOwnerDespiteBlockedOutput(t *testing.T) {
	for _, input := range []string{"q", "\x03"} {
		t.Run(map[string]string{"q": "q", "\x03": "ctrl-c"}[input], func(t *testing.T) {
			e, p, before := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake}, func(config.Config) error { return nil })
			defer e.Close(context.Background())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &subscribedService{Service: e, ready: make(chan struct{})}
			in, writer := io.Pipe()
			defer in.Close()
			defer writer.Close()
			release := make(chan struct{})
			out := &notifyWriter{ready: make(chan struct{}), blocked: make(chan struct{}), finished: make(chan struct{}), blockOn: []byte(ansi.SetModeAltScreenSaveCursor), block: release}
			done := make(chan error, 1)
			observedReady := make(chan uint64, 8)
			filter := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if v, ok := msg.(observed); ok && v.ok {
					select {
					case observedReady <- v.snapshot.Sequence:
					default:
					}
				}
				return msg
			})
			go func() { done <- run(ctx, s, in, out, filter) }()
			select {
			case <-out.ready:
			case <-time.After(3 * time.Second):
				t.Fatal("renderer did not block")
			}
			select {
			case <-s.ready:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("TUI did not subscribe")
			}
			select {
			case <-out.blocked:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("terminal writer did not block")
			}
			updated, err := e.Execute(context.Background(), model.Command{Operation: "monitor", Monitoring: true})
			if err != nil || updated.Sequence <= before.Sequence || !p.active.Load() {
				close(release)
				t.Fatal("could not enqueue a newer owner snapshot", updated, err)
			}
			observedNewer := false
			deadline := time.After(3 * time.Second)
			for !observedNewer {
				select {
				case sequence := <-observedReady:
					observedNewer = sequence >= updated.Sequence
				case <-deadline:
					close(release)
					t.Fatal("TUI did not process the distinct newer snapshot after output blocked")
				}
			}
			go func() { _, _ = io.WriteString(writer, input) }()
			exitDeadline := time.After(3 * time.Second)
			for !p.closed.Load() {
				select {
				case <-exitDeadline:
					close(release)
					t.Fatal("keyboard exit waited for blocked terminal output")
				default:
					time.Sleep(time.Millisecond)
				}
			}
			if p.active.Load() || ctx.Err() != nil {
				close(release)
				t.Fatal("keyboard exit did not release owner independently of parent context", p.active.Load(), ctx.Err())
			}
			select {
			case <-out.finished:
				close(release)
				t.Fatal("renderer write unexpectedly resumed before release")
			default:
			}
			close(release)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal("keyboard exit returned error", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("TUI did not finish after output resumed")
			}
		})
	}
}

func TestForegroundOutputFailureReleasesActiveOwner(t *testing.T) {
	e, p, _ := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake})
	defer e.Close(context.Background())
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	out := &notifyWriter{ready: make(chan struct{}), err: io.ErrClosedPipe}
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), e, in, out) }()
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) || !p.closed.Load() || p.active.Load() {
			t.Fatal("foreground terminal failure lost its cause or retained the hold", err, p.closed.Load(), p.active.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("foreground terminal failure did not release owner")
	}
}

type subscribedService struct {
	model.Service
	ready chan struct{}
	once  sync.Once
}

func (s *subscribedService) Subscribe(ctx context.Context) (<-chan model.Snapshot, error) {
	updates, err := s.Service.Subscribe(ctx)
	s.once.Do(func() { close(s.ready) })
	return updates, err
}

func TestSessionStreamErrorDoesNotReportBubbleTeaCancellation(t *testing.T) {
	cleanupErr := errors.New("service cleanup failed")
	s := &fakeService{err: model.ErrNoInstance, closeErr: cleanupErr}
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	err := run(context.Background(), s, in, io.Discard, tea.WithoutRenderer())
	if !errors.Is(err, model.ErrNoInstance) || !errors.Is(err, cleanupErr) || strings.Contains(err.Error(), "program was killed") {
		t.Fatal("stream or cleanup error was obscured by Bubble Tea cancellation", err)
	}
}

type panicSubscribeService struct{ *fakeService }

func (s *panicSubscribeService) Subscribe(context.Context) (<-chan model.Snapshot, error) {
	panic("subscribe panic")
}

func TestSessionSubscribePanicIsReportedAndClosedOnce(t *testing.T) {
	s := &panicSubscribeService{fakeService: &fakeService{}}
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	err := run(context.Background(), s, in, io.Discard, tea.WithoutRenderer())
	if !errors.Is(err, tea.ErrProgramPanic) || s.closed.Load() != 1 {
		t.Fatal("recovered program panic was hidden or service closed more than once", err, s.closed.Load())
	}
}

func TestEveryForegroundExitClosesTheServiceOnce(t *testing.T) {
	for _, name := range []string{"q", "ctrl+c", "cancelled", "input error", "output error", "panic", "stopped elsewhere", "stopped before the screen"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fake := &fakeService{updates: make(chan model.Snapshot, 1), ready: make(chan struct{})}
			fake.updates <- model.Snapshot{SchemaVersion: 1, Sequence: 1}
			var service model.Service = fake
			ready := fake.ready
			broken := errors.New("terminal is gone")
			out := &notifyWriter{ready: make(chan struct{})}
			switch name {
			case "output error":
				out.err = broken
			case "panic":
				service = &panicSubscribeService{fakeService: fake}
				close(ready)
			case "stopped elsewhere":
				service = &snapshotErrorService{fakeService: fake, snapshotErr: model.ErrStopped}
			case "stopped before the screen":
				fake.err = model.ErrStopped
			}
			in, keys := io.Pipe()
			defer in.Close()
			defer keys.Close()
			done := make(chan error, 1)
			go func() { done <- Run(ctx, service, in, out, true) }()
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
				t.Fatal("session did not subscribe")
			}
			switch name {
			case "q":
				go func() { _, _ = io.WriteString(keys, "q") }()
			case "ctrl+c":
				go func() { _, _ = io.WriteString(keys, "\x03") }()
			case "cancelled":
				cancel()
			case "input error":
				_ = keys.CloseWithError(broken)
			case "stopped elsewhere":
				close(fake.updates)
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("session did not exit")
			}
			switch name {
			case "input error", "output error":
				if !errors.Is(err, broken) {
					t.Fatal("terminal error was not reported", err)
				}
			case "panic":
				if !errors.Is(err, tea.ErrProgramPanic) {
					t.Fatal("panic was not reported", err)
				}
			default:
				if err != nil {
					t.Fatal("clean exit returned an error", err)
				}
			}
			if fake.closed.Load() != 1 {
				t.Fatal("service was closed", fake.closed.Load(), "times")
			}
		})
	}
}

func TestCanceledSessionDoesNotClassifyClosedStreamAsDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &fakeService{}
	m := fresh()
	m.ctx, m.service = ctx, s
	stops := 0
	m.stop = func() { stops++ }
	m, _ = update(m, observed{})
	if m.err != nil || !m.quit || stops != 1 || s.snapshotCalls.Load() != 0 {
		t.Fatal("canceled stream was classified as an owner disconnect", m.err, m.quit, stops, s.snapshotCalls.Load())
	}
}

type snapshotErrorService struct {
	*fakeService
	snapshotErr error
}

func (s *snapshotErrorService) Snapshot(context.Context) (model.Snapshot, error) {
	return model.Snapshot{}, s.snapshotErr
}

func TestAttachedDisconnectKeepsUncertaintyAndUnderlyingError(t *testing.T) {
	updates := make(chan model.Snapshot)
	close(updates)
	s := &snapshotErrorService{
		fakeService: &fakeService{updates: updates},
		snapshotErr: model.ErrNoInstance,
	}
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	err := run(context.Background(), s, in, io.Discard, tea.WithoutRenderer())
	if !errors.Is(err, model.ErrNoInstance) || !strings.Contains(err.Error(), "protection is unconfirmed") || strings.Contains(err.Error(), "program was killed") {
		t.Fatal("attached disconnect lost its uncertainty or cause", err)
	}
}

func TestForegroundContextCancellationIsCleanAndReleasesOwner(t *testing.T) {
	e, p, _ := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake})
	defer e.Close(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &subscribedService{Service: e, ready: make(chan struct{})}
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() { done <- run(ctx, s, in, io.Discard, tea.WithoutRenderer()) }()
	select {
	case <-s.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not subscribe")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("foreground cancellation was reported as an error", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not exit after cancellation")
	}
	if !p.closed.Load() || p.active.Load() {
		t.Fatal("foreground cancellation did not release native power")
	}
}

func TestForegroundObservedOwnerStopIsClean(t *testing.T) {
	e, p, _ := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake})
	defer e.Close(context.Background())
	s := &subscribedService{Service: e, ready: make(chan struct{})}
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), s, in, io.Discard, tea.WithoutRenderer()) }()
	select {
	case <-s.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not subscribe")
	}
	if _, err := e.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
		t.Fatal("owner stop failed", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("confirmed in-process stop was reported as uncertain", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TUI did not exit after owner stop")
	}
	if !p.closed.Load() || p.active.Load() {
		t.Fatal("owner stop did not release native power")
	}
}

func TestAttachedQuitAndOutputFailurePreserveOwnerAndTimer(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "quit", true: "output-error"}[fail], func(t *testing.T) {
			e, p, before := acceptedOwner(t, model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
			defer e.Close(context.Background())
			s := &detached{Service: e}
			in, w := io.Pipe()
			defer in.Close()
			defer w.Close()
			out := &notifyWriter{ready: make(chan struct{})}
			if fail {
				out.err = io.ErrClosedPipe
			}
			done := make(chan error, 1)
			go func() { done <- run(context.Background(), s, in, out) }()
			select {
			case <-out.ready:
			case <-time.After(3 * time.Second):
				t.Fatal("render not started")
			}
			if !fail {
				time.Sleep(50 * time.Millisecond)
				go func() { _, _ = w.Write([]byte("q")) }()
			}
			select {
			case err := <-done:
				if !fail && err != nil {
					t.Fatal(err)
				}
				if fail && !errors.Is(err, io.ErrClosedPipe) {
					t.Fatal("output failure was not preserved", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("session did not exit")
			}
			after, err := e.Snapshot(context.Background())
			if err != nil || !after.Deadline.Equal(*before.Deadline) || after.Mode != model.Awake || !after.NativeRequestActive || !after.NativeRequestAccepted || !after.Hold.OSAccepted || !p.active.Load() || p.closed.Load() || s.closed.Load() != 1 {
				t.Fatal("attachment changed owner", after, err, s.closed.Load())
			}
		})
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestTerminalIOReadAfterCancellationIsCleanEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	readErr := errors.New("read console input: aborted")
	failCalled := false
	reader := &terminalIO{
		reader: failingReader{err: readErr},
		ctx:    ctx,
		fail:   func(error) { failCalled = true },
	}
	n, err := reader.Read(make([]byte, 1))
	if n != 0 || !errors.Is(err, io.EOF) || failCalled {
		t.Fatal("read error after session cancellation was not normalized", n, err, failCalled)
	}
}

func TestTerminalIOReadBeforeCancellationPreservesError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readErr := errors.New("console read failed")
	var got error
	reader := &terminalIO{
		reader: failingReader{err: readErr},
		ctx:    ctx,
		fail:   func(err error) { got = err },
	}
	n, err := reader.Read(make([]byte, 1))
	if n != 0 || !errors.Is(err, readErr) || !errors.Is(got, readErr) {
		t.Fatal("real input error was not preserved and reported", n, err, got)
	}
}

func TestDisconnectAndInvalidSnapshotCloseSession(t *testing.T) {
	for _, msg := range []tea.Msg{observed{}, observed{snapshot: model.Snapshot{SchemaVersion: 9}, ok: true}, stream{err: model.ErrNoInstance}} {
		m := fresh()
		calls := 0
		m.stop = func() { calls++ }
		m, cmd := update(m, msg)
		if cmd == nil || m.err == nil || calls != 1 {
			t.Fatal("disconnect not terminal")
		}
	}
	s := &fakeService{updates: make(chan model.Snapshot), ready: make(chan struct{})}
	in, w := io.Pipe()
	defer in.Close()
	defer w.Close()
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), s, in, io.Discard, tea.WithoutRenderer()) }()
	<-s.ready
	close(s.updates)
	select {
	case err := <-done:
		if err == nil || s.closed.Load() != 1 {
			t.Fatal(err, s.closed.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disconnect leaked session")
	}
}
