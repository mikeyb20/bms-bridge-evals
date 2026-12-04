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
