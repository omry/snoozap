//go:build windows

package windows_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omry/snoozap/internal/app"
	"github.com/omry/snoozap/internal/ipc"
	"github.com/omry/snoozap/internal/model"
	native "github.com/omry/snoozap/internal/platform/windows"
	"github.com/omry/snoozap/internal/wake"
)

func wakeNetwork(t *testing.T) wake.Network {
	t.Helper()
	list, err := native.Wake{}.Adapters()
	if err != nil {
		t.Fatal(err)
	}
	n, err := wake.Choose(list)
	if err != nil {
		t.Fatal("this test needs one connected network with the Private profile:", err)
	}
	return n
}
func powershell(t *testing.T, script string) string {
	t.Helper()
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		t.Fatal(script, err)
	}
	return strings.TrimSpace(string(out))
}

// The child is a second program of the same user. It announces one computer.
func TestWakeFixtureChild(t *testing.T) {
	name := os.Getenv("SNOOZAP_WAKE_FIXTURE")
	if name == "" {
		t.Skip("fixture process only")
	}
	n, done := wakeNetwork(t), make(chan error, 1)
	stop := native.Wake{}.Announce(n, wake.Record{ID: wakeFixtureID, Address: wakeFixtureAddress, Name: name}, func(err error) { done <- err })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	fmt.Println("fixture ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
	// Stop returns at once; the withdrawal follows while the program runs.
	stop()
	for end := time.Now().Add(10 * time.Second); wakeAnswer(n, name, time.Second) != nil; {
		if time.Now().After(end) {
			t.Fatal("still announced after stop")
		}
	}
}

const wakeFixtureID, wakeFixtureAddress = "WAKEFIXTUREABCDEFGHIJKLMNO", "02-00-5e-10-00-01"

func wakeFixture(t *testing.T, name string) (pid int, stop func()) {
	t.Helper()
	path, _ := os.Executable()
	cmd := exec.Command(path, "-test.run=^TestWakeFixtureChild$")
	cmd.Env = append(os.Environ(), "SNOOZAP_WAKE_FIXTURE="+name)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := false
	stop = func() {
		if !ended {
			ended = true
			in.Close()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	if line, _ := bufio.NewReader(out).ReadString('\n'); !strings.Contains(line, "fixture ready") {
		t.Fatal("fixture did not announce", line)
	}
	return cmd.Process.Pid, stop
}
func wakeAnswer(n wake.Network, name string, limit time.Duration) []string {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	text, _ := native.Wake{}.Ask(ctx, n, name)
	return text
}
func wakeSearch(t *testing.T, n wake.Network, name string, limit time.Duration) bool {
	t.Helper()
	names := make(chan string, 256)
	stop, err := native.Wake{}.Browse(n, func(s string) {
		select {
		case names <- s:
		default:
		}
	}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for end := time.After(limit); ; {
		select {
		case s := <-names:
			if s == name {
				return true
			}
		case <-end:
			return false
		}
	}
}

func TestNativeWakeFunctionsNeedNoRuleOrSocket(t *testing.T) {
	requireNative(t)
	if powershell(t, `([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)`) != "False" {
		t.Fatal("run this test as a standard user")
	}
	n := wakeNetwork(t)
	// Windows' own command must agree about the network that was chosen.
	if got := powershell(t, fmt.Sprintf(`$p=Get-NetConnectionProfile -InterfaceIndex %d; $a=Get-NetAdapter -InterfaceIndex %d; "$($p.Name)|$($p.NetworkCategory)|$($a.MacAddress.ToLower())|$($a.Virtual)"`, n.Interface, n.Interface)); got != n.Name+"|Private|"+n.Address+"|False" {
		t.Fatal(got, n)
	}
	name := fmt.Sprintf("SZ-%d", os.Getpid())
	pid, stop := wakeFixture(t, name)
	if !wakeSearch(t, n, name, 5*time.Second) {
		t.Fatal("announced computer was not found")
	}
	if r, err := wake.ParseRecord(name, wakeAnswer(n, name, 3*time.Second)); err != nil || r.ID != wakeFixtureID || r.Address != wakeFixtureAddress {
		t.Fatal(r, err)
	}
	// The announcement and the query use only the chosen adapter.
	interfaces, _ := net.Interfaces()
	others := 0
	for _, i := range interfaces {
		if uint32(i.Index) != n.Interface && i.Flags&net.FlagUp != 0 {
			others++
			if text := wakeAnswer(wake.Network{Interface: uint32(i.Index)}, name, 2*time.Second); text != nil {
				t.Error("answered on adapter", i.Name, text)
			}
		}
	}
	if others == 0 {
		t.Fatal("no second adapter to compare with")
	}
	// A wake sends with the address of the chosen adapter and opens no listener.
	if err := wake.Send(n, wakeFixtureAddress); err != nil {
		t.Fatal(err)
	}
	if wake.Send(wake.Network{Interface: 1, Address: n.Address}, wakeFixtureAddress) == nil {
		t.Fatal("sent through an adapter that does not belong to the network")
	}
	path, _ := os.Executable()
	if got := powershell(t, fmt.Sprintf(`$o=%d,%d; @(Get-NetUDPEndpoint|Where-Object OwningProcess -in $o).Count; @(Get-NetTCPConnection -State Listen|Where-Object OwningProcess -in $o).Count; @(Get-NetFirewallApplicationFilter -PolicyStore ActiveStore -ErrorAction SilentlyContinue|Where-Object Program -eq '%s').Count`, pid, os.Getpid(), path)); strings.Join(strings.Fields(got), " ") != "0 0 0" {
		t.Fatal("UDP sockets, listening sockets and firewall rules:", got)
	}
	stop()
	if text := wakeAnswer(n, name, 2*time.Second); text != nil {
		t.Fatal("answered after it stopped", text)
	}
}

// An outside program plays a computer that falls asleep: it announces the name,
// then stops answering and does not withdraw its record.
func TestNativeWakeCachedRecordIsNotAnAnswer(t *testing.T) {
	requireNative(t)
	name := os.Getenv("SNOOZAP_WAKE_SILENT")
	if name == "" {
		t.Skip("needs an outside computer that stops answering")
	}
	n := wakeNetwork(t)
	deadline := time.Now().Add(20 * time.Second)
	for wakeAnswer(n, name, 2*time.Second) == nil {
		if time.Now().After(deadline) {
			t.Fatal("outside computer never answered")
		}
	}
	for wakeAnswer(n, name, 2*time.Second) != nil {
		if time.Sleep(time.Second); time.Now().After(deadline.Add(20 * time.Second)) {
			t.Fatal("outside computer never stopped")
		}
	}
	if !wakeSearch(t, n, name, 2*time.Second) {
		t.Fatal("the record is no longer cached, so this proves nothing")
	}
	if text := wakeAnswer(n, name, 3*time.Second); text != nil {
		t.Fatal("a cached record counted as an answer", text)
	}
}

func TestNativeWakeOwnerLifetimeAndPrivateState(t *testing.T) {
	requireNative(t)
	n := wakeNetwork(t)
	host, _ := os.Hostname()
	peer := fmt.Sprintf("SZ-%d", os.Getpid())
	wakeFixture(t, peer)
	dir := filepath.Join(t.TempDir(), "data")
	file := filepath.Join(dir, "wake.json")
	client := ipc.NewClient(ipc.Dial)
	defer client.Close(context.Background())
	start := func() model.Service {
		t.Helper()
		service, err := app.Start(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { service.Close(context.Background()) })
		return service
	}
	ask := func(action, id string) model.WakeStatus {
		t.Helper()
		s, err := client.Wake(context.Background(), model.WakeRequest{Action: action, ID: id})
		if err != nil || s.Failure != "" {
			t.Fatal(action, s, err)
		}
		return s
	}
	until := func(action string, done func(model.WakeStatus) bool) model.WakeStatus {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			s := ask(action, "")
			if done(s) {
				return s
			}
			if time.Now().After(end) {
				t.Fatal(action, s)
			}
		}
	}
	service := start()
	if s := ask("list", ""); s.Enabled || s.Allowed || s.Announced || s.Network != n.Name {
		t.Fatal(s)
	}
	if _, err := os.Stat(file); err == nil || wakeAnswer(n, host, 2*time.Second) != nil {
		t.Fatal("wake was used before the user enabled it")
	}
	ask("network-on", "")
	s := until("list", func(s model.WakeStatus) bool { return len(s.Computers) == 1 })
	if c := s.Computers[0]; c.ID != wakeFixtureID || c.Name != peer || c.Address != wakeFixtureAddress || c.State != "answers" || wakeAnswer(n, host, 2*time.Second) != nil {
		t.Fatal(s)
	}
	ask("send", wakeFixtureID)
	woken := until("list", func(s model.WakeStatus) bool { return s.Computers[0].Wake.Result != model.WakeSent })
	if woken.Computers[0].Wake.Result != model.WakeAlready || woken.Computers[0].Kept {
		t.Fatal(woken.Computers[0], woken.Computers[0].Wake)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		h, err := client.History(context.Background())
		if err != nil || time.Now().After(end) {
			t.Fatal("the wake is not in the History", h, err)
		}
		if n := len(h.Records); n > 0 && h.Records[n-1].Operation == "wake" && h.Records[n-1].ProbeID == wakeFixtureID && h.Records[n-1].Result == model.WakeAlready {
			break
		}
	}
	ask("keep", wakeFixtureID)
	if s := ask("allow-on", ""); !s.Announced || wakeAnswer(n, host, 3*time.Second) == nil {
		t.Fatal(s)
	}
	exported, err := service.ExportConfig(context.Background())
	if err != nil || bytes.Contains(exported, []byte("wake")) || bytes.Contains(exported, []byte(peer)) {
		t.Fatal(string(exported), err)
	}
	if got := powershell(t, fmt.Sprintf(`@((Get-Acl '%s').Access|Where-Object {$_.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value -notin @([Security.Principal.WindowsIdentity]::GetCurrent().User.Value,'S-1-5-18','S-1-5-32-544')}).Count`, file)); got != "0" {
		t.Fatal("other accounts have access:", got)
	}
	// A stop command ends wake and the announcement before the process ends, so a
	// console that waits for a wake ends too.
	if _, err := client.Execute(context.Background(), model.Command{Operation: "stop"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []model.WakeRequest{{Action: "list"}, {Action: "send", ID: wakeFixtureID}} {
		if s, err := service.(model.WakeControl).Wake(context.Background(), r); !errors.Is(err, model.ErrStopped) {
			t.Fatal("wake works after stop", s, err)
		}
	}
	for end := time.Now().Add(5 * time.Second); wakeAnswer(n, host, time.Second) != nil; {
		if time.Now().After(end) {
			t.Fatal("announced after stop")
		}
	}
	service.Close(context.Background())
	service = start()
	if s := until("list", func(s model.WakeStatus) bool { return s.Announced }); !s.Enabled || len(s.Computers) != 1 || !s.Computers[0].Kept {
		t.Fatal(s)
	}
	service.Close(context.Background())
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	service = start()
	if s := ask("list", ""); s.Reason == "" || s.Enabled || s.Announced {
		t.Fatal(s)
	}
	if s, err := client.Execute(context.Background(), model.Command{Operation: "mode", Mode: model.Awake, Duration: time.Minute}); err != nil || !s.NativeRequestAccepted {
		t.Fatal("damaged wake settings changed sleep prevention", s, err)
	}
	service.Close(context.Background())
	if data, _ := os.ReadFile(file); string(data) != "{" {
		t.Fatal("damaged file was replaced", string(data))
	}
}
