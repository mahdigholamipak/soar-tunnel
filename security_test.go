package soar

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

// capturePC is a net.PacketConn that records writes; no sockets involved.
type capturePC struct{ writes [][]byte }

func (c *capturePC) ReadFrom(b []byte) (int, net.Addr, error) {
	return 0, nil, net.ErrClosed
}
func (c *capturePC) WriteTo(b []byte, addr net.Addr) (int, error) {
	c.writes = append(c.writes, append([]byte(nil), b...))
	return len(b), nil
}
func (c *capturePC) Close() error                       { return nil }
func (c *capturePC) LocalAddr() net.Addr                { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53} }
func (c *capturePC) SetDeadline(t time.Time) error      { return nil }
func (c *capturePC) SetReadDeadline(t time.Time) error  { return nil }
func (c *capturePC) SetWriteDeadline(t time.Time) error { return nil }

// New (uncached) hellos are rate-limited; cached retransmissions are always answered,
// so a unique-hello flood cannot lock out a real client's resolver retries.
func TestHelloRateLimitShedsNewButAnswersCached(t *testing.T) {
	pc := &capturePC{}
	s := &Server{
		pc:          pc,
		hellos:      make(map[[pubLen]byte]*helloEntry),
		helloQ:      make(chan helloJob, 256),
		helloTokens: tokenBucket{rate: 2, tokens: 2, last: time.Now()},
		rrl:         make(map[netip.Prefix]*byteBucket),
	}
	s.cfg.setDefaults()
	z, err := parseZone("t.example.com")
	if err != nil {
		t.Fatal(err)
	}
	addr := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 53000}
	hello := func(fill byte) {
		eph := make([]byte, pubLen)
		for i := range eph {
			eph[i] = fill
		}
		q := &query{txn: 1, qtype: typeTXT, edns: 1232, size: 100, z: z,
			question: appendQuery(nil, 1, append([]byte{0, 0}, eph...), z, typeTXT, 1232)[12:]}
		s.hello(q, addr, eph)
	}

	hello(1)
	hello(2)
	if len(s.helloQ) != 2 {
		t.Fatalf("first 2 hellos queued = %d, want 2", len(s.helloQ))
	}
	hello(3) // bucket empty: shed with REFUSED, not queued
	if len(s.helloQ) != 2 {
		t.Fatalf("rate-limited hello was queued; queue = %d", len(s.helloQ))
	}
	if len(pc.writes) != 1 {
		t.Fatalf("shed hello replies = %d, want 1 REFUSED", len(pc.writes))
	}

	// A cached hello is answered even with an empty bucket.
	var key [pubLen]byte
	for i := range key {
		key[i] = 9
	}
	s.hellos[key] = &helloEntry{reply: []byte("cached-reply"), at: time.Now(), sid: 7}
	hello(9)
	if len(pc.writes) != 2 {
		t.Fatalf("cached hello not answered under rate limit; writes = %d", len(pc.writes))
	}
	if len(s.helloQ) != 2 {
		t.Fatalf("cached hello consumed a queue slot; queue = %d", len(s.helloQ))
	}
}

func TestTokenBucketRefills(t *testing.T) {
	now := time.Now()
	b := tokenBucket{rate: 10, tokens: 1, last: now}
	if !b.take(now) {
		t.Fatal("first take should succeed")
	}
	if b.take(now) {
		t.Fatal("second take at same instant should fail")
	}
	if !b.take(now.Add(200 * time.Millisecond)) {
		t.Fatal("take after 200ms at 10/s should succeed")
	}
}

// Unknown frame types — including 0x10, the removed FEC frame — are malformed.
// Frames only arrive inside an authenticated packet, so this kills at most the
// sender's own session; an outsider cannot forge one.
func TestUnknownFrameRejected(t *testing.T) {
	for _, typ := range []byte{0x10, 0x20, 0x40, 0x7f, 0xff} {
		err := parseFrames([]byte{typ, 0, 0, 0}, func(f *frame) error { return nil })
		if err == nil {
			t.Fatalf("frame type %#x accepted, want errFrame", typ)
		}
	}
	// Known frames still parse.
	if err := parseFrames([]byte{frPing}, func(f *frame) error { return nil }); err != nil {
		t.Fatalf("ping frame rejected: %v", err)
	}
}
