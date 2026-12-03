// Package faultbox is a Modbus-aware TCP proxy that sits between the bridge
// and the sims. In M-03 it is a transparent pass-through; later milestones
// add faults (reset, blackhole, word-order swap) at this layer because that
// is where field faults live: the network between a BAS and a gateway.
//
// Even as a pass-through it watches the traffic, because two evals need an
// independent witness on the wire:
//   - AC-01: count every request by function code, so a single write
//     (FC 05, 06, 15, 16, and also 22, 23) anywhere in a run is caught
//   - AC-02: track concurrent connections per route, to check max_conns
//
// Client-to-server bytes are parsed as Modbus TCP frames (MBAP header +
// PDU) and forwarded frame by frame. If a frame header is malformed the
// connection is counted and then forwarded as raw bytes, so faultbox never
// changes what a broken client sends. Server-to-client bytes are copied
// unparsed.
package faultbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Route forwards one listen address to one upstream.
type Route struct {
	Listen   string `json:"listen"`
	Upstream string `json:"upstream"`
}

// ParseRoute parses "listen=upstream", e.g. ":1502=ahu-sim:502".
func ParseRoute(s string) (Route, error) {
	l, u, ok := strings.Cut(s, "=")
	if !ok || l == "" || u == "" {
		return Route{}, fmt.Errorf("route %q: want listen=upstream, e.g. :1502=ahu-sim:502", s)
	}
	if !strings.Contains(l, ":") {
		l = ":" + l
	}
	return Route{Listen: l, Upstream: u}, nil
}

// RouteStats is the per-route counters served at GET /stats.
type RouteStats struct {
	Route
	ConnsActive    int64            `json:"conns_active"`
	ConnsMax       int64            `json:"conns_max"`
	ConnsTotal     int64            `json:"conns_total"`
	DialFailures   int64            `json:"dial_failures"`
	FramesByFC     map[string]int64 `json:"frames_by_fc"`
	WriteFrames    int64            `json:"write_frames"`
	MalformedConns int64            `json:"malformed_conns"`
}

// WriteFCs are the Modbus function codes that change device state.
var WriteFCs = map[byte]bool{0x05: true, 0x06: true, 0x0F: true, 0x10: true, 0x16: true, 0x17: true}

type route struct {
	r  Route
	ln net.Listener

	mu sync.Mutex
	st RouteStats
}

// Box is a running faultbox.
type Box struct {
	routes []*route
	wg     sync.WaitGroup
	log    *log.Logger
}

// Start listens on every route.
func Start(routes []Route, logger *log.Logger) (*Box, error) {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	b := &Box{log: logger}
	for _, r := range routes {
		ln, err := net.Listen("tcp", r.Listen)
		if err != nil {
			b.Close()
			return nil, fmt.Errorf("faultbox listen %s: %w", r.Listen, err)
		}
		rt := &route{r: r, ln: ln, st: RouteStats{Route: r, FramesByFC: map[string]int64{}}}
		rt.st.Listen = ln.Addr().String()
		b.routes = append(b.routes, rt)
		b.wg.Add(1)
		go b.accept(rt)
	}
	return b, nil
}

// Addr returns route i's actual listen address (useful with ":0").
func (b *Box) Addr(i int) string { return b.routes[i].ln.Addr().String() }

// Close stops listening. Open connections end when either side closes.
func (b *Box) Close() {
	for _, r := range b.routes {
		r.ln.Close()
	}
	b.wg.Wait()
}

// Stats returns a copy of every route's counters.
func (b *Box) Stats() []RouteStats {
	out := make([]RouteStats, 0, len(b.routes))
	for _, r := range b.routes {
		r.mu.Lock()
		s := r.st
		s.FramesByFC = make(map[string]int64, len(r.st.FramesByFC))
		for k, v := range r.st.FramesByFC {
			s.FramesByFC[k] = v
		}
		r.mu.Unlock()
		out = append(out, s)
	}
	return out
}

func (b *Box) accept(rt *route) {
	defer b.wg.Done()
	for {
		c, err := rt.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			b.log.Printf("faultbox %s: accept: %v", rt.r.Listen, err)
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go b.handle(rt, c)
	}
}

func (b *Box) handle(rt *route, client net.Conn) {
	defer client.Close()
	up, err := net.DialTimeout("tcp", rt.r.Upstream, 3*time.Second)
	if err != nil {
		rt.mu.Lock()
		rt.st.DialFailures++
		rt.mu.Unlock()
		b.log.Printf("faultbox %s: dial %s: %v", rt.r.Listen, rt.r.Upstream, err)
		return
	}
	defer up.Close()

	rt.mu.Lock()
	rt.st.ConnsActive++
	rt.st.ConnsTotal++
	if rt.st.ConnsActive > rt.st.ConnsMax {
		rt.st.ConnsMax = rt.st.ConnsActive
	}
	rt.mu.Unlock()
	defer func() {
		rt.mu.Lock()
		rt.st.ConnsActive--
		rt.mu.Unlock()
	}()

	done := make(chan struct{}, 2)
	go func() { // server -> client: raw copy
		io.Copy(client, up)
		closeWrite(client)
		done <- struct{}{}
	}()
	go func() { // client -> server: frame aware
		b.forwardFrames(rt, client, up)
		closeWrite(up)
		done <- struct{}{}
	}()
	<-done
	<-done
}

// forwardFrames copies Modbus TCP frames from src to dst, counting each by
// function code. MBAP header: transaction id (2), protocol id (2, must be
// 0), length (2, counts unit id + PDU, 2..254), unit id (1). PDU byte 0 is
// the function code.
func (b *Box) forwardFrames(rt *route, src io.Reader, dst io.Writer) {
	hdr := make([]byte, 7)
	for {
		if _, err := io.ReadFull(src, hdr); err != nil {
			if err == io.ErrUnexpectedEOF {
				dst.Write(hdr) // pass partial bytes on unchanged
			}
			return
		}
		proto := binary.BigEndian.Uint16(hdr[2:4])
		length := int(binary.BigEndian.Uint16(hdr[4:6]))
		if proto != 0 || length < 2 || length > 254 {
			rt.mu.Lock()
			rt.st.MalformedConns++
			rt.mu.Unlock()
			if _, err := dst.Write(hdr); err != nil {
				return
			}
			io.Copy(dst, src)
			return
		}
		frame := make([]byte, 7+length-1)
		copy(frame, hdr)
		if _, err := io.ReadFull(src, frame[7:]); err != nil {
			dst.Write(frame)
			return
		}
		fc := frame[7]
		rt.mu.Lock()
		rt.st.FramesByFC[fcKey(fc)]++
		if WriteFCs[fc] {
			rt.st.WriteFrames++
		}
		rt.mu.Unlock()
		if _, err := dst.Write(frame); err != nil {
			return
		}
	}
}

func fcKey(fc byte) string {
	s := strconv.Itoa(int(fc))
	if len(s) == 1 {
		s = "0" + s
	}
	return s
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		tc.CloseWrite()
		return
	}
	c.Close()
}
