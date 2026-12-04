// Command evalkit is the single entrypoint of the eval lab image.
//
//	evalkit ahu-sim      [-listen :8080] [-modbus :502] [-map f]... [-timeline [dev=]f]... [-advertise faultbox:1502]
//	evalkit faultbox     [-listen :8080] -route :1502=ahu-sim:502 [-route ...] [-start-mode :1502=blackhole]
//	evalkit elevator-sim [same flags as ahu-sim; two cars, units 1 and 2]
//	evalkit webhook-tap  [-listen :8080] [-proxy :8090] -upstream http://cmms-mock:8080 [-secret s]
//	evalkit faultctl     [-listen :8080] [-sim http://ahu-sim:8080]... [-faultbox url] [-tap url]
//	evalkit lint         [-map m.yaml]... [-timeline device=file]...  (default: every built-in)
//	evalkit probe        -sim http://ahu-sim:8080 -modbus faultbox:1502 [-json]
//	evalkit healthcheck  [-url http://127.0.0.1:8080/healthz]
//
// The healthcheck subcommand exists because the runtime image is distroless
// (no shell, no curl): compose uses ["CMD", "/evalkit", "healthcheck"].
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/faultbox"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/faultctl"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/lint"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/probe"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/tap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/ahu"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/elevator"
)

// Version is set at build time with -ldflags "-X main.Version=...".
var Version = "dev"

var components = []string{"ahu-sim", "elevator-sim", "faultbox", "webhook-tap", "faultctl"}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "evalkit:", err)
		os.Exit(1)
	}
}

func usage() error {
	return fmt.Errorf("usage: evalkit <%s|probe|lint|healthcheck> [flags]", strings.Join(components, "|"))
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch name, rest := args[0], args[1:]; name {
	case "healthcheck":
		return healthcheck(rest)
	case "probe":
		return runProbe(rest)
	case "ahu-sim":
		return runSim(name, ahu.Devices, rest)
	case "elevator-sim":
		return runSim(name, elevator.Devices, rest)
	case "faultbox":
		return runFaultbox(rest)
	case "webhook-tap":
		return runTap(rest)
	case "faultctl":
		return runFaultctl(rest)
	case "lint":
		return runLint(rest, os.Stdout)
	default:
		return usage()
	}
}

// serveHTTP runs h until SIGINT/SIGTERM.
func serveHTTP(name, listen string, h http.Handler, onStop func()) error {
	srv := &http.Server{Addr: listen, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		if onStop != nil {
			onStop()
		}
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("%s %s: http on %s", name, Version, listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// multiFlag collects a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// runSim serves a device set behind one Modbus endpoint (a gateway when
// there are several units). -map replaces the built-in maps; -timeline
// replaces one device's timeline, as device=file or, for a single device,
// just file.
func runSim(name string, builtin []sims.Device, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "HTTP address for /healthz, /maps, /map, /timeline, /stats, /control")
	mb := fs.String("modbus", ":502", "Modbus TCP listen address")
	var mapFiles, tlFiles multiFlag
	fs.Var(&mapFiles, "map", "device map YAML, repeatable (default: built-in set)")
	fs.Var(&tlFiles, "timeline", "timeline YAML as [device=]file, repeatable (default: built-in)")
	advertise := fs.String("advertise", "", "endpoint.address to publish in /map (default: the map's own)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	type dev struct {
		m  *devmap.Map
		tl []byte
		tn string
	}
	var devs []dev
	if len(mapFiles) > 0 {
		for _, f := range mapFiles {
			m, err := devmap.Load(f)
			if err != nil {
				return err
			}
			devs = append(devs, dev{m: m})
		}
	} else {
		for i, d := range builtin {
			m, err := devmap.Parse(d.Map, fmt.Sprintf("%s built-in map %d", name, i+1))
			if err != nil {
				return err
			}
			devs = append(devs, dev{m: m, tl: d.Timeline, tn: name + " built-in timeline for " + m.Device.ID})
		}
	}
	for _, f := range tlFiles {
		id, file, ok := strings.Cut(f, "=")
		if !ok {
			if len(devs) != 1 {
				return fmt.Errorf("-timeline %s: several devices here, use device=file", f)
			}
			id, file = devs[0].m.Device.ID, f
		}
		found := false
		for i := range devs {
			if devs[i].m.Device.ID == id {
				b, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				devs[i].tl, devs[i].tn, found = b, file, true
			}
		}
		if !found {
			return fmt.Errorf("-timeline %s: no device %q", f, id)
		}
	}
	clock := sim.WallClock() // one clock: every unit plays its timeline from the same start
	var all []*sim.Sim
	for _, d := range devs {
		if d.tl == nil {
			return fmt.Errorf("%s: no timeline for %s", name, d.m.Device.ID)
		}
		tl, err := timeline.Parse(d.tl, d.tn, sim.PointKinds(d.m))
		if err != nil {
			return err
		}
		// A sim never plays an impossible timeline: an eval run on one
		// would judge the bridge on a situation that cannot happen.
		if err := lint.Timeline(d.m, tl, d.tn); err != nil {
			return err
		}
		s, err := sim.New(d.m, tl, clock)
		if err != nil {
			return err
		}
		all = append(all, s)
		log.Printf("%s: %s unit %d, %d points, seed %d", name, d.m.Device.Site+"/"+d.m.Device.ID, d.m.Device.Unit(), len(d.m.Points), tl.Seed())
	}
	g, err := sim.NewGateway(all...)
	if err != nil {
		return err
	}
	mbs, err := g.Serve(*mb)
	if err != nil {
		return fmt.Errorf("modbus listen %s: %w", *mb, err)
	}
	log.Printf("%s: modbus on %s", name, *mb)
	return serveHTTP(name, *listen, g.Handler(name, Version, *advertise), func() { mbs.Stop() })
}

type routeFlags []faultbox.Route

func (r *routeFlags) String() string { return fmt.Sprint(*r) }
func (r *routeFlags) Set(s string) error {
	rt, err := faultbox.ParseRoute(s)
	if err != nil {
		return err
	}
	*r = append(*r, rt)
	return nil
}

func runFaultbox(args []string) error {
	fs := flag.NewFlagSet("faultbox", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "HTTP address for /healthz and /stats")
	var routes routeFlags
	fs.Var(&routes, "route", "listen=upstream, e.g. :1502=ahu-sim:502 (repeatable)")
	var startModes multiFlag
	fs.Var(&startModes, "start-mode", "route=mode applied before the first connection, e.g. :1505=blackhole (repeatable). A device that is down before the bridge starts (never-reachable, design/15 S2)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(routes) == 0 {
		return fmt.Errorf("faultbox: at least one -route is required")
	}
	box, err := faultbox.Start(routes, log.Default())
	if err != nil {
		return err
	}
	for _, sm := range startModes {
		route, mode, ok := strings.Cut(sm, "=")
		if !ok {
			box.Close()
			return fmt.Errorf("faultbox: -start-mode %q: want route=mode", sm)
		}
		if err := box.SetMode(route, faultbox.Mode(mode)); err != nil {
			box.Close()
			return fmt.Errorf("faultbox: -start-mode %q: %w", sm, err)
		}
	}
	for _, st := range box.Stats() {
		log.Printf("faultbox: %s -> %s (%s)", st.Route.Listen, st.Route.Upstream, st.Mode)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"component": "faultbox", "status": "ok", "version": Version})
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"routes": box.Stats()})
	})
	// Internal control API, driven by faultctl (the public fault API).
	// Body: {"route": ":1502" or "ahu-sim:502", "mode": "pass|reset|blackhole"}
	mux.HandleFunc("POST /control/link", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Route string        `json:"route"`
			Mode  faultbox.Mode `json:"mode"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := box.SetMode(req.Route, req.Mode); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"routes": box.Stats()})
	})
	return serveHTTP("faultbox", *listen, mux, box.Close)
}

// runFaultctl serves the public fault API (contracts/faultctl.openapi.yaml).
func runFaultctl(args []string) error {
	fs := flag.NewFlagSet("faultctl", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "HTTP address")
	var simURLs multiFlag
	fs.Var(&simURLs, "sim", "sim HTTP base, repeatable (e.g. http://ahu-sim:8080)")
	fb := fs.String("faultbox", "http://faultbox:8080", "faultbox HTTP base")
	tp := fs.String("tap", "http://webhook-tap:8080", "webhook-tap admin HTTP base")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(simURLs) == 0 {
		simURLs = multiFlag{"http://ahu-sim:8080", "http://elevator-sim:8080"}
	}
	c := faultctl.New(&faultctl.HTTPLab{Sims: simURLs, Faultbox: *fb, Tap: *tp, HTTP: &http.Client{Timeout: 10 * time.Second}})
	log.Printf("faultctl: sims %v, faultbox %s, tap %s, faults %v", simURLs, *fb, *tp, c.Names())
	return serveHTTP("faultctl", *listen, c.Handler(Version), nil)
}

func runProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	simURL := fs.String("sim", "http://127.0.0.1:8080", "sim HTTP base URL")
	mb := fs.String("modbus", "127.0.0.1:1502", "Modbus address to read through (normally faultbox)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	timeout := fs.Duration("timeout", 3*time.Second, "per-request timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	reps, err := probe.RunAll(*simURL, *mb, *timeout)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(reps)
	}
	var bad []string
	for _, rep := range reps {
		if !*asJSON {
			fmt.Printf("probe %s via %s (order %s, %d attempt(s))\n", rep.Device, rep.Modbus, rep.Order, rep.Attempts)
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "POINT\tTABLE\tADDR\tRAW\tGOT\tWANT\tOK")
			for _, r := range rep.Results {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%v\t%v\t%v\n", r.Point, r.Table, r.Address, r.Raw, r.Got, r.Want, r.OK)
			}
			tw.Flush()
		}
		if !rep.OK {
			bad = append(bad, rep.Device)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("probe: %s: at least one point differs from the scripted value", strings.Join(bad, ", "))
	}
	return nil
}

// healthcheck exits non-zero unless url answers 200. Used by compose.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	url := fs.String("url", "http://127.0.0.1:8080/healthz", "health URL to probe")
	if err := fs.Parse(args); err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(*url)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck %s: status %d", *url, resp.StatusCode)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func runTap(args []string) error {
	fs := flag.NewFlagSet("webhook-tap", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "admin HTTP address: /healthz, /deliveries, /stats")
	proxy := fs.String("proxy", ":8090", "proxy address the bridge sends webhooks to")
	upstream := fs.String("upstream", "http://cmms-mock:8080", "CMMS base URL")
	keep := fs.Int("keep", 100000, "deliveries kept in memory")
	secret := fs.String("secret", os.Getenv("TAP_WEBHOOK_SECRET"), "shared webhook secret, for the clock lens to re-sign (default $TAP_WEBHOOK_SECRET)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	u, err := url.Parse(*upstream)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("webhook-tap: -upstream %q must be an absolute URL", *upstream)
	}
	t := tap.New(u, *keep)
	t.SetSecret([]byte(*secret))
	ps := &http.Server{Addr: *proxy, Handler: t, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Printf("webhook-tap: proxy %s -> %s", *proxy, u)
		if err := ps.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("webhook-tap proxy: %v", err)
		}
	}()
	return serveHTTP("webhook-tap", *listen, t.AdminHandler(Version), func() { ps.Close() })
}

// runLint is scenario-lint: it checks timelines against the device maps
// before a run. With no flags it lints every built-in device. -map and
// -timeline work as for the sims: -timeline device=file, -map adds maps
// (a timeline's device is looked up in -map first, then the built-ins).
func runLint(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	var mapFiles, tlFiles multiFlag
	fs.Var(&mapFiles, "map", "device map YAML, repeatable (adds to the built-ins)")
	fs.Var(&tlFiles, "timeline", "device=file to lint, repeatable (default: every built-in timeline)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	maps := map[string]*devmap.Map{}
	type job struct {
		dev, name string
		tl        []byte
	}
	var jobs []job
	for _, set := range []struct {
		name string
		devs []sims.Device
	}{{"ahu-sim", ahu.Devices}, {"elevator-sim", elevator.Devices}} {
		for i, d := range set.devs {
			m, err := devmap.Parse(d.Map, fmt.Sprintf("%s built-in map %d", set.name, i+1))
			if err != nil {
				return err
			}
			maps[m.Device.ID] = m
			if len(tlFiles) == 0 {
				jobs = append(jobs, job{m.Device.ID, set.name + " built-in timeline for " + m.Device.ID, d.Timeline})
			}
		}
	}
	for _, f := range mapFiles {
		m, err := devmap.Load(f)
		if err != nil {
			return err
		}
		maps[m.Device.ID] = m
	}
	for _, f := range tlFiles {
		id, file, ok := strings.Cut(f, "=")
		if !ok {
			return fmt.Errorf("-timeline %s: want device=file", f)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		jobs = append(jobs, job{id, file, b})
	}
	failed := 0
	for _, j := range jobs {
		m := maps[j.dev]
		if m == nil {
			return fmt.Errorf("%s: no map for device %q", j.name, j.dev)
		}
		tl, err := timeline.Parse(j.tl, j.name, sim.PointKinds(m))
		if err != nil {
			return err
		}
		if err := lint.Timeline(m, tl, j.name); err != nil {
			fmt.Fprintln(out, err)
			failed++
			continue
		}
		fmt.Fprintf(out, "ok %s (%s)\n", j.name, j.dev)
	}
	if failed > 0 {
		return fmt.Errorf("scenario-lint: %d of %d timeline(s) impossible", failed, len(jobs))
	}
	return nil
}
