// Package report writes scenario results as JUnit XML (for CI annotations)
// and a JSON summary (for people and the nightly flake hunt). Pass/fail
// only, no scores (design/13).
package report

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"time"
)

// Result is one scenario run.
type Result struct {
	Scenario string            `json:"scenario"`
	ACs      []string          `json:"acs"`
	Seed     int64             `json:"seed"`
	Passed   bool              `json:"passed"`
	Failure  string            `json:"failure,omitempty"`
	Duration time.Duration     `json:"duration_ns"`
	Evidence string            `json:"evidence_dir,omitempty"`
	Images   map[string]string `json:"images,omitempty"`
}

// Summary is the JSON file.
type Summary struct {
	StartedAt time.Time `json:"started_at"`
	Passed    int       `json:"passed"`
	Failed    int       `json:"failed"`
	Results   []Result  `json:"results"`
}

type junitSuite struct {
	XMLName  xml.Name    `xml:"testsuite"`
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Time     float64     `xml:"time,attr"`
	Cases    []junitCase `xml:"testcase"`
}

type junitCase struct {
	Name      string        `xml:"name,attr"`
	Classname string        `xml:"classname,attr"`
	Time      float64       `xml:"time,attr"`
	Failure   *junitFailure `xml:"failure,omitempty"`
}

type junitFailure struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}

// Write writes junit.xml and summary.json into dir.
func Write(dir string, started time.Time, results []Result) (Summary, error) {
	s := Summary{StartedAt: started.UTC(), Results: results}
	suite := junitSuite{Name: "bms-bridge-evals"}
	for _, r := range results {
		c := junitCase{Name: r.Scenario, Classname: "evals." + acList(r.ACs), Time: r.Duration.Seconds()}
		if r.Passed {
			s.Passed++
		} else {
			s.Failed++
			suite.Failures++
			c.Failure = &junitFailure{Message: firstLine(r.Failure), Body: r.Failure}
		}
		suite.Tests++
		suite.Time += c.Time
		suite.Cases = append(suite.Cases, c)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return s, err
	}
	x, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return s, err
	}
	if err := os.WriteFile(filepath.Join(dir, "junit.xml"), append([]byte(xml.Header), x...), 0o644); err != nil {
		return s, err
	}
	j, _ := json.MarshalIndent(s, "", "  ")
	return s, os.WriteFile(filepath.Join(dir, "summary.json"), j, 0o644)
}

func acList(acs []string) string {
	out := ""
	for i, a := range acs {
		if i > 0 {
			out += "_"
		}
		out += a
	}
	if out == "" {
		return "none"
	}
	return out
}

func firstLine(s string) string {
	for i, c := range s {
		if c == '\n' {
			return s[:i]
		}
	}
	return s
}
