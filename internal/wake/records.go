// Package wake finds and remembers other SnooZap computers on networks that the
// user enabled. It opens no socket: the operating system does the discovery.
package wake

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Service is the version-1 DNS-SD service type.
const Service = "_snoozap-wake._udp"

// Record is what one computer announces. Every received value is untrusted.
type Record struct {
	ID      string `json:"id"`
	Address string `json:"address"` // physical address, as 02-00-5e-10-00-01
	Name    string `json:"name"`
}

// Text returns the three announced entries.
func (r Record) Text() []string { return []string{"v=1", "id=" + r.ID, "mac=" + r.Address} }

// ParseRecord accepts a complete version-1 record of "key=value" entries.
// It ignores unknown keys and refuses a repeated known key.
func ParseRecord(name string, text []string) (Record, error) {
	invalid := errors.New("unsupported or invalid wake record")
	known := map[string]string{}
	for _, entry := range text {
		key, value, _ := strings.Cut(entry, "=")
		switch key = strings.ToLower(key); key {
		case "v", "id", "mac":
			if _, repeated := known[key]; repeated {
				return Record{}, invalid
			}
			known[key] = value
		}
	}
	r := Record{ID: known["id"], Address: strings.ToLower(known["mac"]), Name: name}
	if known["v"] != "1" || !r.valid() {
		return Record{}, invalid
	}
	return r, nil
}

func (r Record) valid() bool { return validID(r.ID) && validAddress(r.Address) && validName(r.Name) }

// An ID is the 26-character text of crypto/rand.Text.
func validID(s string) bool {
	return len(s) == 26 && !strings.ContainsFunc(s, func(c rune) bool { return (c < 'A' || c > 'Z') && (c < '2' || c > '7') })
}

func validAddress(s string) bool {
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	// A group address, which includes broadcast, never names one computer.
	return err == nil && len(s) == 17 && len(b) == 6 && s == FormatAddress(b) && b[0]&1 == 0 && string(b) != "\x00\x00\x00\x00\x00\x00"
}

// FormatAddress writes a physical address as 02-00-5e-10-00-01.
func FormatAddress(b []byte) string {
	parts := make([]string, len(b))
	for i := range b {
		parts[i] = hex.EncodeToString(b[i : i+1])
	}
	return strings.Join(parts, "-")
}

// A DNS label holds at most 63 bytes.
func validName(s string) bool {
	return s != "" && len(s) <= 63 && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
