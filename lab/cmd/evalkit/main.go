// Command evalkit is the single entrypoint of the eval lab image.
//
//	evalkit <component> [-listen :8080]
//	evalkit healthcheck [-url http://127.0.0.1:8080/healthz]
//
// The healthcheck subcommand exists because the runtime image is distroless
// (no shell, no curl): compose uses ["CMD", "/evalkit", "healthcheck"].
//
// Components: ahu-sim, elevator-sim, faultbox, webhook-tap, faultctl.
// At v0.0.1 each one is a placeholder that serves GET /healthz only.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// Version is set at build time with -ldflags "-X main.Version=...".
var Version = "dev"

var components = []string{"ahu-sim", "elevator-sim", "faultbox", "webhook-tap", "faultctl"}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "evalkit:", err)
		os.Exit(2)
	}
}

func run(args []string) error {
	if len(args) > 0 && args[0] == "healthcheck" {
		return healthcheck(args[1:])
	}
	if len(args) == 0 || !known(args[0]) {
		return fmt.Errorf("usage: evalkit <%s> [-listen :8080]", join(components))
	}
	name := args[0]
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "HTTP listen address for /healthz")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           newMux(name),
		ReadHeaderTimeout: 5 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Printf("%s %s (placeholder) listening on %s", name, Version, *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func newMux(name string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"component": name,
			"status":    "ok",
			"version":   Version,
			"mode":      "placeholder",
		})
	})
	return mux
}

func known(name string) bool {
	for _, c := range components {
		if c == name {
			return true
		}
	}
	return false
}

func join(xs []string) string {
	s := ""
	for i, x := range xs {
		if i > 0 {
			s += "|"
		}
		s += x
	}
	return s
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
