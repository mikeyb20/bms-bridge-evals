package tap

// Transport-layer faults (design/09) and the clock lens (D-40).
//
// Rules are checked in order against each request the bridge sends; the
// first rule that matches and still has uses left acts on it:
//
//   - replay: forward the request, send Count identical copies (same
//     headers, same body, same signature) to the CMMS, then answer the
//     bridge with the CMMS's response to the original. Models a retry loop or a second
//     integration posting the same alarm. Copies are recorded with
//     injected=true, so "deliveries the bridge sent" stays countable.
//   - delay: hold the request for Delay, then forward it, even if the bridge
//     gave up waiting in the meantime. A bridge that times out and retries
//     (or sends the next event for the key) gets overtaken by the late
//     original, which is how out-of-order delivery happens on a real network.
//   - drop: answer the bridge with Status (default 503) and forward nothing.
//     Models a CMMS outage for those requests.
//
// The clock lens makes the CMMS's clock look Offset ahead of the bridge's
// without either having a clock setting (D-39, D-40). For a signed request
// it moves X-Timestamp back by Offset and re-signs it with the shared
// secret (X-Signature = hex HMAC-SHA256 over X-Timestamp + "." + body), so
// the CMMS sees a bridge running Offset slow. In every JSON response it
// moves top-level server_time forward by Offset, so the bridge sees a CMMS
// running Offset fast. Both ends see the same skew.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Rule is one transport fault.
type Rule struct {
	ID     string            `json:"id"`
	Action string            `json:"action"`          // replay | delay | drop
	Path   string            `json:"path,omitempty"`  // request path prefix; "" = any
	Match  map[string]string `json:"match,omitempty"` // top-level JSON body fields that must equal these strings
	Count  int               `json:"count,omitempty"` // replay: extra copies
	Delay  string            `json:"delay,omitempty"` // delay: hold time
	Status int               `json:"status,omitempty"`
	Times  int               `json:"times,omitempty"` // uses before the rule goes quiet; 0 = unlimited

	delay time.Duration
	hits  int
}

// RuleStats is a rule as /stats reports it.
type RuleStats struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Hits   int    `json:"hits"`
}

// Check validates a rule and fills its parsed fields.
func (r *Rule) Check() error {
	if r.ID == "" {
		return fmt.Errorf("rule: id is required")
	}
	switch r.Action {
	case "replay":
		if r.Count < 1 || r.Count > 100 {
			return fmt.Errorf("rule %s: replay count must be 1..100", r.ID)
		}
	case "delay":
		d, err := time.ParseDuration(r.Delay)
		if err != nil || d <= 0 || d > 10*time.Minute {
			return fmt.Errorf("rule %s: delay %q: want a duration in (0, 10m]", r.ID, r.Delay)
		}
		r.delay = d
	case "drop":
		if r.Status == 0 {
			r.Status = http.StatusServiceUnavailable
		}
		if r.Status < 400 || r.Status > 599 {
			return fmt.Errorf("rule %s: drop status %d: want 4xx or 5xx", r.ID, r.Status)
		}
	default:
		return fmt.Errorf("rule %s: action %q is not replay|delay|drop", r.ID, r.Action)
	}
	if r.Times < 0 {
		return fmt.Errorf("rule %s: times must be >= 0", r.ID)
	}
	return nil
}

func (r *Rule) matches(path string, body []byte) bool {
	if r.Times > 0 && r.hits >= r.Times {
		return false
	}
	if r.Path != "" && !strings.HasPrefix(path, r.Path) {
		return false
	}
	if len(r.Match) == 0 {
		return true
	}
	var top map[string]any
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	for k, want := range r.Match {
		if fmt.Sprint(top[k]) != want {
			return false
		}
	}
	return true
}

// SetRules replaces the active rules (nil clears). All are checked first.
func (t *Tap) SetRules(rules []Rule) error {
	ids := map[string]bool{}
	for i := range rules {
		if err := rules[i].Check(); err != nil {
			return err
		}
		if ids[rules[i].ID] {
			return fmt.Errorf("rule %s: duplicate id", rules[i].ID)
		}
		ids[rules[i].ID] = true
	}
	t.mu.Lock()
	t.rules = rules
	t.mu.Unlock()
	return nil
}

// pick returns a copy of the first rule that acts on this request, counting
// the hit, or nil.
func (t *Tap) pick(path string, body []byte) *Rule {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.rules {
		if t.rules[i].matches(path, body) {
			t.rules[i].hits++
			r := t.rules[i]
			return &r
		}
	}
	return nil
}

// Clock is the clock lens setting.
type Clock struct {
	Offset string `json:"offset"` // e.g. "10m" (CMMS looks 10 min ahead) or "-2m"
	offset time.Duration
}

// SetClock turns the lens on (offset != 0) or off. Re-signing needs the
// shared webhook secret, given to the tap at start.
func (t *Tap) SetClock(c Clock) error {
	d, err := time.ParseDuration(c.Offset)
	if err != nil {
		return fmt.Errorf("clock offset %q: %w", c.Offset, err)
	}
	if d != 0 && len(t.secret) == 0 {
		return fmt.Errorf("clock lens needs the webhook secret (-secret / TAP_WEBHOOK_SECRET)")
	}
	c.offset = d
	t.mu.Lock()
	t.clock = c
	t.mu.Unlock()
	return nil
}

func (t *Tap) clockOffset() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.clock.offset
}

// shiftRequest moves X-Timestamp back by off and re-signs. Unsigned
// requests pass unchanged. Returns the original timestamp, or "" if none.
func (t *Tap) shiftRequest(h http.Header, body []byte, off time.Duration) (string, error) {
	orig := h.Get("X-Timestamp")
	if off == 0 || orig == "" || h.Get("X-Signature") == "" {
		return "", nil
	}
	ts, err := time.Parse(time.RFC3339Nano, orig)
	if err != nil {
		return orig, fmt.Errorf("clock lens: X-Timestamp %q: %w", orig, err)
	}
	shifted := ts.Add(-off).UTC().Format(time.RFC3339Nano)
	h.Set("X-Timestamp", shifted)
	h.Set("X-Signature", Sign(t.secret, shifted, body))
	return orig, nil
}

// Sign is the contract's signature: hex HMAC-SHA256 over ts + "." + body.
func Sign(secret []byte, ts string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts))
	m.Write([]byte("."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// shiftServerTime moves a top-level "server_time" in a JSON object forward
// by off. Anything else is returned unchanged.
func shiftServerTime(body []byte, off time.Duration) ([]byte, bool) {
	if off == 0 {
		return body, false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return body, false
	}
	raw, ok := top["server_time"]
	if !ok {
		return body, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return body, false
	}
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return body, false
	}
	nb, _ := json.Marshal(ts.Add(off).UTC().Format(time.RFC3339Nano))
	top["server_time"] = nb
	out, err := json.Marshal(top)
	if err != nil {
		return body, false
	}
	return out, true
}
