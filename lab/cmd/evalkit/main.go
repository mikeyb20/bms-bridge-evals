// Command evalkit is the single entrypoint of the eval lab image.
//
//	evalkit ahu-sim      [-listen :8080] [-modbus :502] [-map f] [-timeline f] [-advertise faultbox:1502]
//	evalkit faultbox     [-listen :8080] -route :1502=ahu-sim:502 [-route ...]
//	evalkit elevator-sim [same flags as ahu-sim; default -advertise from map]
//	evalkit webhook-tap  [-listen :8080] [-proxy :8090] -upstream http://cmms-mock:8080
//	evalkit faultctl     (placeholder until M-19)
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
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/probe"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/tap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/ahu"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/elevator"
)

// Version is set at build time with -ldflags "-X main.Version=...".
var Version = "dev"

var components = []string{"ahu-sim", "elevator-sim", "faultbox", "webhook-tap", "faultctl"}

var placeholders = map[string]bool{"faultctl": true}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "evalkit:", err)
		os.Exit(1)
	}
}

func usage() error {
	return fmt.Errorf("usage: evalkit <%s|probe|healthcheck> [flags]", strings.Join(components, "|"))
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
		return runSim(name, ahu.Map, ahu.Timeline, rest)
	case "elevator-sim":
		return runSim(name, elevator.Map, elevator.Timeline, rest)
	case "faultbox":
		return runFaultbox(rest)
	case "webhook-tap":
		return runTap(rest)
	default:
		if placeholders[name] {
			return runPlaceholder(name, rest)
		}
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

func runSim(name string, defMap, defTimeline []byte, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "HTTP address for /healthz, /map, /timeline, /stats")
	mb := fs.String("modbus", ":502", "Modbus TCP listen address")
	mapFile := fs.String("map", "", "device map YAML (default: built-in)")
	tlFile := fs.String("timeline", "", "timeline YAML (default: built-in normal operation)")
	advertise := fs.String("advertise", "", "endpoint.address to publish in /map (default: the map's own)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var (
		m   *devmap.Map
		err error
	)
	if *mapFile != "" {
		m, err = devmap.Load(*mapFile)
	} else {
		m, err = devmap.Parse(defMap, name+" built-in map")
	}
	if err != nil {
		return err
	}
	var tl *timeline.Timeline
	if *tlFile != "" {
		tl, err = timeline.Load(*tlFile, sim.PointKinds(m))
	} else {
		tl, err = timeline.Parse(defTimeline, name+" built-in timeline", sim.PointKinds(m))
	}
	if err != nil {
		return err
	}
	s, err := sim.New(m, tl, sim.WallClock())
	if err != nil {
		return err
	}
	mbs, err := s.Serve(*mb)
	if err != nil {
		return fmt.Errorf("modbus listen %s: %w", *mb, err)
	}
	log.Printf("%s: %s unit %d, %d points, modbus on %s, seed %d", name, m.Device.Site+"/"+m.Device.ID, m.Device.Unit(), len(m.Points), *mb, tl.Seed())
	return serveHTTP(name, *listen, s.Handler(name, Version, *advertise), func() { mbs.Stop() })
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
	for _, r := range routes {
		log.Printf("faultbox: %s -> %s (pass-through)", r.Listen, r.Upstream)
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

func runPlaceholder(name string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "HTTP listen address for /healthz")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return serveHTTP(name, *listen, placeholderMux(name), nil)
}

func placeholderMux(name string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"component": name, "status": "ok", "version": Version, "mode": "placeholder"})
	})
	return mux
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
	rep, err := probe.Run(*simURL, *mb, *timeout)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		fmt.Printf("probe %s via %s (order %s, %d attempt(s))\n", rep.Device, rep.Modbus, rep.Order, rep.Attempts)
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "POINT\tTABLE\tADDR\tRAW\tGOT\tWANT\tOK")
		for _, r := range rep.Results {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%v\t%v\t%v\n", r.Point, r.Table, r.Address, r.Raw, r.Got, r.Want, r.OK)
		}
		tw.Flush()
	}
	if !rep.OK {
		return fmt.Errorf("probe: %s: at least one point differs from the scripted value", rep.Device)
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	u, err := url.Parse(*upstream)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("webhook-tap: -upstream %q must be an absolute URL", *upstream)
	}
	t := tap.New(u, *keep)
	ps := &http.Server{Addr: *proxy, Handler: t, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Printf("webhook-tap: proxy %s -> %s", *proxy, u)
		if err := ps.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("webhook-tap proxy: %v", err)
		}
	}()
	return serveHTTP("webhook-tap", *listen, t.AdminHandler(Version), func() { ps.Close() })
}
