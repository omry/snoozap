//go:build windows

package windows_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/omry/snoozap/internal/app"
	"github.com/omry/snoozap/internal/cli"
	"github.com/omry/snoozap/internal/history"
	"github.com/omry/snoozap/internal/ipc"
	"github.com/omry/snoozap/internal/model"
	native "github.com/omry/snoozap/internal/platform/windows"
	"golang.org/x/sys/windows"
)

func TestTUIConsoleChild(t *testing.T) {
	if os.Getenv("SNOOZAP_TUI_CHILD") != "1" {
		t.Skip("ConPTY fixture child")
	}
	stopDiagnostics := watchChildShutdown(t)
	defer stopDiagnostics()
	// The test runner redirects its own standard handles. Open this child's
	// actual ConPTY console instead of inheriting those redirected log files.
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Like the console command, leave both handles open until the process exits.
	// Bubble Tea's reader can enter one more console read while q cancels it, and
	// CloseHandle would wait for that read.
	// Match the actual console entry point, including the cancellable Windows
	// standard-input path used by Bubble Tea's terminal reader.
	if err = windows.SetStdHandle(windows.STD_INPUT_HANDLE, windows.Handle(in.Fd())); err != nil {
		t.Fatal(err)
	}
	if err = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, windows.Handle(out.Fd())); err != nil {
		t.Fatal(err)
	}
	previousIn, previousOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	defer func() {
		_ = windows.SetStdHandle(windows.STD_INPUT_HANDLE, windows.Handle(previousIn.Fd()))
		_ = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, windows.Handle(previousOut.Fd()))
		os.Stdin, os.Stdout = previousIn, previousOut
	}()
	args := []string{"tui"}
	if dir := os.Getenv("SNOOZAP_TUI_OWNER_DIR"); dir != "" {
		args = []string{"run", "--tui", "--data-dir", dir}
	}
	var inputMode, outputMode uint32
	if err = windows.GetConsoleMode(windows.Handle(in.Fd()), &inputMode); err != nil {
		t.Fatal("read initial input mode", err)
	}
	if err = windows.GetConsoleMode(windows.Handle(out.Fd()), &outputMode); err != nil {
		t.Fatal("read initial output mode", err)
	}
	code := cli.Run(context.Background(), args, in, out, out, app.Start, childConnector(t))
	want, _ := strconv.Atoi(os.Getenv("SNOOZAP_TUI_EXIT"))
	if code != want {
		t.Fatalf("TUI exited with status %d, not %d", code, want)
	}
	var restoredInput, restoredOutput uint32
	if err = windows.GetConsoleMode(windows.Handle(in.Fd()), &restoredInput); err != nil || restoredInput != inputMode {
		t.Fatalf("input console mode was not restored: %08x != %08x (%v)", restoredInput, inputMode, err)
	}
	if err = windows.GetConsoleMode(windows.Handle(out.Fd()), &restoredOutput); err != nil || restoredOutput != outputMode {
		t.Fatalf("output console mode was not restored: %08x != %08x (%v)", restoredOutput, outputMode, err)
	}
	// A failed check also ends this process with status 1, so report success separately.
	if err = os.WriteFile(os.Getenv("SNOOZAP_TUI_PASSED"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if want != 0 {
		// Return the status that the real console command returns.
		os.Exit(code)
	}
}

type foreignService struct{ model.Service }

func (foreignService) Close(context.Context) error { return nil }

// childConnector selects how the attached session reaches its owner. The first
// dial is the initial subscription. The waiting dialer stops only the second
// dial, which belongs to the first request that the test sends.
func childConnector(t *testing.T) cli.Connector {
	dial := ipc.Dialer(ipc.Dial)
	switch os.Getenv("SNOOZAP_TUI_CONNECTOR") {
	case "foreign":
		return func(context.Context) (model.Service, error) { return foreignService{}, nil }
	case "waiting":
		var dials atomic.Int32
		dial = func(ctx context.Context) (ipc.Conn, error) {
			if dials.Add(1) == 2 {
				if err := os.WriteFile(os.Getenv("SNOOZAP_TUI_DIAL_WAITS"), nil, 0o600); err != nil {
					t.Error(err)
				}
				for !exists(os.Getenv("SNOOZAP_TUI_DIAL_CONTINUES")) {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			return ipc.Dial(ctx)
		}
	}
	return func(context.Context) (model.Service, error) { return ipc.NewClient(dial), nil }
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func watchChildShutdown(t *testing.T) func() {
	t.Helper()
	stackFile, marker := os.Getenv("SNOOZAP_TUI_STACK_FILE"), os.Getenv("SNOOZAP_TUI_QUIT_MARKER")
	if stackFile == "" || marker == "" {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if _, err := os.Stat(marker); err != nil {
					continue
				}
				timer := time.NewTimer(3 * time.Second)
				select {
				case <-done:
					timer.Stop()
					return
				case <-timer.C:
					file, err := os.Create(stackFile)
					if err == nil {
						if profile := pprof.Lookup("goroutine"); profile != nil {
							_ = profile.WriteTo(file, 2)
						}
						_ = file.Close()
					}
					return
				}
			}
		}
	}()
	return func() { close(done) }
}

type tuiConsole struct {
	input      *os.File
	process    windows.Handle
	console    windows.Handle
	stackFile  string
	quitMarker string
	passed     string
	mu         sync.Mutex
	output     string
}

func startTUIConsole(t *testing.T, dir string) *tuiConsole {
	t.Helper()
	t.Setenv("SNOOZAP_TUI_CHILD", "1")
	t.Setenv("SNOOZAP_TUI_OWNER_DIR", dir)
	diagnostics := os.Getenv("SNOOZAP_TUI_COVER_DIR")
	if diagnostics == "" {
		diagnostics = t.TempDir()
	} else if err := os.MkdirAll(diagnostics, 0o700); err != nil {
		t.Fatal("create coverage diagnostics directory", err)
	}
	name := fmt.Sprintf("child-%d-%d", os.Getpid(), time.Now().UnixNano())
	stackFile := filepath.Join(diagnostics, name+"-goroutines.txt")
	quitMarker := filepath.Join(diagnostics, name+"-q-sent")
	t.Setenv("SNOOZAP_TUI_STACK_FILE", stackFile)
	t.Setenv("SNOOZAP_TUI_QUIT_MARKER", quitMarker)
	passed := filepath.Join(t.TempDir(), "passed")
	t.Setenv("SNOOZAP_TUI_PASSED", passed)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out, ow, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &tuiConsole{input: w, stackFile: stackFile, quitMarker: quitMarker, passed: passed}
	if err = windows.CreatePseudoConsole(windows.Coord{X: 100, Y: 25}, windows.Handle(r.Fd()), windows.Handle(ow.Fd()), 0, &c.console); err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer ow.Close()
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attrs.Delete()
	// This attribute takes the opaque HPCON value, not a pointer to that value.
	update := windows.NewLazySystemDLL("kernel32.dll").NewProc("UpdateProcThreadAttribute")
	if ok, _, callErr := update.Call(uintptr(unsafe.Pointer(attrs.List())), 0, windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, uintptr(c.console), unsafe.Sizeof(c.console), 0, 0); ok == 0 {
		t.Fatal(callErr)
	}
	si := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{}))}, ProcThreadAttributeList: attrs.List()}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{exe, "-test.run=^TestTUIConsoleChild$"}
	if dir := os.Getenv("SNOOZAP_TUI_COVER_DIR"); dir != "" {
		args = append(args, "-test.coverprofile="+filepath.Join(dir, fmt.Sprintf("child-%d-%d.cover", os.Getpid(), w.Fd())))
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		t.Fatal(err)
	}
	pi := windows.ProcessInformation{}
	if err = windows.CreateProcess(nil, line, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT, nil, nil, &si.StartupInfo, &pi); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(pi.Thread)
	c.process = pi.Process
	go func() {
		b := make([]byte, 8192)
		for {
			n, err := out.Read(b)
			if n > 0 {
				c.mu.Lock()
				c.output += string(b[:n])
				if len(c.output) > 262144 {
					c.output = c.output[len(c.output)-262144:]
				}
				c.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		windows.TerminateProcess(c.process, 1)
		windows.WaitForSingleObject(c.process, 2000)
		c.input.Close()
		windows.ClosePseudoConsole(c.console)
		out.Close()
		windows.CloseHandle(c.process)
	})
	return c
}

func (c *tuiConsole) waitText(t *testing.T, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ok := strings.Contains(c.output, text)
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Fatalf("missing %q in terminal: %q", text, c.output)
}
func (c *tuiConsole) clearOutput() {
	c.mu.Lock()
	c.output = ""
	c.mu.Unlock()
}
func (c *tuiConsole) send(t *testing.T, text string) {
	t.Helper()
	if _, err := io.WriteString(c.input, text); err != nil {
		t.Fatal(err)
	}
	if text == "q" && c.quitMarker != "" {
		if err := os.WriteFile(c.quitMarker, []byte("q"), 0o600); err != nil {
			t.Fatal("mark q for shutdown diagnostics", err)
		}
	}
}
func (c *tuiConsole) waitExit(t *testing.T, want uint32) {
	t.Helper()
	result, err := windows.WaitForSingleObject(c.process, 10000)
	if err != nil || result != windows.WAIT_OBJECT_0 {
		stacks, readErr := os.ReadFile(c.stackFile)
		t.Fatalf("TUI did not exit %d (%v); child goroutine dump path %s (read error %v):\n%s", result, err, c.stackFile, readErr, stacks)
	}
	var code uint32
	if err = windows.GetExitCodeProcess(c.process, &code); err != nil || code != want {
		t.Fatal("TUI exit", code, want, err, c.text())
	}
	if !exists(c.passed) {
		t.Fatal("the child's own checks failed", c.text())
	}
}

// repaint hides and restores the view, so the output holds one complete screen.
func (c *tuiConsole) repaint(t *testing.T) {
	t.Helper()
	c.clearOutput()
	if err := windows.ResizePseudoConsole(c.console, windows.Coord{X: 30, Y: 8}); err != nil {
		t.Fatal(err)
	}
	c.waitText(t, "Resize to at least 32x10")
	c.clearOutput()
	if err := windows.ResizePseudoConsole(c.console, windows.Coord{X: 100, Y: 25}); err != nil {
		t.Fatal(err)
	}
	c.waitText(t, "SnooZap |")
	c.waitText(t, "q detach")
}
func (c *tuiConsole) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.output
}

func TestNativeTUIForegroundOwnsAndReleasesRuntime(t *testing.T) {
	requireNative(t)
	// A real ConPTY exercises CLI terminal detection, Bubble Tea input, Wails-free
	// console composition, and Windows native owner/IPC lifetime.
	c := startTUIConsole(t, t.TempDir())
	c.waitText(t, "Selected: ")
	client := ipc.NewClient(ipc.Dial)
	defer client.Close(context.Background())
	c.waitText(t, "q stop/release")
	c.send(t, "t")
	c.waitText(t, "Enter confirms")
	c.send(t, "1h\r")
	c.waitText(t, "Keeping awake")
	s, err := client.Snapshot(context.Background())
	if err != nil || s.Mode != model.Awake || s.Deadline == nil || s.RemainingMS <= 3500000 || s.RemainingMS > 3600000 {
		t.Fatal("timer entry did not set one hour", s, err)
	}
	assertNativeHoldAccepted(t, s)
	c.send(t, "q")
	c.waitExit(t, 0)
	if _, err = client.Snapshot(context.Background()); !errors.Is(err, model.ErrNoInstance) {
		t.Fatal("foreground q retained owner", err)
	}
}

func TestNativeTUIForegroundStoppedByAnotherClientExitsCleanly(t *testing.T) {
	requireNative(t)
	c := startTUIConsole(t, t.TempDir())
	c.waitText(t, "Selected: ")
	client := ipc.NewClient(ipc.Dial)
	defer client.Close(context.Background())
	c.clearOutput() // the first frame says that no owner is confirmed yet
	if _, err := client.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
		t.Fatal(err)
	}
	c.waitExit(t, 0)
	if strings.Contains(c.text(), "protection is unconfirmed") {
		t.Fatal("a requested stop was reported as uncertain", c.text())
	}
}

func TestNativeTUIAttachedDetachesWithoutChangingOwner(t *testing.T) {
	requireNative(t)
	owner, err := app.Start(context.Background(), filepath.Join(t.TempDir(), "owner"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	before, err := owner.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	assertNativeHoldAccepted(t, before)
	attached := startTUIConsole(t, "")
	attached.waitText(t, "Selected: ")
	attached.waitText(t, "remaining; then Auto")
	attached.waitText(t, "q detach")
	attached.repaint(t)
	// The console can repaint the small view before the application redraws.
	if output := attached.text(); strings.Contains(output[strings.LastIndex(output, "SnooZap |"):], "Resize to at least 32x10") {
		t.Fatal("restored console kept the small-terminal view", output)
	}
	beforeQuit, err := owner.Snapshot(context.Background())
	if err != nil || beforeQuit.Deadline == nil || !beforeQuit.Deadline.Equal(*before.Deadline) || !nativeHoldAccepted(beforeQuit) {
		t.Fatal("attached owner was not accepted before q", beforeQuit, err)
	}
	attached.send(t, "q")
	attached.waitExit(t, 0)
	after, err := owner.Snapshot(context.Background())
	if err != nil || after.Mode != model.Awake || after.Deadline == nil || !after.Deadline.Equal(*before.Deadline) || !nativeHoldAccepted(after) {
		t.Fatal("attached q changed owner", after, err)
	}
	if err = owner.Close(context.Background()); err != nil && !errors.Is(err, model.ErrStopped) {
		t.Fatal(err)
	}
}

func TestNativeTUIAgreesWithStatus(t *testing.T) {
	requireNative(t)
	fixture, _ := applicationFixture(t)
	data, err := json.Marshal(map[string]any{"schema_version": 1, "probes": map[string]any{"app": map[string]any{"type": "process", "executable": fixture, "interval_ms": 1000, "timeout_ms": 900}}, "rules": []any{map[string]any{"id": "work", "when": map[string]any{"probe": "app"}}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "owner")
	if err = native.SaveConfig(dir, data); err != nil {
		t.Fatal(err)
	}
	owner, err := app.Start(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	remaining := regexp.MustCompile(`(\d+)m (\d\d)s remaining`)
	c := startTUIConsole(t, "")
	c.waitText(t, "Selected: ")
	for _, control := range []struct {
		keys  string
		mode  model.Mode
		timed bool
	}{{"t", model.Awake, true}, {"w", model.Awake, false}, {"a", model.Auto, false}, {"s", model.AllowSleep, false}} {
		c.clearOutput()
		c.send(t, control.keys)
		if control.timed {
			c.waitText(t, "Enter confirms")
			c.send(t, "1h\r")
		}
		var status model.Snapshot
		deadline := time.Now().Add(10 * time.Second)
		for {
			var out bytes.Buffer
			if code := cli.Run(context.Background(), []string{"status", "--json"}, strings.NewReader(""), &out, io.Discard, app.Start, func(context.Context) (model.Service, error) { return ipc.NewClient(ipc.Dial), nil }); code != 0 {
				t.Fatal("status exit", code)
			}
			status = model.Snapshot{}
			if err = json.Unmarshal(out.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
			if status.Mode == control.mode && control.timed == (status.Deadline != nil) && nativeHoldAccepted(status) == (control.mode != model.AllowSleep) && (control.mode != model.Auto || status.Activity == model.Active) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("owner did not apply the control", control, status, c.text())
			}
			time.Sleep(20 * time.Millisecond)
		}
		c.repaint(t)
		title, request := "Keeping awake", "OS accepted the request"
		if control.mode == model.AllowSleep {
			title, request = "Normal sleep allowed", "No accepted sleep-prevention request"
		}
		for _, want := range []string{title, "Selected: " + string(status.Mode), request, status.Reason, "s releases hold; no Sleep cmd"} {
			c.waitText(t, want)
		}
		shown := remaining.FindStringSubmatch(c.text())
		if (shown != nil) != (status.Deadline != nil) {
			t.Fatal("remaining time differs from status", shown, status.Deadline)
		}
		if shown != nil {
			minutes, _ := strconv.Atoi(shown[1])
			seconds, _ := strconv.Atoi(shown[2])
			if difference := status.RemainingMS/1000 - int64(minutes*60+seconds); difference < -2 || difference > 15 {
				t.Fatal("remaining time differs from status", shown, status.RemainingMS)
			}
		}
	}
	c.send(t, "q")
	c.waitExit(t, 0)
}

// recordingOwner is one owner lifetime. It records each operation it receives.
type recordingOwner struct {
	model.Service
	mu         sync.Mutex
	operations []string
	updates    []chan model.Snapshot
}

func (o *recordingOwner) record(operation string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.operations = append(o.operations, operation)
}
func (o *recordingOwner) recorded() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.operations...)
}
func (o *recordingOwner) Snapshot(context.Context) (model.Snapshot, error) {
	o.record("status")
	return model.Snapshot{SchemaVersion: 1, Sequence: 2, Mode: model.Auto}, nil
}
func (o *recordingOwner) Execute(_ context.Context, c model.Command) (model.Snapshot, error) {
	o.record(c.Operation)
	return model.Snapshot{SchemaVersion: 1, Sequence: 3, Mode: model.Auto}, nil
}
func (o *recordingOwner) History(context.Context) (history.Snapshot, error) {
	o.record("history")
	return history.Snapshot{SchemaVersion: 1}, nil
}
func (o *recordingOwner) Subscribe(context.Context) (<-chan model.Snapshot, error) {
	o.record("subscribe")
	updates := make(chan model.Snapshot, 1)
	updates <- model.Snapshot{SchemaVersion: 1, Sequence: 1, Mode: model.Auto}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.updates = append(o.updates, updates)
	return updates, nil
}
func (o *recordingOwner) endUpdates() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, updates := range o.updates {
		close(updates)
	}
	o.updates = nil
}
func (o *recordingOwner) Close(context.Context) error { return nil }

func TestNativeTUIEditsConfiguration(t *testing.T) {
	requireNative(t)
	dir := filepath.Join(t.TempDir(), "owner")
	owner, err := app.Start(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	before, err := owner.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	c := startTUIConsole(t, "")
	c.waitText(t, "Selected: ")
	c.send(t, "c")
	c.waitText(t, "Ctrl+S save")
	// Page Down to the end, go to the battery floor line and change 20 to 15.
	c.send(t, strings.Repeat("\x1b[6~", 5)+strings.Repeat("\x1b[A", 5)+"\x1b[F\x1b[D\x7f\x7fq\x7f15")
	c.waitText(t, "15")
	c.send(t, "\x13")
	c.waitText(t, "Configuration saved")
	after, err := owner.Snapshot(context.Background())
	if err != nil || after.ConfigurationRevision == before.ConfigurationRevision || after.Mode != model.Awake || after.Deadline == nil || !after.Deadline.Equal(*before.Deadline) || !nativeHoldAccepted(after) {
		t.Fatal("save was not applied, or changed the timer or hold", after, err)
	}
	data, err := owner.ExportConfig(context.Background())
	if err != nil || !bytes.Contains(data, []byte(`"floor_percent": 15`)) {
		t.Fatalf("saved configuration is %s (%v)", data, err)
	}
	// Escape discards a draft, and letters are controls again. Until the screen
	// has read Escape, w is only more text in the draft.
	c.clearOutput()
	c.send(t, "c")
	c.waitText(t, "Ctrl+S save")
	c.send(t, "q")
	c.send(t, "\x1b")
	last := after
	for deadline := time.Now().Add(10 * time.Second); last.Deadline != nil; {
		if time.Now().After(deadline) {
			t.Fatal("Escape did not close the editor", c.text())
		}
		time.Sleep(200 * time.Millisecond)
		c.send(t, "w")
		if last, err = owner.Snapshot(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if last.Mode != model.Awake || last.ConfigurationRevision != after.ConfigurationRevision {
		t.Fatal("a cancelled draft was saved", last)
	}
	c.send(t, "q")
	c.waitExit(t, 0)
}

// This owner sends no updates, so no newer snapshot can overtake the refresh.
func TestNativeTUIRefreshesOnce(t *testing.T) {
	requireNative(t)
	owner := &recordingOwner{}
	listener, err := ipc.Listen(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c := startTUIConsole(t, "")
	c.waitText(t, "Selected: ")
	c.send(t, "r")
	c.waitText(t, "Observed state refreshed")
	c.send(t, "q")
	c.waitExit(t, 0)
	if got := strings.Join(owner.recorded(), " "); got != "subscribe status" {
		t.Fatal("owner received", got)
	}
	owner.endUpdates()
}

type computersOwner struct{ recordingOwner }

func (o *computersOwner) Wake(_ context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	o.record(r.Action + r.ID)
	c := model.WakeComputer{ID: setupComputer, Name: "FIXTURE", State: "not-seen"}
	if r.Action == "send" {
		c.Wake = &model.WakeResult{Result: model.WakeUnconfirmed}
	}
	return model.WakeStatus{Network: "Home", Enabled: true, Computers: []model.WakeComputer{c}}, nil
}

func TestNativeTUIWakesAComputer(t *testing.T) {
	requireNative(t)
	owner := &computersOwner{}
	listener, err := ipc.Listen(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c := startTUIConsole(t, "")
	c.waitText(t, "Selected: ")
	c.send(t, "o")
	c.waitText(t, "> FIXTURE: not seen")
	c.send(t, "\r")
	c.waitText(t, "Wake: no answer in 60 s")
	c.send(t, "p")
	c.waitText(t, "Probes")
	// Only the page that is shown asks.
	time.Sleep(200 * time.Millisecond)
	before := owner.recorded()
	time.Sleep(3 * time.Second)
	c.send(t, "q")
	c.waitExit(t, 0)
	got := owner.recorded()
	if sends := strings.Count(strings.Join(got, " "), "send"+setupComputer); sends != 1 || len(got) != len(before) || got[1] != "list" {
		t.Fatal("owner received", before, got)
	}
	owner.endUpdates()
}

func TestNativeTUIEndsWhenItsOwnerIsReplaced(t *testing.T) {
	requireNative(t)
	for name, request := range map[string]string{"idle": "", "refresh": "r", "allow sleep": "s", "history": "h"} {
		t.Run(name, func(t *testing.T) {
			waiting := request != ""
			first, second := &recordingOwner{}, &recordingOwner{}
			listener, err := ipc.Listen(context.Background(), first)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			waits, continues := filepath.Join(t.TempDir(), "waits"), filepath.Join(t.TempDir(), "continues")
			t.Setenv("SNOOZAP_TUI_EXIT", "1")
			if waiting {
				t.Setenv("SNOOZAP_TUI_CONNECTOR", "waiting")
				t.Setenv("SNOOZAP_TUI_DIAL_WAITS", waits)
				t.Setenv("SNOOZAP_TUI_DIAL_CONTINUES", continues)
			}
			c := startTUIConsole(t, "")
			c.waitText(t, "Selected: ")
			if waiting {
				c.send(t, request)
				for deadline := time.Now().Add(10 * time.Second); !exists(waits); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("request did not dial", c.text())
					}
				}
			}
			// End the subscription first, so the listener does not wait for its drain limit.
			first.endUpdates()
			if err = listener.Close(); err != nil {
				t.Fatal(err)
			}
			replacement, err := ipc.Listen(context.Background(), second)
			if err != nil {
				t.Fatal(err)
			}
			defer replacement.Close()
			if err = os.WriteFile(continues, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			c.waitExit(t, 1)
			c.waitText(t, "protection is unconfirmed")
			if got := first.recorded(); len(got) != 1 || got[0] != "subscribe" {
				t.Fatal("first owner received", got)
			}
			// The replacement is reachable, and got nothing from the session.
			if got := second.recorded(); len(got) != 0 {
				t.Fatal("replacement owner received", got)
			}
			probe := ipc.NewClient(ipc.Dial)
			defer probe.Close(context.Background())
			if _, err = probe.Snapshot(context.Background()); err != nil || len(second.recorded()) != 1 {
				t.Fatal("replacement owner was not reachable", err, second.recorded())
			}
		})
	}
}

func TestNativeTUIWithoutUsableOwner(t *testing.T) {
	requireNative(t)
	t.Run("none", func(t *testing.T) {
		t.Setenv("SNOOZAP_TUI_EXIT", "3")
		c := startTUIConsole(t, "")
		c.waitExit(t, 3)
		c.waitText(t, model.ErrNoInstance.Error())
		if strings.Contains(c.text(), "protection is unconfirmed") {
			t.Fatal("a missing owner was reported as a lost owner", c.text())
		}
	})
	t.Run("foreign service", func(t *testing.T) {
		t.Setenv("SNOOZAP_TUI_EXIT", "1")
		t.Setenv("SNOOZAP_TUI_CONNECTOR", "foreign")
		c := startTUIConsole(t, "")
		c.waitExit(t, 1)
		c.waitText(t, "Owner check needs")
		if strings.Contains(c.text(), "SnooZap |") {
			t.Fatal("the screen started without an owner check", c.text())
		}
	})
}

func nativeHoldAccepted(s model.Snapshot) bool {
	return s.NativeRequestActive && s.NativeRequestAccepted && s.Hold.Requested && s.Hold.OSAccepted
}

func assertNativeHoldAccepted(t *testing.T, s model.Snapshot) {
	t.Helper()
	if !nativeHoldAccepted(s) {
		t.Fatal("native hold was not active and accepted", s)
	}
}
