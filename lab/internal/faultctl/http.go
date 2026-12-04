package faultctl

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Handler serves the contract: GET/POST /faults, DELETE /faults/{id},
// GET /healthz. A lab component that fails to apply a fault is a 502: the
// fault did not happen, and the caller must not assume it did.
func (c *Controller) Handler(version string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"component": "faultctl", "status": "ok", "version": version, "faults": c.Names()})
	})
	mux.HandleFunc("GET /faults", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, c.List())
	})
	mux.HandleFunc("POST /faults", func(w http.ResponseWriter, r *http.Request) {
		var req Request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "request: "+err.Error(), http.StatusBadRequest)
			return
		}
		inst, err := c.Inject(r.Context(), req)
		var br ErrBadRequest
		switch {
		case errors.As(err, &br):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadGateway)
		default:
			writeJSON(w, http.StatusCreated, inst)
		}
	})
	mux.HandleFunc("DELETE /faults/{id}", func(w http.ResponseWriter, r *http.Request) {
		ok, err := c.Revert(r.Context(), r.PathValue("id"))
		switch {
		case !ok:
			http.Error(w, "no such fault", http.StatusNotFound)
		case err != nil:
			http.Error(w, "revert: "+err.Error(), http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
