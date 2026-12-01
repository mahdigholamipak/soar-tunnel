package soar

import (
	"testing"
	"time"
)

// A resolver slower than the initial rto still carries the tunnel: its answers arrive after
// their queries expired, and the client learns the path's round trip from them rather than
// writing every query off as lost. Answers here take 1.4 to 1.8 s against a first rto of 1 s.
func TestSlowResolverLearnsItsRoundTrip(t *testing.T) {
	srv, pub := startServer(t)
	res := lossyForwarder(t, srv, 0, 700*time.Millisecond, 200*time.Millisecond)
	c, err := NewClient(Config{Zone: testZone, ServerKey: pub, Resolvers: []string{res}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	origin := startOrigin(t)
	if d := fetch(t, c, origin, 4000); d > 45*time.Second {
		t.Fatalf("4 KB took %v", d)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var srtt time.Duration
	for _, p := range c.paths {
		if p.hasRTT && p.tcp == nil {
			srtt = p.srtt
		}
	}
	if srtt < time.Second {
		t.Fatalf("the path's srtt is %v; it should have learned a round trip over 1 s", srtt)
	}
}
