package mapdiff

import (
	"os"
	"strings"
	"testing"
)

func load(t *testing.T, path string) *Map {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseYAML(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The eval site files (what the bridge loads) must agree with the sims'
// own maps. This is AC-07 checked offline; the harness repeats it at run
// time against each sim's live /map.
func TestEvalSitesAgreeWithSimMaps(t *testing.T) {
	pairs := map[string]string{
		"../../../lab/sims/ahu/map.yaml":        "../../sites/eval/ahu-1.yaml",
		"../../../lab/sims/elevator/map.yaml":   "../../sites/eval/elevator-1.yaml",
		"../../../lab/sims/elevator/map-2.yaml": "../../sites/eval/elevator-2.yaml",
	}
	for sim, site := range pairs {
		if d := Diff(load(t, sim), load(t, site)); len(d) > 0 {
			t.Errorf("%s vs %s:\n  %s", sim, site, strings.Join(d, "\n  "))
		}
	}
}

// The diff must catch each class of disagreement.
func TestDiffCatches(t *testing.T) {
	base, _ := os.ReadFile("../../sites/eval/ahu-1.yaml")
	sim := load(t, "../../../lab/sims/ahu/map.yaml")
	cases := map[string][2]string{
		"address off by one (40001 habit)": {"address: 100, type: float32}\n    units: degC", "address: 101, type: float32}\n    units: degC"},
		"word order":                       {"word_order: big", "word_order: little"},
		"unit id":                          {"unit_id: 2", "unit_id: 1"},
		"scale":                            {"scale: 0.1", "scale: 0.01"},
		"invert":                           {"invert: true", "invert: false"},
		"type":                             {"type: int16}", "type: uint16}"},
		"missing point":                    {"  - id: sat_sp\n", "  - id: sat_sp_x\n"},
	}
	for name, c := range cases {
		src := strings.Replace(string(base), c[0], c[1], 1)
		if src == string(base) {
			t.Fatalf("%s: replacement didn't apply", name)
		}
		m, err := ParseYAML([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(Diff(sim, m)) == 0 {
			t.Errorf("%s: not caught", name)
		}
	}
	elev := load(t, "../../../lab/sims/elevator/map.yaml")
	eb, _ := os.ReadFile("../../sites/eval/elevator-1.yaml")
	m, _ := ParseYAML([]byte(strings.Replace(string(eb), `"2": fire_phase_1`, `"2": fire_phase_2`, 1)))
	if len(Diff(elev, m)) == 0 {
		t.Error("enum label mismatch not caught")
	}
	for name, c := range map[string][2]string{
		"endpoint id (breaks the S2 rollup)": {"id: elevator-gw,", "id: elevator-1,"},
		"link_health kind":                   {"kind: bit}", "kind: counter, timeout: 5s}"},
		"link_health missing":                {"link_health: {point: gw_ctrl_comm_ok, kind: bit}\n", ""},
	} {
		src := strings.Replace(string(eb), c[0], c[1], 1)
		if src == string(eb) {
			t.Fatalf("%s: replacement didn't apply", name)
		}
		m, err := ParseYAML([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(Diff(elev, m)) == 0 {
			t.Errorf("%s: not caught", name)
		}
	}
}
