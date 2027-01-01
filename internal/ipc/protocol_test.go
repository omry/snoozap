package ipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/engine"
	"github.com/omry/snoozap/internal/model"
)

type testPower struct{}

type applicationService struct {
	model.Service
	calls atomic.Int32
}

func (s *applicationService) SetupT3(ctx context.Context, r model.T3Request) (model.T3Result, error) {
	s.calls.Add(1)
	return model.T3Result{Session: "abcdef0123456789abcdef0123456789", State: "authorizing"}, ctx.Err()
}

func TestT3SetupStrictBoundaryAndObservationalRoundTrip(t *testing.T) {
	s := &applicationService{Service: testEngine(t)}
	client := NewClient(testDial(t, s))
	defer client.Close(context.Background())
	before, _ := s.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	value, err := client.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: "http://127.0.0.1:3773/mcp"})
	if err != nil || value.State != "authorizing" || s.calls.Load() != 1 {
		t.Fatal(value, err)
	}
	for _, raw := range []string{`null`, `{"action":"authorize","endpoint":null}`, `{"Action":"authorize","endpoint":"http://localhost:3773/mcp"}`, `{"action":"authorize","action":"cancel"}`, `{"action":"shell"}`, `{"action":"cancel"}`, `{"action":"authorize","endpoint":"\ud800"}`, `{"action":"status","session":"abcdef0123456789abcdef0123456789","endpoint":"http://localhost:3773/mcp"}`, `{"action":"authorize","endpoint":"http://localhost:3773/mcp","command":"cmd.exe"}`} {
		_, failure := execute(context.Background(), s, request{Operation: "t3-setup", Args: []byte(raw)})
		if failure == nil || failure.Code != "invalid-input" {
			t.Fatalf("admitted %s", raw)
		}
	}
	after, _ := s.Snapshot(context.Background())
	if s.calls.Load() != 1 || before.ConfigurationRevision != after.ConfigurationRevision || !before.Deadline.Equal(*after.Deadline) {
		t.Fatal("T3 request mutated settings or timer")
	}
	_, failure := execute(context.Background(), testEngine(t), request{Operation: "t3-setup", Args: []byte(`{"action":"authorize","endpoint":"http://localhost:3773/mcp"}`)})
	if failure == nil || failure.Code != "unavailable" {
		t.Fatal(failure)
	}
}

func (s *applicationService) SetupApplication(ctx context.Context, r model.ApplicationRequest) (model.ApplicationResult, error) {
	s.calls.Add(1)
	return model.ApplicationResult{Items: []string{`C:\Editor.exe`}}, ctx.Err()
}

func TestApplicationSetupStrictBoundaryAndObservationalRoundTrip(t *testing.T) {
	s := &applicationService{Service: testEngine(t)}
	client := NewClient(testDial(t, s))
	defer client.Close(context.Background())
	before, _ := s.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	value, err := client.SetupApplication(context.Background(), model.ApplicationRequest{Action: "list"})
	if err != nil || len(value.Items) != 1 || s.calls.Load() != 1 {
		t.Fatal(value, err)
	}
	for _, raw := range []string{`null`, `{"action":"list","unknown":true}`, `{"Action":"list"}`, `{"action":"list","distribution":null}`, `{"action":"sources","distribution":"Ubuntu"}`, `{"action":"list","action":"test"}`, `{"action":"test","executable":"relative"}`, `{"action":"list","distribution":"\ud800"}`, `{"action":"shell"}`} {
		_, failure := execute(context.Background(), s, request{Operation: "application-setup", Args: []byte(raw)})
		if failure == nil || failure.Code != "invalid-input" {
			t.Fatalf("admitted %s", raw)
		}
	}
	after, _ := s.Snapshot(context.Background())
	if s.calls.Load() != 1 || before.ConfigurationRevision != after.ConfigurationRevision || !before.Deadline.Equal(*after.Deadline) || before.NativeRequestAccepted != after.NativeRequestAccepted {
		t.Fatal("application query mutated owner", before, after)
	}
	_, failure := execute(context.Background(), testEngine(t), request{Operation: "application-setup", Args: []byte(`{"action":"list"}`)})
	if failure == nil || failure.Code != "unavailable" {
		t.Fatal(failure)
	}
}

type wakeService struct {
	model.Service
	calls atomic.Int32
}

func (s *wakeService) Wake(ctx context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	s.calls.Add(1)
	return model.WakeStatus{Network: "Home", Failure: r.Action, Computers: []model.WakeComputer{{ID: r.ID}}}, ctx.Err()
}

func TestWakeStrictBoundaryAndRoundTrip(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVWX27"
	s := &wakeService{Service: testEngine(t)}
	client := NewClient(testDial(t, s))
	defer client.Close(context.Background())
	for _, r := range []model.WakeRequest{{Action: "list"}, {Action: "network-on"}, {Action: "network-off"}, {Action: "allow-on"}, {Action: "allow-off"}, {Action: "keep", ID: id}, {Action: "forget", ID: id}, {Action: "send", ID: id}} {
		value, err := client.Wake(context.Background(), r)
		if err != nil || value.Failure != r.Action || value.Computers[0].ID != r.ID {
			t.Fatal(r, value, err)
		}
	}
	calls := s.calls.Load()
	for _, raw := range []string{``, `null`, `{}`, `{"action":"send"}`, `{"action":"send","id":"02-00-5e-10-00-01"}`, `{"action":"send","id":"` + id + `","port":9}`, `{"action":"list","id":"` + id + `"}`, `{"action":"keep"}`, `{"action":"keep","id":"short"}`, `{"action":"keep","id":"abcdefghijklmnopqrstuvwxyz"}`,
		`{"action":"forget","id":"ABCDEFGHIJKLMNOPQRSTUVWX28"}`, `{"action":"list","action":"list"}`, `{"Action":"list"}`, `{"action":"list","address":"02-00-5e-10-00-01"}`, `{"action":"list","id":null}`} {
		if _, failure := execute(context.Background(), s, request{Operation: "wake", Args: []byte(raw)}); failure == nil || failure.Code != "invalid-input" {
			t.Errorf("admitted %s", raw)
		}
	}
	if _, err := client.Wake(context.Background(), model.WakeRequest{Action: "send", ID: "DESK"}); err != model.ErrInvalidInput || s.calls.Load() != calls {
		t.Fatal(err)
	}
	if _, failure := execute(context.Background(), testEngine(t), request{Operation: "wake", Args: []byte(`{"action":"list"}`)}); failure == nil || failure.Code != "unavailable" {
		t.Fatal(failure)
	}
}

func (testPower) SetRequired(context.Context, bool) error { return nil }
func (testPower) Close() error                            { return nil }
func testEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New(context.Background(), testPower{}, nil, "", engine.Options{Configuration: config.Empty(), ReadPower: func(context.Context) (model.Battery, error) { return model.Battery{Source: "ac", Known: true}, nil }, Save: func(config.Config) error { return nil }})
	t.Cleanup(func() { e.Close(context.Background()) })
	return e
}
func boundaryConfig(t *testing.T, operator string, groups int) []byte {
	t.Helper()
	expression := config.Expression{Probe: "ac"}
	for range groups {
		group := []config.Expression{expression}
		switch operator {
		case "all":
			expression = config.Expression{All: group}
		case "any":
			expression = config.Expression{Any: group}
		default:
			t.Fatalf("unsupported expression operator %q", operator)
		}
	}
	cfg := config.Empty()
	cfg.Probes["ac"] = config.Probe{Type: "power", Enabled: true, OnStartupUnknown: "wait", OnError: "retain", GraceSeconds: 60, IntervalMS: 5000, TimeoutMS: 2000, Source: "ac"}
	cfg.Rules = []config.Rule{{ID: "boundary", Enabled: true, When: expression}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func boundaryRequest(t *testing.T, id string, args []byte) []byte {
	t.Helper()
	data, err := json.Marshal(request{Version: Version, ID: id, Operation: "config", Args: args})
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func testDial(t *testing.T, s model.Service) Dialer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return func(context.Context) (Conn, error) {
		a, b := net.Pipe()
		go ServeConn(ctx, b, s, strings.Repeat("a", 32))
		return a, nil
	}
}
func rawConn(t *testing.T, s model.Service) Conn {
	t.Helper()
	conn, err := testDial(t, s)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	return conn
}
func exchange(t *testing.T, c Conn, data string) response {
	t.Helper()
	if err := writeFrame(c, []byte(data)); err != nil {
		t.Fatal(err)
	}
	b, err := readFrame(c)
	if err != nil {
		t.Fatal(err)
	}
	var r response
	if json.Unmarshal(b, &r) != nil {
		t.Fatal(string(b))
	}
	return r
}
func TestClientSharesOwnerStateAndDetachDoesNotStopIt(t *testing.T) {
	e := testEngine(t)
	c := NewClient(testDial(t, e))
	defer c.Close(context.Background())
	s, err := c.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	if err != nil || s.Mode != model.Awake || !s.Hold.OSAccepted || s.Deadline == nil {
		t.Fatal(s, err)
	}
	if s, err := c.Execute(context.Background(), model.Command{Operation: "monitor", Monitoring: false}); err != nil || s.Monitoring {
		t.Fatal(s, err)
	}
	cfg := config.Empty()
	cfg.Settings.Monitoring = false
	if _, err := c.Execute(context.Background(), model.Command{Operation: "config", Configuration: &cfg}); err != nil {
		t.Fatal(err)
	}
	data, err := c.ExportConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Parse(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if h, err := c.History(context.Background()); err != nil || h.SchemaVersion != 1 || len(h.Records) == 0 {
		t.Fatal(h, err)
	}
	if err := c.ClearHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h, err := c.History(context.Background()); err != nil || len(h.Records) != 0 {
		t.Fatal(h, err)
	}
	c.Close(context.Background())
	if s, err := e.Snapshot(context.Background()); err != nil || s.Mode != model.Awake || !s.Hold.OSAccepted {
		t.Fatal("client detach stopped owner", s, err)
	}
	other := NewClient(testDial(t, e))
	defer other.Close(context.Background())
	if _, err := other.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Snapshot(context.Background()); !errors.Is(err, model.ErrStopped) {
		t.Fatal("explicit stop did not stop owner", err)
	}
}

func TestConfigurationRevisionRejectsStaleIPCApply(t *testing.T) {
	e := testEngine(t)
	c := NewClient(testDial(t, e))
	defer c.Close(context.Background())
	initial, err := c.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Execute(context.Background(), model.Command{Operation: "monitor", Monitoring: false}); err != nil {
		t.Fatal(err)
	}
	candidate := config.Empty()
	stale := initial.ConfigurationRevision
	if _, err := c.Execute(context.Background(), model.Command{Operation: "config", Configuration: &candidate, ConfigurationRevision: &stale}); err == nil {
		t.Fatal("stale configuration was accepted")
	}
	current, err := c.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if current.Monitoring {
		t.Fatal("stale configuration restored monitoring")
	}
}

func TestConfigurationRevisionRejectsDraftFromPreviousOwner(t *testing.T) {
	ctx := context.Background()
	first := testEngine(t)
	oldClient := NewClient(testDial(t, first))
	old, err := oldClient.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oldClient.Close(ctx)
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Empty()
	cfg.Settings.Monitoring = false
	saves := 0
	second := engine.New(ctx, testPower{}, nil, "", engine.Options{Configuration: cfg, Save: func(config.Config) error { saves++; return nil }})
	t.Cleanup(func() { second.Close(ctx) })
	client := NewClient(testDial(t, second))
	t.Cleanup(func() { client.Close(ctx) })
	current, err := client.Execute(ctx, model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if current.ConfigurationRevision == old.ConfigurationRevision {
		t.Fatal("revision was reused after owner restart")
	}
	candidate := config.Empty()
	if _, err := client.Execute(ctx, model.Command{Operation: "config", Configuration: &candidate, ConfigurationRevision: &old.ConfigurationRevision}); err == nil {
		t.Fatal("previous owner's draft was accepted")
	}
	after, err := client.Snapshot(ctx)
	if err != nil || after.Monitoring || saves != 0 || after.ConfigurationRevision != current.ConfigurationRevision || after.Deadline == nil || !after.Deadline.Equal(*current.Deadline) {
		t.Fatalf("stale save changed owner state: %+v, saves=%d, err=%v", after, saves, err)
	}
	for range 2 {
		saved, err := client.Execute(ctx, model.Command{Operation: "config", Configuration: &cfg, ConfigurationRevision: &after.ConfigurationRevision})
		if err != nil || saved.ConfigurationRevision == after.ConfigurationRevision {
			t.Fatalf("current save did not advance revision: %+v, %v", saved, err)
		}
		after = saved
	}
	if saves != 2 {
		t.Fatalf("save count = %d, want 2", saves)
	}
}

type countedService struct {
	model.Service
	clears atomic.Int32
}

func (s *countedService) ClearHistory(ctx context.Context) error {
	s.clears.Add(1)
	return s.Service.ClearHistory(ctx)
}
func TestConnectionDeduplicatesMutationsAndRefusesConflictingIDs(t *testing.T) {
	s := &countedService{Service: testEngine(t)}
	c := rawConn(t, s)
	request := `{"version":1,"id":"same","operation":"history-clear"}`
	a := exchange(t, c, request)
	b := exchange(t, c, request)
	if a.Error != nil || b.Error != nil || s.clears.Load() != 1 || !bytes.Equal(a.Result, b.Result) {
		t.Fatal(a, b, s.clears.Load())
	}
	r := exchange(t, c, `{"version":1,"id":"same","operation":"mode","args":{"mode":"awake"}}`)
	if r.Error == nil || r.Error.Code != "id-conflict" {
		t.Fatal(r)
	}
	state, _ := s.Snapshot(context.Background())
	if state.Mode != model.Auto {
		t.Fatal("conflicting ID executed")
	}
	for i := 0; i < 31; i++ {
		r := exchange(t, c, `{"version":1,"id":"`+time.Duration(i).String()+`","operation":"history-clear"}`)
		if r.Error != nil {
			t.Fatal(r)
		}
	}
	r = exchange(t, c, `{"version":1,"id":"overflow","operation":"history-clear"}`)
	if r.Error == nil || r.Error.Code != "connection-limit" || s.clears.Load() != 32 {
		t.Fatal("dedup cache silently evicted", r, s.clears.Load())
	}
	if r := exchange(t, c, request); r.Error != nil || s.clears.Load() != 32 {
		t.Fatal("earliest mutation was forgotten")
	}
}
func TestVersionAndInvalidOperationsCannotMutateOwner(t *testing.T) {
	e := testEngine(t)
	for _, test := range []struct{ request, code string }{
		{`{"version":2,"id":"x","operation":"mode","args":{"mode":"awake"}}`, "version-mismatch"},
		{`{"version":1,"id":"x","operation":"shell","args":{"command":"anything"}}`, "unavailable"},
		{`{"version":1,"id":"x","operation":"mode","args":{"mode":"auto","duration":"1h"}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"mode","args":{"mode":"awake","duration":"-1s"}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"monitor","args":{}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"monitor","args":{"enabled":null}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"mode","args":{"Mode":"awake"}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"mode","args":{"mode":"awake","extra":true}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"config","args":{"schema_version":2}}`, "invalid-input"},
		{`{"version":1,"id":"x","operation":"status","args":{"extra":true}}`, "invalid-input"},
	} {
		t.Run(test.code+test.request, func(t *testing.T) {
			r := exchange(t, rawConn(t, e), test.request)
			if r.Error == nil || r.Error.Code != test.code {
				t.Fatal(r)
			}
		})
	}
	s, _ := e.Snapshot(context.Background())
	if s.Mode != model.Auto || s.Hold.Requested {
		t.Fatal("rejected request mutated owner", s)
	}
}
func TestIndependentConfigBoundaryEquivalentPaths(t *testing.T) {
	for _, operator := range []string{"all", "any"} {
		t.Run(operator, func(t *testing.T) {
			data := boundaryConfig(t, operator, 31)
			cfg, err := config.Parse(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("config.Parse rejected approved depth-32 %s expression: %v", operator, err)
			}

			direct := testEngine(t)
			directSnapshot, err := direct.Execute(context.Background(), model.Command{Operation: "config", Configuration: &cfg})
			if err != nil || directSnapshot.ConfigurationError != "" || len(directSnapshot.Rules) != 1 || directSnapshot.Rules[0].ID != "boundary" {
				t.Fatalf("direct service rejected approved depth-32 %s expression: snapshot=%+v err=%v", operator, directSnapshot, err)
			}

			attached := testEngine(t)
			reply := exchange(t, rawConn(t, attached), string(boundaryRequest(t, "boundary-"+operator, data)))
			if reply.Error != nil {
				t.Fatalf("IPC rejected approved depth-32 %s expression: %+v", operator, reply.Error)
			}
			var attachedSnapshot model.Snapshot
			if err := json.Unmarshal(reply.Result, &attachedSnapshot); err != nil {
				t.Fatal(err)
			}
			if attachedSnapshot.ConfigurationError != "" || len(attachedSnapshot.Rules) != 1 || attachedSnapshot.Rules[0].ID != "boundary" {
				t.Fatalf("IPC accepted %s expression with an invalid snapshot: %+v", operator, attachedSnapshot)
			}
			if directSnapshot.SchemaVersion != attachedSnapshot.SchemaVersion || directSnapshot.Rules[0].ID != attachedSnapshot.Rules[0].ID {
				t.Fatalf("direct and IPC paths disagree for %s expression: direct=%+v attached=%+v", operator, directSnapshot, attachedSnapshot)
			}
		})
	}
}
func TestConfigBoundaryRejectsMalformedAndOverDepthWithoutMutation(t *testing.T) {
	valid := boundaryConfig(t, "all", 31)
	malformed := append([]byte(nil), valid[:len(valid)-1]...)
	overDepth := boundaryConfig(t, "all", 32)
	if _, err := config.Parse(bytes.NewReader(malformed)); err == nil {
		t.Fatal("malformed configuration was accepted by config.Parse")
	}
	if _, err := config.Parse(bytes.NewReader(overDepth)); err == nil {
		t.Fatal("depth-33 configuration was accepted by config.Parse")
	}

	t.Run("malformed", func(t *testing.T) {
		e := testEngine(t)
		c := rawConn(t, e)
		malformedRequest := append([]byte(`{"version":1,"id":"malformed","operation":"config","args":`), malformed...)
		if err := writeFrame(c, malformedRequest); err != nil {
			t.Fatal(err)
		}
		if _, err := readFrame(c); err == nil {
			t.Fatal("malformed configuration got an IPC response")
		}
		if snapshot, err := e.Snapshot(context.Background()); err != nil || snapshot.Mode != model.Auto || len(snapshot.Rules) != 0 {
			t.Fatalf("malformed configuration mutated the owner: snapshot=%+v err=%v", snapshot, err)
		}
	})
	t.Run("over-depth", func(t *testing.T) {
		e := testEngine(t)
		reply := exchange(t, rawConn(t, e), string(boundaryRequest(t, "over-depth", overDepth)))
		if reply.Error == nil || reply.Error.Code != "invalid-input" {
			t.Fatalf("depth-33 configuration returned unexpected IPC response: %+v", reply)
		}
		if snapshot, err := e.Snapshot(context.Background()); err != nil || snapshot.Mode != model.Auto || len(snapshot.Rules) != 0 {
			t.Fatalf("depth-33 configuration mutated the owner: snapshot=%+v err=%v", snapshot, err)
		}
	})
}
func TestMalformedAndOversizedFramesCloseWithoutDispatch(t *testing.T) {
	e := testEngine(t)
	for _, data := range [][]byte{
		[]byte(`{"version":1,"id":"x","operation":"mode","operation":"stop"}`),
		[]byte(`{"version":1,"ID":"x","operation":"stop"}`),
		[]byte(`{"version":1,"id":"x","operation":"stop","unknown":true}`),
		[]byte(`{"version":1,"id":"x","operation":"mode","args":{"mode":"auto","mode":"awake"}}`),
		[]byte(`{"version":1,"id":"x","operation":"stop"} {}`),
		[]byte("{\"version\":1,\"id\":\"\xff\",\"operation\":\"stop\"}"),
		[]byte(`null`), []byte(`[]`), []byte(`{"version":1,"id":"","operation":"stop"}`),
	} {
		c := rawConn(t, e)
		go func() { _ = writeFrame(c, data) }()
		if b, err := readFrame(c); err == nil {
			t.Fatal("malformed request got response", string(b))
		}
	}
	for _, n := range []uint32{0, MaxFrame + 1, ^uint32(0)} {
		c := rawConn(t, e)
		var header [4]byte
		binary.LittleEndian.PutUint32(header[:], n)
		if _, err := c.Write(header[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := readFrame(c); err == nil {
			t.Fatal("oversized frame accepted")
		}
	}
	if s, err := e.Snapshot(context.Background()); err != nil || s.Mode != model.Auto {
		t.Fatal(s, err)
	}
}
func TestFrameWritesHandlePartialWritersAndRejectNoProgress(t *testing.T) {
	w := &shortWriter{limit: 2}
	if err := writeFrame(w, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	data, err := readFrame(bytes.NewReader(w.Bytes()))
	if err != nil || string(data) != "hello" {
		t.Fatal(string(data), err)
	}
	if err := writeFrame(&shortWriter{}, []byte("hello")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if err := writeFrame(io.Discard, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("oversized outbound frame")
	}
}

type shortWriter struct {
	bytes.Buffer
	limit int
}

func (w *shortWriter) Write(b []byte) (int, error) {
	if len(b) > w.limit {
		b = b[:w.limit]
	}
	return w.Buffer.Write(b)
}

func TestSubscriptionStreamsInitialAndLatestWithoutBlockingCommands(t *testing.T) {
	e := testEngine(t)
	client := NewClient(testDial(t, e))
	defer client.Close(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates, err := client.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := <-updates; s.Mode != model.Auto {
		t.Fatal(s)
	}
	for i := range 80 {
		mode := model.Awake
		if i%2 == 0 {
			mode = model.AllowSleep
		}
		if _, err := client.Execute(ctx, model.Command{Operation: "mode", Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case s := <-updates:
			if s.Mode == model.Awake {
				goto received
			}
		case <-deadline:
			t.Fatal("latest update not delivered")
		}
	}
received:
	cancel()
	for range updates {
	}
	if s, err := e.Snapshot(context.Background()); err != nil || !s.Hold.OSAccepted {
		t.Fatal("detaching view stopped owner", s, err)
	}
}
func TestStalledOrDisconnectedClientCannotBlockOwnerOrShutdown(t *testing.T) {
	e := testEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { ServeConn(ctx, b, e, strings.Repeat("a", 32)); close(done) }()
	// A partial frame must not occupy the owner goroutine.
	if _, err := a.Write([]byte{1, 0}); err != nil {
		t.Fatal(err)
	}
	callCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err := e.Execute(callCtx, model.Command{Operation: "mode", Mode: model.Awake}); err != nil {
		t.Fatal(err)
	}
	cancel()
	a.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled pipe retained handler")
	}
	client := NewClient(testDial(t, e))
	updates, err := client.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	<-updates
	client.Close(context.Background())
	select {
	case _, ok := <-updates:
		if ok {
			t.Fatal("client close did not detach stream")
		}
	case <-time.After(time.Second):
		t.Fatal("stream retained after client close")
	}
	if _, err := e.Snapshot(callCtx); err != nil {
		t.Fatal("disconnect stopped owner", err)
	}
}
func TestClientNeverRetriesAndIgnoresUntrustedErrorText(t *testing.T) {
	var calls atomic.Int32
	dial := func(context.Context) (Conn, error) {
		calls.Add(1)
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			data, _ := readFrame(b)
			var r request
			_ = json.Unmarshal(data, &r)
			_ = writeFrame(b, []byte(`{"version":1,"id":"`+r.ID+`","error":{"code":"operation-failed","message":"token=secret\\u001b[2J"}}`))
		}()
		return a, nil
	}
	c := NewClient(dial)
	defer c.Close(context.Background())
	_, err := c.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake})
	if err == nil || strings.Contains(err.Error(), "secret") || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	for _, reply := range []string{`{"version":9,"id":"1","result":{}}`, `{"version":1,"id":"wrong","result":{}}`, `{"version":1,"id":"1","result":{},"error":{"code":"invalid-input"}}`, `{"version":1,"id":"1","result":null}`, `{"version":1,"id":"1","result":{}}`, `{"version":1,"id":"1","result":{"schema_version":2,"mode":"auto"}}`} {
		c := NewClient(func(context.Context) (Conn, error) {
			a, b := net.Pipe()
			go func() { defer b.Close(); _, _ = readFrame(b); _ = writeFrame(b, []byte(reply)) }()
			return a, nil
		})
		if _, err := c.Snapshot(context.Background()); err == nil {
			t.Fatal("invalid response accepted", reply)
		}
		c.Close(context.Background())
	}
}
func TestClientCancellationStopsBlockedReadWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	c := NewClient(func(context.Context) (Conn, error) {
		calls.Add(1)
		a, b := net.Pipe()
		go func() { defer b.Close(); _, _ = readFrame(b); var buf [1]byte; _, _ = b.Read(buf[:]) }()
		return a, nil
	})
	defer c.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Snapshot(ctx); err == nil {
		t.Fatal("cancelled read succeeded")
	}
	if time.Since(start) > time.Second || calls.Load() != 1 {
		t.Fatal("cancellation retried or hung")
	}
}

func TestIncompleteFrameDeadlineClosesClientWithoutDispatch(t *testing.T) {
	t.Parallel()
	e := testEngine(t)
	c := rawConn(t, e)
	if err := c.SetReadDeadline(time.Now().Add(ioTimeout + 2*time.Second)); err != nil {
		t.Fatal(err)
	}
	var header [4]byte
	binary.LittleEndian.PutUint32(header[:], 100)
	if _, err := c.Write(header[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte{'{'}); err != nil {
		t.Fatal(err)
	}
	if _, err := readFrame(c); !errors.Is(err, io.EOF) {
		t.Fatal("server did not expire the incomplete frame", err)
	}
	if s, err := e.Snapshot(context.Background()); err != nil || s.Mode != model.Auto {
		t.Fatal("incomplete frame affected owner", s, err)
	}
}

func TestSlowSubscriptionWriteDeadlineLeavesOwnerResponsive(t *testing.T) {
	t.Parallel()
	e := testEngine(t)
	a, b := net.Pipe()
	defer a.Close()
	done := make(chan struct{})
	go func() { ServeConn(context.Background(), b, e, strings.Repeat("a", 32)); close(done) }()
	if err := writeFrame(a, []byte(`{"version":1,"id":"slow","operation":"subscribe"}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Execute(ctx, model.Command{Operation: "mode", Mode: model.Awake}); err != nil {
		t.Fatal("view blocked control", err)
	}
	select {
	case <-done:
	case <-time.After(ioTimeout + 2*time.Second):
		t.Fatal("slow view retained handler beyond write deadline")
	}
	if s, err := e.Snapshot(context.Background()); err != nil || !s.Hold.OSAccepted {
		t.Fatal("slow view stopped owner", s, err)
	}
}

func TestNativeWindowsPipeAttachmentAndLifetime(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows acceptance with no existing product owner")
	}
	e := testEngine(t)
	server, err := Listen(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()); server.Close() })
	if other, err := Listen(context.Background(), e); err == nil {
		other.Close()
		t.Fatal("another server claimed the same user endpoint")
	}
	c := NewClient(Dial)
	defer c.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if s, err := c.Execute(ctx, model.Command{Operation: "mode", Mode: model.Awake}); err != nil || !s.Hold.OSAccepted {
		t.Fatal(s, err)
	}
	updates, err := c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := <-updates; s.Mode != model.Awake {
		t.Fatal(s)
	}
	if _, err := c.Execute(ctx, model.Command{Operation: "mode", Mode: model.AllowSleep}); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-updates:
		if s.Mode != model.AllowSleep {
			t.Fatal(s)
		}
	case <-ctx.Done():
		t.Fatal("native subscription missing")
	}
	if _, err := c.Execute(ctx, model.Command{Operation: "stop"}); err != nil {
		t.Fatal(err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Snapshot(ctx); !errors.Is(err, model.ErrNoInstance) {
		t.Fatal("closed endpoint still attached", err)
	}
}

func TestNativeWindowsPipeExpiresIncompleteFrame(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows deadline acceptance")
	}
	e := testEngine(t)
	server, err := Listen(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()); server.Close() })
	c, err := Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetReadDeadline(time.Now().Add(ioTimeout + 2*time.Second)); err != nil {
		t.Fatal(err)
	}
	var header [4]byte
	binary.LittleEndian.PutUint32(header[:], 100)
	if _, err := c.Write(append(header[:], '{')); err != nil {
		t.Fatal(err)
	}
	var one [1]byte
	if _, err := c.Read(one[:]); !errors.Is(err, io.EOF) {
		t.Fatal("native pipe did not expire incomplete frame", err)
	}
	client := NewClient(Dial)
	defer client.Close(context.Background())
	if s, err := client.Snapshot(context.Background()); err != nil || s.Mode != model.Auto {
		t.Fatal("stalled native client damaged endpoint", s, err)
	}
}

func TestNativeQueuedDisconnectDoesNotStopOwner(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows queued-client regression")
	}
	e := testEngine(t)
	server, err := Listen(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()); server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var clients []Conn
	t.Cleanup(func() {
		for _, c := range clients {
			c.Close()
		}
	})
	for range 15 {
		c, err := Dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
		if err := writeFrame(c, []byte(`{"version":1,"id":"view","operation":"subscribe"}`)); err != nil {
			t.Fatal(err)
		}
		var initial model.Snapshot
		if err := readResponse(c, "view", &initial); err != nil {
			t.Fatal(err)
		}
	}
	// This client can connect to the pending native instance while all handler
	// slots are occupied, then disappear before ConnectNamedPipe is called.
	queued, err := Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued.Close()
	clients[0].Close()
	client := NewClient(Dial)
	defer client.Close(context.Background())
	if s, err := client.Snapshot(ctx); err != nil || s.Mode != model.Auto {
		t.Fatal("queued client disconnect stopped or damaged owner", s, err)
	}
	if _, err := e.Snapshot(ctx); err != nil {
		t.Fatal("disconnect stopped engine", err)
	}
}

func TestNativeRapidDisconnectPreservesProtectedPipeNamespace(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows namespace continuity regression")
	}
	e := testEngine(t)
	server, err := Listen(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()); server.Close() })
	script := `$ErrorActionPreference='Stop'
Add-Type -TypeDefinition @'
using System;
using System.IO.Pipes;
using System.Runtime.InteropServices;
using System.Security.Principal;
using System.Threading.Tasks;
public static class SnooZapNamespaceContinuity {
 [DllImport("kernel32.dll",CharSet=CharSet.Unicode,SetLastError=true)] static extern IntPtr CreateNamedPipe(string name,uint mode,uint pipeMode,uint max,uint output,uint input,uint timeout,IntPtr attributes);
 [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr handle);
 public static string Check() {
  string name="SnooZap.Owner."+WindowsIdentity.GetCurrent().User.Value;
  var churn=Task.Run(() => {
   for(int i=0;i<500;i++) {
    using(var p=new NamedPipeClientStream(".",name,PipeDirection.InOut,PipeOptions.Asynchronous,TokenImpersonationLevel.Identification)) {p.Connect(2000);}
   }
  });
  int attempts=0;
  do {
   IntPtr h=CreateNamedPipe(@"\\.\pipe\"+name,0x40080003,8,16,65536,65536,5000,IntPtr.Zero);
   int error=Marshal.GetLastWin32Error();
   if(h!=new IntPtr(-1)) {CloseHandle(h);throw new Exception("Protected pipe name became unowned during handoff");}
   // ERROR_PIPE_BUSY: every permitted instance is in use, so the name is still owned.
   if(error!=5 && error!=231) throw new Exception("First-instance rejection was not access denied: "+error);
   if(error==5) attempts++;
  } while(!churn.IsCompleted && attempts<100000);
  if(!churn.Wait(5000))throw new Exception("Bounded disconnect churn timed out");
  if(attempts==0)throw new Exception("No first-instance attempt was denied");
  return "PASS protected namespace retained; first-instance rejections="+attempts;
 }
}
'@
[SnooZapNamespaceContinuity]::Check()`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil || !bytes.Contains(data, []byte("PASS protected namespace retained")) {
		t.Fatal(err, string(data))
	}
	client := NewClient(Dial)
	defer client.Close(context.Background())
	if _, err := client.Snapshot(ctx); err != nil {
		t.Fatal("rapid disconnects stopped owner", err)
	}
}

func nativeCLI(t *testing.T, exe string, args ...string) ([]byte, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, exe, args...).CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("CLI invocation timed out", args)
	}
	if err == nil {
		return data, 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return data, exit.ExitCode()
}
func TestNativeAttachedCLIControlsActualOwnerAndStopsForeground(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows product acceptance")
	}
	exe := os.Getenv("SNOOZAP_CONSOLE_EXE")
	if exe == "" {
		t.Fatal("missing built console for native acceptance")
	}
	if data, code := nativeCLI(t, exe, "status", "--json"); code != 3 {
		t.Fatal("owner-free status implicitly started or misreported", code, string(data))
	}
	if _, code := nativeCLI(t, exe, "mode", "awake", "--for", "0s"); code != 2 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	owner := exec.CommandContext(ctx, exe, "run", "--data-dir", filepath.Join(t.TempDir(), "owner"))
	in, err := owner.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	owner.Stderr = &stderr
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		in.Close()
		if !waited {
			_ = owner.Process.Kill()
			_ = owner.Wait()
		}
	})
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() || !strings.Contains(scanner.Text(), "SnooZap manual console") {
		t.Fatal("owner failed startup", stderr.String())
	}
	data, code := nativeCLI(t, exe, "mode", "awake", "--for", "1h")
	if code != 0 {
		t.Fatal(code, string(data))
	}
	data, code = nativeCLI(t, exe, "status", "--json")
	var s model.Snapshot
	if code != 0 || json.Unmarshal(data, &s) != nil || s.Mode != model.Awake || !s.Hold.Requested || !s.Hold.OSAccepted || s.Deadline == nil {
		t.Fatal(code, string(data))
	}
	if len(s.Limitations) == 0 {
		t.Fatal("native limitations missing")
	}
	client := NewClient(Dial)
	defer client.Close(context.Background())
	viewCtx, detach := context.WithCancel(ctx)
	updates, err := client.Subscribe(viewCtx)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot := <-updates; snapshot.Mode != model.Awake {
		t.Fatal(snapshot)
	}
	if data, code := nativeCLI(t, exe, "mode", "allow-sleep"); code != 0 {
		t.Fatal(code, string(data))
	}
	select {
	case snapshot := <-updates:
		if snapshot.Mode != model.AllowSleep || snapshot.Hold.Requested {
			t.Fatal(snapshot)
		}
	case <-ctx.Done():
		t.Fatal("attached view missed native mode change")
	}
	detach()
	for range updates {
	}
	if _, code := nativeCLI(t, exe, "monitor", "off"); code != 0 {
		t.Fatal(code)
	}
	export := filepath.Join(t.TempDir(), "export with spaces.json")
	if data, code := nativeCLI(t, exe, "config", "export", export); code != 0 {
		t.Fatal(code, string(data))
	}
	data, err = os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Parse(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if data, code := nativeCLI(t, exe, "config", "apply", export); code != 0 {
		t.Fatal(code, string(data))
	}
	if data, code := nativeCLI(t, exe, "history", "--json"); code != 0 || !bytes.Contains(data, []byte(`"schema_version":1`)) {
		t.Fatal(code, string(data))
	}
	if _, code := nativeCLI(t, exe, "history", "clear"); code != 0 {
		t.Fatal(code)
	}
	if data, code := nativeCLI(t, exe, "run", "--data-dir", t.TempDir()); code != 1 || !strings.Contains(string(data), "already has an owner") {
		t.Fatal("data-dir bypassed singleton", code, string(data))
	}
	if data, code := nativeCLI(t, exe, "stop"); code != 0 {
		t.Fatal("remote stop ACK failed", code, string(data))
	}
	if err := owner.Wait(); err != nil {
		t.Fatal("foreground retained stopped owner", err, stderr.String())
	}
	waited = true
	if data, code := nativeCLI(t, exe, "status"); code != 3 {
		t.Fatal("stopped owner still accepts commands", code, string(data))
	}
}

func TestNativePipeRejectsAnonymousAndRemoteClients(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows pipe access checks")
	}
	e := testEngine(t)
	server, err := Listen(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()); server.Close() })
	// Test another security principal without creating accounts or elevating.
	// The impersonation exists only inside this disposable PowerShell process.
	script := `$ErrorActionPreference='Stop'
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
using System.Security.Principal;
public static class SnooZapPipeAccess {
 [DllImport("kernel32.dll")] static extern IntPtr GetCurrentThread();
 [DllImport("advapi32.dll", SetLastError=true)] static extern bool ImpersonateAnonymousToken(IntPtr thread);
 [DllImport("advapi32.dll", SetLastError=true)] static extern bool RevertToSelf();
 [DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)] static extern IntPtr CreateFile(string name,uint access,uint share,IntPtr sa,uint creation,uint flags,IntPtr template);
 [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr handle);
 public static string Check() {
  string sid=WindowsIdentity.GetCurrent().User.Value;
  string local=@"\\.\pipe\SnooZap.Owner."+sid;
  if (!ImpersonateAnonymousToken(GetCurrentThread())) throw new Exception("Anonymous fixture unavailable: "+Marshal.GetLastWin32Error());
  int denied=0;
  try {
   IntPtr h=CreateFile(local,0xC0000000,0,IntPtr.Zero,3,0x00110000,IntPtr.Zero);
   denied=Marshal.GetLastWin32Error();
   if (h!=new IntPtr(-1)) {CloseHandle(h);throw new Exception("Anonymous pipe client admitted");}
  } finally { if (!RevertToSelf()) Environment.FailFast("Fixture impersonation cleanup failed"); }
  if (denied!=5) throw new Exception("Anonymous access did not fail with access denied: "+denied);
  IntPtr remote=CreateFile(@"\\localhost\pipe\SnooZap.Owner."+sid,0xC0000000,0,IntPtr.Zero,3,0x00110000,IntPtr.Zero);
  int remoteError=Marshal.GetLastWin32Error();
  if (remote!=new IntPtr(-1)) {CloseHandle(remote);throw new Exception("Remote pipe client admitted");}
  if (remoteError!=5) throw new Exception("Remote access could not prove rejection: "+remoteError);
  return "PASS anonymous principal denied; remote UNC client denied; impersonation reverted";
 }
}
'@
[SnooZapPipeAccess]::Check()`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil || !bytes.Contains(data, []byte("PASS anonymous")) {
		t.Fatal("native security fixture failed", err, string(data))
	}
	client := NewClient(Dial)
	defer client.Close(context.Background())
	if _, err := client.Snapshot(ctx); err != nil {
		t.Fatal("denied probes affected legitimate owner access", err)
	}
}

const idA, idB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// owner is a scripted owner. frames counts operation frames, not ID checks.
type owner struct {
	t        *testing.T
	identity func(id string) []byte      // nil closes
	op       func(c net.Conn, r request) // after identity
	frames   atomic.Int32
}

func good(id string) func(string) []byte {
	return func(r string) []byte { return result(r, ownerIdentity{id}, nil) }
}
func (o *owner) conn() Conn {
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		d, err := readFrame(b)
		if err != nil {
			return
		}
		var r request
		_ = json.Unmarshal(d, &r)
		if r.Operation != identityOp {
			o.t.Errorf("first frame %q", r.Operation)
		}
		reply := o.identity(r.ID)
		if reply == nil {
			return
		}
		if writeFrame(b, reply) != nil {
			return
		}
		if d, err = readFrame(b); err != nil {
			return
		}
		o.frames.Add(1)
		_ = json.Unmarshal(d, &r)
		if o.op != nil {
			o.op(b, r)
		}
	}()
	return a
}

var snap = model.Snapshot{SchemaVersion: 1, Mode: model.Auto}

func serve(c net.Conn, r request) {
	_ = writeFrame(c, result(r.ID, snap, nil))
	if r.Operation == "subscribe" {
		_, _ = io.Copy(io.Discard, c)
	}
}
func guarded(t *testing.T, d Dialer) *Client {
	c := NewClient(d)
	if err := EnableSingleOwner(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}
func calls(c *Client) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"snapshot":  func(x context.Context) error { _, e := c.Snapshot(x); return e },
		"subscribe": func(x context.Context) error { _, e := c.Subscribe(x); return e },
		"execute": func(x context.Context) error {
			_, e := c.Execute(x, model.Command{Operation: "mode", Mode: model.Awake})
			return e
		},
		"history": func(x context.Context) error { _, e := c.History(x); return e },
		"clear":   func(x context.Context) error { return c.ClearHistory(x) },
		"export":  func(x context.Context) error { _, e := c.ExportConfig(x); return e },
		"app": func(x context.Context) error {
			_, e := c.SetupApplication(x, model.ApplicationRequest{Action: "list"})
			return e
		},
		"t3": func(x context.Context) error {
			_, e := c.SetupT3(x, model.T3Request{Action: "authorize", Endpoint: "http://127.0.0.1:3773/mcp"})
			return e
		},
	}
}
func lost(err error) bool {
	return err != nil && strings.Contains(err.Error(), "protection is unconfirmed") && !errors.Is(err, model.ErrStopped) && !errors.Is(err, model.ErrNoInstance)
}

func TestSingleOwnerReplacement(t *testing.T) {
	A, B := &owner{t: t, identity: good(idA), op: serve}, &owner{t: t, identity: good(idB), op: serve}
	cur := atomic.Pointer[owner]{}
	cur.Store(A)
	c := guarded(t, func(context.Context) (Conn, error) { return cur.Load().conn(), nil })
	u, err := c.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	<-u
	if _, err := c.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	cur.Store(B)
	if err := calls(c)["execute"](context.Background()); !lost(err) {
		t.Fatal(err)
	}
	if _, ok := <-u; ok {
		t.Fatal("stream open")
	}
	for n, f := range calls(c) {
		if err := f(context.Background()); !lost(err) {
			t.Fatal(n, err)
		}
	}
	if B.frames.Load() != 0 {
		t.Fatal("B got frames")
	}
	c2 := guarded(t, func(context.Context) (Conn, error) { return B.conn(), nil })
	if _, err := c2.Subscribe(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSingleOwnerFailedBind(t *testing.T) {
	up := func(e error) bool { return e != nil && e.Error() == errUpgrade.Error() }
	plain := func(e error) bool {
		return e != nil && !lost(e) && !up(e) && !errors.Is(e, model.ErrNoInstance) && !errors.Is(e, model.ErrStopped)
	}
	raw := func(s string) func(string) []byte {
		return func(id string) []byte { return []byte(strings.ReplaceAll(s, "ID", id)) }
	}
	for name, k := range map[string]struct {
		identity func(string) []byte
		dialErr  error
		ok       func(error) bool
	}{
		"none":      {nil, model.ErrNoInstance, func(e error) bool { return errors.Is(e, model.ErrNoInstance) && !lost(e) }},
		"busy":      {nil, errors.New("Local SnooZap owner is busy"), plain},
		"eof":       {func(string) []byte { return nil }, nil, plain},
		"legacy":    {func(id string) []byte { return result(id, nil, &wireError{"unavailable", "x"}) }, nil, up},
		"version":   {func(id string) []byte { return result(id, nil, &wireError{"version-mismatch", "x"}) }, nil, up},
		"missing":   {raw(`{"version":1,"id":"ID","result":{}}`), nil, up},
		"short":     {good("abcd"), nil, up},
		"upper":     {good(strings.ToUpper(idA)), nil, up},
		"malformed": {raw(`{`), nil, up},
		"v2":        {raw(`{"version":2,"id":"ID","result":{"owner_id":"` + idA + `"}}`), nil, up},
	} {
		t.Run(name, func(t *testing.T) {
			o := &owner{t: t, identity: k.identity, op: serve}
			gate, waiting := make(chan struct{}), make(chan struct{})
			dials := atomic.Int32{}
			c := guarded(t, func(context.Context) (Conn, error) {
				dials.Add(1)
				close(waiting)
				<-gate
				if k.dialErr != nil {
					return nil, k.dialErr
				}
				return o.conn(), nil
			})
			res := make(chan error, 16)
			go func() { _, e := c.Subscribe(context.Background()); res <- e }()
			<-waiting
			n := 1
			for _, f := range calls(c) {
				n++
				go func() { res <- f(context.Background()) }()
			}
			time.Sleep(20 * time.Millisecond)
			close(gate)
			for range n {
				if e := <-res; !k.ok(e) {
					t.Fatal(e)
				}
			}
			for n, f := range calls(c) {
				if e := f(context.Background()); !k.ok(e) {
					t.Fatal(n, e)
				}
			}
			if o.frames.Load() != 0 || dials.Load() != 1 {
				t.Fatal("frames", o.frames.Load(), "dials", dials.Load())
			}
		})
	}
}

func TestSingleOwnerWaitBounds(t *testing.T) {
	c := guarded(t, func(context.Context) (Conn, error) { t.Error("dialed"); return nil, model.ErrNoInstance })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	for n, f := range calls(c) {
		if n != "subscribe" {
			if e := f(ctx); !errors.Is(e, context.DeadlineExceeded) {
				t.Fatal(n, e)
			}
		}
	}
	start := time.Now()
	if _, e := c.Snapshot(context.Background()); e == nil || lost(e) || errors.Is(e, model.ErrNoInstance) || time.Since(start) < ioTimeout-time.Second {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := c.Snapshot(context.Background()); done <- e }()
	time.Sleep(10 * time.Millisecond)
	c.Close(context.Background())
	if e := <-done; !errors.Is(e, model.ErrStopped) {
		t.Fatal(e)
	}
}

func TestSingleOwnerSubscribeFailsAfterIdentity(t *testing.T) {
	for name, op := range map[string]func(net.Conn, request){
		"eof":     func(c net.Conn, r request) {},
		"invalid": func(c net.Conn, r request) { _ = writeFrame(c, result(r.ID, model.Snapshot{}, nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			o := &owner{t: t, identity: good(idA)}
			release := make(chan struct{})
			o.op = func(c net.Conn, r request) {
				if r.Operation == "subscribe" {
					<-release
					op(c, r)
					return
				}
				serve(c, r)
			}
			c := guarded(t, func(context.Context) (Conn, error) { return o.conn(), nil })
			sub := make(chan error, 1)
			go func() { _, e := c.Subscribe(context.Background()); sub <- e }()
			for !func() bool { c.guard.mu.Lock(); defer c.guard.mu.Unlock(); return c.guard.binding }() {
				time.Sleep(time.Millisecond)
			}
			if _, e := c.Snapshot(context.Background()); e != nil { // released before the first snapshot
				t.Fatal(e)
			}
			close(release)
			if e := <-sub; e == nil || lost(e) {
				t.Fatal(e)
			}
			if _, e := c.Snapshot(context.Background()); e != nil {
				t.Fatal("bound client must stay usable", e)
			}
		})
	}
}

func TestSingleOwnerStopCancelLost(t *testing.T) {
	// Real server: stop closes the stream before or after the stop reply.
	e := testEngine(t)
	c := guarded(t, testDial(t, e))
	u, err := c.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
		t.Fatal("stop", err)
	}
	for range u {
	}
	if _, err := c.Snapshot(context.Background()); !errors.Is(err, model.ErrStopped) {
		t.Fatal(err)
	}
	// Cancel during preflight on a bound client: no loss.
	block := atomic.Bool{}
	A := &owner{t: t, op: serve}
	hold := make(chan struct{})
	defer close(hold)
	A.identity = func(id string) []byte {
		if block.Load() {
			<-hold
		}
		return good(idA)(id)
	}
	c = guarded(t, func(context.Context) (Conn, error) { return A.conn(), nil })
	if _, err = c.Subscribe(context.Background()); err != nil {
		t.Fatal(err)
	}
	block.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Snapshot(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	block.Store(false)
	if _, err := c.Snapshot(context.Background()); err != nil {
		t.Fatal("cancel recorded loss", err)
	}
	// Pending result classified after loss.
	pend := make(chan struct{})
	started := make(chan struct{})
	A.op = func(cn net.Conn, r request) { close(started); <-pend; serve(cn, r) }
	res := make(chan error, 1)
	go func() { res <- calls(c)["execute"](context.Background()) }()
	<-started
	c.guard.settle("", errOwnerLost)
	close(pend)
	if err := <-res; !lost(err) {
		t.Fatal(err)
	}
}

func TestSingleOwnerEnable(t *testing.T) {
	if EnableSingleOwner(nil) == nil || EnableSingleOwner((*Client)(nil)) == nil {
		t.Fatal("nil")
	}
	c := NewClient(func(context.Context) (Conn, error) { return nil, model.ErrNoInstance })
	_, _ = c.Snapshot(context.Background())
	if EnableSingleOwner(c) == nil || c.ctx.Err() == nil {
		t.Fatal("used client accepted")
	}
	e := testEngine(t)
	if EnableSingleOwner(e) == nil {
		t.Fatal("engine accepted")
	}
	if _, err := e.Snapshot(context.Background()); !errors.Is(err, model.ErrStopped) {
		t.Fatal(err)
	}
	one, err := newOwnerID()
	two, err2 := newOwnerID()
	if err != nil || err2 != nil || len(one) != 32 || strings.ToLower(one) != one || one == two {
		t.Fatal("owner IDs", one, two, err, err2)
	}
	old := ownerRandom
	defer func() { ownerRandom = old }()
	ownerRandom = strings.NewReader("short")
	if _, err := newOwnerID(); err == nil {
		t.Fatal("short id")
	}
}

// failing fails one step after the identity exchange.
type failing struct {
	Conn
	mode     string
	writes   int
	deadline int
}

func (f *failing) SetWriteDeadline(t time.Time) error {
	if f.deadline++; f.mode == "deadline" && f.deadline == 2 {
		return errors.New("x")
	}
	return f.Conn.SetWriteDeadline(t)
}
func (f *failing) SetReadDeadline(t time.Time) error {
	if f.mode == "clear" && t.IsZero() {
		return errors.New("x")
	}
	return f.Conn.SetReadDeadline(t)
}
func (f *failing) Write(b []byte) (int, error) {
	f.writes++
	if f.mode == "write" && f.writes == 3 || f.mode == "partial" && f.writes == 4 {
		return 0, errors.New("x")
	}
	return f.Conn.Write(b)
}

func TestSingleOwnerSendFailures(t *testing.T) {
	for _, mode := range []string{"deadline", "write", "partial", "clear"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			o := &owner{t: t, identity: good(idA), op: serve}
			var inject atomic.Bool
			c := guarded(t, func(context.Context) (Conn, error) {
				if inject.Load() {
					return &failing{Conn: o.conn(), mode: mode}, nil
				}
				return o.conn(), nil
			})
			inject.Store(true)
			if _, e := c.Subscribe(context.Background()); e == nil || lost(e) || errors.Is(e, model.ErrNoInstance) {
				t.Fatal("first subscribe", e)
			}
			if mode != "clear" {
				for n, f := range calls(c) {
					if e := f(context.Background()); e == nil || lost(e) {
						t.Fatal(n, e)
					}
				}
			}
			inject.Store(false)
			if _, e := c.Snapshot(context.Background()); e != nil {
				t.Fatal("still bound", e)
			}
			c.guard.settle("", errOwnerLost)
			inject.Store(true)
			for n, f := range calls(c) {
				if e := f(context.Background()); !lost(e) {
					t.Fatal(n, e)
				}
			}
		})
	}
}

func TestSingleOwnerCallerEndsFirst(t *testing.T) {
	for _, phase := range []string{"dial", "identity", "reply"} {
		for _, end := range []string{"context", "close"} {
			t.Run(phase+" "+end, func(t *testing.T) {
				t.Parallel()
				var inject atomic.Bool
				reached, hold := make(chan struct{}), make(chan struct{})
				defer close(hold)
				block := func(at string) {
					if at == phase && inject.Load() {
						close(reached)
						<-hold
					}
				}
				o := &owner{t: t}
				o.identity = func(id string) []byte { block("identity"); return good(idA)(id) }
				o.op = func(c net.Conn, r request) { block("reply"); serve(c, r) }
				c := guarded(t, func(ctx context.Context) (Conn, error) {
					if phase == "dial" && inject.Load() {
						close(reached)
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return o.conn(), nil
				})
				subCtx, stopSub := context.WithCancel(context.Background())
				defer stopSub()
				u, err := c.Subscribe(subCtx)
				if err != nil {
					t.Fatal(err)
				}
				<-u
				inject.Store(true)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				res := make(chan error, 1)
				go func() { _, e := c.Snapshot(ctx); res <- e }()
				<-reached
				inject.Store(false)
				if end == "close" {
					c.Close(context.Background())
					if phase == "dial" {
						cancel() // the dialer itself ends only with the caller's context
					}
				} else {
					cancel()
				}
				e := <-res
				want := context.Canceled
				if end == "close" {
					want = model.ErrStopped
				}
				if e == nil || lost(e) || phase != "reply" && !errors.Is(e, want) {
					t.Fatal(e)
				}
				if end == "context" {
					if _, e := c.Snapshot(context.Background()); e != nil {
						t.Fatal("not usable", e)
					}
					stopSub()
					if _, ok := <-u; ok {
						t.Fatal("stream open")
					}
					if _, e := c.Snapshot(context.Background()); e != nil {
						t.Fatal("cancelled subscription recorded loss", e)
					}
				} else if _, e := c.Snapshot(context.Background()); !errors.Is(e, model.ErrStopped) {
					t.Fatal(e)
				}
			})
		}
	}
}

func TestSingleOwnerIdentityContract(t *testing.T) {
	s := &applicationService{Service: testEngine(t)}
	conn := rawConn(t, s)
	var id ownerIdentity
	r := exchange(t, conn, `{"version":1,"id":"1","operation":"owner-identity"}`)
	if r.Error != nil || json.Unmarshal(r.Result, &id) != nil || id.OwnerID != idA {
		t.Fatal(r)
	}
	if r = exchange(t, conn, `{"version":1,"id":"2","operation":"owner-identity","args":{}}`); r.Error != nil {
		t.Fatal(r)
	}
	if r = exchange(t, conn, `{"version":1,"id":"3","operation":"owner-identity","args":{"x":1}}`); r.Error == nil || r.Error.Code != "invalid-input" {
		t.Fatal(r)
	}
	if s.calls.Load() != 0 {
		t.Fatal("identity reached the service")
	}
	if r = exchange(t, conn, `{"version":1,"id":"4","operation":"status"}`); r.Error != nil {
		t.Fatal("connection unusable after identity", r)
	}
}

func TestSingleOwnerBoundIdentityFailuresAreLoss(t *testing.T) {
	for name, identity := range map[string]func(string) []byte{
		"eof":    func(string) []byte { return nil },
		"legacy": func(id string) []byte { return result(id, nil, &wireError{"unavailable", "x"}) },
		"short":  good("abcd"),
		"other":  good(idB),
	} {
		t.Run(name, func(t *testing.T) {
			A, X := &owner{t: t, identity: good(idA), op: serve}, &owner{t: t, identity: identity, op: serve}
			cur := atomic.Pointer[owner]{}
			cur.Store(A)
			dials := atomic.Int32{}
			c := guarded(t, func(context.Context) (Conn, error) { dials.Add(1); return cur.Load().conn(), nil })
			u, err := c.Subscribe(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			<-u
			cur.Store(X)
			_, first := c.Snapshot(context.Background())
			if !lost(first) || strings.Contains(first.Error(), "upgrade") != (name == "legacy" || name == "short") {
				t.Fatal(first)
			}
			if _, ok := <-u; ok {
				t.Fatal("stream open after loss")
			}
			n := dials.Load()
			for name, f := range calls(c) {
				if e := f(context.Background()); e == nil || e.Error() != first.Error() {
					t.Fatal(name, e)
				}
			}
			if dials.Load() != n || X.frames.Load() != 0 {
				t.Fatal("dialed or sent after loss", dials.Load()-n, X.frames.Load())
			}
		})
	}
}

func TestSingleOwnerFirstSubscribeCallerEnds(t *testing.T) {
	for _, phase := range []string{"dial", "identity"} {
		t.Run(phase, func(t *testing.T) {
			reached, hold := make(chan struct{}), make(chan struct{})
			defer close(hold)
			o := &owner{t: t, op: serve, identity: func(id string) []byte { close(reached); <-hold; return nil }}
			c := guarded(t, func(ctx context.Context) (Conn, error) {
				if phase == "dial" {
					close(reached)
					<-ctx.Done()
					return nil, errors.New("dial interrupted")
				}
				return o.conn(), nil
			})
			ctx, cancel := context.WithCancel(context.Background())
			res := make(chan error, 2)
			go func() { _, e := c.Subscribe(ctx); res <- e }()
			<-reached
			go func() { _, e := c.Snapshot(context.Background()); res <- e }()
			time.Sleep(10 * time.Millisecond)
			cancel()
			for range 2 {
				if e := <-res; !errors.Is(e, context.Canceled) {
					t.Fatal(e)
				}
			}
			for n, f := range calls(c) {
				if e := f(context.Background()); !errors.Is(e, context.Canceled) {
					t.Fatal(n, e)
				}
			}
			if o.frames.Load() != 0 {
				t.Fatal("operation sent")
			}
		})
	}
}

// Ending the call closes the pipe asynchronously, so a fast ID reply can win.
// The operation must still not be sent, and the first Subscribe must not bind.
func TestSingleOwnerCancelledDuringCheckSendsNothing(t *testing.T) {
	for _, at := range []string{"dial", "identity"} {
		for _, first := range []bool{true, false} {
			for _, end := range []string{"context", "close"} {
				t.Run(fmt.Sprintf("%s first=%v %s", at, first, end), func(t *testing.T) {
					t.Parallel()
					for range 200 {
						var arm atomic.Pointer[func()]
						hit := func(p string) {
							if f := arm.Load(); f != nil && p == at {
								(*f)()
							}
						}
						o := &owner{t: t, op: serve}
						o.identity = func(id string) []byte { hit("identity"); return good(idA)(id) }
						c := NewClient(func(context.Context) (Conn, error) { hit("dial"); return o.conn(), nil })
						if err := EnableSingleOwner(c); err != nil {
							t.Fatal(err)
						}
						subCtx, stopSub := context.WithCancel(context.Background())
						if !first {
							if _, err := c.Subscribe(subCtx); err != nil {
								t.Fatal(err)
							}
						}
						before := o.frames.Load()
						ctx, cancel := context.WithCancel(context.Background())
						var ender func() = cancel
						if end == "close" {
							ender = func() { c.Close(context.Background()) }
						}
						arm.Store(&ender)
						var err error
						if first {
							_, err = c.Subscribe(ctx)
						} else {
							_, err = c.Execute(ctx, model.Command{Operation: "mode", Mode: model.Awake})
						}
						want := context.Canceled
						if end == "close" {
							want = model.ErrStopped
						}
						if !errors.Is(err, want) || lost(err) {
							t.Fatal("got", err, "want", want)
						}
						if n := o.frames.Load(); n != before {
							t.Fatal("operation sent after the end:", n-before)
						}
						arm.Store(nil)
						_, next := c.Snapshot(context.Background())
						switch {
						case end == "close":
							if !errors.Is(next, model.ErrStopped) {
								t.Fatal("after Close", next)
							}
						case first:
							if !errors.Is(next, context.Canceled) {
								t.Fatal("first Subscribe result is not final", next)
							}
						case next != nil:
							t.Fatal("bound client not usable", next)
						}
						cancel()
						stopSub()
						c.Close(context.Background())
					}
				})
			}
		}
	}
}

// A connection deadline copied from the caller can end the I/O just before the
// caller's context reports it. That is the caller's end, not owner loss.
func TestSingleOwnerDeadlineBeforeContextIsNotLoss(t *testing.T) {
	o := &owner{t: t, identity: good(idA), op: serve}
	var early atomic.Bool
	c := guarded(t, func(context.Context) (Conn, error) {
		if early.Load() {
			return nil, context.DeadlineExceeded
		}
		return o.conn(), nil
	})
	if _, e := c.Subscribe(context.Background()); e != nil {
		t.Fatal(e)
	}
	early.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, e := c.Snapshot(ctx); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	early.Store(false)
	if _, e := c.Snapshot(context.Background()); e != nil {
		t.Fatal("recorded loss", e)
	}
	early.Store(true)
	if _, e := c.Snapshot(context.Background()); !lost(e) {
		t.Fatal("a dial timeout without a caller deadline must be loss", e)
	}
}

func TestSingleOwnerStopSucceedsInBothOrders(t *testing.T) {
	for _, order := range []string{"stream first", "reply first"} {
		t.Run(order, func(t *testing.T) {
			endStream, replied := make(chan struct{}), make(chan struct{})
			o := &owner{t: t, identity: good(idA)}
			var c *Client
			o.op = func(n net.Conn, r request) {
				_ = writeFrame(n, result(r.ID, snap, nil))
				if r.Operation == "subscribe" {
					<-endStream
				}
			}
			stopping := &owner{t: t, identity: good(idA)}
			stopping.op = func(n net.Conn, r request) {
				if order == "stream first" {
					close(endStream)
					<-c.guard.ended.Done() // the loss is recorded while stop is pending
				}
				_ = writeFrame(n, result(r.ID, snap, nil))
				close(replied)
			}
			cur := atomic.Pointer[owner]{}
			cur.Store(o)
			c = guarded(t, func(context.Context) (Conn, error) { return cur.Load().conn(), nil })
			u, err := c.Subscribe(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			<-u
			cur.Store(stopping)
			if _, e := c.Execute(context.Background(), model.Command{Operation: "stop"}); e != nil {
				t.Fatal("confirmed stop failed", e)
			}
			<-replied
			if order == "reply first" {
				close(endStream)
			}
			for range u {
			}
			for n, f := range calls(c) {
				if e := f(context.Background()); !errors.Is(e, model.ErrStopped) {
					t.Fatal(n, e)
				}
			}
		})
	}
}

func TestSingleOwnerReplyFailuresKeepBinding(t *testing.T) {
	for _, kind := range []string{"eof", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			o := &owner{t: t, identity: good(idA), op: serve}
			c := guarded(t, func(context.Context) (Conn, error) { return o.conn(), nil })
			if _, e := c.Subscribe(context.Background()); e != nil {
				t.Fatal(e)
			}
			before := o.frames.Load()
			hold := make(chan struct{})
			defer close(hold)
			bad := &owner{t: t, identity: good(idA), op: func(net.Conn, request) {
				if kind == "timeout" {
					<-hold
				}
			}}
			good := c.dial
			c.dial = func(context.Context) (Conn, error) { return bad.conn(), nil }
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if _, e := c.Execute(ctx, model.Command{Operation: "mode", Mode: model.Awake}); e == nil || lost(e) {
				t.Fatal(e)
			}
			if bad.frames.Load() != 1 || o.frames.Load() != before {
				t.Fatal("operation was sent again")
			}
			c.dial = good
			if _, e := c.Snapshot(context.Background()); e != nil {
				t.Fatal("binding lost", e)
			}
		})
	}
}

func TestNativeSingleOwnerRefusesReplacement(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("SNOOZAP_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("requires native Windows acceptance with no existing product owner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	identity := func() string {
		conn, err := Dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(ioTimeout)); err != nil {
			t.Fatal(err)
		}
		var v ownerIdentity
		if r := exchange(t, conn, `{"version":1,"id":"1","operation":"owner-identity"}`); r.Error != nil || json.Unmarshal(r.Result, &v) != nil {
			t.Fatal(r)
		}
		return v.OwnerID
	}
	a := testEngine(t)
	serverA, err := Listen(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(context.Background()); serverA.Close() })
	first := identity()
	if len(first) != 32 || identity() != first {
		t.Fatal("one listener returned different IDs")
	}
	c := guarded(t, Dial)
	updates, err := c.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-updates
	a.Close(context.Background())
	if err := serverA.Close(); err != nil {
		t.Fatal(err)
	}
	old := ownerRandom
	ownerRandom = strings.NewReader("")
	failed, err := Listen(ctx, testEngine(t))
	ownerRandom = old
	if err == nil {
		failed.Close()
		t.Fatal("listened without an ID")
	}
	if conn, err := Dial(ctx); !errors.Is(err, model.ErrNoInstance) {
		if err == nil {
			conn.Close()
		}
		t.Fatal("failed listener left a pipe", err)
	}
	b := testEngine(t)
	serverB, err := Listen(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close(context.Background()); serverB.Close() })
	if identity() == first {
		t.Fatal("a new listener reused the ID")
	}
	if _, err := c.Execute(ctx, model.Command{Operation: "mode", Mode: model.Awake}); !lost(err) {
		t.Fatal(err)
	}
	if s, err := b.Snapshot(ctx); err != nil || s.Mode != model.Auto {
		t.Fatal("replacement owner changed", s.Mode, err)
	}
	if _, err := guarded(t, Dial).Subscribe(ctx); err != nil {
		t.Fatal("fresh client cannot attach", err)
	}
}
