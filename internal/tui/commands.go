package tui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/term"
	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/model"
)

const (
	// One write holds a full frame of a 640x180 terminal at four bytes per cell.
	// The queued writes are capped at 128 MiB total.
	terminalOutputQueueItems = 256
	terminalOutputMaxWrite   = 1 << 19
	terminalOutputDrainTime  = 500 * time.Millisecond
)

var errTerminalOutputQueueFull = errors.New("terminal output queue full")

// CheckTerminal runs before the CLI creates or connects to a runtime.
func CheckTerminal(in io.Reader, out io.Writer) error {
	i, iok := in.(*os.File)
	o, ook := out.(*os.File)
	if !iok || !ook || !term.IsTerminal(i.Fd()) || !term.IsTerminal(o.Fd()) || os.Getenv("TERM") == "dumb" {
		return errors.New("TUI requires an interactive terminal for input and output")
	}
	return nil
}

// Run closes the supplied Service: an owner stops, while an IPC client detaches.
func Run(ctx context.Context, service model.Service, in io.Reader, out io.Writer, foreground bool) error {
	return runOwned(ctx, service, in, out, foreground)
}

func run(parent context.Context, service model.Service, in io.Reader, out io.Writer, options ...tea.ProgramOption) error {
	return runOwned(parent, service, in, out, false, options...)
}

func runOwned(parent context.Context, service model.Service, in io.Reader, out io.Writer, foreground bool, options ...tea.ProgramOption) (retErr error) {
	var restoreErr error
	defer func() { retErr = errors.Join(retErr, restoreErr) }()
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	// Restore Windows console modes after reader and renderer teardown.
	for _, v := range []any{in, out} {
		fd := descriptor(v)
		if term.IsTerminal(fd) {
			state, err := term.GetState(fd)
			if err != nil {
				return errors.Join(err, service.Close(context.Background()))
			}
			defer func() { restoreErr = restoreTerminal(restoreErr, fd, state) }()
		}
	}
	input, err := uv.NewCancelReader(in)
	if err != nil {
		return errors.Join(err, service.Close(context.Background()))
	}
	var once sync.Once
	var closeErr error
	var ioMu sync.Mutex
	var ioErr error
	var writer *terminalIO
	failIO := func(err error) {
		ioMu.Lock()
		if ioErr == nil {
			ioErr = err
		}
		ioMu.Unlock()
		writer.prepareOutputShutdown()
		cancel()
	}
	stop := func() {
		once.Do(func() {
			writer.prepareOutputShutdown()
			cancel()
			input.Cancel()
			// Native cleanup precedes renderer shutdown and never waits for output.
			closeErr = service.Close(context.Background())
			_ = input.Close()
		})
	}
	done := make(chan struct{})
	reader := &terminalIO{reader: input, descriptor: descriptor(in), ctx: ctx, fail: failIO}
	writer = &terminalIO{
		writer: out, descriptor: descriptor(out), ctx: ctx, fail: failIO,
		output: make(chan terminalOutput, terminalOutputQueueItems), outputStop: make(chan struct{}),
		outputDone: make(chan struct{}),
	}
	go writer.writeOutput()
	defer context.AfterFunc(parent, stop)()
	go func() { <-ctx.Done(); stop(); close(done) }()
	var size func() (int, int, error)
	if runtime.GOOS == "windows" {
		if fd := descriptor(out); term.IsTerminal(fd) {
			size = func() (int, int, error) { return term.GetSize(fd) }
		}
	}
	m := screen{ctx: ctx, service: service, stop: stop, foreground: foreground, size: size, width: 80, height: 24}
	opts := []tea.ProgramOption{tea.WithContext(ctx), tea.WithInput(reader), tea.WithOutput(writer), tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		switch msg.(type) {
		case tea.QuitMsg, tea.InterruptMsg:
			stop()
		}
		return msg
	})}
	opts = append(opts, options...)
	final, runErr := tea.NewProgram(m, opts...).Run()
	stop()
	writer.finishOutput()
	<-done
	if result, ok := final.(screen); ok {
		err = result.err
	}
	if !errors.Is(runErr, tea.ErrProgramPanic) && (runErr == tea.ErrInterrupted || runErr == context.Canceled ||
		errors.Is(runErr, tea.ErrProgramKilled) && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, tea.ErrInterrupted))) {
		runErr = nil
	}
	ioMu.Lock()
	defer ioMu.Unlock()
	return errors.Join(err, runErr, ioErr, closeErr)
}

func restoreTerminal(err error, fd uintptr, state *term.State) error {
	return errors.Join(err, term.Restore(fd, state))
}

func descriptor(v any) uintptr {
	if f, ok := v.(interface{ Fd() uintptr }); ok {
		return f.Fd()
	}
	return ^uintptr(0)
}

type terminalIO struct {
	reader          io.Reader
	writer          io.Writer
	descriptor      uintptr
	ctx             context.Context
	fail            func(error)
	output          chan terminalOutput
	outputStop      chan struct{}
	outputDone      chan struct{}
	outputMu        sync.Mutex
	outputFinishing bool
	outputStopped   bool
	outputDeadline  time.Time
}

type terminalOutput struct {
	data []byte
	done chan error
}

func (f *terminalIO) Fd() uintptr  { return f.descriptor }
func (f *terminalIO) Close() error { return nil }
func (f *terminalIO) prepareOutputShutdown() {
	f.outputMu.Lock()
	f.outputFinishing = true
	f.outputMu.Unlock()
}
func (f *terminalIO) Read(b []byte) (int, error) {
	n, err := f.reader.Read(b)
	if err != nil {
		if f.ctx.Err() != nil {
			return n, io.EOF
		}
		f.fail(err)
	}
	return n, err
}

func (f *terminalIO) Write(b []byte) (int, error) {
	if len(b) > terminalOutputMaxWrite {
		f.fail(errTerminalOutputQueueFull)
		return 0, errTerminalOutputQueueFull
	}
	copyOfB := append([]byte(nil), b...)
	f.outputMu.Lock()
	if f.outputStopped {
		f.outputMu.Unlock()
		f.fail(errTerminalOutputQueueFull)
		return 0, errTerminalOutputQueueFull
	}
	if f.outputFinishing && f.outputDeadline.IsZero() {
		f.outputDeadline = time.Now().Add(terminalOutputDrainTime)
	}
	deadline := f.outputDeadline
	var done chan error
	if !deadline.IsZero() {
		done = make(chan error, 1)
	}
	select {
	case f.output <- terminalOutput{copyOfB, done}:
		f.outputMu.Unlock()
		if done != nil {
			select {
			case err := <-done:
				if err != nil {
					return 0, err
				}
			case <-time.After(time.Until(deadline)):
				f.fail(context.DeadlineExceeded)
				return 0, context.DeadlineExceeded
			}
		}
		return len(b), nil
	default:
		f.outputMu.Unlock()
		f.fail(errTerminalOutputQueueFull)
		return 0, errTerminalOutputQueueFull
	}
}

func (f *terminalIO) writeOutput() {
	defer close(f.outputDone)
	for {
		select {
		case <-f.outputStop:
			for len(f.output) > 0 {
				if !f.writeOutputChunk(<-f.output) {
					return
				}
			}
			return
		case b := <-f.output:
			if !f.writeOutputChunk(b) {
				return
			}
		}
	}
}

func (f *terminalIO) writeOutputChunk(b terminalOutput) bool {
	f.outputMu.Lock()
	expired := !f.outputDeadline.IsZero() && !time.Now().Before(f.outputDeadline)
	f.outputMu.Unlock()
	if expired {
		return false
	}
	n, err := f.writer.Write(b.data)
	if err == nil && n != len(b.data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		f.fail(err)
	}
	if b.done != nil {
		b.done <- err
	}
	return err == nil
}

func (f *terminalIO) finishOutput() {
	f.outputMu.Lock()
	f.outputStopped = true
	if f.outputDeadline.IsZero() {
		f.outputDeadline = time.Now().Add(terminalOutputDrainTime)
	}
	close(f.outputStop)
	f.outputMu.Unlock()
	select {
	case <-f.outputDone:
	case <-time.After(terminalOutputDrainTime):
	}
}

type reply struct {
	snapshot model.Snapshot
	err      error
	refresh  bool
}
type configReply struct {
	snapshot model.Snapshot
	text     string
	err      error
}
type saveReply struct {
	snapshot model.Snapshot
	err      error
}
type wakeReply struct {
	turn  int
	list  bool // and not a change
	value model.WakeStatus
	err   error
}
type wakeTick int
type stream struct {
	updates <-chan model.Snapshot
	err     error
}
type observed struct {
	snapshot model.Snapshot
	ok       bool
}

func (m screen) subscribe() tea.Msg {
	updates, err := m.service.Subscribe(m.ctx)
	return stream{updates, err}
}
func (m screen) receive() tea.Msg {
	select {
	case s, ok := <-m.updates:
		return observed{s, ok}
	case <-m.ctx.Done():
		return observed{}
	}
}

// loadConfig pairs the configuration with the exact revision that it has.
// Local IPC removes the line breaks, so it formats the text again.
func (m screen) loadConfig() tea.Msg {
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	for range 3 {
		before, err := m.service.Snapshot(ctx)
		if err != nil {
			return configReply{err: err}
		}
		data, err := m.service.ExportConfig(ctx)
		if err != nil {
			return configReply{err: err}
		}
		after, err := m.service.Snapshot(ctx)
		if err != nil {
			return configReply{err: err}
		}
		if after.SchemaVersion != 1 || after.ConfigurationRevision != before.ConfigurationRevision {
			continue
		}
		cfg, err := config.Parse(bytes.NewReader(data))
		if err == nil {
			data, err = config.Export(cfg)
		}
		return configReply{after, string(data), err}
	}
	return configReply{err: model.ErrConfigurationChanged}
}
func (m screen) save(cfg config.Config, revision string) tea.Cmd {
	return func() tea.Msg {
		r := m.command(model.Command{Operation: "config", Configuration: &cfg, ConfigurationRevision: &revision}, false)().(reply)
		return saveReply{r.snapshot, r.err}
	}
}
func (m screen) wake(r model.WakeRequest) tea.Cmd {
	turn := m.turn
	return func() tea.Msg {
		control, ok := m.service.(model.WakeControl)
		if !ok {
			return wakeReply{turn: turn, list: r.Action == "list", err: model.ErrUnavailable}
		}
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		value, err := control.Wake(ctx, r)
		return wakeReply{turn, r.Action == "list", value, err}
	}
}
func (m screen) command(cmd model.Command, refresh bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		var s model.Snapshot
		var err error
		if refresh {
			s, err = m.service.Snapshot(ctx)
		} else {
			s, err = m.service.Execute(ctx, cmd)
		}
		return reply{s, err, refresh}
	}
}
