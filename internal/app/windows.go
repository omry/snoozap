//go:build windows

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/engine"
	"github.com/omry/snoozap/internal/ipc"
	"github.com/omry/snoozap/internal/model"
	"github.com/omry/snoozap/internal/platform/windows"
	"github.com/omry/snoozap/internal/probe"
	t3probe "github.com/omry/snoozap/internal/probe/t3"
	"github.com/omry/snoozap/internal/wake"
	winsys "golang.org/x/sys/windows"
)

type runtimeOwner struct {
	model.Service
	owner       *windows.Owner
	lifecycle   *windows.Lifecycle
	listener    io.Closer
	once        sync.Once
	err         error
	setup       sync.Mutex
	setupCtx    context.Context
	setupCancel context.CancelFunc
	processes   *windows.Processes
	t3          *t3probe.Registry
	t3Session   *t3SetupSession
	// IDs whose prior configuration reference was removed but cleanup failed.
	t3Pending map[string]struct{}
	dir       string
	wake      *wake.Memory
}

type t3SetupSession struct {
	value                model.T3Result
	binding              t3probe.Binding
	cleanupCredentialRef string
	created              string
	ctx                  context.Context
	cancel               context.CancelFunc
	done                 chan struct{}
}

const maxPendingT3Removals = 256

// Configuration changes and temporary binding cleanup share the owner mutex.
// No client-provided binding ID can authorize deletion of an existing binding.
func (r *runtimeOwner) Execute(ctx context.Context, cmd model.Command) (model.Snapshot, error) {
	r.setup.Lock()
	defer r.setup.Unlock()
	var value model.Snapshot
	var err error
	if s := r.t3Session; cmd.Operation == "config" && cmd.Configuration != nil && s != nil && s.created != "" && s.value.State != "saved" {
		for _, p := range cmd.Configuration.Probes {
			if p.Type == "t3" && p.LocalEnvironment == s.created && (s.ctx.Err() != nil || s.value.State != "ready" || s.value.Observation == nil || s.value.Observation.State != model.Active && s.value.Observation.State != model.Inactive) {
				err = model.ErrInvalidInput
			}
		}
	}
	var previousReferences []string
	if err == nil && cmd.Operation == "config" {
		references, refErr := r.t3References(ctx)
		if refErr != nil {
			err = refErr
		} else {
			previousReferences = references
			if !r.canTrackT3Removals(previousReferences) {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				r.reconcilePendingT3(cleanupCtx, previousReferences)
				cancel()
				if !r.canTrackT3Removals(previousReferences) {
					err = model.ErrUnavailable
				}
			}
		}
	}
	configAttempted := false
	if err == nil {
		configAttempted = cmd.Operation == "config"
		value, err = r.Service.Execute(ctx, cmd)
	} else {
		value, _ = r.Service.Snapshot(ctx)
	}
	if configAttempted {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if r.t3Pending == nil {
			r.t3Pending = make(map[string]struct{})
		}
		for _, id := range previousReferences {
			if id != "" {
				r.t3Pending[id] = struct{}{}
			}
		}
		if currentReferences, refErr := r.t3References(cleanupCtx); refErr == nil {
			r.reconcilePendingT3(cleanupCtx, currentReferences)
		}
		cancel()
	}
	if cmd.Operation == "stop" {
		r.setupCancel()
		r.wake.Close()
	}
	if (cmd.Operation == "config" || cmd.Operation == "stop") && r.t3Session != nil {
		r.t3Session.cancel()
		r.cleanupT3()
	}
	return value, err
}

func (r *runtimeOwner) cleanupT3() {
	s := r.t3Session
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.cleanupCredentialRef != "" {
		if r.t3 == nil || r.t3.Secrets == nil || r.t3.Secrets.Delete(ctx, s.cleanupCredentialRef) != nil {
			s.value.State = "cleanup-failed"
			s.value.Failure = "credential-cleanup"
			return
		}
		s.cleanupCredentialRef = ""
		s.value.State = "cancelled"
		s.value.Failure = ""
		return
	}
	if s.binding.ID == "" {
		return
	}
	references, err := r.t3References(ctx)
	if err != nil {
		s.value.State = "cleanup-failed"
		return
	}
	err = r.t3.RemoveUnused(ctx, s.binding.ID, references)
	if errors.Is(err, t3probe.ErrBindingInUse) {
		s.value.State = "saved"
	} else if err != nil {
		s.value.State = "cleanup-failed"
		return
	} else {
		s.value.State = "cancelled"
	}
	s.binding = t3probe.Binding{}
	s.value.Environment, s.value.Identity, s.value.Observation = "", "", nil
}

func (r *runtimeOwner) reconcilePendingT3(ctx context.Context, references []string) {
	if r.t3 == nil {
		return
	}
	for id := range r.t3Pending {
		err := r.t3.RemoveUnused(ctx, id, references)
		if err == nil || errors.Is(err, t3probe.ErrBindingInUse) {
			delete(r.t3Pending, id)
		}
	}
}

func (r *runtimeOwner) canTrackT3Removals(references []string) bool {
	ids := make(map[string]struct{}, len(r.t3Pending)+len(references))
	for id := range r.t3Pending {
		ids[id] = struct{}{}
	}
	for _, id := range references {
		if id != "" {
			ids[id] = struct{}{}
		}
	}
	return len(ids) <= maxPendingT3Removals
}

func (r *runtimeOwner) t3References(ctx context.Context) ([]string, error) {
	data, err := r.Service.ExportConfig(ctx)
	var cfg config.Config
	if err == nil {
		cfg, err = config.Parse(bytes.NewReader(data))
	} else if errors.Is(err, model.ErrStopped) {
		// A stopped engine has no live edits. Its atomic durable configuration
		// also covers an apply whose caller disconnected before confirmation.
		cfg, err = windows.LoadConfig(r.dir)
	}
	if err != nil {
		return nil, err
	}
	var references []string
	for _, p := range cfg.Probes {
		if p.Type == "t3" {
			references = append(references, p.LocalEnvironment)
		}
	}
	return references, nil
}

func (r *runtimeOwner) SetupT3(ctx context.Context, request model.T3Request) (model.T3Result, error) {
	if !request.Valid() {
		return model.T3Result{}, model.ErrInvalidInput
	}
	if request.Action == "status" || request.Action == "cancel" {
		r.setup.Lock()
	} else if !r.setup.TryLock() {
		return model.T3Result{}, model.ErrUnavailable
	}
	defer r.setup.Unlock()
	if ctx.Err() != nil || r.setupCtx.Err() != nil {
		return model.T3Result{}, model.ErrStopped
	}
	if request.Action == "authorize" {
		if _, err := t3probe.Endpoint(request.Endpoint); err != nil {
			return model.T3Result{}, model.ErrInvalidInput
		}
		if r.t3Session != nil {
			select {
			case <-r.t3Session.done:
			default:
				return model.T3Result{}, model.ErrUnavailable
			}
			if r.t3Session.binding.ID != "" || r.t3Session.cleanupCredentialRef != "" {
				return model.T3Result{}, model.ErrUnavailable
			}
		}
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return model.T3Result{}, model.ErrUnavailable
		}
		signin, cancel := context.WithTimeout(r.setupCtx, 2*time.Minute)
		s := &t3SetupSession{value: model.T3Result{Session: hex.EncodeToString(token[:]), State: "authorizing"}, ctx: signin, cancel: cancel, done: make(chan struct{})}
		r.t3Session = s
		go func() {
			defer close(s.done)
			defer cancel()
			var browserOpened atomic.Bool
			binding, err := r.t3.Setup(signin, t3probe.Selection{Endpoint: request.Endpoint, WSLDistribution: request.Distribution}, func(c context.Context, raw string) error {
				// A refused sign-in must not cause a library retry to reopen
				// the browser without another explicit Authorize action.
				if !browserOpened.CompareAndSwap(false, true) {
					return t3probe.ErrAuthorization
				}
				if c.Err() != nil {
					return c.Err()
				}
				url, err := winsys.UTF16PtrFromString(raw)
				if err != nil {
					return err
				}
				return winsys.ShellExecute(0, nil, url, nil, nil, winsys.SW_SHOWNORMAL)
			})
			r.setup.Lock()
			if err != nil {
				s.value.State = "failed"
				s.value.Failure = "authorization"
				if errors.Is(err, t3probe.ErrIdentity) {
					s.value.Failure = "identity"
				}
				if errors.Is(err, t3probe.ErrUnavailable) {
					s.value.Failure = "unavailable"
				}
				if errors.Is(err, t3probe.ErrCredentialCleanup) {
					s.value.Failure = "credential-cleanup"
					s.value.State = "cleanup-failed"
					s.cleanupCredentialRef = binding.CredentialRef
				}
				if signin.Err() != nil && s.cleanupCredentialRef == "" {
					s.value.State = "cancelled"
				}
				r.setup.Unlock()
				return
			}
			s.binding = binding
			s.created = binding.ID
			s.value.State, s.value.Environment, s.value.Identity = "ready", binding.ID, binding.EnvironmentID
			r.setup.Unlock()
			<-signin.Done()
			r.setup.Lock()
			r.cleanupT3()
			r.setup.Unlock()
		}()
		return s.value, nil
	}
	s := r.t3Session
	if s == nil || request.Session != s.value.Session {
		return model.T3Result{}, model.ErrInvalidInput
	}
	switch request.Action {
	case "cancel":
		credentialCleanupWasPending := s.cleanupCredentialRef != ""
		s.cancel()
		r.cleanupT3()
		// Authorization may be between its durable write and publishing the
		// binding here. Confirm its cleanup before a client forgets the session.
		r.setup.Unlock()
		select {
		case <-s.done:
		case <-ctx.Done():
			r.setup.Lock()
			return model.T3Result{}, ctx.Err()
		}
		r.setup.Lock()
		if !credentialCleanupWasPending && s.cleanupCredentialRef != "" {
			r.cleanupT3()
		}
	case "test":
		if s.value.State != "ready" {
			return s.value, model.ErrUnavailable
		}
		check, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		stop := context.AfterFunc(r.setupCtx, cancel)
		defer stop()
		value := (t3probe.Probe{Registry: r.t3, Environment: s.binding.ID}).Check(check)
		s.value.Observation = &value
	}
	return s.value, nil
}

func (r *runtimeOwner) SetupApplication(ctx context.Context, request model.ApplicationRequest) (model.ApplicationResult, error) {
	value := model.ApplicationResult{Items: []string{}}
	if !request.Valid() {
		return value, model.ErrInvalidInput
	}
	if !r.setup.TryLock() {
		return value, model.ErrUnavailable
	}
	defer r.setup.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	stop := context.AfterFunc(r.setupCtx, cancel)
	defer stop()
	if _, err := r.Service.Snapshot(ctx); err != nil {
		return value, model.ErrUnavailable
	}
	wsl := windows.WSL{Distribution: request.Distribution}
	var err error
	switch request.Action {
	case "sources":
		value.Items, err = wsl.ApplicationSources(ctx)
	case "list":
		if request.Distribution == "" {
			value.Items, err = r.processes.Applications(ctx)
		} else {
			value.Items, err = wsl.Applications(ctx)
		}
	case "test":
		var reader model.ProcessReader = r.processes
		if request.Distribution != "" {
			reader = wsl
		}
		observation := reader.Match(ctx, "", request.Executable)
		value.Observation = &observation
	}
	if err != nil || ctx.Err() != nil {
		return model.ApplicationResult{}, model.ErrUnavailable
	}
	return value, nil
}

// wakeSystem adds sending and the History to the native operations.
type wakeSystem struct {
	windows.Wake
	service model.Service
}

func (wakeSystem) Send(n wake.Network, address string) error { return wake.Send(n, address) }
func (s wakeSystem) Record(id, result string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = s.service.Execute(ctx, model.Command{Operation: "wake-result", WakeID: id, WakeResult: result})
}

// Wake is independent of the engine: no result changes sleep prevention.
func (r *runtimeOwner) Wake(ctx context.Context, request model.WakeRequest) (model.WakeStatus, error) {
	return r.wake.Wake(ctx, request)
}

func (r *runtimeOwner) Close(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var cleanupErr error
	r.setupCancel()
	r.setup.Lock()
	s := r.t3Session
	r.setup.Unlock()
	if s != nil {
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		r.setup.Lock()
		r.cleanupT3()
		cleanupFailed := s.value.State == "cleanup-failed"
		r.setup.Unlock()
		if cleanupFailed {
			cleanupErr = t3probe.ErrCredentialCleanup
		}
	}
	// Keep configuration changes out until the engine has stopped, so no new
	// saved-binding cleanup can become pending after this final reconciliation.
	r.setup.Lock()
	if len(r.t3Pending) > 0 {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		references, refErr := r.t3References(cleanupCtx)
		if refErr != nil {
			cleanupErr = errors.Join(cleanupErr, t3probe.ErrCredentialCleanup, refErr)
		} else {
			r.reconcilePendingT3(cleanupCtx, references)
			if len(r.t3Pending) > 0 {
				cleanupErr = errors.Join(cleanupErr, t3probe.ErrCredentialCleanup)
			}
		}
		cancel()
	}
	err := r.Service.Close(ctx)
	r.setup.Unlock()
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	r.once.Do(func() {
		r.wake.Close()
		r.err = errors.Join(r.listener.Close(), r.lifecycle.Close(), r.owner.Close())
	})
	return errors.Join(err, r.err, cleanupErr)
}
func Start(ctx context.Context, dir string) (model.Service, error) {
	owner, err := windows.AcquireOwner()
	if err != nil {
		return nil, err
	}
	power, err := windows.NewPower()
	if err != nil {
		owner.Close()
		return nil, err
	}
	lifecycle, err := windows.NewLifecycle()
	if err != nil {
		power.Close()
		owner.Close()
		return nil, err
	}
	processes, err := windows.NewProcesses()
	if err != nil {
		lifecycle.Close()
		power.Close()
		owner.Close()
		return nil, err
	}
	var configErr error
	if dir == "" {
		dir, configErr = os.UserCacheDir()
		dir = filepath.Join(dir, "SnooZap")
	}
	cfg := config.Empty()
	if configErr == nil {
		cfg, configErr = windows.LoadConfig(dir)
	}
	message := ""
	if configErr != nil {
		cfg = config.Empty()
		message = "Startup configuration rejected; automatic work is inactive"
	}
	reader := windows.SystemPower{}
	t3 := &t3probe.Registry{Read: func() ([]byte, error) { return windows.LoadT3Bindings(dir) }, Write: func(data []byte) error { return windows.SaveT3Bindings(dir, data) }, Secrets: windows.NewCredentials(), Owner: windows.VerifyT3Owner, Verify: windows.VerifyT3}
	registry := probe.Registry{
		Processes:   processes,
		WSL:         func(distribution string) model.ProcessReader { return windows.WSL{Distribution: distribution} },
		Power:       reader,
		T3:          t3,
		Credentials: windows.NewCredentials(),
	}
	store := config.Store{Replace: func(data []byte) error { return windows.SaveConfig(dir, data) }}
	options := engine.Options{Configuration: cfg, ReadPower: reader.ReadPower, Save: store.Save, Events: lifecycle.Events, Resolve: registry.Resolve}
	service := engine.New(ctx, power, windows.Clock{}, message, options)
	setupCtx, setupCancel := context.WithCancel(ctx)
	runtime := &runtimeOwner{Service: service, owner: owner, lifecycle: lifecycle, setupCtx: setupCtx, setupCancel: setupCancel, processes: processes, t3: t3, dir: dir}
	name, _ := os.Hostname()
	runtime.wake = wake.Start(wakeSystem{windows.Wake{Dir: dir}, service}, name)
	listener, err := ipc.Listen(ctx, runtime)
	if err != nil {
		setupCancel()
		runtime.wake.Close()
		service.Close(context.Background())
		lifecycle.Close()
		owner.Close()
		return nil, err
	}
	runtime.listener = listener
	return runtime, nil
}
