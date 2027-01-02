//go:build windows

package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os/user"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/omry/snoozap/frontend"
	"github.com/omry/snoozap/internal/app"
	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/history"
	"github.com/omry/snoozap/internal/ipc"
	"github.com/omry/snoozap/internal/model"
	"github.com/omry/snoozap/internal/platform/windows"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// State keeps the last selected mode separate from current connection evidence.
type State struct {
	Snapshot  model.Snapshot
	Connected bool
	Pending   bool
	Message   string
	// Attachment counts explicit attaches. Each owner starts its own sequence.
	Attachment int
	CanAttach  bool
}

// attachment is the Service of a runtime that another process owns. Each client
// stays with the owner that it found first. Only attach starts a new client.
type attachment struct {
	dial   ipc.Dialer
	client atomic.Pointer[ipc.Client]
	signIn atomic.Pointer[ipc.Client] // began the last T3 sign-in
}

// NewAttachment returns a Service that never uses a replacement owner by itself.
func NewAttachment(dial ipc.Dialer) (model.Service, error) {
	a := &attachment{dial: dial}
	return a, a.attach()
}

func (a *attachment) attach() error {
	client := ipc.NewClient(a.dial)
	if err := ipc.EnableSingleOwner(client); err != nil {
		return err
	}
	if former := a.client.Swap(client); former != nil {
		_ = former.Close(context.Background())
	}
	return nil
}

func (a *attachment) Close(ctx context.Context) error { return a.client.Load().Close(ctx) }
func (a *attachment) Snapshot(ctx context.Context) (model.Snapshot, error) {
	return a.client.Load().Snapshot(ctx)
}
func (a *attachment) Subscribe(ctx context.Context) (<-chan model.Snapshot, error) {
	return a.client.Load().Subscribe(ctx)
}
func (a *attachment) Execute(ctx context.Context, c model.Command) (model.Snapshot, error) {
	return a.client.Load().Execute(ctx, c)
}
func (a *attachment) History(ctx context.Context) (history.Snapshot, error) {
	return a.client.Load().History(ctx)
}
func (a *attachment) ClearHistory(ctx context.Context) error {
	return a.client.Load().ClearHistory(ctx)
}
func (a *attachment) ExportConfig(ctx context.Context) ([]byte, error) {
	return a.client.Load().ExportConfig(ctx)
}
func (a *attachment) SetupApplication(ctx context.Context, r model.ApplicationRequest) (model.ApplicationResult, error) {
	return a.client.Load().SetupApplication(ctx, r)
}

// SetupT3 keeps a sign-in with the client that began it. After another attach it
// has failed: it ended with the former owner, and the page must forget it.
func (a *attachment) SetupT3(ctx context.Context, r model.T3Request) (model.T3Result, error) {
	client := a.client.Load()
	if r.Action == "authorize" {
		a.signIn.Store(client)
	} else if a.signIn.Load() != client {
		return model.T3Result{Session: r.Session, State: "failed", Failure: "unavailable"}, nil
	}
	return client.SetupT3(ctx, r)
}
func (a *attachment) Wake(ctx context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	return a.client.Load().Wake(ctx, r)
}

// Controller uses one Service. update must return promptly without calling back
// into the controller; the native view posts updates to the Wails UI thread.
type Controller struct {
	service model.Service
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	update  func(State)
	mu      sync.Mutex
	state   State
	// A command reply cannot restore a subscription that has terminated.
	subscriptionEnded bool
	command           sync.Mutex
	once              sync.Once
	err               error
}

func NewController(ctx context.Context, service model.Service, update func(State)) *Controller {
	ctx, cancel := context.WithCancel(ctx)
	c := &Controller{service: service, ctx: ctx, cancel: cancel, done: make(chan struct{}), update: update}
	go c.watch(make(chan error, 1))
	return c
}

// watch reports once whether it reached the owner. The state shows a failure first.
func (c *Controller) watch(reached chan<- error) {
	defer close(c.done)
	updates, err := c.service.Subscribe(c.ctx)
	if err != nil {
		message := "Owner unavailable; protection is unconfirmed"
		if _, ok := c.service.(*attachment); ok && !errors.Is(err, model.ErrNoInstance) {
			message = "Protection is unconfirmed. " + err.Error()
		}
		c.disconnect(message)
		reached <- err
		return
	}
	reached <- nil
	for {
		select {
		case <-c.ctx.Done():
			return
		case s, ok := <-updates:
			if !ok {
				c.disconnect("Owner disconnected; protection is unconfirmed")
				return
			}
			c.publish(s, "", false)
		}
	}
}

func (c *Controller) disconnect(message string) {
	c.mu.Lock()
	c.subscriptionEnded = true
	_, c.state.CanAttach = c.service.(*attachment)
	c.mu.Unlock()
	c.publish(model.Snapshot{}, message, false)
}

func (c *Controller) publish(s model.Snapshot, message string, finish bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	if s.SchemaVersion == 1 && !c.subscriptionEnded {
		if s.Sequence >= c.state.Snapshot.Sequence {
			c.state.Snapshot = s
			c.state.Connected = true
		}
	} else {
		c.state.Connected = false
	}
	if !finish || !c.subscriptionEnded { // a lost owner stays the reason
		c.state.Message = message
	}
	if finish {
		c.state.Pending = false
	}
	c.update(c.state)
}

// Execute never queues or replays a mutation. A later snapshot reconciles an
// uncertain result. The engine remains the authority for validation and policy.
func (c *Controller) Execute(cmd model.Command) error {
	_, err := c.ExecuteSnapshot(cmd)
	return err
}

// ExecuteSnapshot returns the snapshot produced by this command before later
// subscription updates can replace it. Callers that need command-specific
// result data must use this method instead of reading the cached controller
// state after Execute.
func (c *Controller) ExecuteSnapshot(cmd model.Command) (model.Snapshot, error) {
	if (cmd.Operation != "mode" && cmd.Operation != "stop" && cmd.Operation != "config") || (cmd.Operation == "config" && cmd.Configuration == nil) {
		return model.Snapshot{}, model.ErrInvalidInput
	}
	if !c.command.TryLock() {
		return model.Snapshot{}, model.ErrUnavailable
	}
	defer c.command.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return model.Snapshot{}, err
	}
	c.mu.Lock()
	c.state.Pending = true
	c.update(c.state)
	c.mu.Unlock()
	s, err := c.service.Execute(ctx, cmd)
	message := ""
	if err != nil {
		message = "Command not confirmed; check current status before trying again"
		if s.SchemaVersion == 0 {
			// A failed command does not end the separate status subscription.
			c.mu.Lock()
			s = c.state.Snapshot
			c.mu.Unlock()
		}
	}
	c.publish(s, message, true)
	return s, err
}

// Quit stops the runtime, also one of another process, and reports whether the
// desktop app can end. Without an owner there is nothing to stop, so only the
// app ends.
func (c *Controller) Quit() bool {
	detached := func() (bool, <-chan struct{}) {
		_, attached := c.service.(*attachment)
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.subscriptionEnded || attached && !c.state.Connected, c.done
	}
	if alone, _ := detached(); alone {
		return true
	}
	err := c.Execute(model.Command{Operation: "stop"})
	if err == nil || errors.Is(err, model.ErrStopped) || errors.Is(err, model.ErrNoInstance) {
		return true
	}
	// The stop can be the first to find the loss. Then the subscription ends too.
	_, done := detached()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
	alone, _ := detached()
	return alone
}

// Attach binds to the current owner after the former one was lost, and waits for
// the result. It sends no command and is never called without a request of the user.
func (c *Controller) Attach() error {
	reached, err := c.begin()
	if err != nil || reached == nil {
		return err
	}
	return <-reached // without the command lock, so that Quit still works
}

func (c *Controller) begin() (<-chan error, error) {
	if !c.command.TryLock() {
		return nil, model.ErrUnavailable
	}
	defer c.command.Unlock()
	service, ok := c.service.(*attachment)
	c.mu.Lock()
	ended := c.subscriptionEnded
	c.mu.Unlock()
	if !ok || c.ctx.Err() != nil {
		return nil, model.ErrUnavailable
	}
	if !ended {
		return nil, nil
	}
	<-c.done
	if err := service.attach(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.subscriptionEnded = false
	c.state = State{Message: "Connecting; protection is unconfirmed", Attachment: c.state.Attachment + 1}
	c.done = make(chan struct{})
	c.update(c.state)
	c.mu.Unlock()
	reached := make(chan error, 1)
	go c.watch(reached)
	return reached, nil
}

// Close stops a locally owned runtime, or only detaches an IPC client. Explicit
// Quit therefore executes the stop command before closing an attached client.
func (c *Controller) Close() error {
	c.once.Do(func() {
		c.cancel()
		c.command.Lock()
		defer c.command.Unlock()
		c.err = c.service.Close(context.Background())
		<-c.done
	})
	return c.err
}

// StatusBridge is the entire web-facing Service surface. In particular, the
// Controller, runtime shutdown and general dispatch are unbound. Configuration
// and history use only the explicit bounded maintenance methods in setup.go.
// Private state travels only in the requesting document's HTTP response.
type StatusBridge struct{ controller *Controller }

type StatusView struct {
	State        State
	Presentation Presentation
}

func NewStatusBridge(controller *Controller) *StatusBridge { return &StatusBridge{controller} }

func (b *StatusBridge) Read() StatusView {
	b.controller.mu.Lock()
	defer b.controller.mu.Unlock()
	s := b.controller.state
	return StatusView{State: s, Presentation: Describe(s)}
}

func (b *StatusBridge) viewForSnapshot(snapshot model.Snapshot) StatusView {
	b.controller.mu.Lock()
	state := b.controller.state
	b.controller.mu.Unlock()
	state.Snapshot = snapshot
	state.Pending = false
	return StatusView{State: state, Presentation: Describe(state)}
}

func (b *StatusBridge) Mode(mode model.Mode, duration string) (StatusView, error) {
	if !mode.Valid() || duration != "" && mode != model.Awake {
		return b.Read(), model.ErrInvalidInput
	}
	var d time.Duration
	if duration != "" {
		var err error
		d, err = time.ParseDuration(duration)
		if err != nil || d <= 0 {
			return b.Read(), model.ErrInvalidInput
		}
	}
	err := b.controller.Execute(model.Command{Operation: "mode", Mode: mode, Duration: d})
	return b.Read(), err
}

// Attach is the only request that can bind this window to another owner.
func (b *StatusBridge) Attach() (StatusView, error) {
	err := b.controller.Attach()
	return b.Read(), err
}

const statusOrigin = "http://wails.localhost"
const statusMethodPrefix = "github.com/omry/snoozap/internal/desktop.StatusBridge."

// StatusMiddleware precedes every Wails middleware. CORS and window IDs are
// not authorization. Deny all framework operations except the explicit bindings;
// canonicalise their bounded envelopes before the framework parses them again.
func StatusMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; object-src 'none'; frame-src 'none'; frame-ancestors 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Host != "" && r.URL.Host != "wails.localhost" || r.Host != "wails.localhost" || r.URL.Scheme != "" && r.URL.Scheme != "http" {
			http.Error(w, "Untrusted application host", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/wails/runtime":
			media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if r.Method != http.MethodPost || r.Header.Get("Origin") != statusOrigin || r.Header.Get("Sec-Fetch-Site") == "cross-site" || err != nil || media != "application/json" || r.URL.RawQuery != "" {
				http.Error(w, "Untrusted application request", http.StatusForbidden)
				return
			}
			for name := range r.Header {
				if len(name) >= 14 && http.CanonicalHeaderKey(name)[:14] == "X-Wails-Chunk-" {
					http.Error(w, "Chunked calls are unavailable", http.StatusForbidden)
					return
				}
			}
			var call struct {
				Object *int `json:"object"`
				Method *int `json:"method"`
				Args   struct {
					ID     string            `json:"call-id"`
					Name   string            `json:"methodName"`
					Values []json.RawMessage `json:"args"`
				} `json:"args"`
			}
			// A full configuration is at most 1 MiB. JSON string quoting can
			// double its size; other operations retain the original small bound.
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*config.MaxBytes+4096))
			if err != nil || config.ValidateJSONEncoding(raw) != nil {
				http.Error(w, "Invalid application request", http.StatusForbidden)
				return
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			err = decoder.Decode(&call)
			var extra any
			if err != nil || decoder.Decode(&extra) != io.EOF || call.Object == nil || *call.Object != 0 || call.Method == nil || *call.Method != 0 || len(call.Args.ID) == 0 || len(call.Args.ID) > 64 ||
				!((call.Args.Name == statusMethodPrefix+"Read" || call.Args.Name == statusMethodPrefix+"Attach") && len(call.Args.Values) == 0 || call.Args.Name == statusMethodPrefix+"Mode" && len(call.Args.Values) == 2 ||
					(call.Args.Name == statusMethodPrefix+"SetupRead" || call.Args.Name == statusMethodPrefix+"HistoryRead" || call.Args.Name == statusMethodPrefix+"HistoryClear") && len(call.Args.Values) == 0 ||
					call.Args.Name == statusMethodPrefix+"SetupApply" && len(call.Args.Values) == 2 ||
					call.Args.Name == statusMethodPrefix+"Startup" && len(call.Args.Values) == 1 ||
					(call.Args.Name == statusMethodPrefix+"ApplicationSetup" || call.Args.Name == statusMethodPrefix+"T3Setup" || call.Args.Name == statusMethodPrefix+"Computers") && len(call.Args.Values) == 1) ||
				call.Args.Name != statusMethodPrefix+"SetupApply" && len(raw) > 4096 && !(call.Args.Name == statusMethodPrefix+"ApplicationSetup" && len(raw) <= 65536) {
				http.Error(w, "Unavailable application operation", http.StatusForbidden)
				return
			}
			if call.Args.Name == statusMethodPrefix+"Startup" {
				var action string
				if json.Unmarshal(call.Args.Values[0], &action) != nil || action != "read" && action != "enable" && action != "disable" {
					http.Error(w, "Invalid startup action", http.StatusForbidden)
					return
				}
			}
			if call.Args.Name == statusMethodPrefix+"ApplicationSetup" {
				var request model.ApplicationRequest
				decoder := json.NewDecoder(bytes.NewReader(call.Args.Values[0]))
				decoder.DisallowUnknownFields()
				if decoder.Decode(&request) != nil || !request.Valid() {
					http.Error(w, "Invalid application selection", http.StatusForbidden)
					return
				}
			}
			if call.Args.Name == statusMethodPrefix+"T3Setup" {
				var request model.T3Request
				if json.Unmarshal(call.Args.Values[0], &request) != nil || !request.Valid() {
					http.Error(w, "Invalid T3 selection", http.StatusForbidden)
					return
				}
			}
			if call.Args.Name == statusMethodPrefix+"Computers" {
				var request model.WakeRequest
				decoder := json.NewDecoder(bytes.NewReader(call.Args.Values[0]))
				decoder.DisallowUnknownFields()
				if decoder.Decode(&request) != nil || !request.Valid() {
					http.Error(w, "Invalid computer request", http.StatusForbidden)
					return
				}
			}
			body, _ := json.Marshal(call)
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		case "/", "/index.html", "/status.js", "/setup.js", "/rules.js", "/history.js", "/settings.js", "/wake.js", "/styles.css", "/wails/runtime.js", "/wails/transport.js":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "Read-only asset", http.StatusMethodNotAllowed)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// A user-launched second process can pass its foreground permission to this
// user's existing Wails instance. Never grant it to an arbitrary process.
func allowInstanceActivation(id string) {
	class, _ := syscall.UTF16PtrFromString("wails-app-" + id + "-sic")
	title, _ := syscall.UTF16PtrFromString("wails-app-" + id + "-siw")
	user32 := syscall.NewLazyDLL("user32.dll")
	hwnd, _, _ := user32.NewProc("FindWindowExW").Call(^uintptr(2), 0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)))
	if hwnd != 0 {
		var pid uint32
		user32.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != 0 {
			user32.NewProc("AllowSetForegroundWindow").Call(uintptr(pid))
		}
	}
}

func Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	identity, err := user.Current()
	if err != nil || identity.Uid == "" {
		return errors.New("current Windows user could not be identified")
	}
	instanceID := "com.omry.snoozap.tray." + identity.Uid
	allowInstanceActivation(instanceID)
	activate := make(chan struct{}, 1)
	var controller *Controller
	var view *trayView
	var window *application.WebviewWindow
	var closeErr error
	var shuttingDown atomic.Bool
	var a *application.App
	windowReady, quitRequested := false, false // UI thread only.
	showRequested, customRequested := false, false
	quit := func() {
		quitRequested = true
		// Cancelling Wails during asynchronous WebView2 creation aborts its
		// controller with a fatal startup error. The Service has already stopped;
		// finish initialization before destroying the presentation resources.
		if windowReady {
			a.Quit()
		}
	}
	show := func(custom bool) {
		if window == nil {
			return
		}
		if !windowReady {
			showRequested = true
			customRequested = customRequested || custom
			return
		}
		window.Show()
		window.UnMinimise()
		window.Focus()
		// This is a fixed, data-free focus hint, never a snapshot delivery path.
		if custom {
			window.ExecJS("if(location.origin==='http://wails.localhost'){document.body.dataset.custom='';document.dispatchEvent(new Event('snoozap-custom'))}")
		}
	}
	bridge := &StatusBridge{}
	a = application.New(application.Options{
		Name:     "SnooZap",
		Icon:     appIcon(),
		Services: []application.Service{application.NewService(bridge)},
		Assets:   application.AssetOptions{Handler: frontend.Handler(), Middleware: StatusMiddleware},
		Windows: application.WindowsOptions{
			WndClass: "SnooZapTrayWindow",
			WndProcInterceptor: func(_ uintptr, msg uint32, _, lParam uintptr) (uintptr, bool) {
				const (
					wmUserSystray = 0x0401
					ninSelect     = 0x0400
					ninKeySelect  = 0x0401
				)
				if msg == wmUserSystray {
					switch lParam & 0xffff {
					case ninSelect:
						application.InvokeAsync(func() { show(false) })
					case ninKeySelect:
						if view != nil {
							application.InvokeAsync(view.tray.OpenMenu)
						}
					}
				}
				return 0, false
			},
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: instanceID,
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				// Activation is the only accepted meaning of this untrusted payload.
				select {
				case activate <- struct{}{}:
				default:
				}
			},
		},
		OnShutdown: func() {
			shuttingDown.Store(true)
			if controller != nil {
				closeErr = controller.Close()
			}
		},
	})
	// New handles repeated UI launches before any runtime resource is created.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, err := app.Start(ctx, "")
	owned := true
	if errors.Is(err, windows.ErrAlreadyRunning) {
		owned = false
		service, err = NewAttachment(ipc.Dial)
	}
	if err != nil {
		return err
	}
	window = a.Window.NewWithOptions(application.WebviewWindowOptions{
		Name: "SnooZap status", Title: "SnooZap", URL: "/", Width: 620, Height: 720,
		MinWidth: 340, MinHeight: 400, Hidden: true, DevToolsEnabled: false,
		DefaultContextMenuDisabled: true, EnableFileDrop: false,
	})
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if !shuttingDown.Load() {
			window.Hide()
			e.Cancel()
		}
	})
	window.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		application.InvokeAsync(func() {
			windowReady = true
			if quitRequested {
				a.Quit()
			} else if showRequested {
				show(customRequested)
				showRequested, customRequested = false, false
			}
		})
	})
	view = newTray(a, func(cmd model.Command) {
		if cmd.Operation == "stop" {
			if controller.Quit() {
				application.InvokeAsync(quit)
			}
			return
		}
		_ = controller.Execute(cmd)
	}, func() { _ = controller.Attach() }, func(custom bool) {
		application.InvokeAsync(func() { show(custom) })
	})
	controller = NewController(ctx, service, func(s State) {
		application.InvokeAsync(func() {
			view.render(s)
			if owned && !s.Connected {
				quit()
			}
		})
	})
	bridge.controller = controller
	defer controller.Close()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-activate:
				application.InvokeAsync(func() { show(false) })
			}
		}
	}()
	err = a.Run()
	return errors.Join(err, closeErr, controller.Close())
}
