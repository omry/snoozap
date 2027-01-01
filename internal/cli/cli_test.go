package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/omry/snoozap/internal/cli"
	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/engine"
	"github.com/omry/snoozap/internal/model"
	"github.com/omry/snoozap/internal/tui"
)

type power struct{ deny bool }

func (p power) SetRequired(_ context.Context, on bool) error {
	if p.deny && on {
		return errors.New("native denial")
	}
	return nil
}
func (power) Close() error { return nil }

type attached struct {
	model.Service
	closed *int
}

func (s attached) Close(context.Context) error { *s.closed++; return nil }

func fixture(t *testing.T, deny bool) *engine.Engine {
	t.Helper()
	e := engine.New(context.Background(), power{deny}, nil, "", engine.Options{Configuration: config.Empty(), ReadPower: func(context.Context) (model.Battery, error) { return model.Battery{Source: "ac", Known: true}, nil }, Save: func(config.Config) error { return nil }})
	t.Cleanup(func() { e.Close(context.Background()) })
	return e
}
func neverStart(t *testing.T) cli.Factory {
	t.Helper()
	return func(context.Context, string) (model.Service, error) {
		t.Error("attached command started an owner")
		return nil, errors.New("unexpected owner")
	}
}
func TestAttachedCommandsShareOneOwnerAndDetach(t *testing.T) {
	e := fixture(t, false)
	closes := 0
	connects := 0
	connector := func(context.Context) (model.Service, error) { connects++; return attached{e, &closes}, nil }
	dir := t.TempDir()
	cfg := filepath.Join(dir, "candidate with spaces.json")
	export := filepath.Join(dir, "export with spaces.json")
	history := filepath.Join(dir, "history with spaces.json")
	if err := os.WriteFile(cfg, []byte(`{"schema_version":1,"probes":{},"rules":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"mode", "awake", "--for", "1h"}, {"status", "--json"}, {"monitor", "off"}, {"history", "--json"}, {"history"}, {"history", "export", history}, {"history", "clear"}, {"config", "apply", cfg}, {"config", "export", export}, {"mode", "allow-sleep"}, {"mode", "auto"},
	} {
		var out, stderr bytes.Buffer
		if code := cli.Run(context.Background(), args, strings.NewReader(""), &out, &stderr, neverStart(t), connector); code != 0 {
			t.Fatal(args, code, stderr.String())
		}
		if _, err := e.Snapshot(context.Background()); err != nil {
			t.Fatal("attached command stopped owner", args, err)
		}
		if args[0] == "status" {
			var s model.Snapshot
			if json.Unmarshal(out.Bytes(), &s) != nil || s.SchemaVersion != 1 || s.Mode != model.Awake || !s.Hold.OSAccepted {
				t.Fatal(out.String())
			}
		}
	}
	if connects != 11 || closes != connects {
		t.Fatal("attached connection lifetime", connects, closes)
	}
	data, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Parse(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if code := cli.Run(context.Background(), []string{"stop"}, strings.NewReader(""), io.Discard, io.Discard, neverStart(t), connector); code != 0 {
		t.Fatal(code)
	}
	if _, err := e.Snapshot(context.Background()); !errors.Is(err, model.ErrStopped) {
		t.Fatal("stop only detached", err)
	}
}
func TestAttachedExitCodesAndInvalidInputDoNotStartAnOwner(t *testing.T) {
	for _, test := range []struct {
		err  error
		code int
	}{{model.ErrNoInstance, 3}, {model.ErrInvalidInput, 2}, {errors.New("operational error"), 1}} {
		code := cli.Run(context.Background(), []string{"status"}, strings.NewReader(""), io.Discard, io.Discard, neverStart(t), func(context.Context) (model.Service, error) { return nil, test.err })
		if code != test.code {
			t.Fatal(code, test.code)
		}
	}
	for _, args := range [][]string{{"mode", "auto", "--for", "1h"}, {"mode", "awake", "--for", "0s"}, {"mode", "awake", "--for", "999999999h"}, {"status", "--raw"}, {"history", "clear", "extra"}, {"monitor", "maybe"}, {"stop", "extra"}, {"config", "apply", "missing.json"}, {"shell", "anything"}} {
		code := cli.Run(context.Background(), args, strings.NewReader(""), io.Discard, io.Discard, neverStart(t), func(context.Context) (model.Service, error) {
			t.Error("invalid command attempted attachment", args)
			return nil, model.ErrNoInstance
		})
		if code != 2 {
			t.Fatal(args, code)
		}
	}
}
func TestStatusSuccessDoesNotClaimNativeProtection(t *testing.T) {
	e := fixture(t, true)
	_, _ = e.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake})
	closes := 0
	var out bytes.Buffer
	code := cli.Run(context.Background(), []string{"status", "--json"}, strings.NewReader(""), &out, io.Discard, neverStart(t), func(context.Context) (model.Service, error) { return attached{e, &closes}, nil })
	var s model.Snapshot
	if code != 0 || json.Unmarshal(out.Bytes(), &s) != nil || !s.Hold.Requested || s.Hold.OSAccepted || len(s.Limitations) == 0 {
		t.Fatal(code, out.String())
	}
}
func TestOfflineCheckNeverConnectsAndReportsResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"probes":{},"rules":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := cli.Run(context.Background(), []string{"config", "check", path}, strings.NewReader(""), &out, io.Discard, neverStart(t), func(context.Context) (model.Service, error) {
		t.Error("offline check contacted owner")
		return nil, model.ErrNoInstance
	})
	if code != 0 || !strings.Contains(out.String(), "Configuration valid") {
		t.Fatal(code, out.String())
	}
}
func TestForegroundConsoleExitsWhenAttachedCallerStopsOwner(t *testing.T) {
	e := fixture(t, false)
	in, writer := io.Pipe()
	defer writer.Close()
	defer in.Close()
	ready := make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- cli.Run(context.Background(), []string{"run"}, in, io.Discard, io.Discard, func(context.Context, string) (model.Service, error) { close(ready); return e, nil })
	}()
	<-ready
	if _, err := e.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
		t.Fatal(err)
	}
	// Startup can race stop: either a clean observed exit or an operational
	// startup observation error is truthful, and neither may retain a hold.
	var code int
	select {
	case code = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("foreground console retained stopped owner")
	}
	if code != 0 && code != 1 {
		t.Fatal(code)
	}
}

type wakeOwner struct {
	model.Service
	requests *[]model.WakeRequest
	status   model.WakeStatus
	err      error
}

func (s wakeOwner) Wake(_ context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	*s.requests = append(*s.requests, r)
	return s.status, s.err
}
func (wakeOwner) Close(context.Context) error { return nil }

func TestWakeCommands(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	e := fixture(t, false)
	var requests []model.WakeRequest
	run := func(s model.Service, args ...string) (int, string, string) {
		var out, stderr bytes.Buffer
		code := cli.Run(context.Background(), append([]string{"wake"}, args...), strings.NewReader(""), &out, &stderr, neverStart(t), func(context.Context) (model.Service, error) { return s, nil })
		return code, out.String(), stderr.String()
	}
	seen := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
	owner := wakeOwner{Service: e, requests: &requests, status: model.WakeStatus{Network: "Home", Reason: "a reason", Enabled: true, Full: true, Computers: []model.WakeComputer{
		{ID: id, Name: "DESK", Address: "02-00-5e-10-00-01", OtherAddress: "02-00-5e-10-00-02", State: "not-seen", LastSeen: seen, Kept: true, Wake: &model.WakeResult{Result: model.WakeUnconfirmed}}}}}
	for _, args := range [][]string{{"list"}, {"network", "on"}, {"network", "off"}, {"allow", "on"}, {"allow", "off"}, {"keep", id}, {"forget", id}} {
		code, out, stderr := run(owner, args...)
		if code != 0 || stderr != "" {
			t.Fatal(args, code, stderr)
		}
		for _, text := range []string{`Wake on this network ("Home"): on`, "Allow this computer to be woken: off, announced now: false", "Unavailable: a reason", "The list is full", id + ` "DESK" state=not-seen last_seen=` + seen.Format(time.RFC3339) + " kept=true address=02-00-5e-10-00-01 wake=unconfirmed announces=02-00-5e-10-00-02"} {
			if !strings.Contains(out, text) {
				t.Errorf("%v: missing %q in %s", args, text, out)
			}
		}
	}
	if !slices.Equal(requests, []model.WakeRequest{{Action: "list"}, {Action: "network-on"}, {Action: "network-off"}, {Action: "allow-on"}, {Action: "allow-off"}, {Action: "keep", ID: id}, {Action: "forget", ID: id}}) {
		t.Fatal(requests)
	}
	for _, args := range [][]string{{}, {"list", "x"}, {"network"}, {"network", "maybe"}, {"allow", "on", "x"}, {"keep"}, {"keep", "DESK"}, {"forget", "02-00-5e-10-00-01"}, {"send"}, {"send", "02-00-5e-10-00-01"}, {"send", "DESK"}, {"send", id, "9"}} {
		if code, _, _ := run(owner, args...); code != 2 {
			t.Error(args, code)
		}
	}
	// A refused request is an error.
	owner.status.Failure = "refused"
	if code, out, stderr := run(owner, "network", "on"); code != 1 || out != "" || !strings.Contains(stderr, "refused") {
		t.Fatal(code, out, stderr)
	}
	owner.err = errors.New("lost")
	if code, _, _ := run(owner, "list"); code != 1 {
		t.Fatal(code)
	}
	closes := 0
	if code, _, stderr := run(attached{e, &closes}, "list"); code != 1 || !strings.Contains(stderr, "unavailable") {
		t.Fatal(code, stderr)
	}
}

// wakingOwner returns one more result of its list for each request.
type wakingOwner struct {
	model.Service
	requests *[]model.WakeRequest
	results  []string
}

func (s wakingOwner) Wake(_ context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	*s.requests = append(*s.requests, r)
	result := s.results[min(len(*s.requests), len(s.results))-1]
	if result == "lost" {
		return model.WakeStatus{}, errors.New("lost")
	}
	if result == "refused" {
		return model.WakeStatus{Failure: "refused"}, nil
	}
	if result == "forgotten" {
		return model.WakeStatus{}, nil
	}
	c := model.WakeComputer{ID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", Name: "DESK"}
	if result != "" {
		c.Wake = &model.WakeResult{Result: result}
	}
	return model.WakeStatus{Computers: []model.WakeComputer{{ID: "OTHER", Wake: &model.WakeResult{Result: model.WakeReachable}}, c}}, nil
}
func (wakingOwner) Close(context.Context) error { return nil }

func TestWakeSendWaitsForTheFinalResult(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, test := range []struct {
		results []string
		code    int
		out     string
		err     string
	}{
		{[]string{model.WakeSent, model.WakeSent, model.WakeReachable}, 0, "packet_sent: Packets sent. Waiting up to 60 seconds for an answer.\ntarget_reachable: The computer answers now.\n", ""},
		{[]string{model.WakeAlready}, 0, "already_reachable: The computer already answers.\n", ""},
		{[]string{model.WakeUnconfirmed}, 1, "unconfirmed: The computer did not answer within 60 seconds.\n", ""},
		{[]string{model.WakeSendFailed}, 1, "send_failed: The packets could not be sent.\n", ""},
		{[]string{model.WakeWrongNetwork}, 1, "wrong_network: Wake is not in use on the network of this computer.\n", ""},
		{[]string{"refused"}, 1, "", "refused\n"},
		{[]string{model.WakeSent, "lost"}, 1, "packet_sent: Packets sent. Waiting up to 60 seconds for an answer.\n", "lost\n"},
		{[]string{model.WakeSent, ""}, 1, "packet_sent: Packets sent. Waiting up to 60 seconds for an answer.\n", "The result of this wake is not available any more\n"},
		{[]string{model.WakeSent, "forgotten"}, 1, "packet_sent: Packets sent. Waiting up to 60 seconds for an answer.\n", "The computer is not remembered any more\n"},
	} {
		t.Run(strings.Join(test.results, " "), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var requests []model.WakeRequest
				var out, stderr bytes.Buffer
				start := time.Now()
				code := cli.Run(context.Background(), []string{"wake", "send", id}, strings.NewReader(""), &out, &stderr, neverStart(t), func(context.Context) (model.Service, error) {
					return wakingOwner{requests: &requests, results: test.results}, nil
				})
				if code != test.code || out.String() != test.out || stderr.String() != test.err {
					t.Fatal(code, out.String(), stderr.String())
				}
				// One send, then one list for each second.
				if len(requests) != len(test.results) || requests[0] != (model.WakeRequest{Action: "send", ID: id}) || time.Since(start) != time.Duration(len(requests)-1)*time.Second {
					t.Fatal(requests, time.Since(start))
				}
				for _, r := range requests[1:] {
					if r != (model.WakeRequest{Action: "list"}) {
						t.Fatal(requests)
					}
				}
			})
		})
	}
}

func TestTUIRejectsNonTerminalBeforeStartingOrConnecting(t *testing.T) {
	for _, args := range [][]string{{"tui"}, {"run", "--tui"}, {"run", "--tui", "--data-dir", t.TempDir()}} {
		var stderr bytes.Buffer
		code := cli.Run(context.Background(), args, strings.NewReader("q"), io.Discard, &stderr, neverStart(t), func(context.Context) (model.Service, error) {
			t.Fatal("non-TTY attempted attachment")
			return nil, model.ErrUnavailable
		})
		if code != 1 || !strings.Contains(stderr.String(), "interactive terminal") {
			t.Fatal(args, code, stderr.String())
		}
	}
}

type recordedExecutes struct {
	model.Service
	operations *[]string
}

func (s recordedExecutes) Execute(ctx context.Context, c model.Command) (model.Snapshot, error) {
	*s.operations = append(*s.operations, c.Operation)
	return s.Service.Execute(ctx, c)
}

func TestConsoleRefusesTheScreenWithoutACommand(t *testing.T) {
	var operations []string
	var out, stderr bytes.Buffer
	code := cli.Run(context.Background(), []string{"run"}, strings.NewReader("tui\nmonitor on\n"), &out, &stderr, func(context.Context, string) (model.Service, error) {
		return recordedExecutes{fixture(t, false), &operations}, nil
	})
	if code != 1 || !strings.Contains(stderr.String(), "tui is unavailable") || len(operations) != 1 || operations[0] != "monitor" {
		t.Fatal("console tui sent a command or was not refused", code, operations, stderr.String())
	}
}

// observedOwner gives one fixed snapshot to every reader.
type observedOwner struct {
	model.Service
	snapshot model.Snapshot
}

func (s observedOwner) Snapshot(context.Context) (model.Snapshot, error) { return s.snapshot, nil }
func (s observedOwner) Subscribe(context.Context) (<-chan model.Snapshot, error) {
	updates := make(chan model.Snapshot, 1)
	updates <- s.snapshot
	return updates, nil
}
func (observedOwner) Close(context.Context) error { return nil }

type screenText struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (s *screenText) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(b)
}
func (s *screenText) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ansi.Strip(s.text.String())
}

// screenOf runs the real terminal session until it has shown the snapshot.
func screenOf(t *testing.T, s model.Snapshot) string {
	t.Helper()
	in, keys := io.Pipe()
	defer in.Close()
	defer keys.Close()
	out := &screenText{}
	done := make(chan error, 1)
	go func() { done <- tui.Run(context.Background(), observedOwner{snapshot: s}, in, out, false) }()
	// The test has no console, so report its size in the input stream. Repeat it:
	// Bubble Tea's own 0x0 start size can arrive after the first report. The same
	// writer sends q last, so no later report can follow it.
	shown := make(chan struct{})
	go func() {
		for {
			select {
			case <-shown:
				_, _ = io.WriteString(keys, "q")
				return
			case <-time.After(20 * time.Millisecond):
				if _, err := io.WriteString(keys, "\x1b[48;24;100;480;1000t"); err != nil {
					return
				}
			}
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "Selected: ") {
		if time.Now().After(deadline) {
			t.Fatal("screen did not show the snapshot", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(shown)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("screen did not exit")
	}
	return out.String()
}

func TestScreenAndStatusReportTheSameSnapshot(t *testing.T) {
	until := time.Now().Add(time.Hour)
	held := func(s model.Snapshot) model.Snapshot {
		s.DesiredHold, s.NativeRequestActive, s.NativeRequestAccepted = true, true, true
		s.Hold = model.Hold{Requested: true, OSAccepted: true}
		return s
	}
	for _, tc := range []struct {
		name, title, remaining string
		s                      model.Snapshot
	}{
		{"timed", "Keeping awake", "61m 01s remaining; then Auto", held(model.Snapshot{Mode: model.Awake, Deadline: &until, RemainingMS: 3660001, Reason: "Timed stay awake"})},
		{"manual", "Keeping awake", "", held(model.Snapshot{Mode: model.Awake, Reason: "Manual stay awake"})},
		{"automatic", "Keeping awake", "", held(model.Snapshot{Mode: model.Auto, Activity: model.Active, Monitoring: true, Reason: "Rule work is active"})},
		{"unknown source", "Activity unconfirmed", "", model.Snapshot{Mode: model.Auto, Activity: model.Unknown, Monitoring: true, Reason: "Source did not answer"}},
		{"battery", "Sleep prevention paused", "", model.Snapshot{Mode: model.Awake, Reason: "Battery cutoff", Battery: model.Battery{Known: true, Source: "battery", Blocked: true, Reason: "Battery cutoff"}}},
		{"failed request", "Sleep prevention failed", "", model.Snapshot{Mode: model.Awake, DesiredHold: true, Hold: model.Hold{Requested: true}, NativeError: "Windows refused", Reason: "Manual Stay awake"}},
		{"failed release", "Sleep prevention failed", "", model.Snapshot{Mode: model.AllowSleep, NativeRequestActive: true, NativeError: "Windows refused", Reason: "Allow sleep"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.s.SchemaVersion, tc.s.Sequence = 1, 7
			status := func(args ...string) string {
				var out bytes.Buffer
				if code := cli.Run(context.Background(), append([]string{"status"}, args...), strings.NewReader(""), &out, io.Discard, neverStart(t), func(context.Context) (model.Service, error) { return observedOwner{snapshot: tc.s}, nil }); code != 0 {
					t.Fatal(code)
				}
				return out.String()
			}
			var reported model.Snapshot
			if err := json.Unmarshal([]byte(status("--json")), &reported); err != nil {
				t.Fatal(err)
			}
			line, screen := status(), screenOf(t, tc.s)
			active, accepted := reported.NativeRequestActive, reported.NativeRequestAccepted
			if reported.DesiredHold != reported.Hold.Requested || accepted != reported.Hold.OSAccepted || accepted && !active {
				t.Fatal("the case is not a state that the engine reports", reported)
			}
			for text, want := range map[string]bool{
				"SnooZap | " + tc.title:                true,
				"Selected: " + string(reported.Mode):   true,
				reported.Reason:                        true,
				"OS accepted the request":              accepted,
				"No accepted sleep-prevention request": !active,
				"Earlier request is still active":      active && !accepted,
				"remaining; then Auto":                 reported.Deadline != nil,
				"Native failure: " + "Windows refused": reported.NativeError != "",
			} {
				if strings.Contains(screen, text) != want {
					t.Errorf("screen contains %q = %t: %q", text, !want, screen)
				}
			}
			if !strings.Contains(screen, tc.remaining) || reported.RemainingMS != tc.s.RemainingMS {
				t.Errorf("remaining time differs: %q %d", screen, reported.RemainingMS)
			}
			if want := fmt.Sprintf("mode=%s desired=%t native_request_active=%t accepted=%t: %s\n", reported.Mode, reported.Hold.Requested, active, accepted, reported.Reason); line != want {
				t.Errorf("status output is %q, not %q", line, want)
			}
		})
	}
}
