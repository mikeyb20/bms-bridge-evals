// Package probe reads every point a sim publishes, over real Modbus TCP
// (normally through faultbox), decodes it with the eval-side reference
// codec, and compares it with what the sim's timeline says it should be.
//
// It proves the sim and faultbox chain before any bridge is involved
// (M-03), and it is the template for the decode-vector eval (AC-05).
//
// Consistent snapshot: the probe takes the sim's /timeline before and after
// the Modbus reads. If the two snapshots differ, a scripted change happened
// mid-read and the comparison would be meaningless, so it reads again (at
// most 5 times). This is a snapshot protocol, not retry-until-green: a value
// mismatch inside a stable window fails immediately.
package probe

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/codec"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
)

// Result is one point's comparison.
type Result struct {
	Point   string `json:"point"`
	Table   string `json:"table"`
	Address int    `json:"address"`
	Raw     string `json:"raw"`
	Got     any    `json:"got"`
	Want    any    `json:"want"`
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

// Report is the whole probe run.
type Report struct {
	Device   string   `json:"device"`
	Modbus   string   `json:"modbus"`
	Order    string   `json:"order"`
	Attempts int      `json:"attempts"`
	Results  []Result `json:"results"`
	OK       bool     `json:"ok"`
}

// Run probes the only device of simURL (e.g. http://ahu-sim:8080) through
// modbusAddr (e.g. faultbox:1502).
func Run(simURL, modbusAddr string, timeout time.Duration) (*Report, error) {
	return RunDevice(simURL, "", modbusAddr, timeout)
}

// RunAll probes every device the sim serves (each unit behind a gateway).
func RunAll(simURL, modbusAddr string, timeout time.Duration) ([]*Report, error) {
	var maps []devmap.Map
	if err := getJSON(&http.Client{Timeout: timeout}, simURL+"/maps", &maps); err != nil {
		return nil, err
	}
	var out []*Report
	for _, m := range maps {
		r, err := RunDevice(simURL, m.Device.ID, modbusAddr, timeout)
		if err != nil {
			return out, fmt.Errorf("%s: %w", m.Device.ID, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// RunDevice probes one device ("" = the sim's only device).
func RunDevice(simURL, device, modbusAddr string, timeout time.Duration) (*Report, error) {
	hc := &http.Client{Timeout: timeout}
	q := ""
	if device != "" {
		q = "?device=" + url.QueryEscape(device)
	}
	var m devmap.Map
	if err := getJSON(hc, simURL+"/map"+q, &m); err != nil {
		return nil, err
	}
	if err := m.Check(); err != nil {
		return nil, fmt.Errorf("sim /map: %w", err)
	}
	cl, err := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + modbusAddr, Timeout: timeout})
	if err != nil {
		return nil, err
	}
	if err := cl.Open(); err != nil {
		return nil, fmt.Errorf("modbus connect %s: %w", modbusAddr, err)
	}
	defer cl.Close()
	if err := cl.SetUnitId(m.Device.Unit()); err != nil {
		return nil, err
	}
	order := codec.OrderOf(m.Device.Encoding)
	rep := &Report{Device: m.Device.Site + "/" + m.Device.ID, Modbus: modbusAddr, Order: order.String()}

	for attempt := 1; attempt <= 5; attempt++ {
		rep.Attempts = attempt
		var before, after sim.Snapshot
		if err := getJSON(hc, simURL+"/timeline"+q, &before); err != nil {
			return nil, err
		}
		raws := map[string]any{}
		for _, p := range m.Points {
			r, err := read(cl, p)
			if err != nil {
				return nil, fmt.Errorf("read %s (%s %d): %w", p.ID, p.Source.Table, p.Source.Address, err)
			}
			raws[p.ID] = r
		}
		if err := getJSON(hc, simURL+"/timeline"+q, &after); err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(before.Values, after.Values) {
			continue // scripted change mid-read; take a fresh snapshot
		}
		rep.Results, rep.OK = compare(m, order, raws, before.Values)
		return rep, nil
	}
	return nil, fmt.Errorf("timeline kept changing during 5 read windows; can't get a stable snapshot")
}

func read(cl *modbus.ModbusClient, p devmap.Point) (any, error) {
	a := uint16(p.Source.Address)
	switch p.Source.Table {
	case "coil":
		return cl.ReadCoil(a)
	case "discrete":
		return cl.ReadDiscreteInput(a)
	case "holding":
		return cl.ReadRegisters(a, uint16(p.Regs()), modbus.HOLDING_REGISTER)
	case "input":
		return cl.ReadRegisters(a, uint16(p.Regs()), modbus.INPUT_REGISTER)
	}
	return nil, fmt.Errorf("table %q", p.Source.Table)
}

func compare(m devmap.Map, o codec.Order, raws map[string]any, want map[string]any) ([]Result, bool) {
	allOK := true
	var out []Result
	for _, p := range m.Points {
		r := Result{Point: p.ID, Table: p.Source.Table, Address: p.Source.Address, Want: want[p.ID]}
		switch raw := raws[p.ID].(type) {
		case bool:
			got := codec.DecodeBool(p, raw)
			r.Raw = fmt.Sprint(raw)
			r.Got = got
			w, ok := want[p.ID].(bool)
			r.OK = ok && w == got
		case []uint16:
			r.Raw = fmt.Sprintf("%04x", raw)
			got, err := codec.Decode(p, o, raw)
			if err != nil {
				r.Problem = err.Error()
				break
			}
			r.Got = jsonNum(got)
			switch w := want[p.ID].(type) {
			case float64:
				r.OK = math.Abs(got-w) <= codec.Quantum(p, w)/2+1e-9
			case string:
				r.OK = w == "NaN" && math.IsNaN(got)
			}
		}
		if !r.OK && r.Problem == "" {
			r.Problem = "decoded value differs from the scripted value"
		}
		allOK = allOK && r.OK
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Point < out[j].Point })
	return out, allOK
}

func jsonNum(v float64) any {
	if math.IsNaN(v) {
		return "NaN"
	}
	return v
}

func getJSON(hc *http.Client, url string, v any) error {
	resp, err := hc.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s: %d %s", url, resp.StatusCode, b)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}
