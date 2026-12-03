package faultbox

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

// echo upstream: returns whatever it receives
func echo(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	return l.Addr().String()
}

func roundTrip(t *testing.T, addr string, payload []byte) []byte {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write(payload)
	c.(*net.TCPConn).CloseWrite()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	got, _ := io.ReadAll(c)
	return got
}

func TestPassThroughUnchangedAndCounted(t *testing.T) {
	b, err := Start([]Route{{Listen: "127.0.0.1:0", Upstream: echo(t)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	// two frames: FC 04 read input regs, FC 16 write multiple regs
	f1 := []byte{0, 1, 0, 0, 0, 6, 2, 0x04, 0, 100, 0, 2}
	f2 := []byte{0, 2, 0, 0, 0, 11, 2, 0x10, 0, 100, 0, 2, 4, 0, 1, 0, 2}
	in := append(append([]byte{}, f1...), f2...)
	if got := roundTrip(t, b.Addr(0), in); !bytes.Equal(got, in) {
		t.Fatalf("bytes changed in transit:\n got %x\nwant %x", got, in)
	}
	s := b.Stats()[0]
	if s.FramesByFC["04"] != 1 || s.FramesByFC["16"] != 1 || s.WriteFrames != 1 || s.MalformedConns != 0 {
		t.Errorf("stats: %+v", s)
	}
}

func TestMalformedForwardedRaw(t *testing.T) {
	b, err := Start([]Route{{Listen: "127.0.0.1:0", Upstream: echo(t)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	junk := []byte("GET / HTTP/1.0\r\n\r\nhello")
	if got := roundTrip(t, b.Addr(0), junk); !bytes.Equal(got, junk) {
		t.Fatalf("junk changed: %q", got)
	}
	if s := b.Stats()[0]; s.MalformedConns != 1 {
		t.Errorf("malformed: %+v", s)
	}
}

func TestDialFailureCounted(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := l.Addr().String()
	l.Close()
	b, err := Start([]Route{{Listen: "127.0.0.1:0", Upstream: dead}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	roundTrip(t, b.Addr(0), []byte{0})
	if s := b.Stats()[0]; s.DialFailures != 1 || s.ConnsTotal != 0 {
		t.Errorf("stats: %+v", s)
	}
}

func TestParseRoute(t *testing.T) {
	r, err := ParseRoute("1502=ahu-sim:502")
	if err != nil || r.Listen != ":1502" || r.Upstream != "ahu-sim:502" {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := ParseRoute("nope"); err == nil {
		t.Error("want error")
	}
}

// dialSend returns a dial error rather than failing the test: in reset mode
// faultbox accepts and sends RST at once, and the RST can land before Go's
// non-blocking connect reads SO_ERROR, so the dial itself reports
// ECONNRESET. A refused dial and a reset read are the same fault to a client.
func dialSend(t *testing.T, addr string, payload []byte, wait time.Duration) ([]byte, error) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.Write(payload)
	c.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	return buf[:n], err
}

func TestResetModeRefusesAndRecovers(t *testing.T) {
	b, err := Start([]Route{{Listen: "127.0.0.1:0", Upstream: echo(t)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	addr := b.Addr(0)
	frame := []byte{0, 1, 0, 0, 0, 6, 1, 0x03, 0, 0, 0, 1}

	// an open connection gets reset when the fault starts
	live, _ := net.Dial("tcp", addr)
	defer live.Close()
	live.Write(frame)
	live.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := live.Read(make([]byte, 64)); err != nil {
		t.Fatalf("before fault: %v", err)
	}
	if err := b.SetMode(":nope", Reset); err == nil {
		t.Error("unknown route: want error")
	}
	if err := b.SetMode(b.routes[0].r.Upstream, Reset); err != nil {
		t.Fatal(err)
	}
	live.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := live.Read(make([]byte, 64)); err == nil {
		t.Error("open connection survived reset")
	}
	if _, err := dialSend(t, addr, frame, time.Second); err == nil {
		t.Error("new connection answered during reset")
	}
	b.SetMode(b.routes[0].r.Upstream, Pass)
	got, err := dialSend(t, addr, frame, time.Second)
	if err != nil || len(got) != len(frame) {
		t.Errorf("after revert: %x %v", got, err)
	}
	s := b.Stats()[0]
	if s.ResetConns < 2 || s.Mode != Pass {
		t.Errorf("stats %+v", s)
	}
}

func TestBlackholeTimesOutAndRecovers(t *testing.T) {
	b, err := Start([]Route{{Listen: "127.0.0.1:0", Upstream: echo(t)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	addr := b.Addr(0)
	up := b.routes[0].r.Upstream
	frame := []byte{0, 1, 0, 0, 0, 6, 1, 0x03, 0, 0, 0, 1}
	b.SetMode(up, Blackhole)
	_, err = dialSend(t, addr, frame, 500*time.Millisecond)
	ne, ok := err.(net.Error)
	if !ok || !ne.Timeout() {
		t.Errorf("blackhole: want a read timeout (silence), got %v", err)
	}
	if b.Stats()[0].BlackholedConn != 1 {
		t.Errorf("stats %+v", b.Stats()[0])
	}
	b.SetMode(up, Pass)
	got, err := dialSend(t, addr, frame, time.Second)
	if err != nil || len(got) != len(frame) {
		t.Errorf("after revert: %x %v", got, err)
	}
}

func TestBlackholeSilencesOpenConnection(t *testing.T) {
	b, err := Start([]Route{{Listen: "127.0.0.1:0", Upstream: echo(t)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	up := b.routes[0].r.Upstream
	frame := []byte{0, 1, 0, 0, 0, 6, 1, 0x03, 0, 0, 0, 1}
	live, _ := net.Dial("tcp", b.Addr(0))
	defer live.Close()
	live.Write(frame)
	live.SetReadDeadline(time.Now().Add(time.Second))
	live.Read(make([]byte, 64))
	b.SetMode(up, Blackhole)
	live.Write(frame)
	live.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	_, err = live.Read(make([]byte, 64))
	if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Errorf("open conn during blackhole: want timeout, got %v", err)
	}
	b.SetMode(up, Pass) // desynced stream is closed on revert
	live.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := live.Read(make([]byte, 64)); err == nil {
		t.Error("blackholed connection should be closed on revert")
	}
}
