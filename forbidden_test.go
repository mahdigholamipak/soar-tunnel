package soar

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	mrand "math/rand"
	"strings"
	"testing"
	"time"
)

// qnameOf extracts the presentation-format QNAME from a query built by appendQuery.
func qnameOf(t *testing.T, msg []byte) string {
	t.Helper()
	var labels []string
	i := hdrLen
	for {
		n := int(msg[i])
		if n == 0 {
			break
		}
		if n > maxLabel {
			t.Fatalf("label of %d chars exceeds %d", n, maxLabel)
		}
		labels = append(labels, string(msg[i+1:i+1+n]))
		i += 1 + n
	}
	return strings.Join(labels, ".")
}

func assertClean(t *testing.T, qname string, words []string) {
	t.Helper()
	lower := strings.ToLower(qname)
	dotless := strings.ReplaceAll(lower, ".", "")
	for _, w := range words {
		if strings.Contains(lower, w) || strings.Contains(dotless, w) {
			t.Fatalf("QNAME %q contains forbidden substring %q", qname, w)
		}
	}
	if len(qname) > maxName {
		t.Fatalf("QNAME of %d chars exceeds %d", len(qname), maxName)
	}
}

// No emitted query may contain a forbidden substring, in presentation or dotless form,
// and the payload must survive the round trip through the (unpatched) decoder.
func TestForbiddenSubstringProperty(t *testing.T) {
	z, err := parseZone(testZone)
	if err != nil {
		t.Fatal(err)
	}
	rng := mrand.New(mrand.NewSource(1))
	total, hyphens, poisoned := 0, 0, 0
	for _, size := range []int{34, 60, 100, 140} {
		for range 50_000 {
			payload := make([]byte, size)
			rng.Read(payload)
			if _, _, bad := findForbidden(b32Append(nil, payload), z.dotless, z.forbidden); bad {
				poisoned++
			}
			msg := appendQuery(nil, 7, payload, z, typeTXT, 1232)
			qname := qnameOf(t, msg)
			assertClean(t, qname, z.forbidden)
			hyphens += strings.Count(qname, "-")
			q, err := parseQuery(msg, z)
			if err != nil || !bytes.Equal(q.payload, payload) {
				t.Fatalf("round trip failed at size %d: err=%v equal=%v", size, err, bytes.Equal(q.payload, payload))
			}
			total++
		}
	}
	t.Logf("%d queries, %d would have been poisoned, %d hyphens inserted (%.5f/query)",
		total, poisoned, hyphens, float64(hyphens)/float64(total))
	if poisoned == 0 {
		t.Fatal("sweep never hit a forbidden substring; it proves nothing")
	}
}

// Matches crossing the encoded-label/zone boundary are broken too, including when only
// the first character of the word lies in the encoding.
func TestForbiddenAcrossZoneBoundary(t *testing.T) {
	for _, tc := range []struct{ enc, zoneText string }{
		{"abcv2r", "a.example.com"},
		{"abcv2", "ra.example.com"},
		{"abcv", "2ra.example.com"},
		{"xxv2rayy", "t.example.com"},
		{"xxtunnelyy", "t.example.com"},
		{"v2rav2ra", "t.example.com"},
	} {
		z, err := parseZone(tc.zoneText)
		if err != nil {
			t.Fatal(err)
		}
		out := breakForbidden([]byte(tc.enc), z)
		combined := string(out) + z.dotless
		for _, w := range z.forbidden {
			if strings.Contains(combined, w) {
				t.Errorf("enc %q zone %q: %q still contains %q", tc.enc, tc.zoneText, combined, w)
			}
		}
		dec, err := b32Decode(nil, out)
		want, _ := b32Decode(nil, []byte(tc.enc))
		if err != nil || !bytes.Equal(dec, want) {
			t.Errorf("enc %q: decode changed: %v", tc.enc, err)
		}
	}
	// A word entirely inside the zone cannot be fixed by encoding; input is unchanged
	// (client construction warns about this configuration instead).
	z, _ := parseZone("v2ra.example.com")
	if out := breakForbidden([]byte("abcdef"), z); string(out) != "abcdef" {
		t.Errorf("zone-internal word: got %q, want unchanged", out)
	}
	// Disabled denylist leaves even a poisoned encoding alone.
	z2, _ := parseZone(testZone)
	z2.forbidden = nil
	if out := breakForbidden([]byte("v2ra"), z2); string(out) != "v2ra" {
		t.Errorf("disabled denylist: got %q, want unchanged", out)
	}
}

// Consecutive hellos differ and are clean, even when the bare hello encoding would
// contain a forbidden substring.
func TestHelloQNameVaries(t *testing.T) {
	c := gapClient(t, Config{Resolvers: []string{"192.0.2.1:53"}, TCP: "off"})
	c.mu.Lock()
	defer c.mu.Unlock()
	eph, _ := ecdh.X25519().GenerateKey(rand.Reader)
	cs := &clientSession{eph: eph, ready: make(chan struct{})}
	seen := map[string]bool{}
	now := time.Now()
	for range 50 {
		c.sendHellosLocked(cs, now)
		for _, q := range c.pending {
			name := string(q.question)
			if seen[name] {
				t.Fatal("identical hello QNAME resent")
			}
			seen[name] = true
			assertClean(t, qnameOf(t, append(make([]byte, hdrLen), q.question...)), c.z.forbidden)
		}
		c.pending = map[uint16]*pendingQuery{}
		for _, p := range c.paths {
			p.inflight = 0
		}
		now = now.Add(helloRetry + time.Millisecond)
	}
	if len(seen) != 50 {
		t.Fatalf("saw %d distinct hellos, want 50", len(seen))
	}
}

// A hello key whose bare encoding is poisoned still produces clean, varying hellos.
func TestHelloPoisonedKeyRecovers(t *testing.T) {
	c := gapClient(t, Config{Resolvers: []string{"192.0.2.1:53"}, TCP: "off"})
	// Search random key bytes whose unpadded hello encoding contains "v2ra".
	var pub []byte
	for {
		pub = make([]byte, pubLen)
		rand.Read(pub)
		payload := append([]byte{0, 0}, pub...)
		if bytes.Contains(b32Append(nil, payload), []byte("v2ra")) {
			break
		}
	}
	// Drive helloPayload through a session whose key we then swap is not possible (the
	// key type is opaque), so exercise the same construction directly: padded variants
	// of the poisoned payload must be clean after breakForbidden and all distinct.
	seen := map[string]bool{}
	for range 100 {
		padLen := 4 + int(binary.BigEndian.Uint16(pub)%9)
		payload := append([]byte{0, 0}, pub...)
		pad := make([]byte, padLen)
		rand.Read(pad)
		payload = append(payload, pad...)
		msg := appendQuery(nil, 1, payload, c.z, typeTXT, 1232)
		qname := qnameOf(t, msg)
		assertClean(t, qname, c.z.forbidden)
		if seen[qname] {
			t.Fatal("padded hello QNAME repeated")
		}
		seen[qname] = true
		q, err := parseQuery(msg, c.z)
		if err != nil || !bytes.Equal(q.payload[:2+pubLen], payload[:2+pubLen]) {
			t.Fatal("server-side decode of padded hello changed the key bytes")
		}
	}
}

func BenchmarkAppendQueryForbiddenScan(b *testing.B) {
	z, _ := parseZone(testZone)
	payload := make([]byte, 140)
	rand.Read(payload)
	b.ReportAllocs()
	for b.Loop() {
		appendQuery(nil, 7, payload, z, typeTXT, 1232)
	}
}

func BenchmarkAppendQueryNoScan(b *testing.B) {
	z, _ := parseZone(testZone)
	z.forbidden = nil
	payload := make([]byte, 140)
	rand.Read(payload)
	b.ReportAllocs()
	for b.Loop() {
		appendQuery(nil, 7, payload, z, typeTXT, 1232)
	}
}

// sealClean is the primary defence: a poisoned encoding is re-sealed under a new pn until
// clean, so no '-' is needed even if a filter strips punctuation before matching.
func TestSealCleanResamplesUnderNewPN(t *testing.T) {
	c := gapClient(t, Config{Resolvers: []string{"192.0.2.1:53"}, TCP: "off"})
	cs := &clientSession{sid: 1}
	cs.session = newSession(true, streamConfig{StreamWindow: 1 << 16, SendBuffer: 1 << 16, MaxStreams: 4}, &packetCipher{}, &packetCipher{})
	rng := mrand.New(mrand.NewSource(7))
	poisoned, cleaned := 0, 0
	for pn := range uint64(200_000) {
		plain := make([]byte, 100)
		rng.Read(plain)
		raw := cs.seal.sealUp(cs.sid, pn, plain)
		if _, _, bad := findForbidden(b32Append(nil, raw), c.z.dotless, c.z.forbidden); !bad {
			continue
		}
		poisoned++
		newPN, out := c.sealClean(cs, pn, nil, plain)
		enc := b32Append(nil, out)
		if _, _, bad := findForbidden(enc, c.z.dotless, c.z.forbidden); bad {
			t.Fatalf("pn %d: sealClean left a forbidden substring in %q", pn, enc)
		}
		if bytes.ContainsRune(enc, '-') {
			t.Fatalf("pn %d: sealClean relied on hyphen insertion", pn)
		}
		// The re-sealed packet still opens under the same packet number.
		gotPN, opened, err := cs.open.openUp(out, func(trunc uint16) uint64 { return newPN })
		if err != nil || gotPN != newPN || !bytes.Equal(opened, plain) {
			t.Fatalf("pn %d: reopen failed err=%v gotPN=%d equal=%v", pn, err, gotPN, bytes.Equal(opened, plain))
		}
		cleaned++
		if cleaned >= 20 {
			break
		}
	}
	if poisoned == 0 {
		t.Fatal("never hit a poisoned encoding; test proves nothing")
	}
	t.Logf("%d poisoned encodings re-sealed clean under a new pn", cleaned)
}
