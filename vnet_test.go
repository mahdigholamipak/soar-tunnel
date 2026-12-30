package soar

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	mrand "math/rand"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Virtual PacketConn network: client and server run their real code over
// in-process endpoints, so end-to-end behaviour is testable on hosts where
// UDP sockets are unavailable or blocked, and loss can be injected exactly.

type vnetPacket struct {
	data []byte
	from net.Addr
}

type vnetHub struct {
	mu    sync.Mutex
	conns map[string]*vnetConn
}

func newVnetHub() *vnetHub { return &vnetHub{conns: make(map[string]*vnetConn)} }

func (h *vnetHub) endpoint(addr string) *vnetConn {
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		panic(err)
	}
	c := &vnetConn{hub: h, addr: ua, inbox: make(chan vnetPacket, 8192), done: make(chan struct{})}
	h.mu.Lock()
	h.conns[addr] = c
	h.mu.Unlock()
	return c
}

func (h *vnetHub) deliver(to net.Addr, data []byte, from net.Addr) {
	h.mu.Lock()
	c := h.conns[to.String()]
	h.mu.Unlock()
	if c == nil {
		return
	}
	select {
	case c.inbox <- vnetPacket{append([]byte(nil), data...), from}:
	case <-c.done:
	default:
	}
}

type vnetConn struct {
	hub   *vnetHub
	addr  *net.UDPAddr
	inbox chan vnetPacket
	done  chan struct{}
	once  sync.Once

	// Optional impairment on writes, set before use.
	dropRate float64
	rng      *mrand.Rand
	rngMu    sync.Mutex
}

func (c *vnetConn) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case p := <-c.inbox:
		return copy(b, p.data), p.from, nil
	case <-c.done:
		return 0, nil, net.ErrClosed
	}
}

func (c *vnetConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	select {
	case <-c.done:
		return 0, net.ErrClosed
	default:
	}
	if c.dropRate > 0 {
		c.rngMu.Lock()
		drop := c.rng.Float64() < c.dropRate
		c.rngMu.Unlock()
		if drop {
			return len(b), nil
		}
	}
	c.hub.deliver(addr, b, c.addr)
	return len(b), nil
}

func (c *vnetConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}
func (c *vnetConn) LocalAddr() net.Addr                { return c.addr }
func (c *vnetConn) SetDeadline(t time.Time) error      { return nil }
func (c *vnetConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *vnetConn) SetWriteDeadline(t time.Time) error { return nil }

// vnetEcho starts a TCP echo origin and a soar client+server pair over the
// virtual network, with the given per-direction drop rate.
func vnetEcho(t *testing.T, dropRate float64) (*Client, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()

	h := newVnetHub()
	srvPC := h.endpoint("127.0.9.1:53")
	cliPC := h.endpoint("127.0.3.1:50000")
	if dropRate > 0 {
		srvPC.dropRate, srvPC.rng = dropRate, mrand.New(mrand.NewSource(11))
		cliPC.dropRate, cliPC.rng = dropRate, mrand.New(mrand.NewSource(22))
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go Serve(ctx, srvPC, ServerConfig{
		Zone: testZone, PrivateKey: priv, Dial: (&net.Dialer{}).DialContext,
	})
	client, err := NewClient(Config{
		Zone: testZone, ServerKey: pub, Resolvers: []string{"127.0.9.1:53"}, TCP: "off",
		ListenPacket: func(ctx context.Context, network, address string) (net.PacketConn, error) {
			return cliPC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client, ln.Addr().String()
}

func vnetRoundTrip(t *testing.T, client *Client, origin string, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := client.DialContext(ctx, "tcp", origin)
	if err != nil {
		t.Fatalf("dial through tunnel: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	want := make([]byte, n)
	mrand.New(mrand.NewSource(99)).Read(want)
	go func() {
		conn.Write(want)
	}()
	got := make([]byte, n)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("read %d bytes through tunnel: %v", n, err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("corrupt byte at %d", i)
		}
	}
}

func TestVirtualNetworkEcho(t *testing.T) {
	client, origin := vnetEcho(t, 0)
	vnetRoundTrip(t, client, origin, 100<<10)
}

// 10% loss in both directions (20KB): selective retransmission must still deliver
// byte-exact data (this is the loss-recovery mechanism; there is no FEC).
func TestVirtualNetworkEchoLossy(t *testing.T) {
	client, origin := vnetEcho(t, 0.10)
	vnetRoundTrip(t, client, origin, 20<<10)
}

// The tuner must not report an FEC parity rate: FEC was removed, and a
// telemetry field claiming it would be a false claim to dashboards.
func TestTunerSnapshotHasNoFECClaim(t *testing.T) {
	snap := NewAdaptiveTuner().Snapshot()
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(b)), "fec") {
		t.Fatalf("tuner snapshot still claims FEC: %s", b)
	}
	if line := NewAdaptiveTuner().TelemetryLine(1, 1); strings.Contains(line, "fec") {
		t.Fatalf("telemetry line still claims FEC: %s", line)
	}
}
