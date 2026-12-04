// Package stack brings up one isolated docker compose project per scenario
// run (design/13 harness flow): project name eval-<scenario>-<seed>, images
// pinned by the caller, every HTTP port published on a random localhost
// port and discovered with `docker compose port`.
//
// The bridge and cmms-mock are started exactly as the runtime interface
// agreed with the builder says (images, env, mounts, commands); the harness
// never reaches inside a container except through these public ports.
package stack

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"
)

//go:embed compose.tmpl
var composeTmpl string

var tmpl = template.Must(template.New("compose").Parse(composeTmpl))

// Config is one stack's inputs.
type Config struct {
	Scenario         string
	Seed             int64
	LabImage         string
	BridgeImage      string
	CMMSImage        string
	SitesDir         string // absolute; mounted at /etc/bms-bridge/sites
	SettingsFile     string // absolute; mounted at /etc/bms-bridge/bridge.yaml
	ScenarioDir      string // absolute; mounted at /scenario in the sims
	PreflightDir     string // absolute; seeded broken site dirs, mounted at /preflight
	AHUTimeline      string // file name in ScenarioDir, or "" for the built-in
	ElevatorTimeline string // file in ScenarioDir; replaces car 1 (elevator-1) timeline
	HeartbeatTimeout string // e.g. "30s"
	Secret           string
	APIToken         string
}

// Project is the compose project name.
func (c Config) Project() string {
	return "eval-" + slug(c.Scenario) + "-" + fmt.Sprint(c.Seed)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9-]+`)

func slug(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Render returns the compose file for c.
func Render(c Config) ([]byte, error) {
	for name, v := range map[string]string{"LabImage": c.LabImage, "BridgeImage": c.BridgeImage, "CMMSImage": c.CMMSImage, "SitesDir": c.SitesDir, "SettingsFile": c.SettingsFile, "ScenarioDir": c.ScenarioDir, "PreflightDir": c.PreflightDir} {
		if v == "" {
			return nil, fmt.Errorf("stack: %s is required", name)
		}
	}
	for _, p := range []string{c.SitesDir, c.SettingsFile, c.ScenarioDir, c.PreflightDir} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("stack: %q must be an absolute path", p)
		}
	}
	if c.HeartbeatTimeout == "" {
		c.HeartbeatTimeout = "30s"
	}
	var b bytes.Buffer
	err := tmpl.Execute(&b, struct {
		Config
		Project string
	}{c, c.Project()})
	return b.Bytes(), err
}

// Stack is a running compose project.
type Stack struct {
	cfg  Config
	file string
}

// Up writes the compose file into workDir and starts the project, waiting
// for every health check. services limits which services start (empty =
// all); pre-flight uses this to keep the bridge process off. On failure it
// tears the project down.
func Up(ctx context.Context, c Config, workDir string, timeout time.Duration, services ...string) (*Stack, error) {
	y, err := Render(c)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	f := filepath.Join(workDir, "compose.yaml")
	if err := os.WriteFile(f, y, 0o644); err != nil {
		return nil, err
	}
	s := &Stack{cfg: c, file: f}
	args := append([]string{"up", "-d", "--wait", "--wait-timeout", fmt.Sprint(int(timeout.Seconds()))}, services...)
	if out, err := s.compose(ctx, args...); err != nil {
		// The job log is often the only evidence a reader has (artifacts may
		// be unreachable), so put container state and each container's last
		// log lines into the error itself.
		ps, _ := s.compose(context.Background(), "ps", "-a", "--format", "{{.Service}}\t{{.State}}\t{{.Status}}")
		logs, _ := s.compose(context.Background(), "logs", "--no-color", "--tail", "15")
		s.Down(context.Background(), workDir)
		return nil, fmt.Errorf("compose up %s: %w\n%s\n-- containers --\n%s-- last log lines --\n%s",
			c.Project(), err, tail(out, 1500), ps, tail(logs, 6000))
	}
	return s, nil
}

// URL returns http://127.0.0.1:<port> for a service's container port 8080.
func (s *Stack) URL(ctx context.Context, service string) (string, error) {
	out, err := s.compose(ctx, "port", service, "8080")
	if err != nil {
		return "", err
	}
	hp := strings.TrimSpace(out)
	if i := strings.LastIndex(hp, ":"); i >= 0 {
		return "http://127.0.0.1" + hp[i:], nil
	}
	return "", fmt.Errorf("compose port %s: unexpected %q", service, hp)
}

// Exec runs a one-off command in a fresh container of service (used for
// `bridge validate`, which must not open sockets). Returns combined output
// and the exit code.
func (s *Stack) Exec(ctx context.Context, service string, args ...string) (string, int, error) {
	full := append([]string{"run", "--rm", "--no-deps", service}, args...)
	out, err := s.compose(ctx, full...)
	if ee, ok := err.(*exec.ExitError); ok {
		return out, ee.ExitCode(), nil
	}
	return out, 0, err
}

// Restart stops and starts one service (restart-mid-alarm evals).
func (s *Stack) Restart(ctx context.Context, service string) error {
	_, err := s.compose(ctx, "restart", service)
	return err
}

// Stop stops one service without removing it.
func (s *Stack) Stop(ctx context.Context, service string) error {
	_, err := s.compose(ctx, "stop", service)
	return err
}

// Start starts a stopped service.
func (s *Stack) Start(ctx context.Context, service string) error {
	_, err := s.compose(ctx, "start", service)
	return err
}

// Down collects logs into evidenceDir and removes the project and volumes.
func (s *Stack) Down(ctx context.Context, evidenceDir string) {
	if out, err := s.compose(ctx, "logs", "--no-color", "--timestamps"); err == nil {
		os.WriteFile(filepath.Join(evidenceDir, "compose.log"), []byte(out), 0o644)
	}
	s.compose(ctx, "down", "-v", "--remove-orphans", "--timeout", "5")
}

func (s *Stack) compose(ctx context.Context, args ...string) (string, error) {
	full := append([]string{"compose", "-f", s.file, "-p", s.cfg.Project()}, args...)
	cmd := exec.CommandContext(ctx, "docker", full...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return out.String(), err
		}
		return out.String(), fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
	}
	return out.String(), nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
