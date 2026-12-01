package soar

import (
	"testing"
	"time"
)

// A downstream packet on a path slower than LossTimeout isn't declared lost before its ack could
// arrive, and one on a path that stopped answering still is, within maxLossTimeout.
func TestLossTimeoutFollowsTheAckRTT(t *testing.T) {
	const base = 3 * time.Second
	sent := time.Unix(100, 0)
	for _, tc := range []struct {
		name   string
		ackRTT time.Duration
		after  time.Duration
		lost   bool
	}{
		{"fast path, past base", 200 * time.Millisecond, base + time.Millisecond, true},
		{"fast path, within base", 200 * time.Millisecond, base - time.Millisecond, false},
		{"slow path, past base but within twice its RTT", 4 * time.Second, 5 * time.Second, false},
		{"slow path, past twice its RTT", 4 * time.Second, 8*time.Second + time.Millisecond, true},
		{"stalled path, past the cap", time.Minute, maxLossTimeout + time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(false, streamConfig{StreamWindow: 1 << 16, SendBuffer: 1 << 16, MaxStreams: 8}, nil, nil)
			s.ackRTT = tc.ackRTT
			s.sent[7] = &sentPkt{pn: 7, at: sent}
			s.mu.Lock()
			s.expireUnacked(sent.Add(tc.after), base)
			s.mu.Unlock()
			if _, still := s.sent[7]; still == tc.lost {
				t.Fatalf("lost=%v after %v with ackRTT %v; want lost=%v", !still, tc.after, tc.ackRTT, tc.lost)
			}
		})
	}
}
