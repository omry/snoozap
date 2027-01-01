package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/ipc"
	"github.com/omry/snoozap/internal/model"
	"github.com/omry/snoozap/internal/tui"
)

type Factory func(context.Context, string) (model.Service, error)
type Connector func(context.Context) (model.Service, error)

const usage = "Usage: snoozap run [--data-dir path] [--tui] | tui | status [--json] | mode auto|awake|allow-sleep [--for duration] | monitor on|off | config check|apply|export <path> | history [--json]|clear|export <path> | wake list|send <id>|keep <id>|forget <id>|network on|off|allow on|off | stop\nrun --tui owns a foreground runtime; tui attaches to an existing owner.\n"

func Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer, start Factory, attach ...Connector) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "help") {
		if _, err := fmt.Fprint(out, usage); err != nil {
			return 1
		}
		return 0
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if args[0] != "run" {
		c, err := parseCommand(args)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if c.operation == "config-check" {
			code, _ := c.execute(ctx, nil, out, stderr)
			return code
		}
		if c.operation == "tui" {
			if err := tui.CheckTerminal(in, out); err != nil {
				return failure(stderr, err)
			}
		}
		if len(attach) != 1 || attach[0] == nil {
			fmt.Fprint(stderr, usage)
			return 2
		}
		service, err := attach[0](ctx)
		if err != nil {
			return failure(stderr, err)
		}
		if c.operation == "tui" {
			if err := ipc.EnableSingleOwner(service); err != nil {
				return failure(stderr, err)
			}
			if err := tui.Run(ctx, service, in, out, false); err != nil {
				return failure(stderr, err)
			}
			return 0
		}
		defer service.Close(context.Background())
		code, _ := c.execute(ctx, service, out, stderr)
		return code
	}
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("data-dir", "", "current-user configuration directory")
	textUI := flags.Bool("tui", false, "foreground TUI; exiting releases its runtime")
	if err := flags.Parse(args[1:]); err != nil || len(flags.Args()) != 0 {
		return 2
	}
	if *textUI {
		if err := tui.CheckTerminal(in, out); err != nil {
			return failure(stderr, err)
		}
	}
	service, err := start(ctx, *dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *textUI {
		if err := tui.Run(ctx, service, in, out, true); err != nil {
			return failure(stderr, err)
		}
		return 0
	}
	code := console(ctx, service, in, out, stderr)
	if err := service.Close(context.Background()); err != nil {
		fmt.Fprintln(stderr, "Runtime cleanup failed:", err)
		return 1
	}
	return code
}

type command struct {
	operation string
	cmd       model.Command
	path      string
	json      bool
	wake      model.WakeRequest
}

func parseCommand(args []string) (command, error) {
	c := command{}
	invalid := func() (command, error) { return command{}, model.ErrInvalidInput }
	if len(args) == 0 {
		return invalid()
	}
	c.operation = args[0]
	switch {
	case args[0] == "status" && (len(args) == 1 || len(args) == 2 && args[1] == "--json"):
		c.cmd.Operation = "status"
		c.json = len(args) == 2
	case args[0] == "mode" && (len(args) == 2 || len(args) == 4) && model.Mode(args[1]).Valid():
		c.cmd = model.Command{Operation: "mode", Mode: model.Mode(args[1])}
		if len(args) == 4 {
			duration, err := time.ParseDuration(args[3])
			if args[2] != "--for" || err != nil || duration <= 0 || c.cmd.Mode == model.Auto {
				return invalid()
			}
			c.cmd.Duration = duration
		}
	case args[0] == "monitor" && len(args) == 2 && (args[1] == "on" || args[1] == "off"):
		c.cmd = model.Command{Operation: "monitor", Monitoring: args[1] == "on"}
	case args[0] == "stop" && len(args) == 1:
		c.cmd.Operation = "stop"
	case args[0] == "history":
		switch {
		case len(args) == 1:
		case len(args) == 2 && args[1] == "--json":
			c.json = true
		case len(args) == 2 && args[1] == "clear":
			c.operation = "history-clear"
		case len(args) == 3 && args[1] == "export":
			c.operation = "history-export"
			c.path = args[2]
		default:
			return invalid()
		}
	case args[0] == "config" && len(args) == 3:
		c.path = args[2]
		switch args[1] {
		case "export":
			c.operation = "config-export"
		case "check", "apply":
			f, err := os.Open(c.path)
			if err != nil {
				return command{}, fmt.Errorf("%w: cannot read configuration", model.ErrInvalidInput)
			}
			cfg, err := config.Parse(f)
			f.Close()
			if err != nil {
				return command{}, fmt.Errorf("%w: %s", model.ErrInvalidInput, err)
			}
			if args[1] == "check" {
				c.operation = "config-check"
			} else {
				c.cmd = model.Command{Operation: "config", Configuration: &cfg}
			}
		default:
			return invalid()
		}
	case args[0] == "wake" && len(args) == 2 && args[1] == "list":
		c.wake.Action = "list"
	case args[0] == "wake" && len(args) == 3 && (args[1] == "network" || args[1] == "allow"):
		c.wake.Action = args[1] + "-" + args[2]
	case args[0] == "wake" && len(args) == 3 && (args[1] == "keep" || args[1] == "forget" || args[1] == "send"):
		c.wake = model.WakeRequest{Action: args[1], ID: args[2]}
	case args[0] == "tui" && len(args) == 1:
		c.operation = "tui"
	default:
		return invalid()
	}
	if c.operation == "wake" && !c.wake.Valid() {
		return invalid()
	}
	return c, nil
}
func failure(out io.Writer, err error) int {
	fmt.Fprintln(out, err)
	if errors.Is(err, model.ErrNoInstance) {
		return 3
	}
	if errors.Is(err, model.ErrInvalidInput) {
		return 2
	}
	return 1
}
func (c command) execute(ctx context.Context, s model.Service, out, stderr io.Writer) (int, bool) {
	switch c.operation {
	case "config-check":
		_, err := fmt.Fprintln(out, "Configuration valid")
		if err != nil {
			return 1, true
		}
		return 0, false
	case "wake":
		control, ok := s.(model.WakeControl)
		if !ok {
			return failure(stderr, model.ErrUnavailable), false
		}
		status, err := control.Wake(ctx, c.wake)
		if err != nil {
			return failure(stderr, err), false
		}
		if status.Failure != "" {
			fmt.Fprintln(stderr, status.Failure)
			return 1, false
		}
		if c.wake.Action == "send" {
			return c.awaitWake(ctx, control, status, out, stderr)
		}
		return outputResult(writeWake(out, status))
	case "tui":
		// A running console cannot also show the screen.
		if _, err := s.Snapshot(ctx); err != nil {
			return failure(stderr, err), false
		}
		fmt.Fprintf(stderr, "%s is unavailable in this increment\n", c.operation)
		return 1, false
	case "history-clear":
		if err := s.ClearHistory(ctx); err != nil {
			fmt.Fprintln(stderr, "Cannot clear history")
			return errorCode(err), false
		}
		_, err := fmt.Fprintln(out, "History cleared")
		return outputResult(err)
	case "history", "history-export":
		h, err := s.History(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "Cannot read history")
			return errorCode(err), false
		}
		if c.operation == "history-export" {
			data, err := json.MarshalIndent(h, "", "  ")
			if err == nil {
				err = writeExport(c.path, append(data, '\n'))
			}
			if err != nil {
				fmt.Fprintln(stderr, "Cannot export history; destination must be a new writable file")
				return 1, false
			}
			_, err = fmt.Fprintln(out, "History exported")
			return outputResult(err)
		}
		if c.json {
			return outputResult(json.NewEncoder(out).Encode(h))
		}
		for _, r := range h.Records {
			if _, err := fmt.Fprintf(out, "%s %s %s probe=%s duration_ms=%d\n", r.Time.Format(time.RFC3339), r.Operation, r.Result, r.ProbeID, r.DurationMS); err != nil {
				return 1, true
			}
		}
		return 0, false
	case "config-export":
		data, err := s.ExportConfig(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "Cannot export configuration")
			return errorCode(err), false
		}
		if err = writeExport(c.path, data); err != nil {
			fmt.Fprintln(stderr, "Cannot export configuration; destination must be a new writable file")
			return 1, false
		}
		_, err = fmt.Fprintln(out, "Configuration exported")
		return outputResult(err)
	}
	var snapshot model.Snapshot
	var err error
	if c.operation == "status" {
		snapshot, err = s.Snapshot(ctx)
	} else {
		snapshot, err = s.Execute(ctx, c.cmd)
	}
	code := 0
	if err != nil {
		code = failure(stderr, err)
		if snapshot.SchemaVersion != 1 {
			return code, false
		}
	}
	if c.operation == "stop" {
		return code, true
	}
	if c.json {
		if err := json.NewEncoder(out).Encode(snapshot); err != nil {
			return 1, true
		}
	} else {
		if _, err := fmt.Fprintf(out, "mode=%s desired=%t native_request_active=%t accepted=%t: %s\n", snapshot.Mode, snapshot.DesiredHold, snapshot.NativeRequestActive, snapshot.NativeRequestAccepted, snapshot.Reason); err != nil {
			return 1, true
		}
	}
	return code, false
}

// wakeText never says that a packet woke a computer.
var wakeText = map[string]string{
	model.WakeSent:         "Packets sent. Waiting up to 60 seconds for an answer.",
	model.WakeAlready:      "The computer already answers.",
	model.WakeReachable:    "The computer answers now.",
	model.WakeUnconfirmed:  "The computer did not answer within 60 seconds.",
	model.WakeSendFailed:   "The packets could not be sent.",
	model.WakeWrongNetwork: "Wake is not in use on the network of this computer.",
}

// awaitWake reads the list until the wake has its final result.
func (c command) awaitWake(ctx context.Context, control model.WakeControl, s model.WakeStatus, out, stderr io.Writer) (int, bool) {
	shown := ""
	for {
		i := slices.IndexFunc(s.Computers, func(w model.WakeComputer) bool { return w.ID == c.wake.ID })
		if i < 0 {
			fmt.Fprintln(stderr, "The computer is not remembered any more")
			return 1, false
		}
		if s.Computers[i].Wake == nil {
			fmt.Fprintln(stderr, "The result of this wake is not available any more")
			return 1, false
		}
		result := s.Computers[i].Wake.Result
		if result != shown {
			if _, err := fmt.Fprintf(out, "%s: %s\n", result, wakeText[result]); err != nil {
				return 1, true
			}
		}
		shown = result
		switch result {
		case model.WakeAlready, model.WakeReachable:
			return 0, false
		case model.WakeSent:
		default:
			return 1, false
		}
		select {
		case <-ctx.Done():
			return failure(stderr, ctx.Err()), false
		case <-time.After(time.Second):
		}
		var err error
		if s, err = control.Wake(ctx, model.WakeRequest{Action: "list"}); err != nil {
			return failure(stderr, err), false
		}
	}
}

// writeWake shows names as one quoted value, because other computers choose them.
func writeWake(out io.Writer, s model.WakeStatus) error {
	onOff := map[bool]string{true: "on", false: "off"}
	network := "no network"
	if s.Network != "" {
		network = strconv.Quote(s.Network)
	}
	text := fmt.Sprintf("Wake on this network (%s): %s\nAllow this computer to be woken: %s, announced now: %t\n", network, onOff[s.Enabled], onOff[s.Allowed], s.Announced)
	if s.Reason != "" {
		text += "Unavailable: " + s.Reason + "\n"
	}
	if s.Full {
		text += "The list is full: forget a computer to remember another one\n"
	}
	for _, c := range s.Computers {
		text += fmt.Sprintf("%s %s state=%s last_seen=%s kept=%t address=%s", c.ID, strconv.Quote(c.Name), c.State, c.LastSeen.Local().Format(time.RFC3339), c.Kept, c.Address)
		if c.Wake != nil {
			text += " wake=" + c.Wake.Result
		}
		if c.OtherAddress != "" {
			text += " announces=" + c.OtherAddress + " (forget it to accept the new address)"
		}
		text += "\n"
	}
	_, err := io.WriteString(out, text)
	return err
}
func errorCode(err error) int {
	if errors.Is(err, model.ErrNoInstance) {
		return 3
	}
	if errors.Is(err, model.ErrInvalidInput) {
		return 2
	}
	return 1
}
func outputResult(err error) (int, bool) {
	if err != nil {
		return 1, true
	}
	return 0, false
}

type input struct {
	line string
	err  error
	eof  bool
}

func console(ctx context.Context, service model.Service, in io.Reader, out, stderr io.Writer) int {
	if _, err := fmt.Fprintln(out, "SnooZap manual console. Enter mode awake [--for 15m], mode auto, mode allow-sleep, monitor on|off, config check|apply|export <path>, history [--json]|clear|export <path>, wake list|send|keep|forget|network|allow, status --json, or stop."); err != nil {
		return 1
	}
	initial, err := service.Snapshot(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if initial.ConfigurationError != "" {
		fmt.Fprintln(stderr, "Configuration rejected; automatic work is inactive:", initial.ConfigurationError)
	}
	reading, cancel := context.WithCancel(ctx)
	defer cancel()
	updates, err := service.Subscribe(reading)
	if err != nil {
		fmt.Fprintln(stderr, "Cannot observe owner shutdown")
		return 1
	}
	lines := make(chan input)
	go func() {
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 1024), 64*1024)
		for scanner.Scan() {
			select {
			case lines <- input{line: scanner.Text()}:
			case <-reading.Done():
				return
			}
		}
		select {
		case lines <- input{eof: true, err: scanner.Err()}:
		case <-reading.Done():
		}
	}()
	exit := 0
	for {
		select {
		case <-ctx.Done():
			return exit
		case _, ok := <-updates:
			if !ok {
				return exit
			}
		case line := <-lines:
			if line.eof {
				if line.err != nil {
					fmt.Fprintln(stderr, "Console input failed")
					return 1
				}
				return exit
			}
			args := strings.Fields(line.line)
			if len(args) == 0 {
				continue
			}
			if len(args) >= 3 && (args[0] == "config" || args[0] == "history" && args[1] == "export") {
				args = append(args[:2], consolePath(line.line, args[0]+" "+args[1]+" "))
			}
			c, err := parseCommand(args)
			if err != nil {
				fmt.Fprintln(stderr, err)
				if exit != 1 {
					exit = 2
				}
				continue
			}
			code, fatal := c.execute(ctx, service, out, stderr)
			if code != 0 && (exit != 1 || code == 1) {
				exit = code
			}
			if fatal {
				return exit
			}
		}
	}
}

func consolePath(line, prefix string) string {
	path := strings.TrimSpace(line)
	for range strings.Fields(prefix) {
		i := strings.IndexFunc(path, unicode.IsSpace)
		if i < 0 {
			return ""
		}
		path = strings.TrimSpace(path[i:])
	}
	if len(path) >= 2 && path[0] == '"' && path[len(path)-1] == '"' {
		path = path[1 : len(path)-1]
	}
	return path
}

// Exports never replace another file or follow an existing destination symlink.
func writeExport(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("export destination unavailable")
	}
	complete := false
	defer func() {
		f.Close()
		if !complete {
			_ = os.Remove(path)
		}
	}()
	if n, err := f.Write(data); err != nil || n != len(data) {
		return errors.New("cannot write export")
	}
	if err := f.Sync(); err != nil {
		return errors.New("cannot flush export")
	}
	if err := f.Close(); err != nil {
		return errors.New("cannot close export")
	}
	complete = true
	return nil
}
