package wake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/omry/snoozap/internal/model"
)

const (
	// Limit is the number of remembered computers.
	Limit    = 32
	networks = 32
	// MaxState limits the saved state in bytes.
	MaxState = 64 << 10
)

// Computer is one remembered computer on one network.
type Computer struct {
	Record
	Network  string    `json:"network"`
	LastSeen time.Time `json:"last_seen"`
	Kept     bool      `json:"kept"`
}

// State is machine-local. It is not part of the portable configuration.
type State struct {
	SchemaVersion int        `json:"schema_version"`
	ID            string     `json:"id"`
	Allowed       bool       `json:"allowed"`  // this computer may be woken
	Networks      []string   `json:"networks"` // networks that the user enabled
	Computers     []Computer `json:"computers"`
}

// NewState has both settings off.
func NewState() State {
	return State{SchemaVersion: 1, ID: rand.Text(), Networks: []string{}, Computers: []Computer{}}
}

func ParseState(data []byte) (State, error) {
	invalid := errors.New("invalid wake state")
	if len(data) > MaxState {
		return State{}, invalid
	}
	var s State
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || s.SchemaVersion != 1 || !validID(s.ID) || len(s.Networks) > networks || len(s.Computers) > Limit {
		return State{}, invalid
	}
	if _, err := d.Token(); err != io.EOF {
		return State{}, invalid
	}
	for i, n := range s.Networks {
		if !validNetwork(n) || slices.Contains(s.Networks[:i], n) {
			return State{}, invalid
		}
	}
	for i, c := range s.Computers {
		if !c.valid() || !validNetwork(c.Network) || find(s.Computers[:i], c.Network, c.ID) >= 0 {
			return State{}, invalid
		}
	}
	return s, nil
}

func (s State) Export() ([]byte, error) {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil || len(data) >= MaxState {
		return nil, errors.New("cannot encode wake state")
	}
	return append(data, '\n'), nil
}

func validNetwork(s string) bool { return len(s) <= 128 && validName(s[:min(len(s), 63)]) }

func find(list []Computer, network, id string) int {
	return slices.IndexFunc(list, func(c Computer) bool { return c.Network == network && c.ID == id })
}

// Outcome says what one received record did.
type Outcome int

const (
	Ignored Outcome = iota
	Updated
	Added
	AddressDiffers // the stored address stays; forgetting the entry accepts the new one
	Full           // every entry is kept
)

// Observe remembers a computer that was found on an enabled network.
func (s *State) Observe(network string, r Record, now time.Time) Outcome {
	if !r.valid() || r.ID == s.ID || !slices.Contains(s.Networks, network) {
		return Ignored
	}
	now = now.UTC().Round(0)
	if i := find(s.Computers, network, r.ID); i >= 0 {
		c := &s.Computers[i]
		if c.Address != r.Address {
			return AddressDiffers
		}
		c.Name, c.LastSeen = r.Name, now
		return Updated
	}
	if len(s.Computers) >= Limit {
		oldest := -1
		for i, c := range s.Computers {
			if !c.Kept && (oldest < 0 || c.LastSeen.Before(s.Computers[oldest].LastSeen)) {
				oldest = i
			}
		}
		if oldest < 0 {
			return Full
		}
		s.Computers = slices.Delete(s.Computers, oldest, oldest+1)
	}
	s.Computers = append(s.Computers, Computer{Record: r, Network: network, LastSeen: now})
	return Added
}

// Keep protects a computer from automatic removal.
func (s *State) Keep(id string) bool {
	known := false
	for i := range s.Computers {
		if s.Computers[i].ID == id {
			s.Computers[i].Kept, known = true, true
		}
	}
	return known
}

// Forget removes a computer on every network.
func (s *State) Forget(id string) bool {
	before := len(s.Computers)
	s.Computers = slices.DeleteFunc(s.Computers, func(c Computer) bool { return c.ID == id })
	return len(s.Computers) < before
}

// Enable changes whether wake is used on a network. Its entries stay.
func (s *State) Enable(network string, on bool) bool {
	i := slices.Index(s.Networks, network)
	switch {
	case !validNetwork(network) || on && i < 0 && len(s.Networks) >= networks:
		return false
	case on && i < 0:
		s.Networks = append(s.Networks, network)
	case !on && i >= 0:
		s.Networks = slices.Delete(s.Networks, i, i+1)
	}
	return true
}

// Network is one connected network, as seen through one adapter.
type Network struct {
	ID        string // from the operating system; it includes the adapter
	Name      string
	Interface uint32
	Address   string // physical address of the adapter
}

// Adapter is a connected physical adapter that has an IPv4 address.
type Adapter struct {
	Network
	Wired   bool
	Private bool
}

// System supplies the native operations. Found names are hints only: a cached
// name is not evidence, so every record comes from Ask, which must return only
// an answer that the computer gave after the call.
type System interface {
	Adapters() ([]Adapter, error)
	// Watch calls changed once at the start, after a network change or resume and
	// regularly, never concurrently. resumed means that the computer slept.
	Watch(changed func(resumed bool)) (stop func(), err error)
	// Announce and its stop return at once. done is called at most once, by
	// another goroutine, when the system confirmed or refused the announcement.
	Announce(n Network, r Record, done func(error)) (stop func())
	// ended is called once if the search fails by itself. It must not wait.
	Browse(n Network, found func(name string), ended func()) (stop func(), err error)
	Ask(ctx context.Context, n Network, name string) ([]string, error)
	Load() ([]byte, error) // nil when nothing was saved
	Save([]byte) error
}

// Owner adds what the runtime owner supplies to the native operations.
type Owner interface {
	System
	// Send is called with the lock of the memory, so it must not wait.
	Send(n Network, address string) error
	Record(id, result string) // one finished wake, for the History
}

// Choose returns the one adapter that wake uses: the wired one if there are more.
func Choose(list []Adapter) (Network, error) {
	if wired := slices.DeleteFunc(slices.Clone(list), func(a Adapter) bool { return !a.Wired }); len(wired) > 0 {
		list = wired
	}
	switch {
	case len(list) == 0:
		return Network{}, errors.New("No physical network adapter is connected")
	case len(list) > 1:
		return Network{}, errors.New("More than one network adapter is connected")
	case !validNetwork(list[0].ID) || !validAddress(list[0].Address):
		return Network{}, errors.New("The system did not identify this network")
	case !list[0].Private:
		return Network{}, errors.New("This network is not set as a private network")
	}
	return list[0].Network, nil
}

const (
	askTime  = 1500 * time.Millisecond
	first    = time.Second      // groups the names of one search
	interval = 10 * time.Second // limits how often found names cause work
)

// Memory finds, announces and remembers computers for the runtime owner.
type Memory struct {
	system Owner
	name   string // this computer

	mu         sync.Mutex
	state      State
	damaged    bool
	closed     bool
	unsaved    bool // only last-seen times and names wait for the next save
	network    Network
	reason     string // why wake is unavailable now
	session    int    // changes whenever finding stops
	finding    func()
	findCtx    context.Context // ends when finding stops; questions use it
	findCancel context.CancelFunc
	active     context.Context // ends when wake on this network ends
	deactivate context.CancelFunc
	wakes      map[string]*model.WakeResult // ID to its last wake
	announcing func()
	settled    chan struct{}     // closed when the announcement is confirmed or refused
	confirmed  bool              // the system announces this computer
	refused    bool              // announcing failed; the next network check tries again
	lost       bool              // finding failed; the next network check tries again
	differs    map[string]Record // ID to the last record with another address
	stopWatch  func()

	names     sync.Mutex // never held during a native call
	waiting   map[string]bool
	scheduled bool
	collected time.Time
}

// Start loads the machine-local state. Wake problems never stop the runtime.
func Start(system Owner, name string) *Memory {
	m := &Memory{system: system, name: name, state: NewState(), differs: map[string]Record{}, wakes: map[string]*model.WakeResult{}, waiting: map[string]bool{}}
	data, err := system.Load()
	if err == nil && data != nil {
		m.state, err = ParseState(data)
	}
	if err != nil {
		m.damaged, m.reason = true, "Saved wake settings cannot be read; delete wake.json to start again"
		return m
	}
	stop, err := system.Watch(m.changed)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.damaged, m.reason = true, "Network changes cannot be observed"
		m.halt()
	}
	m.stopWatch = stop
	return m
}

func (m *Memory) changed(resumed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.state.Networks) > 0 { // otherwise nothing is active, so do no work
		m.refused, m.lost = false, false
		m.refresh(resumed)
	}
}

// refresh makes finding and announcing match the settings and current network.
func (m *Memory) refresh(restart bool) {
	if m.closed || m.damaged {
		return
	}
	var network Network
	list, err := m.system.Adapters()
	if err != nil {
		err = errors.New("The network cannot be read")
	} else {
		network, err = Choose(list)
	}
	if restart || network != m.network {
		m.halt()
	}
	same := m.network
	same.Name = network.Name // Windows can rename a network
	if network != same {
		m.endWakes()
	}
	m.network, m.reason = network, ""
	if err != nil {
		m.reason = err.Error()
		return
	}
	if !slices.Contains(m.state.Networks, network.ID) {
		m.endWakes()
		m.halt()
		return
	}
	if m.active == nil {
		m.active, m.deactivate = context.WithCancel(context.Background())
	}
	if m.finding == nil && !m.lost {
		session := m.session
		m.findCtx, m.findCancel = context.WithCancel(context.Background())
		m.finding, err = m.system.Browse(network, m.found, func() { go m.searchEnded(session) })
		if err != nil {
			m.findCancel()
			m.finding, m.findCtx, m.findCancel, m.lost = nil, nil, nil, true
		}
	}
	if m.lost {
		m.reason = "Other computers cannot be found"
	}
	if !m.state.Allowed {
		m.withdraw()
	}
	if m.state.Allowed && m.announcing == nil && !m.refused {
		settled := make(chan struct{})
		m.settled = settled
		m.announcing = m.system.Announce(network, Record{ID: m.state.ID, Address: network.Address, Name: m.name}, func(err error) { m.announced(settled, err) })
	}
}

// announced records the result of the announcement that settled belongs to.
func (m *Memory) announced(settled chan struct{}, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	close(settled)
	if m.settled == settled {
		m.confirmed, m.refused = err == nil, err != nil
		if err != nil {
			m.announcing, m.settled = nil, nil
		}
	}
}
func (m *Memory) withdraw() {
	if m.announcing != nil {
		m.announcing()
	}
	m.announcing, m.settled, m.confirmed, m.refused = nil, nil, false, false
}

// searchEnded handles a search that Windows ended by itself. The next check
// starts it again.
func (m *Memory) searchEnded(session int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.closed && m.session == session {
		m.endSearch()
		m.lost, m.reason = true, "Other computers cannot be found"
	}
}

// halt stops announcing, finding and the questions that it started.
func (m *Memory) halt() {
	m.withdraw()
	m.endSearch()
	m.lost = false
}
func (m *Memory) endSearch() {
	if m.finding != nil {
		m.findCancel()
		m.finding()
	}
	m.finding, m.findCtx, m.findCancel = nil, nil, nil
	m.session++
	clear(m.differs)
}

// found accepts an untrusted name from a native callback. It never blocks.
func (m *Memory) found(name string) {
	m.names.Lock()
	defer m.names.Unlock()
	if len(m.waiting) >= Limit || !validName(name) {
		return
	}
	m.waiting[name] = true
	if !m.scheduled {
		m.scheduled = true
		time.AfterFunc(max(first, interval-time.Since(m.collected)), m.collect)
	}
}

// collect asks the found names on the network that is in use now.
func (m *Memory) collect() {
	m.names.Lock()
	names := slices.Sorted(maps.Keys(m.waiting))
	clear(m.waiting)
	m.scheduled, m.collected = false, time.Now()
	m.names.Unlock()
	m.mu.Lock()
	network, session, finding := m.network, m.session, m.findCtx
	m.mu.Unlock()
	if finding != nil {
		records := m.ask(finding, network, names)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.observe(session, records)
	}
}

// ask returns the records of the computers that answer now.
func (m *Memory) ask(ctx context.Context, network Network, names []string) []Record {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	answers := make([]*Record, len(names))
	var all sync.WaitGroup
	for i, name := range names {
		all.Go(func() {
			if text, err := m.system.Ask(ctx, network, name); err == nil {
				if r, err := ParseRecord(name, text); err == nil {
					answers[i] = &r
				}
			}
		})
	}
	all.Wait()
	var records []Record
	for _, r := range answers {
		if r != nil {
			records = append(records, *r)
		}
	}
	return records
}

func (m *Memory) observe(session int, records []Record) {
	if m.session != session || m.finding == nil {
		return
	}
	added := false
	for _, r := range records {
		// Two computers can announce one ID, so only the same one ends a difference.
		maps.DeleteFunc(m.differs, func(_ string, other Record) bool { return other.Name == r.Name })
		switch m.state.Observe(m.network.ID, r, time.Now()) {
		case Added:
			added = true
		case Updated:
			m.unsaved = true
		case AddressDiffers:
			m.differs[r.ID] = r
		}
	}
	if added {
		m.unsaved = m.save(m.state) != nil
	}
}

func (m *Memory) save(s State) error {
	data, err := s.Export()
	if err == nil {
		err = m.system.Save(data)
	}
	return err
}

// Wake performs one local request. A refusal is a Failure in the status.
func (m *Memory) Wake(ctx context.Context, r model.WakeRequest) (model.WakeStatus, error) {
	if !r.Valid() {
		return model.WakeStatus{}, model.ErrInvalidInput
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return model.WakeStatus{}, model.ErrStopped
	}
	m.refresh(false)
	failure := ""
	if r.Action != "list" {
		failure = m.change(r)
	}
	network, session, finding, settled := m.network, m.session, m.findCtx, m.settled
	var names []string
	if m.finding != nil {
		for _, c := range m.state.Computers {
			if c.Network == network.ID && !slices.Contains(names, c.Name) {
				names = append(names, c.Name)
			}
		}
	}
	m.mu.Unlock()
	// The lock is never held during a wait, so this is the time of one request.
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	if finding != nil { // halt ends the questions at once
		defer context.AfterFunc(finding, cancel)()
	}
	records := m.ask(ctx, network, names)
	if settled != nil {
		select {
		case <-settled:
		case <-ctx.Done():
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observe(session, records)
	answered := map[string]bool{}
	if m.session == session {
		for _, r := range records {
			answered[r.ID] = true
		}
	}
	status := m.status(answered)
	status.Failure = failure
	return status, nil
}

func (m *Memory) change(r model.WakeRequest) string {
	if m.damaged {
		return m.reason
	}
	if r.Action == "send" {
		return m.send(r.ID)
	}
	next := m.state
	next.Networks, next.Computers = slices.Clone(next.Networks), slices.Clone(next.Computers)
	known, name := true, ""
	switch r.Action {
	case "network-on", "network-off":
		if m.network.ID == "" {
			return m.reason
		}
		if !next.Enable(m.network.ID, r.Action == "network-on") {
			return "Too many networks use wake"
		}
	case "allow-on", "allow-off":
		next.Allowed = r.Action == "allow-on"
	case "keep":
		known = next.Keep(r.ID)
	case "forget":
		if i := find(next.Computers, m.network.ID, r.ID); i >= 0 {
			name = next.Computers[i].Name
		}
		known = next.Forget(r.ID)
	}
	if !known {
		return "No remembered computer has this ID"
	}
	if m.save(next) != nil {
		return "Wake settings cannot be saved; nothing changed"
	}
	m.state, m.unsaved = next, false
	if r.Action == "forget" {
		// Forgetting a computer does not permit an earlier second wake.
		if last := m.wakes[r.ID]; last != nil && time.Since(last.RequestedAt) >= wakeAgain {
			delete(m.wakes, r.ID)
		}
		if m.finding != nil && name != "" {
			m.found(name) // it can be found again at once
			m.found(m.differs[r.ID].Name)
			delete(m.differs, r.ID)
		}
		return ""
	}
	if r.Action == "network-on" || r.Action == "allow-on" {
		m.refused, m.lost = false, false // the user asks again
	}
	m.refresh(false)
	return ""
}

func (m *Memory) status(answered map[string]bool) model.WakeStatus {
	s := model.WakeStatus{Network: m.network.Name, Reason: m.reason, Enabled: slices.Contains(m.state.Networks, m.network.ID), Allowed: m.state.Allowed, Announced: m.confirmed, Computers: []model.WakeComputer{}}
	if s.Reason == "" && m.refused {
		s.Reason = "This computer cannot be announced"
	} else if s.Reason == "" && m.announcing != nil && !m.confirmed {
		s.Reason = "This computer is not announced yet"
	}
	kept := 0
	for _, c := range m.state.Computers {
		state := "unavailable"
		if m.finding != nil && c.Network == m.network.ID {
			state = "not-seen"
			if answered[c.ID] {
				state = "answers"
			}
		}
		computer := model.WakeComputer{ID: c.ID, Name: c.Name, Address: c.Address, State: state, LastSeen: c.LastSeen, Kept: c.Kept, Wake: m.wakes[c.ID]}
		if c.Network == m.network.ID {
			computer.OtherAddress = m.differs[c.ID].Address
		}
		if c.Kept {
			kept++
		}
		s.Computers = append(s.Computers, computer)
	}
	s.Full = kept >= Limit
	return s
}

// Close stops announcing and finding. It is safe to repeat.
func (m *Memory) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	m.endWakes()
	m.halt()
	if m.unsaved {
		_ = m.save(m.state)
	}
	if m.stopWatch != nil {
		m.stopWatch()
	}
}
