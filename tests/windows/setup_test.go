//go:build windows

package windows_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/omry/snoozap/frontend"
	"github.com/omry/snoozap/internal/app"
	"github.com/omry/snoozap/internal/config"
	"github.com/omry/snoozap/internal/desktop"
	"github.com/omry/snoozap/internal/engine"
	"github.com/omry/snoozap/internal/history"
	"github.com/omry/snoozap/internal/ipc"
	"github.com/omry/snoozap/internal/model"
	native "github.com/omry/snoozap/internal/platform/windows"
	t3probe "github.com/omry/snoozap/internal/probe/t3"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

const setupConfiguration = `{"schema_version":1,"probes":{"http":{"type":"http","enabled":false,"url":"http://127.0.0.1:8080/private","pointer":"/count","operator":"equals","value":9007199254740993.125,"credential_headers":{"Authorization":"opaque-ref"}},"app":{"type":"process","enabled":false,"name":"Editor.exe","on_error":"release_after","on_startup_unknown":"hold"},"t3":{"type":"t3","enabled":false,"local_environment":"existing"}},"rules":[{"id":"nested","enabled":false,"when":{"all":[{"probe":"http"},{"not":{"any":[{"probe":"app"},{"probe":"t3"}]}}]}}],"settings":{"monitoring":true,"battery":{"ac_only":false,"floor_percent":20,"resume_percent":25}}}`

// This loopback fixture exercises the actual system-browser PKCE callback and
// current-user credential store. It has no connection to the user's T3 server.
func setupT3Endpoint(t *testing.T, scenario string) (string, *atomic.Int32) {
	t.Helper()
	var endpoint, challenge, redirect string
	var mu sync.Mutex
	visits := new(atomic.Int32)
	server := mcp.NewServer(&mcp.Implementation{Name: "SnooZap setup acceptance", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "t3_environment_read", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		platform := "windows"
		if scenario == "identity" {
			platform = "linux"
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"environmentId": "fixture-local", "platform": map[string]any{"os": platform}}}, nil
	})
	server.AddTool(&mcp.Tool{Name: "t3_thread_list", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if scenario == "unknown" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Fixture activity unavailable"}}}, nil
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"projectId": nil, "currentThreadId": nil, "threads": []any{}, "nextCursor": nil, "total": 0}}, nil
	})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Log("isolated T3 fixture request", r.Method, r.URL.Path)
		write := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource/mcp":
			write(map[string]any{"resource": endpoint + "/mcp", "authorization_servers": []string{endpoint}, "scopes_supported": []string{"orchestration:read"}, "bearer_methods_supported": []string{"header"}})
		case "/.well-known/oauth-authorization-server":
			write(map[string]any{"issuer": endpoint, "authorization_endpoint": endpoint + "/authorize", "token_endpoint": endpoint + "/token", "registration_endpoint": endpoint + "/register", "scopes_supported": []string{"orchestration:read"}, "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code"}, "code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"}})
		case "/register":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				http.Error(w, "invalid", 400)
				return
			}
			body["client_id"] = "fixture-client"
			write(body)
		case "/authorize":
			visits.Add(1)
			if scenario == "timeout" || scenario == "close" || scenario == "cancel-pending" {
				_, _ = io.WriteString(w, "Isolated SnooZap acceptance is waiting for cancellation.")
				return
			}
			q := r.URL.Query()
			if q.Get("scope") != "orchestration:read" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
				http.Error(w, "invalid", 400)
				return
			}
			mu.Lock()
			challenge, redirect = q.Get("code_challenge"), q.Get("redirect_uri")
			mu.Unlock()
			callback, err := url.Parse(q.Get("redirect_uri"))
			if err != nil {
				http.Error(w, "invalid", 400)
				return
			}
			v := callback.Query()
			v.Set("state", q.Get("state"))
			if scenario == "refuse" {
				v.Set("error", "access_denied")
			} else {
				v.Set("code", "fixture-code")
			}
			callback.RawQuery = v.Encode()
			http.Redirect(w, r, callback.String(), http.StatusFound)
		case "/token":
			_ = r.ParseForm()
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			mu.Lock()
			valid := base64.RawURLEncoding.EncodeToString(sum[:]) == challenge && r.Form.Get("redirect_uri") == redirect
			mu.Unlock()
			if !valid || r.Form.Get("code") != "fixture-code" {
				http.Error(w, "invalid", 400)
				return
			}
			write(map[string]any{"access_token": "setup-fixture-only", "token_type": "Bearer", "expires_in": 3600, "scope": "orchestration:read"})
		case "/mcp":
			if r.Header.Get("Authorization") != "Bearer setup-fixture-only" {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+endpoint+`/.well-known/oauth-protected-resource/mcp"`)
				http.Error(w, "authorize", 401)
				return
			}
			mcpHandler.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	endpoint = httpServer.URL
	t.Cleanup(httpServer.Close)
	return endpoint + "/mcp", visits
}

func TestNativeT3DesktopAuthorizationDirectAndAttached(t *testing.T) {
	requireNative(t)
	if os.Getenv("SNOOZAP_T3_BROWSER_ACCEPTANCE") != "1" {
		t.Skip("explicit isolated system-browser acceptance")
	}
	for _, attached := range []bool{false, true} {
		for _, disposition := range []string{"cancel", "stale", "save", "save-close-recovered", "save-close-denied", "refuse", "identity", "storage", "close", "cancel-pending", "cleanup", "stop", "untested", "unknown"} {
			t.Run(fmt.Sprintf("attached=%t/%s", attached, disposition), func(t *testing.T) {
				savedBinding := disposition == "save" || disposition == "save-close-recovered" || disposition == "save-close-denied"
				dir := t.TempDir()
				service, err := app.Start(context.Background(), dir)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if service != nil {
						_ = service.Close(context.Background())
					}
				}()
				var target model.Service = service
				var client *ipc.Client
				if attached {
					client = ipc.NewClient(ipc.Dial)
					defer func() { _ = client.Close(context.Background()) }()
					target = client
				}
				var setup model.T3Setup = target.(model.T3Setup)
				before, err := target.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
				if err != nil {
					t.Fatal(err)
				}
				endpoint, visits := setupT3Endpoint(t, disposition)
				if savedBinding {
					t.Cleanup(func() {
						data, err := native.LoadT3Bindings(dir)
						if err != nil {
							t.Errorf("load fixture bindings for deferred cleanup: %v", err)
							return
						}
						if len(data) == 0 {
							return
						}
						var inventory struct {
							Bindings []struct {
								ID            string `json:"id"`
								Endpoint      string `json:"endpoint"`
								EnvironmentID string `json:"environment_id"`
							} `json:"bindings"`
						}
						if json.Unmarshal(data, &inventory) != nil {
							t.Error("decode fixture bindings for deferred cleanup")
							return
						}
						registry := t3Registry(dir)
						for _, binding := range inventory.Bindings {
							if binding.Endpoint != endpoint || binding.EnvironmentID != "fixture-local" {
								continue
							}
							if err := registry.RemoveUnused(context.Background(), binding.ID, nil); err != nil {
								t.Errorf("remove fixture binding %q after assertion: %v", binding.ID, err)
							}
						}
					})
				}
				if disposition == "storage" {
					if err := native.SaveT3Bindings(dir, []byte(`{"schema_version":1,"bindings":[]}`)); err != nil {
						t.Fatal(err)
					}
					file := filepath.Join(dir, "environments.json")
					if err := os.Chmod(file, 0400); err != nil {
						t.Fatal(err)
					}
					defer os.Chmod(file, 0600)
				}
				for _, bad := range []string{"http://remote.test:3773/mcp", "http://127.0.0.1:3773/other"} {
					if _, err := setup.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: bad}); err == nil {
						t.Fatal("remote or wrong resource accepted")
					}
				}
				value, err := setup.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: endpoint})
				if err != nil || value.State != "authorizing" {
					t.Fatal(value, err)
				}
				if _, err := setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: strings.Repeat("0", 32)}); err == nil {
					t.Fatal("foreign session accepted")
				}
				deadline := time.Now().Add(20 * time.Second)
				if disposition == "close" || disposition == "cancel-pending" {
					for visits.Load() == 0 && time.Now().Before(deadline) {
						time.Sleep(50 * time.Millisecond)
					}
					if visits.Load() != 1 {
						t.Fatal("system browser was not observed before owner shutdown")
					}
					if disposition == "cancel-pending" {
						value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "cancel", Session: value.Session})
						if err != nil || value.State != "cancelled" {
							t.Fatal("cancellation did not confirm the owner's terminal state", value, err)
						}
						if data, err := native.LoadT3Bindings(dir); err != nil || len(data) != 0 {
							t.Fatal("cancelled sign-in retained binding data", err)
						}
						return
					}
					if err := service.Close(context.Background()); err != nil {
						t.Fatal(err)
					}
					if _, err := setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: value.Session}); err == nil {
						t.Fatal("closed owner retained authorization")
					}
					return
				}
				for value.State == "authorizing" && time.Now().Before(deadline) {
					time.Sleep(50 * time.Millisecond)
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: value.Session})
					if err != nil {
						t.Fatal(err)
					}
				}
				if visits.Load() != 1 {
					t.Fatal("system browser did not visit the isolated authorization endpoint", value.State)
				}
				if disposition == "refuse" || disposition == "identity" || disposition == "storage" {
					if value.State != "failed" {
						t.Fatal(value)
					}
					after, _ := target.Snapshot(context.Background())
					if after.ConfigurationRevision != before.ConfigurationRevision || !after.Deadline.Equal(*before.Deadline) {
						t.Fatal("failure changed settings/timer")
					}
					if disposition == "identity" && value.Failure != "identity" {
						t.Fatal("identity mismatch unclassified", value.Failure)
					}
					return
				}
				if value.State != "ready" || value.Identity != "fixture-local" {
					t.Fatal("verified authorization unavailable", value.State, value.Failure)
				}
				binding := value.Environment
				if disposition != "untested" {
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "test", Session: value.Session})
					expected := model.Inactive
					if disposition == "unknown" {
						expected = model.Unknown
					}
					if err != nil || value.Observation == nil || value.Observation.State != expected {
						t.Fatal("one-shot T3 Test", value, err)
					}
				}
				after, _ := target.Snapshot(context.Background())
				if after.ConfigurationRevision != before.ConfigurationRevision || !after.Deadline.Equal(*before.Deadline) {
					t.Fatal("authorization or Test mutated config/timer")
				}
				cfg := config.Empty()
				cfg.Probes["t3"] = config.Probe{Type: "t3", Enabled: true, LocalEnvironment: binding, IntervalMS: 5000, TimeoutMS: 2000, OnError: "retain", OnStartupUnknown: "wait", GraceSeconds: 60}
				cfg.Rules = []config.Rule{{ID: "t3", Enabled: true, When: config.Expression{Probe: "t3"}}}
				if disposition == "cancel" {
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "cancel", Session: value.Session})
					if err != nil || value.State != "cancelled" {
						t.Fatal(value, err)
					}
				} else if disposition == "stop" {
					if _, err := target.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
						t.Fatal(err)
					}
					data, err := native.LoadT3Bindings(dir)
					if err != nil || !bytes.Contains(data, []byte(`"bindings":[]`)) {
						t.Fatal("stopped owner retained temporary binding", err)
					}
					if _, err := setup.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: endpoint}); err == nil {
						t.Fatal("stopped owner admitted sign-in")
					}
					return
				} else if disposition == "cleanup" {
					file := filepath.Join(dir, "environments.json")
					if err := os.Chmod(file, 0400); err != nil {
						t.Fatal(err)
					}
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "cancel", Session: value.Session})
					if err != nil || value.State != "cleanup-failed" {
						t.Fatal("cleanup failure was hidden", value, err)
					}
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: value.Session})
					if err != nil || value.State != "cleanup-failed" {
						t.Fatal("pending cleanup was not retained", value, err)
					}
					if _, err := setup.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: endpoint}); err == nil {
						t.Fatal("replacement authorization was admitted during cleanup")
					}
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: value.Session})
					if err != nil || value.State != "cleanup-failed" {
						t.Fatal("pending cleanup did not survive rejected replacement", value, err)
					}
					data, err := native.LoadT3Bindings(dir)
					if err != nil {
						t.Fatal("pending cleanup lost its binding inventory", err)
					}
					var document map[string]json.RawMessage
					var bindings []map[string]string
					if json.Unmarshal(data, &document) != nil || json.Unmarshal(document["bindings"], &bindings) != nil || len(bindings) != 1 || bindings[0]["id"] != binding {
						t.Fatal("pending cleanup changed active binding inventory", string(data))
					}
					pendingSnapshot, err := target.Snapshot(context.Background())
					if err != nil || pendingSnapshot.ConfigurationRevision != before.ConfigurationRevision || !pendingSnapshot.Deadline.Equal(*before.Deadline) {
						t.Fatal("pending cleanup changed config or timer", err)
					}
					if err := os.Chmod(file, 0600); err != nil {
						t.Fatal(err)
					}
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "cancel", Session: value.Session})
					if err != nil || value.State != "cancelled" {
						t.Fatal("cleanup retry failed", value, err)
					}
				} else {
					revision := before.ConfigurationRevision
					if disposition == "stale" {
						revision = "stale"
					}
					_, err = target.Execute(context.Background(), model.Command{Operation: "config", Configuration: &cfg, ConfigurationRevision: &revision})
					if (err != nil) != (disposition == "stale" || disposition == "untested" || disposition == "unknown") {
						t.Fatal("apply disposition", err)
					}
					value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: value.Session})
					if err != nil {
						t.Fatal(err)
					}
					if savedBinding && value.State != "saved" || (disposition == "stale" || disposition == "untested" || disposition == "unknown") && value.State != "cancelled" {
						t.Fatal(value)
					}
				}
				data, err := native.LoadT3Bindings(dir)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]json.RawMessage
				if json.Unmarshal(data, &document) != nil {
					t.Fatal("invalid binding store")
				}
				var bindings []map[string]string
				if json.Unmarshal(document["bindings"], &bindings) != nil {
					t.Fatal("invalid bindings")
				}
				if savedBinding {
					type bindingRecord struct {
						ID            string `json:"id"`
						CredentialRef string `json:"credential_ref"`
					}
					loadBindings := func() []bindingRecord {
						data, err := native.LoadT3Bindings(dir)
						if err != nil {
							t.Fatal(err)
						}
						var document struct {
							Bindings []bindingRecord `json:"bindings"`
						}
						if len(data) == 0 {
							return nil
						}
						if json.Unmarshal(data, &document) != nil {
							t.Fatal("invalid T3 binding inventory")
						}
						return document.Bindings
					}
					checkCredential := func(ref string, present bool) {
						secret, err := native.NewCredentials().Read(context.Background(), ref)
						if present && err != nil {
							t.Fatal("protected credential missing", err)
						}
						if !present && err == nil {
							clear(secret)
							t.Fatal("protected credential remained after final reference removal")
						}
						clear(secret)
					}
					if len(bindings) != 1 || bindings[0]["id"] != binding {
						t.Fatal("saved binding lost")
					}
					originalCredentialRef := bindings[0]["credential_ref"]
					checkCredential(originalCredentialRef, true)

					shared := config.Empty()
					sharedProbe := cfg.Probes["t3"]
					shared.Probes["t3"] = sharedProbe
					sharedProbe.Enabled = false
					shared.Probes["t3_shared"] = sharedProbe
					shared.Rules = []config.Rule{
						{ID: "t3", Enabled: true, When: config.Expression{Probe: "t3"}},
						{ID: "t3_shared", Enabled: false, When: config.Expression{Probe: "t3_shared"}},
					}
					applyConfig := func(configuration config.Config) model.Snapshot {
						current, err := target.Snapshot(context.Background())
						if err != nil {
							t.Fatal(err)
						}
						revision := current.ConfigurationRevision
						if _, err := target.Execute(context.Background(), model.Command{Operation: "config", Configuration: &configuration, ConfigurationRevision: &revision}); err != nil {
							t.Fatal("revision-protected configuration save", err)
						}
						after, err := target.Snapshot(context.Background())
						if err != nil {
							t.Fatal(err)
						}
						return after
					}
					applyConfig(shared)
					sharedOnly := config.Empty()
					sharedOnlyProbe := cfg.Probes["t3"]
					sharedOnlyProbe.Enabled = false
					sharedOnly.Probes["t3_shared"] = sharedOnlyProbe
					sharedOnly.Rules = []config.Rule{{ID: "t3_shared", Enabled: false, When: config.Expression{Probe: "t3_shared"}}}
					applyConfig(sharedOnly)
					remaining := loadBindings()
					if len(remaining) != 1 || remaining[0].ID != binding {
						t.Fatal("shared T3 reference lost its binding", remaining)
					}
					checkCredential(originalCredentialRef, true)

					var second model.T3Result
					deadline := time.Now().Add(5 * time.Second)
					for {
						second, err = setup.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: endpoint})
						if err == nil {
							break
						}
						if !errors.Is(err, model.ErrUnavailable) || time.Now().After(deadline) {
							t.Fatal("second authorization was not admitted while the saved binding remained referenced", err)
						}
						time.Sleep(25 * time.Millisecond)
					}
					if second.State != "authorizing" {
						t.Fatal("second authorization did not start", second)
					}
					deadline = time.Now().Add(20 * time.Second)
					for second.State == "authorizing" && time.Now().Before(deadline) {
						time.Sleep(50 * time.Millisecond)
						second, err = setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: second.Session})
						if err != nil {
							t.Fatal(err)
						}
					}
					if second.State != "ready" || second.Environment == binding || visits.Load() != 2 {
						t.Fatal("second authorization did not produce an independent binding", second, visits.Load())
					}
					second, err = setup.SetupT3(context.Background(), model.T3Request{Action: "test", Session: second.Session})
					if err != nil || second.Observation == nil || second.Observation.State != model.Inactive {
						t.Fatal("second binding test", second, err)
					}
					second, err = setup.SetupT3(context.Background(), model.T3Request{Action: "cancel", Session: second.Session})
					if err != nil || second.State != "cancelled" {
						t.Fatal("second authorization did not cancel independently", second, err)
					}
					remaining = loadBindings()
					if len(remaining) != 1 || remaining[0].ID != binding {
						t.Fatal("cancelling the second authorization changed the saved binding", remaining)
					}
					checkCredential(originalCredentialRef, true)

					if attached {
						if err := client.Close(context.Background()); err != nil {
							t.Fatal(err)
						}
					}
					if err := service.Close(context.Background()); err != nil {
						t.Fatal(err)
					}
					service, err = app.Start(context.Background(), dir)
					if err != nil {
						t.Fatal("restart owner with saved T3 binding", err)
					}
					target = service
					if attached {
						client = ipc.NewClient(ipc.Dial)
						target = client
					}
					setup = target.(model.T3Setup)
					restarted, err := target.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
					if err != nil || restarted.Deadline == nil {
						t.Fatal("restart manual mode", restarted, err)
					}
					before = restarted
					empty := config.Empty()
					file := filepath.Join(dir, "environments.json")
					if err := os.Chmod(file, 0400); err != nil {
						t.Fatal("prepare saved-binding cleanup failure", err)
					}
					defer os.Chmod(file, 0600)
					pending := applyConfig(empty)
					if pending.Deadline == nil || !pending.Deadline.Equal(*restarted.Deadline) {
						t.Fatal("failed saved-binding cleanup changed the manual deadline", pending)
					}
					remaining = loadBindings()
					if len(remaining) != 1 || remaining[0].ID != binding {
						t.Fatal("failed saved-binding cleanup was not retained for retry", remaining)
					}
					if disposition == "save-close-denied" {
						if attached {
							if err := client.Close(context.Background()); err != nil {
								t.Fatal("close attached client before owner shutdown", err)
							}
						}
						if err := service.Close(context.Background()); !errors.Is(err, t3probe.ErrCredentialCleanup) {
							t.Fatal("continued saved-binding cleanup denial was hidden at close", err)
						}
						remaining = loadBindings()
						if len(remaining) != 1 || remaining[0].ID != binding {
							t.Fatal("denied shutdown cleanup lost the pending binding", remaining)
						}
						if err := os.Chmod(file, 0600); err != nil {
							t.Fatal("restore saved-binding registry", err)
						}
						if err := service.Close(context.Background()); err != nil {
							t.Fatal("same owner did not retry pending cleanup after access recovery", err)
						}
					} else if disposition == "save-close-recovered" {
						if attached {
							if err := client.Close(context.Background()); err != nil {
								t.Fatal("close attached client before owner shutdown", err)
							}
						}
						if err := os.Chmod(file, 0600); err != nil {
							t.Fatal("restore saved-binding registry", err)
						}
						if err := service.Close(context.Background()); err != nil {
							t.Fatal("graceful close did not retry pending cleanup after access recovery", err)
						}
					} else {
						if err := os.Chmod(file, 0600); err != nil {
							t.Fatal("restore saved-binding registry", err)
						}
						applyConfig(empty)
						removed, err := target.Snapshot(context.Background())
						if err != nil || removed.Deadline == nil || !removed.Deadline.Equal(*restarted.Deadline) {
							t.Fatal("saved-binding config retry changed the manual deadline", removed, err)
						}
					}
					if remaining = loadBindings(); len(remaining) != 0 {
						t.Fatal("graceful close retained the unreferenced binding", remaining)
					}
					checkCredential(originalCredentialRef, false)
				} else if len(bindings) != 0 {
					t.Fatal("temporary binding retained")
				}
				if !savedBinding {
					after, _ = target.Snapshot(context.Background())
					if !after.Deadline.Equal(*before.Deadline) {
						t.Fatal("final apply changed manual timer")
					}
				}
			})
		}
	}
}

func TestNativeT3AuthorizationDeadline(t *testing.T) {
	requireNative(t)
	if os.Getenv("SNOOZAP_T3_BROWSER_ACCEPTANCE") != "1" {
		t.Skip("explicit isolated system-browser acceptance")
	}
	dir := t.TempDir()
	service, err := app.Start(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close(context.Background())
	before, err := service.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, visits := setupT3Endpoint(t, "timeout")
	setup := service.(model.T3Setup)
	started := time.Now()
	value, err := setup.SetupT3(context.Background(), model.T3Request{Action: "authorize", Endpoint: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	for value.State == "authorizing" && time.Since(started) < 130*time.Second {
		time.Sleep(100 * time.Millisecond)
		value, err = setup.SetupT3(context.Background(), model.T3Request{Action: "status", Session: value.Session})
		if err != nil {
			t.Fatal(err)
		}
	}
	if value.State != "cancelled" || visits.Load() != 1 || time.Since(started) < 115*time.Second {
		t.Fatal("two-minute sign-in deadline", value.State, visits.Load(), time.Since(started))
	}
	after, _ := service.Snapshot(context.Background())
	if after.ConfigurationRevision != before.ConfigurationRevision || !after.Deadline.Equal(*before.Deadline) {
		t.Fatal("timeout changed configuration/timer")
	}
	data, err := native.LoadT3Bindings(dir)
	if err != nil || len(data) != 0 {
		t.Fatal("timeout retained temporary bindings", err)
	}
}

func setupConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.Parse(strings.NewReader(setupConfiguration))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type setupApplicationService struct{ model.Service }

func (s setupApplicationService) SetupApplication(ctx context.Context, request model.ApplicationRequest) (model.ApplicationResult, error) {
	value := model.ApplicationResult{Items: []string{}}
	switch request.Action {
	case "sources":
		value.Items = []string{"FixtureUbuntu"}
	case "list":
		value.Items = []string{`C:\fixture\Editor.exe`}
	case "test":
		value.Observation = &model.Observation{State: model.Active}
	}
	return value, ctx.Err()
}

func (s setupApplicationService) SetupT3(ctx context.Context, request model.T3Request) (model.T3Result, error) {
	value := model.T3Result{Session: "abcdef0123456789abcdef0123456789", State: "ready", Environment: "t3_fixture", Identity: "fixture-local"}
	if request.Action == "test" {
		value.Observation = &model.Observation{State: model.Active}
	}
	if request.Action == "cancel" {
		value.State = "saved"
	}
	return value, ctx.Err()
}

func setupBridge(t *testing.T, options engine.Options) (*desktop.StatusBridge, *desktop.Controller, *engine.Engine) {
	t.Helper()
	service := engine.New(context.Background(), &trayPower{}, nil, "", options)
	updates, update := trayUpdates()
	controller := desktop.NewController(context.Background(), setupApplicationService{service}, update)
	t.Cleanup(func() { _ = controller.Close() })
	waitTray(t, updates, func(s desktop.State) bool { return s.Connected })
	return desktop.NewStatusBridge(controller), controller, service
}

func TestApplicationSetupTestAndCancelAreObservational(t *testing.T) {
	bridge, _, service := setupBridge(t, engine.Options{Configuration: setupConfig(t), Save: func(config.Config) error { t.Fatal("test saved config"); return nil }})
	before, err := bridge.Mode(model.Awake, "1h")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := bridge.SetupRead()
	if err != nil {
		t.Fatal(err)
	}
	value, err := bridge.ApplicationSetup(model.ApplicationRequest{Action: "test", Executable: `C:\fixture\Editor.exe`})
	if err != nil || value.Observation == nil || value.Observation.State != model.Active {
		t.Fatal(value, err)
	}
	after, err := bridge.SetupRead()
	snapshot, _ := service.Snapshot(context.Background())
	if err != nil || !reflect.DeepEqual(doc, after) || !snapshot.Deadline.Equal(*before.State.Snapshot.Deadline) {
		t.Fatal("setup modified configuration or manual timer", err)
	}
}

const setupComputer = "ABCDEFGHIJKLMNOPQRSTUVWXY2"

// Wake shows one computer, which has a result only after a send.
func (s setupApplicationService) Wake(ctx context.Context, request model.WakeRequest) (model.WakeStatus, error) {
	c := model.WakeComputer{ID: setupComputer, Name: "FIXTURE", State: "not-seen"}
	if request.Action == "send" {
		c.Wake = &model.WakeResult{Result: model.WakeSent}
	}
	return model.WakeStatus{Network: "Home", Enabled: true, Computers: []model.WakeComputer{c}}, ctx.Err()
}

type blockingComputers struct {
	model.Service
	entered chan struct{}
}

func (s blockingComputers) Wake(ctx context.Context, _ model.WakeRequest) (model.WakeStatus, error) {
	close(s.entered)
	<-ctx.Done()
	return model.WakeStatus{}, errors.New("SECRET")
}

func TestComputersListDoesNotBlockModesAndEndsWithTheWindow(t *testing.T) {
	service := blockingComputers{engine.New(context.Background(), &trayPower{}, nil, ""), make(chan struct{})}
	controller := desktop.NewController(context.Background(), service, func(desktop.State) {})
	t.Cleanup(func() { controller.Close() })
	bridge, done := desktop.NewStatusBridge(controller), make(chan error, 1)
	go func() { _, err := bridge.Computers(model.WakeRequest{Action: "list"}); done <- err }()
	<-service.entered
	if _, err := bridge.Mode(model.Awake, "1h"); err != nil {
		t.Fatal("a slow list refused a mode", err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("the list stayed after the window closed")
	}
}

type blockingApplicationSetup struct {
	model.Service
	entered chan struct{}
}

func (s blockingApplicationSetup) SetupApplication(ctx context.Context, _ model.ApplicationRequest) (model.ApplicationResult, error) {
	close(s.entered)
	<-ctx.Done()
	return model.ApplicationResult{}, ctx.Err()
}

func TestApplicationSetupSerializesAndClosesPendingWork(t *testing.T) {
	service := blockingApplicationSetup{Service: engine.New(context.Background(), &trayPower{}, nil, ""), entered: make(chan struct{})}
	controller := desktop.NewController(context.Background(), service, func(desktop.State) {})
	t.Cleanup(func() { controller.Close() })
	bridge, done := desktop.NewStatusBridge(controller), make(chan error, 1)
	go func() { _, err := bridge.ApplicationSetup(model.ApplicationRequest{Action: "list"}); done <- err }()
	select {
	case <-service.entered:
	case <-time.After(time.Second):
		t.Fatal("setup did not start")
	}
	if _, err := bridge.ApplicationSetup(model.ApplicationRequest{Action: "list"}); !errors.Is(err, model.ErrUnavailable) {
		t.Fatal("concurrent setup admitted", err)
	}
	if _, err := bridge.Mode(model.Awake, "1h"); !errors.Is(err, model.ErrUnavailable) {
		t.Fatal("concurrent command admitted", err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled setup confirmed")
		}
	case <-time.After(time.Second):
		t.Fatal("close retained setup")
	}
}

func TestApplicationSetupFixedWSLInventoryAndPreflight(t *testing.T) {
	var calls [][]string
	wsl := native.WSL{Distribution: "FixtureUbuntu", Run: func(ctx context.Context, args []string, input []byte) ([]byte, error) {
		calls = append(calls, args)
		switch {
		case args[0] == "--list":
			return wslList("FixtureUbuntu\r\n"), nil
		case args[3] == "/usr/bin/id":
			return []byte("1000\n"), nil
		case args[3] == "/usr/bin/ps":
			return []byte("/usr/bin/ps\n/opt/App One/worker\n/opt/App One/worker\n"), nil
		}
		t.Fatalf("unexpected command: %q", args)
		return nil, nil
	}}
	sources, err := wsl.ApplicationSources(context.Background())
	if err != nil || !reflect.DeepEqual(sources, []string{"FixtureUbuntu"}) {
		t.Fatal(sources, err)
	}
	items, err := wsl.Applications(context.Background())
	if err != nil || !reflect.DeepEqual(items, []string{"/opt/App One/worker"}) {
		t.Fatal(items, err)
	}
	for i, args := range calls {
		if args[0] == "--distribution" && (i == 0 || !reflect.DeepEqual(calls[i-1], []string{"--list", "--running", "--quiet"})) {
			t.Fatal("inspection without preflight", calls)
		}
	}
	wsl.Run = func(_ context.Context, args []string, _ []byte) ([]byte, error) {
		if args[0] != "--list" {
			t.Fatal("stopped source inspected")
		}
		return wslList("OtherUbuntu\r\n"), nil
	}
	if _, err := wsl.Applications(context.Background()); err == nil {
		t.Fatal("stopped source confirmed")
	}
	for _, rows := range []string{"/usr/bin/ps\n-\n", "/usr/bin/ps\n/tmp/deleted (deleted)\n", "/usr/bin/ps\n/truncated", "/other/worker\n", "/usr/bin/ps\n\xff\n"} {
		wsl.Run = func(_ context.Context, args []string, _ []byte) ([]byte, error) {
			if args[0] == "--list" {
				return wslList("FixtureUbuntu\r\n"), nil
			}
			if args[3] == "/usr/bin/id" {
				return []byte("1000\n"), nil
			}
			return []byte(rows), nil
		}
		if _, err := wsl.Applications(context.Background()); err == nil {
			t.Fatalf("incomplete inventory admitted: %q", rows)
		}
	}
}

func TestNativeApplicationSetupDirectAndAttached(t *testing.T) {
	requireNative(t)
	service, err := app.Start(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close(context.Background()) })
	client := ipc.NewClient(ipc.Dial)
	defer client.Close(context.Background())
	executable, _ := os.Executable()
	for _, setup := range []model.ApplicationSetup{service.(model.ApplicationSetup), client} {
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := setup.SetupApplication(cancelled, model.ApplicationRequest{Action: "list"}); err == nil {
			t.Fatal("cancelled inventory confirmed")
		}
		items, err := setup.SetupApplication(context.Background(), model.ApplicationRequest{Action: "list"})
		found := false
		for _, item := range items.Items {
			found = found || strings.EqualFold(item, executable)
		}
		if err != nil || !found {
			t.Fatal("current-user executable missing", items, err)
		}
		value, err := setup.SetupApplication(context.Background(), model.ApplicationRequest{Action: "test", Executable: executable})
		if err != nil || value.Observation == nil || value.Observation.State != model.Active {
			t.Fatal(value, err)
		}
		if distro := os.Getenv("SNOOZAP_WSL_DISTRIBUTION"); distro != "" {
			sources, err := setup.SetupApplication(context.Background(), model.ApplicationRequest{Action: "sources"})
			found := false
			for _, source := range sources.Items {
				found = found || source == distro
			}
			if err != nil || !found {
				t.Fatal("running WSL source missing", sources, err)
			}
			value, err := setup.SetupApplication(context.Background(), model.ApplicationRequest{Action: "list", Distribution: distro})
			if err != nil {
				t.Fatal("live WSL inventory unavailable", value, err)
			}
		}
	}
	if os.Getenv("SNOOZAP_WSL_DISTRIBUTION") != "" {
		start := make(chan struct{})
		var workers sync.WaitGroup
		var accepted, busy atomic.Int32
		for range 16 {
			workers.Add(1)
			go func() {
				defer workers.Done()
				<-start
				_, err := service.(model.ApplicationSetup).SetupApplication(context.Background(), model.ApplicationRequest{Action: "sources"})
				if err == nil {
					accepted.Add(1)
				} else if errors.Is(err, model.ErrUnavailable) {
					busy.Add(1)
				} else {
					t.Error(err)
				}
			}()
		}
		close(start)
		workers.Wait()
		if accepted.Load() == 0 || busy.Load() == 0 {
			t.Fatal("concurrent setup limit not exercised", accepted.Load(), busy.Load())
		}
	}
}

func TestNativeCancelledOwnerClosePreservesApplicationSetup(t *testing.T) {
	requireNative(t)
	service, err := app.Start(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close(context.Background()) })
	before, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.Close(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled stop result", err)
	}
	after, err := service.Snapshot(context.Background())
	if err != nil || before.ConfigurationRevision != after.ConfigurationRevision || before.Mode != after.Mode || !reflect.DeepEqual(before.Deadline, after.Deadline) {
		t.Fatal("cancelled close changed owner", err)
	}
	for range 3 {
		if _, err := service.(model.ApplicationSetup).SetupApplication(context.Background(), model.ApplicationRequest{Action: "list"}); err != nil {
			t.Fatal("cancelled shutdown disabled setup", err)
		}
	}
}

func setupRevision(t *testing.T, service model.Service) string {
	t.Helper()
	snapshot, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.ConfigurationRevision
}

func TestSetupFullCandidatePreservesExactConfigAndManualDeadline(t *testing.T) {
	cfg := setupConfig(t)
	var saved []byte
	store := config.Store{Replace: func(data []byte) error { saved = append([]byte(nil), data...); return nil }}
	bridge, _, service := setupBridge(t, engine.Options{Configuration: cfg, Save: store.Save, ReadPower: func(context.Context) (model.Battery, error) { return model.Battery{Source: "ac", Known: true}, nil }})
	manual, err := bridge.Mode(model.Awake, "1h")
	if err != nil || manual.State.Snapshot.Deadline == nil || !manual.State.Snapshot.NativeRequestAccepted {
		t.Fatal(manual, err)
	}
	doc, err := bridge.SetupRead()
	if err != nil || doc.Comparisons["http"] != "9007199254740993.125" {
		t.Fatal(doc, err)
	}
	loaded, err := config.Parse(strings.NewReader(doc.Configuration))
	if err != nil || !reflect.DeepEqual(loaded, cfg) {
		t.Fatal("read changed config", err)
	}
	loaded.Settings.Monitoring = false
	loaded.Settings.Battery.FloorPercent = 30
	loaded.Settings.Battery.ResumePercent = 40
	data, _ := config.Export(loaded)
	view, err := bridge.SetupApply(string(data), doc.ConfigurationRevision)
	if err != nil || view.State.Snapshot.ConfigurationRevision == doc.ConfigurationRevision || view.State.Snapshot.Monitoring || view.State.Snapshot.Mode != model.Awake || !view.State.Snapshot.Deadline.Equal(*manual.State.Snapshot.Deadline) || !view.State.Snapshot.NativeRequestAccepted {
		t.Fatal("apply changed manual mode/deadline or did not apply monitoring", view, err)
	}
	persisted, err := config.Parse(bytes.NewReader(saved))
	if err != nil || !reflect.DeepEqual(persisted, loaded) {
		t.Fatal("persisted candidate differs", err)
	}
	exported, _ := service.ExportConfig(context.Background())
	if !bytes.Equal(exported, saved) || !bytes.Contains(exported, []byte("9007199254740993.125")) {
		t.Fatal("active and saved config differ")
	}
}

func TestSetupInvalidOrUnpersistedCandidateKeepsOldConfigAndTimer(t *testing.T) {
	var writes int
	bridge, _, service := setupBridge(t, engine.Options{Configuration: setupConfig(t), Save: func(config.Config) error { writes++; return errors.New("private storage failure") }})
	manual, err := bridge.Mode(model.Awake, "1h")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := service.ExportConfig(context.Background())
	invalid := []string{
		strings.Replace(setupConfiguration, `"schema_version":1`, `"schema_version":2`, 1),
		strings.Replace(setupConfiguration, `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1),
		strings.Replace(setupConfiguration, `"/count"`, `"\ud800"`, 1),
		strings.Replace(setupConfiguration, `"probe":"http"`, `"probe":"missing"`, 1),
		strings.Replace(setupConfiguration, `"floor_percent":20`, `"floor_percent":30`, 1),
		strings.Replace(setupConfiguration, `"monitoring":true`, `"monitoring":null`, 1),
		strings.Replace(setupConfiguration, `"settings":`, `"unexpected":1,"settings":`, 1),
		strings.Repeat(" ", config.MaxBytes+1),
	}
	for i, candidate := range invalid {
		view, err := bridge.SetupApply(candidate, setupRevision(t, service))
		if err == nil || writes != 0 || view.State.Snapshot.Mode != model.Awake || !view.State.Snapshot.Deadline.Equal(*manual.State.Snapshot.Deadline) {
			t.Fatal("invalid candidate mutated owner", i, view, writes, err)
		}
	}
	view, err := bridge.SetupApply(strings.Replace(setupConfiguration, `"monitoring":true`, `"monitoring":false`, 1), setupRevision(t, service))
	if err == nil || writes != 1 || !view.State.Snapshot.Monitoring || !view.State.Snapshot.Deadline.Equal(*manual.State.Snapshot.Deadline) {
		t.Fatal("failed persistence changed active config/timer", view, err)
	}
	after, _ := service.ExportConfig(context.Background())
	if !bytes.Equal(before, after) {
		t.Fatal("rejected candidate changed config")
	}
}

func TestSetupMonitoringAndBatteryEffectsRemainEngineOwned(t *testing.T) {
	percent := 35
	bridge, _, service := setupBridge(t, engine.Options{Configuration: config.Empty(), Save: func(config.Config) error { return nil }, ReadPower: func(context.Context) (model.Battery, error) {
		return model.Battery{Source: "battery", Present: true, Known: true, Percent: &percent}, nil
	}})
	manual, err := bridge.Mode(model.Awake, "1h")
	if err != nil || !manual.State.Snapshot.NativeRequestAccepted {
		t.Fatal(manual, err)
	}
	cfg := config.Empty()
	cfg.Settings.Monitoring = false
	cfg.Settings.Battery.FloorPercent = 40
	cfg.Settings.Battery.ResumePercent = 45
	data, _ := config.Export(cfg)
	view, err := bridge.SetupApply(string(data), setupRevision(t, service))
	if err != nil || view.State.Snapshot.Monitoring || view.State.Snapshot.NativeRequestActive || view.State.Snapshot.Mode != model.Awake || !view.State.Snapshot.Deadline.Equal(*manual.State.Snapshot.Deadline) {
		t.Fatal("battery suppression did not retain manual selection", view, err)
	}
	cfg.Settings.Battery.FloorPercent = 10
	cfg.Settings.Battery.ResumePercent = 15
	data, _ = config.Export(cfg)
	view, err = bridge.SetupApply(string(data), setupRevision(t, service))
	if err != nil || !view.State.Snapshot.NativeRequestAccepted || view.State.Snapshot.Monitoring {
		t.Fatal("monitoring off disabled manual hold", view, err)
	}
	view, err = bridge.Mode(model.AllowSleep, "")
	if err != nil || view.State.Snapshot.NativeRequestActive || view.State.Snapshot.Mode != model.AllowSleep || view.State.Snapshot.Deadline != nil {
		t.Fatal(view, err)
	}
}

func TestSetupHistoryUsesOwnerRedactionAndClearPreservesTimer(t *testing.T) {
	bridge, _, service := setupBridge(t, engine.Options{Configuration: setupConfig(t), Save: func(config.Config) error { return nil }})
	manual, _ := bridge.Mode(model.Awake, "1h")
	if _, err := bridge.SetupApply(setupConfiguration, setupRevision(t, service)); err != nil {
		t.Fatal(err)
	}
	before, _ := service.Snapshot(context.Background())
	h, err := bridge.HistoryRead()
	if err != nil || len(h.Records) == 0 || len(h.Records) > 2*history.Limit {
		t.Fatal(h, err)
	}
	data, _ := json.Marshal(h)
	for _, secret := range []string{"opaque-ref", "127.0.0.1", "/private", "Authorization", "9007199254740993"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("history leaked config", secret)
		}
	}
	if cleared, err := bridge.HistoryClear(); err != nil || len(cleared.Records) != 0 {
		t.Fatal("clear failed", cleared, err)
	}
	after, _ := service.Snapshot(context.Background())
	if before.Sequence != after.Sequence || after.Mode != model.Awake || !after.Deadline.Equal(*manual.State.Snapshot.Deadline) {
		t.Fatal("history operation changed owner", before, after)
	}
}

func TestSetupRejectsStaleDraftAfterMonitoringChanges(t *testing.T) {
	bridge, _, service := setupBridge(t, engine.Options{Configuration: setupConfig(t), Save: func(config.Config) error { return nil }})
	doc, err := bridge.SetupRead()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.Mode(model.Awake, "1h"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Execute(context.Background(), model.Command{Operation: "monitor", Monitoring: false}); err != nil {
		t.Fatal(err)
	}
	view, err := bridge.SetupApply(doc.Configuration, doc.ConfigurationRevision)
	if !errors.Is(err, model.ErrConfigurationChanged) {
		t.Fatalf("stale save error = %v", err)
	}
	if view.State.Snapshot.Monitoring {
		t.Fatal("stale save re-enabled monitoring")
	}
}

type setupFailingService struct{ model.Service }

type setupChangingSnapshotService struct {
	model.Service
	changed atomic.Bool
}

func (s *setupChangingSnapshotService) Snapshot(ctx context.Context) (model.Snapshot, error) {
	snapshot, err := s.Service.Snapshot(ctx)
	if err == nil && s.changed.CompareAndSwap(false, true) {
		_, _ = s.Service.Execute(ctx, model.Command{Operation: "monitor", Monitoring: false})
	}
	return snapshot, err
}

func (setupFailingService) ExportConfig(context.Context) ([]byte, error) {
	return nil, errors.New("SECRET")
}
func (setupFailingService) History(context.Context) (history.Snapshot, error) {
	return history.Snapshot{}, errors.New("SECRET")
}
func (setupFailingService) ClearHistory(context.Context) error { return errors.New("SECRET") }

func TestSetupReadAndClearFailuresDoNotExposeRawErrors(t *testing.T) {
	service := engine.New(context.Background(), &trayPower{}, nil, "")
	controller := desktop.NewController(context.Background(), setupFailingService{service}, func(desktop.State) {})
	t.Cleanup(func() { _ = controller.Close() })
	bridge := desktop.NewStatusBridge(controller)
	_, e1 := bridge.SetupRead()
	_, e2 := bridge.HistoryRead()
	_, e3 := bridge.HistoryClear()
	for _, err := range []error{e1, e2, e3} {
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Fatal("raw service error leaked", err)
		}
	}
}

func TestSetupReadRetriesWhenConfigurationChangesDuringExport(t *testing.T) {
	base := engine.New(context.Background(), &trayPower{}, nil, "", engine.Options{Configuration: setupConfig(t), Save: func(config.Config) error { return nil }})
	service := &setupChangingSnapshotService{Service: base}
	controller := desktop.NewController(context.Background(), service, func(desktop.State) {})
	t.Cleanup(func() { _ = controller.Close() })
	document, err := desktop.NewStatusBridge(controller).SetupRead()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(document.ConfigurationRevision, ":2") {
		t.Fatalf("revision = %s, want owner counter 2", document.ConfigurationRevision)
	}
	if strings.Contains(document.Configuration, `"monitoring":true`) {
		t.Fatal("read returned configuration from before the revision change")
	}
}

type setupCorruptExportService struct{ model.Service }

func (setupCorruptExportService) ExportConfig(context.Context) ([]byte, error) {
	return []byte(`{"schema_version":99}`), nil
}

type setupAfterClearFailureService struct{ model.Service }

func (setupAfterClearFailureService) ClearHistory(context.Context) error { return nil }
func (setupAfterClearFailureService) History(context.Context) (history.Snapshot, error) {
	return history.Snapshot{}, errors.New("SECRET")
}

func TestSetupRejectsCorruptExportAndAnUnavailableReadAfterClear(t *testing.T) {
	for _, which := range []string{"corrupt-export", "after-clear"} {
		t.Run(which, func(t *testing.T) {
			var service model.Service = engine.New(context.Background(), &trayPower{}, nil, "")
			if which == "corrupt-export" {
				service = setupCorruptExportService{service}
			} else {
				service = setupAfterClearFailureService{service}
			}
			controller := desktop.NewController(context.Background(), service, func(desktop.State) {})
			t.Cleanup(func() { _ = controller.Close() })
			bridge := desktop.NewStatusBridge(controller)
			var err error
			if which == "corrupt-export" {
				_, err = bridge.SetupRead()
			} else {
				_, err = bridge.HistoryClear()
			}
			if err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Fatal("invalid response was accepted or leaked raw error", err)
			}
		})
	}
}

type setupBlockingClearService struct {
	model.Service
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (s *setupBlockingClearService) ClearHistory(ctx context.Context) error {
	s.calls.Add(1)
	close(s.entered)
	select {
	case <-s.release:
		return s.Service.ClearHistory(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestSetupClearSerializesWithModesAndCancelsWithController(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service := &setupBlockingClearService{Service: engine.New(ctx, &trayPower{}, nil, ""), entered: make(chan struct{}), release: make(chan struct{})}
	controller := desktop.NewController(ctx, service, func(desktop.State) {})
	t.Cleanup(func() { _ = controller.Close() })
	bridge := desktop.NewStatusBridge(controller)
	done := make(chan error, 1)
	go func() { _, err := bridge.HistoryClear(); done <- err }()
	select {
	case <-service.entered:
	case <-time.After(time.Second):
		t.Fatal("clear did not enter")
	}
	if _, err := bridge.Mode(model.Awake, "1h"); !errors.Is(err, model.ErrUnavailable) {
		t.Fatal("queued concurrent mode", err)
	}
	if _, err := bridge.HistoryClear(); !errors.Is(err, model.ErrUnavailable) || service.calls.Load() != 1 {
		t.Fatal("replayed concurrent clear", err)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled clear succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("clear ignored cancellation")
	}
}

func TestSetupStartupFailurePreservesConfigurationAndManualDeadline(t *testing.T) {
	bridge, controller, service := setupBridge(t, engine.Options{Configuration: setupConfig(t), Save: func(config.Config) error { t.Fatal("startup saved config"); return nil }})
	manual, err := bridge.Mode(model.Awake, "1h")
	if err != nil {
		t.Fatal(err)
	}
	before, err := service.ExportConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.Startup("launch"); err == nil {
		t.Fatal("invalid startup action accepted")
	}
	// The test executable is not snoozap-tray.exe. Enable must return an
	// unconfirmed error before opening or changing the user's Run key.
	if state, err := bridge.Startup("enable"); err == nil || state != (native.StartupState{}) {
		t.Fatal("ineligible startup enable reported an unread state", state, err)
	}
	after, err := service.Snapshot(context.Background())
	if err != nil || after.Mode != manual.State.Snapshot.Mode || after.Deadline == nil || !after.Deadline.Equal(*manual.State.Snapshot.Deadline) {
		t.Fatal("startup changed manual timer", after, err)
	}
	configuration, err := service.ExportConfig(context.Background())
	if err != nil || !bytes.Equal(before, configuration) {
		t.Fatal("startup changed config", err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.Startup("enable"); !errors.Is(err, model.ErrUnavailable) {
		t.Fatal("closed bridge admitted startup", err)
	}
}

func TestSetupStartupGuardRejectsUnboundedOrInvalidActions(t *testing.T) {
	for _, action := range []any{"read", "enable", "disable", "launch", "Enable", "", nil, true, 1, map[string]any{"action": "enable"}, strings.Repeat("x", 5000)} {
		body := statusCall("Startup", action)
		dispatched := false
		handler := desktop.StatusMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { dispatched = true; w.WriteHeader(http.StatusNoContent) }))
		request := httptest.NewRequest("POST", "http://wails.localhost/wails/runtime", strings.NewReader(body))
		request.Header.Set("Origin", "http://wails.localhost")
		request.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, request)
		valid := action == "read" || action == "enable" || action == "disable"
		if dispatched != valid {
			t.Fatal("startup guard", action, out.Code)
		}
	}
}

func TestSetupGuardBindsOnlyExactMaintenanceOperations(t *testing.T) {
	for _, method := range []string{"SetupRead", "SetupApply", "HistoryRead", "HistoryClear", "ApplicationSetup", "T3Setup", "Startup", "Computers"} {
		for _, origin := range []string{"http://wails.localhost", "null", "http://localhost", "https://evil.test"} {
			for _, arityOK := range []bool{true, false} {
				args := []any{}
				if method == "SetupApply" {
					args = append(args, setupConfiguration, "owner:1")
				}
				if method == "ApplicationSetup" {
					args = append(args, model.ApplicationRequest{Action: "list"})
				}
				if method == "T3Setup" {
					args = append(args, model.T3Request{Action: "authorize", Endpoint: "http://127.0.0.1:3773/mcp"})
				}
				if method == "Startup" {
					args = append(args, "read")
				}
				if method == "Computers" {
					args = append(args, model.WakeRequest{Action: "send", ID: setupComputer})
				}
				if !arityOK {
					args = append(args, "extra")
				}
				body := statusCall(method, args...)
				dispatched := false
				h := desktop.StatusMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { dispatched = true; w.WriteHeader(http.StatusNoContent) }))
				r := httptest.NewRequest("POST", "http://wails.localhost/wails/runtime", strings.NewReader(body))
				r.Header.Set("Origin", origin)
				r.Header.Set("Content-Type", "application/json")
				out := httptest.NewRecorder()
				h.ServeHTTP(out, r)
				if dispatched != (arityOK && origin == "http://wails.localhost") {
					t.Fatal(method, origin, arityOK, out.Code)
				}
			}
		}
	}
	for _, raw := range []string{`{"action":"list","action":"sources"}`, `{"action":"list","distribution":null}`, `{"action":"list","shell":"cmd"}`, `{"Action":"list"}`, `{"action":"test","executable":"\ud800"}`} {
		body := statusCall("ApplicationSetup", json.RawMessage(raw))
		h := desktop.StatusMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("invalid application request dispatched") }))
		r := httptest.NewRequest("POST", "http://wails.localhost/wails/runtime", strings.NewReader(body))
		r.Header.Set("Origin", "http://wails.localhost")
		r.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if out.Code != http.StatusForbidden {
			t.Fatal(raw, out.Code)
		}
	}
	for _, raw := range []string{`{}`, `{"action":"send"}`, `{"action":"send","id":"02-00-5e-10-00-01"}`, `{"action":"send","id":"` + setupComputer + `","address":"02-00-5e-10-00-01"}`, `{"action":"list","port":9}`} {
		h := desktop.StatusMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("invalid computer request dispatched", raw) }))
		r := httptest.NewRequest("POST", "http://wails.localhost/wails/runtime", strings.NewReader(statusCall("Computers", json.RawMessage(raw))))
		r.Header.Set("Origin", "http://wails.localhost")
		r.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		if h.ServeHTTP(out, r); out.Code != http.StatusForbidden {
			t.Error(raw, out.Code)
		}
	}
	for _, path := range []string{"/setup.js", "/rules.js", "/settings.js", "/history.js", "/wake.js"} {
		out := httptest.NewRecorder()
		desktop.StatusMiddleware(frontend.Handler()).ServeHTTP(out, httptest.NewRequest("GET", "http://wails.localhost"+path, nil))
		if out.Code != 200 || !strings.Contains(out.Header().Get("Content-Type"), "javascript") {
			t.Fatal(path, out.Code)
		}
	}
	for _, body := range []string{statusCall("SetupApply", strings.Repeat("x", 2*config.MaxBytes+4096), "owner:1"), strings.Replace(statusCall("SetupApply", "x", "owner:1"), `"x"`, `"\ud800"`, 1)} {
		h := desktop.StatusMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("malformed/oversized dispatch") }))
		r := httptest.NewRequest("POST", "http://wails.localhost/wails/runtime", strings.NewReader(body))
		r.Header.Set("Origin", "http://wails.localhost")
		r.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if out.Code != 403 {
			t.Fatal(out.Code)
		}
	}
}

// This opt-in isolated WebView uses fake power and a private data directory. It
// drives the real bundled modules without mouse/keyboard injection or owner lock.
func TestNativeSetupBundledRulesSettingsHistory(t *testing.T) {
	requireNative(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSetupWebviewFixtureChild$", "-test.v", "-test.timeout=35s")
	data, err := os.MkdirTemp("", "snoozap-setup")
	if err != nil {
		t.Fatal(err)
	}
	// The browser processes keep their files open for a moment after the window closed.
	t.Cleanup(func() {
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if err := os.RemoveAll(data); err == nil {
				return
			} else if time.Now().After(end) {
				t.Error(err)
				return
			}
		}
	})
	cmd.Env = append(os.Environ(), "SNOOZAP_SETUP_FIXTURE=1", "SNOOZAP_SETUP_FIXTURE_DATA="+data)
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("SETUP_NATIVE_PASSED")) {
		t.Fatalf("native maintenance UI: %v\n%s", err, out)
	}
	t.Log(string(out))
}

func TestNativeT3BundledWebviewAndSystemBrowser(t *testing.T) {
	requireNative(t)
	if os.Getenv("SNOOZAP_T3_BROWSER_ACCEPTANCE") != "1" {
		t.Skip("explicit isolated system-browser acceptance")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSetupWebviewFixtureChild$", "-test.v", "-test.timeout=45s")
	cmd.Env = append(os.Environ(), "SNOOZAP_SETUP_FIXTURE=1", "SNOOZAP_T3_WEBVIEW_FIXTURE=1", "SNOOZAP_SETUP_FIXTURE_DATA="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("T3_WEBVIEW_NATIVE_PASSED")) {
		t.Fatalf("T3 native WebView: %v\n%s", err, out)
	}
	t.Log(string(out))
}

func t3SetupWebview(t *testing.T) {
	service, err := app.Start(context.Background(), os.Getenv("SNOOZAP_SETUP_FIXTURE_DATA"))
	if err != nil {
		t.Fatal(err)
	}
	controller := desktop.NewController(context.Background(), service, func(desktop.State) {})
	defer controller.Close()
	bridge := desktop.NewStatusBridge(controller)
	endpoint, visits := setupT3Endpoint(t, "success")
	encoded, _ := json.Marshal(endpoint)
	results := make(chan string, 2)
	assets := frontend.Handler()
	a := application.New(application.Options{Name: "SnooZap isolated T3 acceptance", Services: []application.Service{application.NewService(bridge)}, Windows: application.WindowsOptions{WndClass: "SnooZapIsolatedT3SetupFixture", WebviewUserDataPath: filepath.Join(os.Getenv("SNOOZAP_SETUP_FIXTURE_DATA"), "webview")}, Assets: application.AssetOptions{Middleware: func(next http.Handler) http.Handler {
		return desktop.StatusMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/wails/runtime" {
				data, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(data))
				var call struct {
					Args struct {
						ID string `json:"call-id"`
					} `json:"args"`
				}
				_ = json.Unmarshal(data, &call)
				if strings.HasPrefix(call.Args.ID, "setup-fixture-") {
					results <- call.Args.ID
				}
			}
			next.ServeHTTP(w, r)
		}))
	}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/setup.js" {
			assets.ServeHTTP(w, r)
			return
		}
		out := httptest.NewRecorder()
		assets.ServeHTTP(out, r)
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(out.Body.Bytes())
		_, _ = io.WriteString(w, "\nconst t3FixtureEndpoint="+string(encoded)+";\n"+t3SetupNativeDriver)
	})}})
	a.Window.NewWithOptions(application.WebviewWindowOptions{Title: "SnooZap isolated T3 acceptance", URL: "/", Width: 620, Height: 720, Hidden: true, DevToolsEnabled: false})
	completed := make(chan error, 1)
	go func() {
		var failure error
		select {
		case result := <-results:
			if result != "setup-fixture-t3-passed" {
				failure = errors.New(result)
			}
		case <-time.After(35 * time.Second):
			failure = errors.New("T3 WebView acceptance timed out")
		}
		if failure == nil && visits.Load() != 1 {
			failure = errors.New("system-browser authorization was not observed")
		}
		completed <- failure
		application.InvokeAsync(a.Quit)
	}()
	if err := a.Run(); err != nil {
		t.Fatal(err)
	}
	if err := <-completed; err != nil {
		t.Fatal(err)
	}
	// Remove only this fixture's persisted binding and credential after proving
	// that the explicit save adopted it. Never touch the user's data directory.
	data, err := service.ExportConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	empty := config.Empty()
	if _, err := service.Execute(context.Background(), model.Command{Operation: "config", Configuration: &empty}); err != nil {
		t.Fatal(err)
	}
	for _, probe := range cfg.Probes {
		if probe.Type == "t3" {
			if err := t3Registry(os.Getenv("SNOOZAP_SETUP_FIXTURE_DATA")).RemoveUnused(context.Background(), probe.LocalEnvironment, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Log("T3_WEBVIEW_NATIVE_PASSED: real bundled Add T3, system-browser PKCE, local identity, protected credentials, observational Test, explicit revision save and retained timer")
}

const t3SetupNativeDriver = `
(async()=>{
const wait=async(test)=>{for(let i=0;i<400;i++){if(test())return;await new Promise(r=>setTimeout(r,50))}throw Error('T3 UI wait failed')};
const call=async(name,args=[],id='native-t3')=>{const r=await fetch('/wails/runtime',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({object:0,method:0,args:{'call-id':id,methodName:'github.com/omry/snoozap/internal/desktop.StatusBridge.'+name,args}})});if(!r.ok)throw Error('binding failed');return r.json()};
await wait(()=>!document.getElementById('configuration-fields').disabled);await call('Mode',['awake','1h']);const before=await call('Read');
const press=text=>{const b=[...document.querySelectorAll('button')].find(n=>n.textContent===text);if(!b)throw Error('button missing');b.click()};
press('Add T3');const input=[...document.querySelectorAll('label')].find(n=>n.firstChild.textContent==='Local T3 MCP endpoint').querySelector('input');input.value=t3FixtureEndpoint;input.dispatchEvent(new Event('input'));press('Authorize T3');
await wait(()=>document.getElementById('rules-panel').textContent.includes('Verified local environment:'));press('Test T3');await wait(()=>document.getElementById('rules-panel').textContent.includes('T3 is inactive.'));
if((await call('Read')).State.Snapshot.configuration_revision!==before.State.Snapshot.configuration_revision)throw Error('Test changed config');
press('Add T3 rule');document.getElementById('save-configuration').click();await wait(()=>document.getElementById('setup-message').textContent.includes('Configuration saved'));
const cfg=JSON.parse((await call('SetupRead')).configuration);if(!cfg.probes.t3_1.enabled||!cfg.probes.t3_1.local_environment.startsWith('t3_')||!cfg.rules.some(r=>r.id==='t3_1'&&r.enabled))throw Error('verified T3 rule missing');if((await call('Read')).State.Snapshot.deadline!==before.State.Snapshot.deadline)throw Error('T3 save changed timer');
await call('Read',[],'setup-fixture-t3-passed');
})().catch(async()=>{await fetch('/wails/runtime',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({object:0,method:0,args:{'call-id':'setup-fixture-t3-failed',methodName:'github.com/omry/snoozap/internal/desktop.StatusBridge.Read',args:[]}})})});
`

func TestSetupWebviewFixtureChild(t *testing.T) {
	if os.Getenv("SNOOZAP_SETUP_FIXTURE") != "1" {
		t.Skip("isolated setup fixture child only")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr := w32.CoInitializeEx(w32.COINIT_APARTMENTTHREADED); hr != 0 && hr != 1 {
		t.Fatalf("COM: %x", hr)
	}
	defer w32.CoUninitialize()
	if os.Getenv("SNOOZAP_T3_WEBVIEW_FIXTURE") == "1" {
		t3SetupWebview(t)
		return
	}
	var saves atomic.Int32
	bridge, _, service := setupBridge(t, engine.Options{Configuration: setupConfig(t), Save: func(cfg config.Config) error {
		data, err := config.Export(cfg)
		if err == nil {
			err = os.WriteFile(filepath.Join(os.Getenv("SNOOZAP_SETUP_FIXTURE_DATA"), "config.json"), data, 0600)
		}
		if err == nil {
			saves.Add(1)
		}
		return err
	}, ReadPower: func(context.Context) (model.Battery, error) { return model.Battery{Source: "ac", Known: true}, nil }})
	results := make(chan string, 2)
	assets := frontend.Handler()
	a := application.New(application.Options{Name: "SnooZap isolated maintenance acceptance", Services: []application.Service{application.NewService(bridge)},
		Windows: application.WindowsOptions{WndClass: "SnooZapIsolatedSetupFixture", WebviewUserDataPath: os.Getenv("SNOOZAP_SETUP_FIXTURE_DATA")},
		Assets: application.AssetOptions{Middleware: func(next http.Handler) http.Handler {
			return desktop.StatusMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/wails/runtime" {
					data, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(data))
					var call struct {
						Args struct {
							ID string `json:"call-id"`
						} `json:"args"`
					}
					_ = json.Unmarshal(data, &call)
					if strings.HasPrefix(call.Args.ID, "setup-fixture-") {
						results <- call.Args.ID
					}
				}
				next.ServeHTTP(w, r)
			}))
		}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/setup.js" {
				assets.ServeHTTP(w, r)
				return
			}
			out := httptest.NewRecorder()
			assets.ServeHTTP(out, r)
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write(out.Body.Bytes())
			_, _ = io.WriteString(w, "\n"+setupNativeDriver)
		})},
	})
	a.Window.NewWithOptions(application.WebviewWindowOptions{Title: "SnooZap isolated maintenance acceptance", URL: "/", Width: 620, Height: 720, Hidden: true, DevToolsEnabled: false})
	completed := make(chan error, 1)
	go func() {
		var failure error
		select {
		case result := <-results:
			if result != "setup-fixture-passed" {
				failure = errors.New(result)
			}
		case <-time.After(25 * time.Second):
			failure = errors.New("setup fixture timed out")
		}
		if failure == nil && saves.Load() != 2 {
			failure = fmt.Errorf("expected two explicit config saves, got%d", saves.Load())
		}
		if failure == nil {
			data, err := service.ExportConfig(context.Background())
			if err != nil || !bytes.Contains(data, []byte("9007199254740993.125")) {
				failure = errors.New("exact scalar changed")
			}
		}
		completed <- failure
		application.InvokeAsync(a.Quit)
	}()
	if err := a.Run(); err != nil {
		t.Fatal(err)
	}
	if err := <-completed; err != nil {
		t.Fatal(err)
	}
	t.Log("SETUP_NATIVE_PASSED: bundled application/rules/settings/history; two explicit candidates; exact decimal; retained timer; rejected invalid candidate; fake power only")
}

const setupNativeDriver = `
(async()=>{
// A hidden window runs timers once a second, so the limit is a time and not a count.
const wait=async(test)=>{for(const end=Date.now()+6000;Date.now()<end;){if(test())return;await new Promise(r=>setTimeout(r,40))}throw Error('wait '+String(test).replace(/^.*?=>/,''))};
const call=async(name,args=[],id='native-setup')=>{const r=await fetch('/wails/runtime',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({object:0,method:0,args:{'call-id':id,methodName:'github.com/omry/snoozap/internal/desktop.StatusBridge.'+name,args}})});if(!r.ok)throw Error('binding '+r.status);return r.json()};
const doc=document;await wait(()=>!doc.getElementById('configuration-fields').disabled);
await wait(()=>window.wails?.Call?.ByName);
let startupState;try{startupState=await window.wails.Call.ByName('github.com/omry/snoozap/internal/desktop.StatusBridge.Startup','read')}catch(error){throw Error('framework startup binding did not reach native read state: '+error)}
if(!startupState||startupState.ineligible!==true||typeof startupState.registered!=='boolean'||typeof startupState.enabled!=='boolean')throw Error('framework startup binding did not expose the ineligible read state');
if(startupState.enabled&&(!startupState.registered||!startupState.other_location))throw Error('ineligible test executable was falsely reported On');
await wait(()=>{const text=doc.getElementById('settings-panel').textContent;return text.includes('file name or location cannot be used')||text.includes('turned off in Windows Startup apps')||text.includes('approval is unrecognized')});
if(doc.getElementById('settings-panel').textContent.includes('Start at sign-in: On'))throw Error('ineligible test executable was falsely reported On');
await call('Mode',['awake','1h']);const before=await call('Read');
doc.querySelector('[data-view="rules"]').click();const control=[...doc.querySelectorAll('label')].find(n=>n.firstChild.textContent==='Rule ID').querySelector('input');
for(let part=control.closest('details');part;part=part.parentElement.closest('details'))part.open=true;
control.value='native_draft';control.dispatchEvent(new Event('input'));control.focus();control.setSelectionRange(1,4);
await new Promise(r=>setTimeout(r,2200));if(doc.activeElement!==control||control.value!=='native_draft'||control.selectionStart!==1)throw Error('poll clobbered draft/focus');
doc.querySelector('[data-view="settings"]').click();const monitor=[...doc.querySelectorAll('label')].find(n=>n.firstChild.textContent==='Check rules').querySelector('input');
monitor.checked=false;monitor.dispatchEvent(new Event('input'));doc.getElementById('save-configuration').click();await wait(()=>doc.getElementById('setup-message').textContent.includes('Configuration saved'));
const after=await call('Read');if(after.State.Snapshot.mode!=='awake'||after.State.Snapshot.deadline!==before.State.Snapshot.deadline||after.State.Snapshot.monitoring)throw Error('config/timer mismatch');
doc.querySelector('[data-view="rules"]').click();control.value='';control.dispatchEvent(new Event('input'));doc.getElementById('save-configuration').click();await wait(()=>doc.getElementById('setup-message').textContent.includes('not confirmed'));
if((await call('Read')).State.Snapshot.deadline!==before.State.Snapshot.deadline||control.value!=='')throw Error('reject changed timer/draft');
// This window is hidden, so the page must not ask. Then act as a shown window.
const computers=doc.getElementById('computers-panel');doc.querySelector('[data-view="computers"]').click();await new Promise(r=>setTimeout(r,1500));
if(!doc.hidden||computers.querySelector('li'))throw Error('hidden page asked');
Object.defineProperty(doc,'hidden',{configurable:true,get:()=>false});doc.querySelector('[data-view="history"]').click();doc.querySelector('[data-view="computers"]').click();await wait(()=>doc.querySelector('#computers-panel li')?.textContent.includes('FIXTURENot seen.'));
doc.querySelector('button[aria-label="Wake FIXTURE"]').click();await wait(()=>doc.querySelector('#computers-panel [role="status"]').textContent.startsWith('FIXTURE: Packets sent.'));delete doc.hidden;
doc.querySelector('[data-view="history"]').click();const exporting=[...doc.querySelectorAll('#history-panel button')].find(n=>n.textContent==='Export');await wait(()=>doc.querySelectorAll('#history-panel li').length>0&&exporting.getAttribute('aria-disabled')==='false');
doc.body.style.width='324px';for(const name of doc.querySelectorAll('#history-panel li span'))if(name.getBoundingClientRect().width<120)throw Error('narrow history');doc.body.style.width='';
let exported,downloaded=false;const original=URL.createObjectURL;URL.createObjectURL=blob=>{exported=blob;return original.call(URL,blob)};
const click=HTMLAnchorElement.prototype.click;HTMLAnchorElement.prototype.click=function(){const event=new MouseEvent('click',{bubbles:true,cancelable:true});this.dispatchEvent(event);downloaded=this.download==='snoozap-history.json'&&this.href.startsWith('blob:')&&!event.defaultPrevented};
exporting.click();await wait(()=>downloaded);
HTMLAnchorElement.prototype.click=click;const data=await exported.text();if(data.includes('opaque-ref')||data.includes('127.0.0.1')||data.includes('/private')||!JSON.parse(data).records.length)throw Error('unsafe export');
[...doc.querySelectorAll('#history-panel button')].find(n=>n.textContent==='Clear').click();await wait(()=>doc.querySelector('#history-panel [role="status"]').textContent==='History cleared.');
if((await call('Read')).State.Snapshot.deadline!==before.State.Snapshot.deadline)throw Error('history changed timer');
doc.querySelector('[data-view="rules"]').click();doc.getElementById('reload-configuration').click();await wait(()=>doc.getElementById('setup-message').textContent==='Saved configuration loaded.');
const press=text=>[...doc.querySelectorAll('button')].find(n=>n.textContent===text).click();
press('Add application');press('Refresh applications');await wait(()=>[...doc.querySelectorAll('label')].find(n=>n.firstChild.textContent==='Executable').querySelector('select').options.length>0);
press('Test application');await wait(()=>doc.querySelector('#rules-panel section').textContent.includes('Application is running.'));
if((await call('Read')).State.Snapshot.configuration_revision!==after.State.Snapshot.configuration_revision)throw Error('Test saved settings');
press('Add application rule');doc.getElementById('save-configuration').click();await wait(()=>doc.getElementById('setup-message').textContent.includes('Configuration saved'));
const saved=await call('SetupRead'),cfg=JSON.parse(saved.configuration);if(!cfg.probes.application_1.enabled||!cfg.rules.some(r=>r.id==='application_1'&&r.enabled))throw Error('application rule missing');
if((await call('Read')).State.Snapshot.deadline!==before.State.Snapshot.deadline)throw Error('application changed timer');
await call('Read',[],'setup-fixture-passed');
})().catch(async error=>{await fetch('/wails/runtime',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({object:0,method:0,args:{'call-id':'setup-fixture-failed-'+String(error).slice(0,35),methodName:'github.com/omry/snoozap/internal/desktop.StatusBridge.Read',args:[]}})})});
`
