#!/usr/bin/env python3
"""DNS keyword-filter canary / قناری تست فیلتر کلمه‌ای DNS

EN: Probes ONE resolver you specify, under ONE zone you specify (use a zone
you control), with three length-matched classes of random TXT queries:
  control : random label, no keyword
  v2ra    : random label with "v2ra" embedded
  v2-ra   : same, but with "v2-ra" embedded (hyphen inside the keyword)
It measures drop/refusal rates per class and reports whether the resolver
appears to strip '-' before keyword matching:
  - v2ra dropped, v2-ra fine   -> filter matches literally; '-' breaks it
  - both dropped               -> filter strips '-' (normalizes) before matching
  - neither dropped            -> no keyword filtering observed on this path
Queries are interleaved in random order and rate-limited (default 5/s,
hard cap 20/s). Nothing is hardcoded: resolver and zone are required args.

FA: یک ریزالور و یک زون را که خودتان مشخص می‌کنید (زونی که دست خودتان است)
با سه دسته کوئری TXT تصادفیِ هم‌طول تست می‌کند: کنترل (بدون کلمه)، v2ra و
v2-ra. نرخ افت/رد هر دسته را می‌سنجد و می‌گوید آیا فیلتر قبل از تطبیق،
'-' را حذف می‌کند یا نه. کوئری‌ها درهم و با سقف نرخ ارسال می‌شوند.

Example / مثال:
  python3 dns-filter-canary.py --resolver 203.0.113.53 --zone t.example.com
  python3 dns-filter-canary.py --resolver 203.0.113.53:53 --zone t.example.com --count 100 --rate 5
"""
import argparse
import math
import random
import socket
import struct
import sys
import time

ALPHABET = "abcdefghijklmnopqrstuvwxyz234567"  # base32, like tunnel QNAMEs
CLASSES = ("control", "v2ra", "v2-ra")
MAX_COUNT = 300
MAX_RATE = 20.0


def build_query(txn, qname, qtype=16):  # TXT
    flags = 0x0100  # RD
    header = struct.pack(">HHHHHH", txn, flags, 1, 0, 0, 1)
    question = b""
    for label in qname.rstrip(".").split("."):
        question += bytes([len(label)]) + label.encode()
    question += b"\x00" + struct.pack(">HH", qtype, 1)
    # EDNS OPT: root, type 41, UDP size 1232, ttl 0, rdlen 0
    opt = b"\x00" + struct.pack(">HHIH", 41, 1232, 0, 0)
    return header + question + opt


def parse_response(msg, txn):
    """Return (rcode, ancount) or None if not a matching response."""
    if len(msg) < 12:
        return None
    rtxn, flags, _qd, an, _ns, _ar = struct.unpack(">HHHHHH", msg[:12])
    if rtxn != txn or not flags & 0x8000:
        return None
    return flags & 0x000F, an


def make_label(cls, rng, total=48):
    """Random base32 label of fixed length; keyword embedded for test classes."""
    label = [rng.choice(ALPHABET) for _ in range(total)]
    if cls == "control":
        # Make sure the control really is clean.
        s = "".join(label)
        while "v2ra" in s or "tunnel" in s:
            label = [rng.choice(ALPHABET) for _ in range(total)]
            s = "".join(label)
        return s
    token = cls  # "v2ra" or "v2-ra"
    off = rng.randrange(4, total - len(token) - 4)
    label[off:off + len(token)] = list(token)
    return "".join(label)


def classify(result):
    """result: (rcode, ancount) or None (timeout). -> 'ok' or 'blocked'."""
    if result is None:
        return "blocked"  # dropped / no answer
    rcode, _an = result
    # NOERROR (even NODATA/NXDOMAIN from a real authoritative) means the query
    # got through; REFUSED/SERVFAIL from the resolver means it did not.
    # NXDOMAIN is ambiguous (filter or authoritative) -> count as blocked only
    # relative to control, which shares the same zone and randomness.
    return "ok" if rcode == 0 else "blocked"


def run_probe(transport, zone, count=60, rate=5.0, timeout=3.0, seed=None,
              sleep=time.sleep, clock=time.monotonic):
    """transport(query_bytes, timeout) -> response_bytes or None.

    Returns {cls: {'ok': n, 'blocked': n, 'rcodes': {rcode: n}}}.
    """
    rng = random.Random(seed)
    plan = [cls for cls in CLASSES for _ in range(count)]
    rng.shuffle(plan)
    stats = {cls: {"ok": 0, "blocked": 0, "rcodes": {}} for cls in CLASSES}
    interval = 1.0 / rate if rate > 0 else 0
    next_at = clock()
    for cls in plan:
        if interval:
            wait = next_at - clock()
            if wait > 0:
                sleep(wait)
            next_at = max(next_at + interval, clock())
        txn = rng.randrange(65536)
        qname = f"{make_label(cls, rng)}.{zone}"
        resp = transport(build_query(txn, qname), timeout)
        parsed = parse_response(resp, txn) if resp else None
        stats[cls][classify(parsed)] += 1
        rcode = parsed[0] if parsed else "timeout"
        stats[cls]["rcodes"][rcode] = stats[cls]["rcodes"].get(rcode, 0) + 1
    return stats


def _z_test(blocked_a, n_a, blocked_b, n_b):
    """Two-proportion z statistic for blocked-rate difference a - b."""
    if n_a == 0 or n_b == 0:
        return 0.0
    pa, pb = blocked_a / n_a, blocked_b / n_b
    p = (blocked_a + blocked_b) / (n_a + n_b)
    se = math.sqrt(p * (1 - p) * (1 / n_a + 1 / n_b))
    return (pa - pb) / se if se > 0 else 0.0


def verdict(stats):
    """Return (code, english, persian)."""
    def rate(cls):
        s = stats[cls]
        n = s["ok"] + s["blocked"]
        return (s["blocked"] / n if n else 0.0), n

    rc, nc = rate("control")
    rv, nv = rate("v2ra")
    rh, nh = rate("v2-ra")
    zv = _z_test(stats["v2ra"]["blocked"], nv, stats["control"]["blocked"], nc)
    zh = _z_test(stats["v2-ra"]["blocked"], nh, stats["control"]["blocked"], nc)
    v_blocked = zv > 3 and rv - rc > 0.2
    h_blocked = zh > 3 and rh - rc > 0.2
    if v_blocked and h_blocked:
        return ("strips-hyphen",
                "Filter blocks BOTH v2ra and v2-ra: it strips '-' (normalizes) "
                "before matching. Hyphen insertion alone would NOT work; "
                "re-sealing under a fresh packet number (Plan B) is required.",
                "فیلتر هر دو v2ra و v2-ra را می‌بندد: قبل از تطبیق '-' را حذف "
                "می‌کند. درج '-' به‌تنهایی کافی نیست؛ باز-سیل با pn تازه (پلن B) لازم است.")
    if v_blocked and not h_blocked:
        return ("literal",
                "Filter blocks v2ra but not v2-ra: it matches literally, "
                "hyphen insertion breaks the keyword on this path.",
                "فیلتر v2ra را می‌بندد ولی v2-ra را نه: تطبیق لفظی است و درج '-' "
                "در این مسیر کلمه را می‌شکند.")
    if not v_blocked and not h_blocked:
        return ("no-filter-observed",
                "No keyword filtering observed on this resolver/zone "
                "(v2ra passes like control). Try more samples or another resolver.",
                "در این ریزالور/زون فیلتر کلمه‌ای دیده نشد (v2ra مثل کنترل رد می‌شود). "
                "نمونه بیشتر یا ریزالور دیگری را امتحان کنید.")
    return ("inconclusive",
            "Inconclusive pattern (v2-ra blocked but v2ra not); rerun with more samples.",
            "الگوی نامشخص؛ با نمونه بیشتر دوباره اجرا کنید.")


def udp_transport(resolver, port):
    def send(query, timeout):
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.settimeout(timeout)
        try:
            sock.sendto(query, (resolver, port))
            while True:
                data, _ = sock.recvfrom(4096)
                if parse_response(data, struct.unpack(">H", query[:2])[0]):
                    return data
        except (socket.timeout, OSError):
            return None
        finally:
            sock.close()
    return send


def main(argv=None):
    ap = argparse.ArgumentParser(
        description="DNS keyword-filter canary / قناری تست فیلتر کلمه‌ای DNS",
        epilog="Use only a zone you control. / فقط از زونی استفاده کنید که دست خودتان است.")
    ap.add_argument("--resolver", required=True,
                    help="resolver IP, optionally IP:port / آی‌پی ریزالور")
    ap.add_argument("--zone", required=True,
                    help="zone you control, e.g. t.example.com / زون خودتان")
    ap.add_argument("--count", type=int, default=60,
                    help=f"queries per class (default 60, max {MAX_COUNT})")
    ap.add_argument("--rate", type=float, default=5.0,
                    help=f"queries/second (default 5, max {MAX_RATE})")
    ap.add_argument("--timeout", type=float, default=3.0)
    args = ap.parse_args(argv)
    if not (1 <= args.count <= MAX_COUNT):
        ap.error(f"--count must be 1..{MAX_COUNT}")
    if not (0 < args.rate <= MAX_RATE):
        ap.error(f"--rate must be (0, {MAX_RATE}]")
    resolver, _, port = args.resolver.partition(":")
    port = int(port) if port else 53
    print(f"Probing resolver {resolver}:{port} under zone {args.zone}: "
          f"{args.count}/class x3 at {args.rate}/s ...", flush=True)
    stats = run_probe(udp_transport(resolver, port), args.zone,
                      count=args.count, rate=args.rate, timeout=args.timeout)
    for cls in CLASSES:
        s = stats[cls]
        n = s["ok"] + s["blocked"]
        print(f"  {cls:8s} ok={s['ok']:4d} blocked={s['blocked']:4d} "
              f"({100*s['blocked']/n:.1f}%) rcodes={s['rcodes']}")
    code, en, fa = verdict(stats)
    print(f"VERDICT [{code}] {en}")
    print(f"حکم: {fa}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
