# Swaps the example address shown on the Servers page for a neutral one of the
# same length, inside already published packages. Nothing else changes.
import io, re, sys, tarfile

CONTEXT = re.compile(rb'''((?:"peerIpPh" = "[^"\d]{1,12})|(?:peerIp" dir="ltr" placeholder=")|(?:publicIp \|\| '))(\d{1,3}(?:\.\d{1,3}){3})''')
NEUTRAL = (b"203.0.113.", b"198.51.100.", b"192.0.2.")
count = 0

def swap(m):
    global count
    ip = m[2]
    if ip.startswith(NEUTRAL):
        return m[0]
    new = b"203.0.113." + b"200"[: len(ip) - 10]
    assert len(new) == len(ip)
    count += 1
    return m[1] + new

src, dst = sys.argv[1:]
with tarfile.open(src) as a, tarfile.open(dst, "w:gz", compresslevel=6) as b:
    for m in a:
        f = a.extractfile(m) if m.isfile() else None
        if f is None:
            b.addfile(m)
            continue
        d = f.read()
        if m.name.rsplit("/", 1)[-1] == "x-ui":
            c = CONTEXT.sub(swap, d)
            assert len(c) == len(d)
            d = c
        b.addfile(m, io.BytesIO(d))
print(count)
