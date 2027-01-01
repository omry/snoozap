package wake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/omry/snoozap/internal/model"
)

const mac = "02-00-5e-10-00-01"

var home = Network{ID: "home", Name: "Home", Interface: 5, Address: "02-00-5e-00-00-99"}

func id(i int) string {
	return strings.Repeat("A", 24) + string(rune('A'+i/26)) + string(rune('A'+i%26))
}
func record(i int) Record {
	return Record{ID: id(i), Address: fmt.Sprintf("02-00-5e-10-00-%02x", i), Name: fmt.Sprint("PC-", i)}
}

func TestParseRecordAcceptsOnlyCompleteVersionOneRecords(t *testing.T) {
	good := record(1)
	if r, err := ParseRecord(good.Name, good.Text()); err != nil || r != good {
		t.Fatal(r, err)
	}
	if r, err := ParseRecord(good.Name, []string{"V=1", "ID=" + good.ID, "MAC=02-00-5E-10-00-01", "role=admin", "role=user", "flag", ""}); err != nil || r != good {
		t.Fatal(r, err)
	}
	v, i, m := "v=1", "id="+good.ID, "mac="+mac
	for name, text := range map[string][]string{
		"empty": nil, "no version": {i, m}, "version 2": {"v=2", i, m}, "version 01": {"v=01", i, m}, "no id": {v, m}, "no address": {v, i},
		"repeated version": {v, v, i, m}, "repeated id": {v, i, i, m}, "repeated address": {v, i, m, "MAC=" + mac},
		"short id": {v, i[:28], m}, "long id": {v, i + "A", m}, "id case": {v, strings.ToLower(i), m}, "id digit": {v, "id=" + strings.Repeat("1", 26), m},
		"colons": {v, i, "mac=02:00:5e:10:00:01"}, "short address": {v, i, "mac=02-00-5e-10-00"}, "long address": {v, i, m + "-02"}, "moved dashes": {v, i, "mac=0200--5e-10-00-01"},
		"broadcast": {v, i, "mac=ff-ff-ff-ff-ff-ff"}, "group": {v, i, "mac=01-00-5e-10-00-01"}, "zero": {v, i, "mac=00-00-00-00-00-00"}, "not hex": {v, i, "mac=02-00-5e-10-00-0g"},
	} {
		if r, err := ParseRecord(good.Name, text); err == nil {
			t.Error("accepted", name, r)
		}
	}
	for _, name := range []string{"", strings.Repeat("x", 64), "a\x1b[2J", "a\nb", "a\u202eb", "\xff"} {
		if _, err := ParseRecord(name, good.Text()); err == nil {
			t.Errorf("accepted name %q", name)
		}
	}
}

func TestObserveKeepsAddressesAndReplacesOnlyTheOldestUnkept(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s := NewState()
	if s.Observe("home", record(1), start) != Ignored || !s.Enable("home", true) {
		t.Fatal("observed a network that is not enabled")
	}
	own := record(0)
	own.ID = s.ID
	if s.Observe("home", own, start) != Ignored || s.Observe("home", Record{ID: id(1)}, start) != Ignored || len(s.Computers) != 0 {
		t.Fatal(s.Computers)
	}
	for i := range Limit {
		if s.Observe("home", record(i), start.Add(time.Duration(i)*time.Minute)) != Added {
			t.Fatal(i)
		}
	}
	renamed := record(0)
	renamed.Name = "NEW"
	if s.Observe("home", renamed, start.Add(time.Hour)) != Updated || s.Computers[0].Name != "NEW" || !s.Computers[0].LastSeen.Equal(start.Add(time.Hour)) {
		t.Fatal(s.Computers[0])
	}
	moved, before := record(5), s.Computers[5]
	moved.Address = "02-00-5e-10-00-ff"
	if s.Observe("home", moved, start.Add(time.Hour)) != AddressDiffers || s.Computers[5] != before {
		t.Fatal(s.Computers[5])
	}
	if !s.Keep(id(1)) || s.Keep(id(100)) || s.Forget(id(100)) {
		t.Fatal("keep or forget of an unknown computer")
	}
	// 0 was seen again and 1 is kept, so 2 is the oldest one that may go.
	if s.Observe("home", record(40), start.Add(time.Hour)) != Added || len(s.Computers) != Limit || find(s.Computers, "home", id(2)) >= 0 || find(s.Computers, "home", id(1)) < 0 {
		t.Fatal(s.Computers)
	}
	for _, c := range slices.Clone(s.Computers) {
		s.Keep(c.ID)
	}
	if s.Observe("home", record(41), start.Add(time.Hour)) != Full || len(s.Computers) != Limit {
		t.Fatal("replaced a kept computer")
	}
	if !s.Forget(id(1)) || s.Observe("home", record(41), start) != Added {
		t.Fatal("no place after forget")
	}
}

func TestStateRoundTripAndDamage(t *testing.T) {
	s := NewState()
	if s.Allowed || len(s.Networks) != 0 || !validID(s.ID) || s.ID == NewState().ID {
		t.Fatal(s)
	}
	s.Allowed = true
	for i := range networks {
		if !s.Enable(fmt.Sprint("n", i), true) {
			t.Fatal(i)
		}
	}
	if s.Enable("one more", true) || !s.Enable("n0", true) || s.Enable("", true) || len(s.Networks) != networks {
		t.Fatal(s.Networks)
	}
	s.Observe("n1", record(1), time.Now())
	data, err := s.Export()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := ParseState(data); err != nil || !reflect.DeepEqual(again, s) {
		t.Fatal(again, err)
	}
	text := string(data)
	for name, bad := range map[string]string{
		"empty": "", "cut": text[:len(text)/2], "trailing": text + "{}", "version": strings.Replace(text, `"schema_version": 1`, `"schema_version": 2`, 1),
		"unknown field": strings.Replace(text, `"allowed"`, `"other"`, 1), "id": strings.Replace(text, s.ID, "short", 1), "address": strings.Replace(text, "02-00-5e-10-00-01", "ff-ff-ff-ff-ff-ff", 1),
		"repeated network": strings.Replace(text, `"n2"`, `"n1"`, 1), "large": text + strings.Repeat(" ", MaxState),
	} {
		if bad == text {
			t.Fatal("unchanged", name)
		}
		if _, err := ParseState([]byte(bad)); err == nil {
			t.Error("accepted", name)
		}
	}
	s.Computers = append(s.Computers, s.Computers[0])
	data, _ = s.Export()
	if _, err := ParseState(data); err == nil {
		t.Error("accepted a repeated computer")
	}
}

func TestChooseUsesOnePrivateAdapterAndPrefersTheWiredOne(t *testing.T) {
	adapter := func(name string, wired, private bool) Adapter {
		return Adapter{Network: Network{ID: name, Address: mac}, Wired: wired, Private: private}
	}
	lan, wifi, public := adapter("lan", true, true), adapter("wifi", false, true), adapter("public", true, false)
	unknown, noAddress := adapter("", true, true), lan
	noAddress.Address = ""
	for _, test := range []struct {
		name string
		list []Adapter
		want string
	}{
		{"wired", []Adapter{wifi, lan}, "lan"}, {"only wifi", []Adapter{wifi}, "wifi"}, {"none", nil, ""}, {"two wired", []Adapter{lan, lan}, ""}, {"two wifi", []Adapter{wifi, wifi}, ""},
		{"public", []Adapter{public}, ""}, {"wired public", []Adapter{wifi, public}, ""}, {"unknown", []Adapter{unknown}, ""}, {"no address", []Adapter{noAddress}, ""},
	} {
		if n, err := Choose(test.list); n.ID != test.want || (err == nil) != (test.want != "") {
			t.Error(test.name, n, err)
		}
	}
}

// lan is a fake operating system. It records what is active and since when.
type lan struct {
	mu        sync.Mutex
	adapters  []Adapter
	answers   map[string]Record
	asked     []string
	saved     []byte
	saves     int
	reads     int
	loadErr   error
	saveErr   error
	nativeErr error
	silentErr error         // only announcing fails
	slow      time.Duration // an announcement takes this long
	tries     int           // calls of Announce
	contexts  []context.Context
	sent      []string
	sendErr   error
	sendTime  time.Duration
	history   []string
	ended     func()
	asking    func()
	announced *Record
	found     func(string)
	changed   func(bool)
	log       []string
}

func (l *lan) Adapters() ([]Adapter, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	return l.adapters, nil
}
func (l *lan) Watch(changed func(bool)) (func(), error) {
	l.changed = changed
	changed(false)
	return func() { l.note("unwatch") }, nil
}
func (l *lan) note(s string) { l.mu.Lock(); defer l.mu.Unlock(); l.log = append(l.log, s) }
func (l *lan) Announce(n Network, r Record, done func(error)) func() {
	l.note("announce " + n.ID)
	l.mu.Lock()
	l.tries++
	l.announced = &r
	err, slow := errors.Join(l.nativeErr, l.silentErr), l.slow
	l.mu.Unlock()
	go func() {
		time.Sleep(slow)
		done(err)
	}()
	return func() { l.note("withdraw " + n.ID); l.announced = nil }
}
func (l *lan) Browse(n Network, found func(string), ended func()) (func(), error) {
	if l.nativeErr != nil {
		return nil, l.nativeErr
	}
	l.note("search " + n.ID)
	l.found, l.ended = found, ended
	return func() { l.note("end " + n.ID) }, nil
}
func (l *lan) Ask(ctx context.Context, n Network, name string) ([]string, error) {
	l.mu.Lock()
	l.asked = append(l.asked, name)
	l.contexts = append(l.contexts, ctx)
	r, ok := l.answers[name]
	asking := l.asking
	l.mu.Unlock()
	if asking != nil {
		asking()
	}
	if ok {
		return r.Text(), nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (l *lan) Send(n Network, address string) error {
	time.Sleep(l.sendTime)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, n.ID+" "+address)
	return l.sendErr
}
func (l *lan) Record(id, result string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.history = append(l.history, id+" "+result)
}
func (l *lan) Load() ([]byte, error) { return l.saved, l.loadErr }
func (l *lan) Save(data []byte) error {
	if l.saveErr == nil {
		l.saved = data
		l.saves++
	}
	return l.saveErr
}
func (l *lan) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.Join(l.log, ", ")
	l.log = nil
	return s
}

// pass lets fake time go by and waits for the work that it started.
func pass(d time.Duration) { time.Sleep(d); synctest.Wait() }

func (l *lan) questions() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	asked := l.asked
	l.asked = nil
	return asked
}
func (l *lan) answer(name string, r *Record) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if delete(l.answers, name); r != nil {
		l.answers[name] = *r
	}
}

func newLAN(records ...Record) *lan {
	l := &lan{adapters: []Adapter{{Network: home, Wired: true, Private: true}}, answers: map[string]Record{}}
	for _, r := range records {
		l.answers[r.Name] = r
	}
	return l
}
func request(t *testing.T, m *Memory, action string, id ...string) model.WakeStatus {
	t.Helper()
	s, err := m.Wake(context.Background(), model.WakeRequest{Action: action, ID: strings.Join(id, "")})
	if err != nil {
		t.Fatal(action, err)
	}
	return s
}
func want(t *testing.T, l *lan, text string) {
	t.Helper()
	if got := l.take(); got != text {
		t.Fatalf("got %q, want %q", got, text)
	}
}

func TestNothingIsActiveUntilTheUserEnablesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN(record(1))
		m := Start(l, "ME")
		l.changed(false)
		if l.reads != 0 {
			t.Fatal("the network was read while wake is off")
		}
		if s := request(t, m, "list"); s.Enabled || s.Allowed || s.Announced || s.Network != "Home" || s.Reason != "" || l.saves != 0 {
			t.Fatal(s, l.saves)
		}
		if s := request(t, m, "allow-on"); s.Announced || !s.Allowed {
			t.Fatal(s)
		}
		want(t, l, "")
		request(t, m, "allow-off")
		request(t, m, "network-on")
		want(t, l, "search home")
		// This computer is not announced, and still finds others.
		l.found("PC-1")
		pass(2 * time.Second)
		if s := request(t, m, "list"); len(s.Computers) != 1 || s.Computers[0].State != "answers" || s.Computers[0].Address != record(1).Address || l.announced != nil {
			t.Fatal(s)
		}
		if s := request(t, m, "allow-on"); !s.Announced || l.announced.Name != "ME" || l.announced.Address != home.Address || l.announced.ID != m.state.ID {
			t.Fatal(s, l.announced)
		}
		want(t, l, "announce home")
		request(t, m, "allow-off")
		want(t, l, "withdraw home")
		request(t, m, "allow-on")
		l.take()
		if s := request(t, m, "network-off"); s.Enabled || s.Announced || s.Computers[0].State != "unavailable" {
			t.Fatal(s)
		}
		want(t, l, "withdraw home, end home")
		m.Close()
	})
}

func TestNetworkChangeResumeAndCloseStopFirst(t *testing.T) {
	l := newLAN()
	m := Start(l, "ME")
	request(t, m, "network-on")
	request(t, m, "allow-on")
	want(t, l, "search home, announce home")
	l.changed(false)
	want(t, l, "")
	l.changed(true)
	want(t, l, "withdraw home, end home, search home, announce home")
	away := l.adapters
	l.adapters = []Adapter{{Network: Network{ID: "cafe", Name: "Cafe", Address: mac}, Private: true}}
	l.changed(false)
	want(t, l, "withdraw home, end home")
	if s := request(t, m, "list"); s.Enabled || s.Announced || s.Network != "Cafe" {
		t.Fatal(s)
	}
	l.adapters = away
	l.changed(false)
	want(t, l, "search home, announce home")
	l.adapters = []Adapter{{Network: home, Wired: true}} // the profile became public
	l.changed(false)
	want(t, l, "withdraw home, end home")
	if s := request(t, m, "network-on"); s.Failure == "" || s.Failure != s.Reason || s.Enabled {
		t.Fatal(s)
	}
	l.adapters = away
	l.changed(false)
	l.take()
	m.Close()
	m.Close()
	want(t, l, "withdraw home, end home, unwatch")
	l.changed(false)
	want(t, l, "")
	if _, err := m.Wake(context.Background(), model.WakeRequest{Action: "list"}); err != model.ErrStopped {
		t.Fatal(err)
	}
	// A restart uses the saved settings.
	m = Start(l, "ME")
	want(t, l, "search home, announce home")
	m.Close()
}

func TestOnlyAnswersCountAndChangesAreLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN(record(1))
		m := Start(l, "ME")
		defer m.Close()
		request(t, m, "network-on")
		l.found("PC-1")
		l.found("SILENT") // a cached name that does not answer
		l.found("bad\nname")
		pass(5 * time.Second)
		if len(m.state.Computers) != 1 || len(l.questions()) != 2 {
			t.Fatal(m.state.Computers)
		}
		for i := range 100 {
			l.found(fmt.Sprint("flood-", i))
		}
		pass(time.Second)
		if n := len(l.questions()); n != 0 {
			t.Fatal("asked again within the interval", n)
		}
		pass(interval)
		if n := len(l.questions()); n != Limit {
			t.Fatal(n)
		}
		// The computer stops answering: it is not seen, and its last time stays.
		seen := request(t, m, "list").Computers[0]
		l.answer("PC-1", nil)
		pass(time.Minute)
		if s := request(t, m, "list"); s.Computers[0].State != "not-seen" || !s.Computers[0].LastSeen.Equal(seen.LastSeen) {
			t.Fatal(s)
		}
		// A name found just before the setting changed adds nothing.
		other := record(2)
		l.answer("PC-2", &other)
		l.found("PC-2")
		request(t, m, "network-off")
		l.questions()
		pass(time.Minute)
		if asked := l.questions(); len(m.state.Computers) != 1 || len(asked) != 0 {
			t.Fatal(m.state.Computers, asked)
		}
	})
}

func TestChangedAddressIsShownAndAcceptedByForgetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN(record(1))
		m := Start(l, "ME")
		defer m.Close()
		request(t, m, "network-on")
		l.found("PC-1")
		pass(3 * time.Second)
		moved := record(1)
		moved.Address = "02-00-5e-10-00-ff"
		l.answer("PC-1", &moved)
		if c := request(t, m, "list").Computers[0]; c.Address != record(1).Address || c.OtherAddress != moved.Address {
			t.Fatal(c)
		}
		same := record(1)
		l.answer("PC-1", &same)
		if c := request(t, m, "list").Computers[0]; c.OtherAddress != "" {
			t.Fatal(c)
		}
		l.answer("PC-1", &moved)
		request(t, m, "list")
		if s := request(t, m, "keep", id(1)); !s.Computers[0].Kept || s.Full {
			t.Fatal(s)
		}
		if s := request(t, m, "forget", id(1)); len(s.Computers) != 0 {
			t.Fatal(s)
		}
		pass(interval + time.Second)
		if c := request(t, m, "list").Computers[0]; c.Address != moved.Address || c.OtherAddress != "" || c.Kept {
			t.Fatal(c)
		}
		// A computer without a difference is found again too.
		request(t, m, "forget", id(1))
		pass(interval + time.Second)
		if s := request(t, m, "list"); len(s.Computers) != 1 || s.Computers[0].Address != moved.Address {
			t.Fatal(s)
		}
		if s := request(t, m, "keep", id(9)); s.Failure == "" {
			t.Fatal(s)
		}
		if _, err := m.Wake(context.Background(), model.WakeRequest{Action: "keep"}); err != model.ErrInvalidInput {
			t.Fatal(err)
		}
	})
}

func TestFullListIsReported(t *testing.T) {
	l := newLAN()
	s := NewState()
	s.Enable("home", true)
	for i := range Limit {
		s.Observe("home", record(i), time.Now())
		s.Keep(id(i))
	}
	l.saved, _ = s.Export()
	l.adapters = nil
	m := Start(l, "ME")
	defer m.Close()
	if s := request(t, m, "list"); !s.Full || len(s.Computers) != Limit || s.Computers[0].State != "unavailable" || s.Reason == "" {
		t.Fatal(s)
	}
	if s := request(t, m, "forget", id(3)); s.Full || len(s.Computers) != Limit-1 {
		t.Fatal(s)
	}
}

func TestDamagedOrUnsavedSettingsChangeNothing(t *testing.T) {
	for name, l := range map[string]*lan{"damaged": {saved: []byte("{")}, "unreadable": {loadErr: errors.New("denied")}} {
		l.adapters = newLAN().adapters
		m := Start(l, "ME")
		for _, action := range []string{"list", "network-on", "allow-on"} {
			if s := request(t, m, action); s.Reason == "" || s.Enabled || s.Allowed || (s.Failure != "") != (action != "list") {
				t.Error(name, action, s)
			}
		}
		m.Close()
		if l.saves != 0 || l.take() != "" {
			t.Error(name, "was used or replaced")
		}
	}
	l := newLAN()
	m := Start(l, "ME")
	defer m.Close()
	l.saveErr = errors.New("disk full")
	if s := request(t, m, "network-on"); s.Failure == "" || s.Enabled || l.take() != "" {
		t.Fatal(s)
	}
}

func TestNativeFailureIsShownAndTriedAgainLater(t *testing.T) {
	l := newLAN()
	l.nativeErr = errors.New("service stopped")
	m := Start(l, "ME")
	defer m.Close()
	if s := request(t, m, "network-on"); !s.Enabled || s.Reason == "" || s.Failure != "" {
		t.Fatal(s)
	}
	if s := request(t, m, "allow-on"); s.Announced || s.Reason == "" {
		t.Fatal(s)
	}
	l.nativeErr, l.silentErr = nil, errors.New("name refused")
	l.changed(false)
	if s := request(t, m, "list"); s.Announced || !strings.Contains(s.Reason, "announced") {
		t.Fatal(s)
	}
	l.silentErr = nil
	l.changed(false)
	if s := request(t, m, "list"); !s.Announced || s.Reason != "" {
		t.Fatal(s)
	}
	want(t, l, "announce home, search home, announce home, announce home")
}

func TestAnswerFromTheFormerNetworkIsNotKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN(record(1))
		work := []Adapter{{Network: Network{ID: "work", Name: "Work", Address: mac}, Private: true}}
		m := Start(l, "ME")
		request(t, m, "network-on")
		before := l.adapters
		l.adapters = work
		request(t, m, "network-on")
		want(t, l, "search home, end home, search work")
		l.adapters = before
		l.changed(false)
		want(t, l, "end work, search home")
		// The network changes to another enabled one while the computer answers.
		l.asking = func() { l.adapters = work; l.changed(false) }
		l.found("PC-1")
		pass(3 * time.Second)
		l.asking = nil
		if s := request(t, m, "list"); len(s.Computers) != 0 || s.Network != "Work" {
			t.Fatal(s)
		}
		// A new computer is saved at once; a later last-seen time is saved at close.
		l.found("PC-1")
		pass(interval + time.Second)
		if s, err := ParseState(l.saved); err != nil || len(s.Computers) != 1 || s.Computers[0].Network != "work" {
			t.Fatal(s, err)
		}
		pass(time.Hour)
		seen := request(t, m, "list").Computers[0].LastSeen
		saves := l.saves
		m.Close()
		if s, err := ParseState(l.saved); err != nil || !s.Computers[0].LastSeen.Equal(seen) || l.saves != saves+1 {
			t.Fatal(s, err)
		}
	})
}

func TestFailedAnnouncementIsNotRepeatedByRequestsButByTheNextCheckOrAllowOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN()
		m := Start(l, "ME")
		defer m.Close()
		request(t, m, "network-on")
		l.silentErr = errors.New("name refused")
		if s := request(t, m, "allow-on"); s.Announced || !strings.Contains(s.Reason, "cannot be announced") || l.tries != 1 {
			t.Fatal(s, l.tries)
		}
		if s := request(t, m, "list"); s.Announced || l.tries != 1 {
			t.Fatal("a list announced again", s, l.tries)
		}
		request(t, m, "allow-on")
		if l.tries != 2 {
			t.Fatal("allow-on did not try again", l.tries)
		}
		for _, action := range []string{"list", "allow-off", "list"} {
			if s := request(t, m, action); s.Announced || s.Failure != "" || l.tries != 2 || s.Allowed != (s.Reason != "") {
				t.Fatal(action, s, l.tries)
			}
		}
		request(t, m, "allow-on")
		l.silentErr = nil
		if s := request(t, m, "list"); s.Announced || l.tries != 3 {
			t.Fatal(s, l.tries)
		}
		l.changed(false)
		if s := request(t, m, "list"); !s.Announced || s.Reason != "" || l.tries != 4 {
			t.Fatal(s, l.tries)
		}
	})
}

func TestSlowAnnouncementDelaysNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN(record(1))
		m := Start(l, "ME")
		request(t, m, "network-on")
		l.found("PC-1")
		pass(2 * time.Second)
		l.answer("PC-1", nil)
		l.slow = 10 * time.Second
		took := func(action string, want time.Duration) model.WakeStatus {
			t.Helper()
			start := time.Now()
			s := request(t, m, action)
			if time.Since(start) != want || s.Failure != "" {
				t.Fatal(action, time.Since(start), s)
			}
			return s
		}
		// The silent computer and the announcement share one time.
		if s := took("allow-on", askTime); !s.Allowed || s.Announced || s.Computers[0].State != "not-seen" || !strings.Contains(s.Reason, "not announced yet") {
			t.Fatal(s)
		}
		start := time.Now()
		l.changed(false)
		if time.Since(start) != 0 || l.tries != 1 {
			t.Fatal("the check waited or announced again", time.Since(start), l.tries)
		}
		took("allow-off", askTime)
		want(t, l, "search home, announce home, withdraw home")
		// Its result comes after a newer announcement started, and changes nothing.
		l.slow = time.Hour
		took("allow-on", askTime)
		pass(10 * time.Second)
		if s := took("list", askTime); s.Announced {
			t.Fatal(s)
		}
		start = time.Now()
		m.Close()
		if time.Since(start) != 0 {
			t.Fatal("close waited", time.Since(start))
		}
		want(t, l, "announce home, withdraw home, end home, unwatch")
		pass(2 * time.Hour) // the last result arrives after the end
	})
}

func TestHaltEndsTheQuestionsThatWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN()
		m := Start(l, "ME")
		defer m.Close()
		request(t, m, "network-on")
		l.found("PC-1")
		pass(first + time.Millisecond)
		contexts := l.contexts
		if len(contexts) != 1 || contexts[0].Err() != nil {
			t.Fatal("no question waits", len(contexts))
		}
		request(t, m, "network-off")
		synctest.Wait()
		if !errors.Is(contexts[0].Err(), context.Canceled) {
			t.Fatal("the question goes on", contexts[0].Err())
		}
		// Nothing is sought now, so nothing is asked.
		l.found("PC-2")
		pass(time.Minute)
		if len(l.contexts) != 1 {
			t.Fatal("asked after network-off", l.questions())
		}

		// A request that waits for a remembered computer ends too.
		other := record(1)
		l.answer("PC-1", &other)
		request(t, m, "network-on")
		l.found("PC-1")
		pass(2 * time.Second)
		l.answer("PC-1", nil)
		l.contexts = nil
		done := make(chan struct{})
		go func() { defer close(done); request(t, m, "list") }()
		synctest.Wait()
		if len(l.contexts) != 1 || l.contexts[0].Err() != nil {
			t.Fatal("no request waits", len(l.contexts))
		}
		start := time.Now()
		request(t, m, "network-off")
		<-done
		if !errors.Is(l.contexts[0].Err(), context.Canceled) || time.Since(start) >= askTime {
			t.Fatal("the request waited", l.contexts[0].Err(), time.Since(start))
		}
	})
}

func TestSearchThatEndsByItselfShowsItsReasonAndStartsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLAN()
		m := Start(l, "ME")
		defer m.Close()
		request(t, m, "network-on")
		request(t, m, "allow-on")
		want(t, l, "search home, announce home")
		old := l.ended
		old()
		synctest.Wait()
		// A request shows the reason. Only the next check searches again.
		if s := request(t, m, "list"); !s.Enabled || !s.Announced || s.Reason != "Other computers cannot be found" {
			t.Fatal(s)
		}
		want(t, l, "end home")
		l.changed(false)
		want(t, l, "search home")
		if s := request(t, m, "list"); s.Reason != "" {
			t.Fatal(s)
		}
		// The first search ends once more, late. The new one stays.
		old()
		synctest.Wait()
		want(t, l, "")
		if s := request(t, m, "list"); s.Reason != "" || m.finding == nil {
			t.Fatal(s)
		}
	})
}

func TestTwoComputersWithOneIDShowTheDifference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clone := record(1)
		clone.Name, clone.Address = "CLONE", "02-00-5e-10-00-ff"
		l := newLAN(record(1))
		m := Start(l, "ME")
		defer m.Close()
		request(t, m, "network-on")
		l.found("PC-1")
		pass(2 * time.Second)
		l.answer("CLONE", &clone)
		l.found("CLONE")
		l.found("PC-1")
		pass(interval)
		for range 2 {
			if s := request(t, m, "list"); len(s.Computers) != 1 || s.Computers[0].Name != "PC-1" || s.Computers[0].Address != record(1).Address || s.Computers[0].OtherAddress != clone.Address {
				t.Fatal(s)
			}
		}
		// The other computer gets its own ID, or it is gone and the user forgets the entry.
		own := clone
		own.ID = id(2)
		l.answer("CLONE", &own)
		l.found("CLONE")
		pass(interval)
		if s := request(t, m, "list"); len(s.Computers) != 2 || s.Computers[0].OtherAddress != "" || s.Computers[1].OtherAddress != "" {
			t.Fatal(s)
		}
		request(t, m, "forget", id(2))
		l.answer("CLONE", &clone)
		pass(interval + time.Second)
		if s := request(t, m, "list"); s.Computers[0].OtherAddress != clone.Address {
			t.Fatal(s)
		}
		l.answer("CLONE", nil)
		request(t, m, "forget", id(1))
		pass(interval + 3*time.Second)
		if s := request(t, m, "list"); len(s.Computers) != 1 || s.Computers[0].Name != "PC-1" || s.Computers[0].OtherAddress != "" {
			t.Fatal(s)
		}
		l.answer("CLONE", &clone)
		l.found("CLONE")
		pass(interval)
		// Forgetting finds both again, also when only the other one still answers.
		l.answer("PC-1", nil)
		request(t, m, "forget", id(1))
		pass(interval + 3*time.Second)
		if s := request(t, m, "list"); len(s.Computers) != 1 || s.Computers[0].Name != "CLONE" || s.Computers[0].Address != clone.Address || s.Computers[0].OtherAddress != "" {
			t.Fatal(s)
		}
	})
}

func TestPacketAndSubnet(t *testing.T) {
	p := magic([]byte{2, 0, 0x5e, 0x10, 0, 1})
	if len(p) != 102 || !bytes.Equal(p[:6], bytes.Repeat([]byte{0xff}, 6)) || !bytes.Equal(p[6:], bytes.Repeat([]byte{2, 0, 0x5e, 0x10, 0, 1}, 16)) {
		t.Fatal(p)
	}
	for text, want := range map[string]string{"172.30.0.2/24": "172.30.0.255", "10.1.2.3/20": "10.1.15.255", "10.0.0.1/30": "10.0.0.3", "10.0.0.1/31": "", "10.0.0.1/32": "", "169.254.1.2/16": "", "fe80::1/64": ""} {
		ip, n, _ := net.ParseCIDR(text)
		own, broadcast := subnet(&net.IPNet{IP: ip, Mask: n.Mask})
		if (want == "") != (own == nil) || want != "" && (!own.Equal(ip) || broadcast.String() != want) {
			t.Error(text, own, broadcast)
		}
	}
	if Send(Network{Interface: 1 << 30, Address: mac}, mac) == nil || Send(home, "ff-ff-ff-ff-ff-ff") == nil {
		t.Error("sent without an adapter or to a group address")
	}
}

var cafe = Network{ID: "cafe", Address: mac}

func (l *lan) use(n Network) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.adapters = []Adapter{{Network: n, Private: true}}
}

// woken starts a memory that remembers PC-1 and PC-2 on the home network. Wake is
// also in use on the network of the cafe.
func woken(t *testing.T) (*lan, *Memory) {
	t.Helper()
	l := newLAN(record(1), record(2))
	l.use(cafe)
	m := Start(l, "ME")
	request(t, m, "network-on")
	l.use(home)
	request(t, m, "network-on")
	l.found("PC-1")
	l.found("PC-2")
	pass(2 * time.Second)
	if len(m.state.Computers) != 2 {
		t.Fatal(m.state.Computers)
	}
	return l, m
}
func result(t *testing.T, m *Memory) string {
	t.Helper()
	w := request(t, m, "list").Computers[0].Wake
	if w == nil {
		return ""
	}
	return w.Result
}

func TestWakeResults(t *testing.T) {
	for _, test := range []struct {
		name, want, after string
		kept              bool
		act               func(*lan, *Memory, *testing.T)
	}{
		{name: "awake", want: model.WakeAlready},
		{name: "answers later", want: model.WakeReachable, after: model.WakeSent, kept: true, act: func(l *lan, _ *Memory, _ *testing.T) { r := record(1); pass(20 * time.Second); l.answer("PC-1", &r) }},
		{name: "silent", want: model.WakeUnconfirmed, after: model.WakeSent, act: func(*lan, *Memory, *testing.T) {}},
		{name: "answers under a new name", want: model.WakeReachable, after: model.WakeSent, kept: true, act: func(l *lan, _ *Memory, _ *testing.T) {
			r := record(1)
			r.Name = "RENAMED"
			pass(15 * time.Second)
			l.answer(r.Name, &r)
			l.found(r.Name)
		}},
		{name: "another computer with this name", want: model.WakeUnconfirmed, after: model.WakeSent, act: func(l *lan, _ *Memory, _ *testing.T) { r := record(3); r.Name = "PC-1"; l.answer("PC-1", &r) }},
		{name: "another computer with this address", want: model.WakeUnconfirmed, after: model.WakeSent, act: func(l *lan, _ *Memory, _ *testing.T) { r := record(1); r.ID = id(3); l.answer("PC-1", &r) }},
		{name: "another address", want: model.WakeUnconfirmed, after: model.WakeSent, act: func(l *lan, _ *Memory, _ *testing.T) {
			r := record(1)
			r.Address = "02-00-5e-10-00-ff"
			l.answer("PC-1", &r)
		}},
		{name: "switched off", want: model.WakeWrongNetwork, after: model.WakeSent, act: func(_ *lan, m *Memory, t *testing.T) { request(t, m, "network-off") }},
		{name: "other network", want: model.WakeWrongNetwork, after: model.WakeSent, act: func(l *lan, _ *Memory, _ *testing.T) {
			l.use(cafe)
			l.changed(false)
		}},
		{name: "network renamed", want: model.WakeReachable, after: model.WakeSent, kept: true, act: func(l *lan, _ *Memory, _ *testing.T) {
			renamed, r := home, record(1)
			renamed.Name = "New name"
			l.use(renamed)
			l.changed(false)
			pass(10 * time.Second)
			l.answer("PC-1", &r)
		}},
		{name: "this computer resumed", want: model.WakeReachable, after: model.WakeSent, kept: true, act: func(l *lan, _ *Memory, _ *testing.T) { l.changed(true); r := record(1); l.answer("PC-1", &r) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, m := woken(t)
				defer m.Close()
				if test.act != nil {
					l.answer("PC-1", nil)
				}
				s := request(t, m, "send", id(1))
				synctest.Wait()
				if s.Failure != "" || len(l.sent) != 1 || l.sent[0] != "home "+record(1).Address {
					t.Fatal(s, l.sent)
				}
				if test.act != nil {
					if got := result(t, m); got != test.after {
						t.Fatal(got)
					}
					test.act(l, m, t)
				}
				pass(70 * time.Second)
				s = request(t, m, "list")
				if got := s.Computers[0]; got.Wake.Result != test.want || got.Kept != test.kept || s.Computers[1].Wake != nil {
					t.Fatal(got.Wake, got.Kept)
				}
				if len(l.sent) != 1 || !slices.Equal(l.history, []string{id(1) + " " + test.want}) {
					t.Fatal(l.sent, l.history)
				}
			})
		})
	}
}

func TestWakeRefusalsAndFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, m := woken(t)
		if s := request(t, m, "send", id(9)); s.Failure == "" {
			t.Fatal(s)
		}
		l.answer("PC-1", nil)
		request(t, m, "send", id(1))
		if s := request(t, m, "send", id(1)); !strings.Contains(s.Failure, "requested less than five seconds ago") || strings.Contains(s.Failure, "woken") || len(l.sent) != 1 {
			t.Fatal(s, l.sent)
		}
		if s := request(t, m, "send", id(2)); s.Failure != "" || len(l.sent) != 2 {
			t.Fatal(s, l.sent)
		}
		// A later wake replaces the result. The earlier one still ends in the History.
		pass(5 * time.Second)
		l.sendErr = errors.New("no route")
		request(t, m, "send", id(1))
		if got := result(t, m); got != model.WakeSendFailed {
			t.Fatal(got)
		}
		pass(70 * time.Second)
		if got := result(t, m); got != model.WakeSendFailed || !slices.Contains(l.history, id(1)+" "+model.WakeUnconfirmed) || !slices.Contains(l.history, id(1)+" "+model.WakeSendFailed) {
			t.Fatal(got, l.history)
		}
		// Nothing is sent for a computer of a network that is not in use.
		l.sendErr, l.sent = nil, nil
		request(t, m, "network-off")
		if s := request(t, m, "send", id(1)); s.Failure != "" || s.Computers[0].Wake.Result != model.WakeWrongNetwork || len(l.sent) != 0 {
			t.Fatal(s, l.sent)
		}
		pass(5 * time.Second)
		request(t, m, "forget", id(1))
		if m.wakes[id(1)] != nil {
			t.Fatal("the result of a forgotten computer stays")
		}
		request(t, m, "network-on")
		// Forgetting does not permit an earlier second wake.
		l.sent = nil
		request(t, m, "send", id(2))
		request(t, m, "forget", id(2))
		l.found("PC-2")
		pass(2 * time.Second)
		if s := request(t, m, "send", id(2)); !strings.Contains(s.Failure, "five seconds") || len(l.sent) != 1 {
			t.Fatal(s, l.sent)
		}
		l.answer("PC-2", nil)
		pass(5 * time.Second)
		request(t, m, "send", id(2))
		count := len(l.history)
		m.Close()
		synctest.Wait()
		l.questions()
		pass(70 * time.Second)
		if asked := l.questions(); len(l.history) != count || len(asked) != 0 {
			t.Fatal("recorded or asked after the end", l.history, asked)
		}
	})
}

func TestPacketsAreSentBeforeTheListSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, m := woken(t) // both computers answer at once
		defer m.Close()
		l.sendTime, l.sendErr = 50*time.Millisecond, errors.New("no route")
		if s := request(t, m, "send", id(1)); s.Failure != "" || s.Computers[0].Wake.Result != model.WakeSendFailed {
			t.Fatal(s.Failure, s.Computers[0].Wake)
		}
		l.sendErr = nil
		if s := request(t, m, "send", id(2)); s.Failure != "" || s.Computers[1].Wake.Result == model.WakeSendFailed || len(l.sent) != 2 {
			t.Fatal(s.Failure, s.Computers[1].Wake, l.sent)
		}
	})
}

func TestAnswerDuringCloseChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, m := woken(t)
		l.answer("PC-1", nil)
		request(t, m, "send", id(1))
		pass(10 * time.Second)
		r := record(1)
		l.answer("PC-1", &r)
		during := func(f func()) { l.mu.Lock(); defer l.mu.Unlock(); l.asking = f }
		during(m.Close) // the answer arrives while the runtime ends
		pass(10 * time.Second)
		during(nil)
		saves := l.saves
		pass(70 * time.Second)
		if s, err := ParseState(l.saved); err != nil || s.Computers[0].Kept || l.saves != saves || len(l.history) != 0 {
			t.Fatal(s, err, l.saves, saves, l.history)
		}
	})
}
