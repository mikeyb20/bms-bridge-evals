// Command harness runs bms-bridge eval scenarios.
//
//	harness run [-scenario name,name|all] [-seed N] [-out results] [-list]
//
// Images come from the environment, pinned by the caller:
//
//	BRIDGE_IMAGE  ghcr.io/mikeyb20/bms-bridge/bridge:sha-<12>
//	CMMS_IMAGE    ghcr.io/mikeyb20/bms-bridge/cmms-mock:sha-<12>
//	LAB_IMAGE     ghcr.io/mikeyb20/bms-bridge-evals:<tag> (or a local build)
//
// Each scenario gets its own compose project eval-<scenario>-<seed>, a fresh
// CMMS database, and its logs and API dumps in <out>/<project>/. Exit status
// is 1 if any scenario failed. There are no retries (AC-52): a failure is
// either a bridge bug or an evals bug, and the seed replays it.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/harness/internal/api"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/report"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/scenario"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/stack"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "run" {
		fmt.Fprintln(os.Stderr, "usage: harness run [-scenario all|a,b] [-seed N] [-out dir] [-list]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	which := fs.String("scenario", "all", "comma-separated scenario names, or all")
	seed := fs.Int64("seed", 1, "seed; PRs use a fixed seed, the nightly flake hunt random ones")
	out := fs.String("out", "results", "output directory")
	list := fs.Bool("list", false, "list scenarios and exit")
	root := fs.String("root", ".", "harness directory (holds sites/)")
	fs.Parse(os.Args[2:])

	if *list {
		for _, s := range scenario.All {
			fmt.Printf("%-12s %s\n", s.Name, strings.Join(s.ACs, " "))
		}
		return
	}
	var run []scenario.Scenario
	if *which == "all" {
		run = scenario.All
	} else {
		for _, n := range strings.Split(*which, ",") {
			s, ok := scenario.ByName(strings.TrimSpace(n))
			if !ok {
				fmt.Fprintf(os.Stderr, "unknown scenario %q\n", n)
				os.Exit(2)
			}
			run = append(run, s)
		}
	}
	images := map[string]string{"bridge": os.Getenv("BRIDGE_IMAGE"), "cmms": os.Getenv("CMMS_IMAGE"), "lab": os.Getenv("LAB_IMAGE")}
	for k, v := range images {
		if v == "" {
			fmt.Fprintf(os.Stderr, "%s image not set (BRIDGE_IMAGE, CMMS_IMAGE, LAB_IMAGE)\n", k)
			os.Exit(2)
		}
	}
	absRoot, _ := filepath.Abs(*root)
	absOut, _ := filepath.Abs(*out)
	started := time.Now()
	var results []report.Result
	for _, s := range run {
		r := runOne(s, *seed, absRoot, absOut, images)
		status := "PASS"
		if !r.Passed {
			status = "FAIL"
		}
		fmt.Printf("%s %s (seed %d, %s)\n", status, s.Name, *seed, r.Duration.Round(time.Second))
		if !r.Passed {
			fmt.Printf("    %s\n", strings.ReplaceAll(r.Failure, "\n", "\n    "))
		}
		results = append(results, r)
	}
	sum, err := report.Write(absOut, started, results)
	if err != nil {
		fmt.Fprintln(os.Stderr, "write report:", err)
		os.Exit(1)
	}
	fmt.Printf("%d passed, %d failed; reports in %s\n", sum.Passed, sum.Failed, absOut)
	if sum.Failed > 0 {
		os.Exit(1)
	}
}

func runOne(s scenario.Scenario, seed int64, root, out string, images map[string]string) (res report.Result) {
	start := time.Now()
	res = report.Result{Scenario: s.Name, ACs: s.ACs, Seed: seed, Images: images}
	defer func() {
		res.Duration = time.Since(start)
		if p := recover(); p != nil {
			res.Passed, res.Failure = false, fmt.Sprintf("harness panic: %v", p)
		}
	}()
	cfg := stack.Config{
		Scenario: s.Name, Seed: seed,
		LabImage: images["lab"], BridgeImage: images["bridge"], CMMSImage: images["cmms"],
		SitesDir:     filepath.Join(root, "sites", "eval"),
		SettingsFile: filepath.Join(root, "sites", "eval-bridge.yaml"),
		ScenarioDir:  filepath.Join(root, "scenarios", s.Name),
		PreflightDir: filepath.Join(root, "sites", "preflight"),
		Secret:       fmt.Sprintf("eval-secret-%d", seed),
		APIToken:     fmt.Sprintf("eval-token-%d", seed),
	}
	os.MkdirAll(cfg.ScenarioDir, 0o755)
	ev := filepath.Join(out, cfg.Project())
	os.MkdirAll(ev, 0o755)
	res.Evidence = ev

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var services []string
	if s.NoBridge {
		services = []string{"ahu-sim", "elevator-sim", "faultbox", "faultctl", "webhook-tap", "cmms-mock"}
	}
	st, err := stack.Up(ctx, cfg, ev, 3*time.Minute, services...)
	if err != nil {
		res.Failure = "stack: " + err.Error()
		return res
	}
	logf, _ := os.Create(filepath.Join(ev, "harness.log"))
	defer logf.Close()
	env := &scenario.Env{
		Seed: seed, Rand: rand.New(rand.NewSource(seed)), Stack: st,
		Timing: scenario.EvalTiming, SitesDir: cfg.SitesDir, Sims: map[string]*api.Client{},
		Log: func(f string, a ...any) {
			fmt.Fprintf(logf, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(f, a...))
		},
	}
	defer func() {
		dumpEvidence(env, ev)
		st.Down(context.Background(), ev)
	}()
	url := func(svc string) string {
		u, err := st.URL(ctx, svc)
		if err != nil {
			panic(fmt.Sprintf("port of %s: %v", svc, err))
		}
		return u
	}
	if !s.NoBridge {
		env.Bridge = api.New(url("bridge"), cfg.APIToken)
	}
	env.CMMS = api.New(url("cmms-mock"), "")
	env.Faultbox = api.New(url("faultbox"), "")
	env.Tap = api.New(url("webhook-tap"), "")
	for _, sim := range []string{"ahu-sim", "elevator-sim"} {
		env.Sims[sim] = api.New(url(sim), "")
	}
	if err := s.Run(ctx, env); err != nil {
		res.Failure = err.Error()
		return res
	}
	if err := scenario.NoWrites(ctx, env); err != nil {
		res.Failure = err.Error()
		return res
	}
	res.Passed = true
	return res
}

// dumpEvidence saves what the public APIs said at the end of the run.
func dumpEvidence(e *scenario.Env, dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	save := func(name string, c *api.Client, path string) {
		if c == nil {
			return
		}
		var v any
		if err := c.GetJSON(ctx, path, &v); err != nil {
			v = map[string]string{"error": err.Error()}
		}
		b, _ := json.MarshalIndent(v, "", "  ")
		os.WriteFile(filepath.Join(dir, name), b, 0o644)
	}
	save("bridge-status.json", e.Bridge, "/status")
	save("cmms-work-orders.json", e.CMMS, "/api/v1/work-orders?site="+scenario.Site)
	save("cmms-events.json", e.CMMS, "/api/v1/events?site="+scenario.Site)
	save("cmms-stats.json", e.CMMS, "/api/v1/stats")
	save("faultbox-stats.json", e.Faultbox, "/stats")
	save("tap-deliveries.json", e.Tap, "/deliveries")
	for name, c := range e.Sims {
		save(name+"-stats.json", c, "/stats")
	}
}
