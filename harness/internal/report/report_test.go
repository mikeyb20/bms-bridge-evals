package report

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	s, err := Write(dir, time.Now(), []Result{
		{Scenario: "link-drop", ACs: []string{"AC-25"}, Seed: 1, Passed: true, Duration: time.Second},
		{Scenario: "no-write", ACs: []string{"AC-01"}, Seed: 1, Failure: "AC-01: faultbox saw 1 write frame\nFC 06 on :1502", Duration: 2 * time.Second},
	})
	if err != nil || s.Passed != 1 || s.Failed != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "junit.xml"))
	var suite junitSuite
	if err := xml.Unmarshal(b[len(xml.Header):], &suite); err != nil {
		t.Fatal(err)
	}
	if suite.Tests != 2 || suite.Failures != 1 || suite.Cases[1].Failure.Message != "AC-01: faultbox saw 1 write frame" {
		t.Errorf("%+v", suite)
	}
	j, _ := os.ReadFile(filepath.Join(dir, "summary.json"))
	if !strings.Contains(string(j), `"seed": 1`) {
		t.Errorf("summary missing seed: %s", j)
	}
}
