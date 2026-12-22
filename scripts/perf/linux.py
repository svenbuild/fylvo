#!/usr/bin/env python3
"""Measures two server programs against each other on Linux: files down, files up, WebDAV, ZIP.

Both run at once on 127.0.0.1, each with a data folder of its own that holds the same generated files
(fixed seed). Every round asks the old and the new one in turn, in alternating order. Shown are the
median and the 95th percentile of the time and of the CPU time of the server, and what does not depend
on the computer: bytes sent and system calls (strace, in a run of its own).

Usage: scripts/perf/linux.py <old program> <new program> [--runs 10] [--only name,name] [--mib 512] [--json file]

The previews of documents need the programs of the image, so they are measured in it:
docker run --rm --network none --cpus 2 -v "$PWD/scripts/perf:/perf:ro" -v <old program>:/old:ro -v <new program>:/new:ro \
  --entrypoint python3 <image> /perf/linux.py /old /new --no-strace --mib 1 --only preview-pdf,preview-text
"""
import argparse
import base64
import collections
import glob
import io
import json
import os
import random
import re
import shutil
import signal
import socket
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.parse
import urllib.request
import zipfile

MIB = 1 << 20


class Server:
    def __init__(self, name, program, port, work, trace=None):
        self.name, self.port, self.trace = name, port, trace
        self.dir = os.path.join(work, name)
        os.makedirs(os.path.join(self.dir, "data"))
        with open(os.path.join(self.dir, "data", "conf.ini"), "w") as f:
            f.write(f"[System]\nMode = master\nListen = 127.0.0.1:{port}\n")
        self.program = os.path.join(self.dir, "fylvo")
        shutil.copyfile(program, self.program)
        os.chmod(self.program, 0o755)
        self.token, self.made = None, set()
        self.start()

    def start(self):
        log = open(os.path.join(self.dir, "server.log"), "ab")
        # Previews are made when somebody asks, not ahead of time.
        env = dict(os.environ, GOMAXPROCS="3", CR_SETTING_DEFAULT_thumb_pregen_enabled="0")
        command = ["strace", "-f", "-qq", "-s", "0", "-o", self.trace] if self.trace else []
        self.process = subprocess.Popen(command + [self.program], cwd=self.dir, stdout=log, stderr=log, env=env)
        end = time.time() + 90
        while True:
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{self.port}/api/v4/site/ping", timeout=5) as r:
                    if json.load(r).get("code") == 0:
                        return
            except (OSError, ValueError):
                pass
            if self.process.poll() is not None or time.time() > end:
                sys.exit(f"{self.name}: the server did not start, see {self.dir}/server.log")
            time.sleep(0.02)

    def stop(self):
        # strace itself ignores the signal, and ends with the server.
        with open(f"/proc/{self.process.pid}/task/{self.process.pid}/children") as f:
            child = f.read().split() if self.trace else []
        os.kill(int(child[0]) if child else self.process.pid, signal.SIGTERM)
        self.process.wait(30)

    def cpu(self):
        """CPU time of the server and of the programs it started so far, in seconds."""
        with open(f"/proc/{self.process.pid}/stat") as f:
            started = f.read().rpartition(") ")[2].split()[13:15]
        total = sum(map(int, started)) * 1e9 / os.sysconf("SC_CLK_TCK")
        for path in glob.glob(f"/proc/{self.process.pid}/task/*/schedstat"):
            try:
                with open(path) as f:
                    total += int(f.read().split()[0])
            except OSError:
                pass
        return total / 1e9

    def api(self, method, path, body=None):
        headers = {"Content-Type": "application/json"}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        data = None if body is None else body if isinstance(body, bytes) else json.dumps(body).encode()
        request = urllib.request.Request(f"http://127.0.0.1:{self.port}/api/v4{path}", data, headers, method=method)
        with urllib.request.urlopen(request, timeout=600) as r:
            res = json.load(r)
        if res["code"] != 0:
            raise RuntimeError(f"{method} {path}: {res}")
        return res.get("data")

    def exchange(self, method, path, headers=(), body=None, rate=None):
        """One request over a plain socket. Returns the status, the headers and the bytes of the body as sent.
        With a rate the answer is taken no faster than that many bytes per second."""
        s = socket.socket()
        if rate:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 32768)
        s.connect(("127.0.0.1", self.port))
        head = f"{method} {path} HTTP/1.1\r\nHost: 127.0.0.1:{self.port}\r\nConnection: close\r\n"
        head += "".join(f"{k}: {v}\r\n" for k, v in headers)
        if body is not None:
            head += f"Content-Length: {len(body)}\r\n"
        s.sendall(head.encode() + b"\r\n")
        if body is not None:
            s.sendall(body)
        buffer, got, first, start = bytearray(16384 if rate else MIB), 0, b"", time.perf_counter()
        while b"\r\n\r\n" not in first:
            part = s.recv(65536)
            if not part:
                break
            first += part
        head, _, rest = first.partition(b"\r\n\r\n")
        got = len(rest)
        while n := s.recv_into(buffer):
            got += n
            if rate and (early := start + got / rate - time.perf_counter()) > 0:
                time.sleep(early)
        s.close()
        lines = head.decode().split("\r\n")
        return int(lines[0].split()[1]), {l.split(": ", 1)[0].lower(): l.split(": ", 1)[1] for l in lines[1:] if ": " in l}, got


def uri(path=""):
    return "cloudreve://my" + ("/" + urllib.parse.quote(path) if path else "")


def text(rng, size):
    """Text that packs about as well as a log file."""
    words = ["".join(rng.choices("abcdefghijklmnopqrstuvwxyz", k=rng.randint(3, 10))) for _ in range(4000)]
    line = lambda: f"{rng.randint(10**9, 2 * 10**9)} {' '.join(rng.choices(words, k=12))}\n"
    block = "".join(line() for _ in range(20000)).encode()
    return (block * (size // len(block) + 1))[:size]


def table(rng, size):
    """A CSV file with numbers and dates."""
    rows = []
    while len(rows) * 30 < size:
        rows.append(f"{len(rows)},{rng.gauss(20, 5):.3f},{rng.choice(['ok', 'warn', 'error'])},"
                    f"2026-{rng.randint(1, 12):02}-{rng.randint(1, 28):02},{rng.randint(0, 10**6)}\n")
    return "".join(rows).encode()[:size]


def pdf(rng, pages):
    """A PDF of text pages, all of one size."""
    objects = ["<</Type/Catalog/Pages 2 0 R>>",
               f"<</Type/Pages/Count {pages}/Kids[{' '.join(f'{4 + 2 * i} 0 R' for i in range(pages))}]>>",
               "<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>"]
    for i in range(pages):
        lines = "".join(f"0 -14 Td (Page {i + 1}, line {n}: {rng.randint(0, 10**9)} and some more words up to the end) Tj\n"
                        for n in range(50))
        content = f"BT /F1 11 Tf 50 790 Td\n{lines}ET"
        objects.append(f"<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]/Contents {5 + 2 * i} 0 R/Resources<</Font<</F1 3 0 R>>>>>>")
        objects.append(f"<</Length {len(content)}>>\nstream\n{content}\nendstream")
    out, places = b"%PDF-1.4\n", []
    for i, o in enumerate(objects):
        places.append(len(out))
        out += f"{i + 1} 0 obj\n{o}\nendobj\n".encode()
    table = "".join(f"{p:010} 00000 n \n" for p in places)
    return out + (f"xref\n0 {len(objects) + 1}\n0000000000 65535 f \n{table}trailer\n<</Size {len(objects) + 1}/Root 1 0 R>>\n"
                  f"startxref\n{len(out)}\n%%EOF\n").encode()


def prepare(server, files):
    server.api("POST", "/user", {"email": "perf@example.com", "password": "password-of-perf", "language": "en-US"})
    login = server.api("POST", "/session/token", {"email": "perf@example.com", "password": "password-of-perf"})
    server.token = login["token"]["access_token"]
    dav = server.api("PUT", "/devices/dav", {"uri": uri(), "name": "perf"})
    server.dav = [("Authorization", "Basic " + base64.b64encode(f"perf@example.com:{dav['password']}".encode()).decode())]
    server.api("POST", "/file/create", {"uri": uri("small"), "type": "folder"})
    for name, content in files.items():
        status, _, _ = server.exchange("PUT", "/dav/" + name, server.dav, content)
        if status != 201:
            raise RuntimeError(f"PUT {name}: {status}")


def address(server, name):
    url = server.api("POST", "/file/url", {"uris": [uri(name)], "download": True})["urls"][0]["url"]
    return urllib.parse.urlsplit(url)._replace(scheme="", netloc="").geturl()


def expect(answer, status, size=None):
    if answer[0] != status or (size is not None and answer[2] != size):
        raise RuntimeError(f"unexpected answer: {answer}")
    return answer[2]


def cases(files):
    """What is measured: name, a function that prepares a round, a function that does it and returns bytes."""
    big = len(files["big.bin"])
    small = [n for n in files if n.startswith("small/")]
    gzip = [("Accept-Encoding", "gzip")]
    get = lambda name, headers=(), rate=None: lambda s, _: expect(
        s.exchange("GET", "/dav/" + name, s.dav + list(headers), rate=rate), 200)
    slow = 20_000_000 / 8

    def archive(server):
        url = server.api("POST", "/file/url", {"uris": [uri("big.bin"), uri("small")], "download": True, "archive": True})
        return urllib.parse.urlsplit(url["urls"][0]["url"])._replace(scheme="", netloc="").geturl()

    def chunked(server):
        me = uri(f"up-{time.time_ns()}.bin")
        policy = server.api("GET", f"/file?uri={urllib.parse.quote(uri(), safe='')}&page_size=10")["storage_policy"]["id"]
        return server.api("PUT", "/file/upload", {"uri": me, "size": big, "policy_id": policy})

    def upload(server, session):
        chunk = session["chunk_size"] or big
        for i, start in enumerate(range(0, big, chunk)):
            part = memoryview(files["big.bin"])[start:start + chunk]
            expect(server.exchange("POST", f"/api/v4/file/upload/{session['session_id']}/{i}",
                                   [("Authorization", "Bearer " + server.token)], part), 200)
        return big

    def work(server, kind, names, to):
        """Starts a task and waits until it counts as done."""
        task = server.api("POST", "/workflow/" + kind, {"src": [uri(n) for n in names], "dst": uri(to)})["id"]
        while True:
            tasks = server.api("GET", "/workflow?page_size=10&category=general")["tasks"]
            status = next(t["status"] for t in tasks if t["id"] == task)
            if status == "completed":
                return
            if status in ("error", "canceled"):
                raise RuntimeError(f"{kind}: {status}")
            time.sleep(0.01)

    def pack(names):
        """Has the server make a ZIP of files in the cloud."""
        def act(server, _):
            name = f"made-{time.time_ns()}.zip"
            work(server, "archive", names, name)
            return server.api("GET", f"/file/info?uri={urllib.parse.quote(uri(name), safe='')}")["size"]
        return act

    def packed(names):
        """The same ZIP of the files for both servers, uploaded once, and a new folder for what is in it."""
        out = io.BytesIO()
        with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as archive:
            for name in names:
                archive.writestr(zipfile.ZipInfo(name, (2026, 1, 1, 0, 0, 0)), files[name], zipfile.ZIP_DEFLATED)

        def before(server):
            name = f"{names[0].replace('/', '-')}.zip"
            if name not in server.made:
                expect(server.exchange("PUT", "/dav/" + name, server.dav, out.getvalue()), 201)
                server.made.add(name)
            to = f"out-{time.time_ns()}"
            server.api("POST", "/file/create", {"uri": uri(to), "type": "folder"})
            return name, to
        return before

    def unpack(server, arg):
        work(server, "extract", [arg[0]], arg[1])
        return 0

    def preview(name):
        """The preview of a file nobody has looked at yet."""
        stem, _, ext = name.partition(".")

        def before(server):
            new = f"{stem}-{time.time_ns()}.{ext}"
            expect(server.exchange("PUT", "/dav/" + new, server.dav, files[name]), 201)
            return new

        def act(server, new):
            url = urllib.parse.urlsplit(server.api("GET", f"/file/thumb?uri={urllib.parse.quote(uri(new), safe='')}")["url"])
            return expect(server.exchange("GET", f"{url.path}?{url.query}"), 200)
        return before, act

    return {
        # These need LibreOffice, so they run in the image, see above.
        "preview-pdf": preview("book.pdf"),
        "preview-text": preview("notes.txt"),
        "download": (lambda s: address(s, "big.bin"), lambda s, a: expect(s.exchange("GET", a), 200, big)),
        "download-range": (lambda s: address(s, "big.bin"), lambda s, a: expect(
            s.exchange("GET", a, [("Range", f"bytes=1000-{big - 1000}")]), 206, big - 1999)),
        "dav-get": (None, get("big.bin")),
        "dav-get-gzip-video": (None, get("video.mp4", gzip)),
        "dav-get-gzip-text": (None, get("log.txt", gzip)),
        "dav-get-gzip-csv": (None, get("table.csv", gzip)),
        "20mbit-gzip-video": (None, get("clip.mp4", gzip, slow)),
        "20mbit-gzip-text": (None, get("part.txt", gzip, slow)),
        "20mbit-gzip-csv": (None, get("table.csv", gzip, slow)),
        "dav-get-small": (None, lambda s, _: sum(get(n)(s, _) for n in small)),
        "zip": (archive, lambda s, a: expect(s.exchange("GET", a), 200)),
        "make-zip-small": (None, pack(["small"])),
        "make-zip-packed": (None, pack(["video.mp4", "small"])),
        "make-zip-text": (None, pack(["log.txt", "table.csv"])),
        "unpack-small": (packed(small), unpack),
        "unpack-big": (packed(["video.mp4", "log.txt"]), unpack),
        "upload": (chunked, upload),
        "dav-put": (None, lambda s, _: expect(s.exchange("PUT", "/dav/put.bin", s.dav, files["big.bin"]), 201) and big or big),
    }


def syscalls(server, before, act):
    """The system calls of a server that runs under strace, during one round, the most frequent first."""
    arg = before(server) if before else None
    time.sleep(1)
    start = os.path.getsize(server.trace)
    act(server, arg)
    time.sleep(0.5)
    counts = collections.Counter()
    with open(server.trace) as f:
        f.seek(start)
        for line in f:
            call = re.match(r"\d+ +(\w+)\(", line)
            if call:
                counts[call[1]] += 1
    return dict(counts.most_common())


def p95(values):
    return sorted(values)[max(0, -(-95 * len(values) // 100) - 1)]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("old")
    parser.add_argument("new")
    parser.add_argument("--runs", type=int, default=10)
    parser.add_argument("--only", default="")
    parser.add_argument("--mib", type=int, default=512)
    parser.add_argument("--pages", type=int, default=100, help="of the PDF for its preview")
    parser.add_argument("--text-mib", type=int, default=1, help="of the text for its preview")
    parser.add_argument("--port", type=int, default=5431)
    parser.add_argument("--json")
    parser.add_argument("--no-strace", action="store_true")
    args = parser.parse_args()

    rng = random.Random(4711)
    files = {
        "big.bin": rng.randbytes(args.mib * MIB),
        "video.mp4": rng.randbytes(64 * MIB),
        "log.txt": text(rng, 64 * MIB),
        "clip.mp4": rng.randbytes(3 * MIB),
        "part.txt": text(rng, 6 * MIB),
        "table.csv": table(rng, 8 * MIB),
        "book.pdf": pdf(rng, args.pages),
        "notes.txt": text(rng, args.text_mib * MIB),
        **{f"small/{i:03}.bin": rng.randbytes(40_000 + 100 * i) for i in range(200)},
    }
    work = tempfile.mkdtemp(prefix="fylvo-perf-")
    servers, result = [], {}
    try:
        for i, (name, program) in enumerate((("old", args.old), ("new", args.new))):
            servers.append(Server(name, program, args.port + i, work))
            prepare(servers[-1], files)
        timed, traced = servers[:], {}
        for i, (name, program) in enumerate((("old", args.old), ("new", args.new))):
            if not args.no_strace:
                servers.append(Server(name + "-traced", program, args.port + 2 + i, work, os.path.join(work, name + ".trace")))
                prepare(servers[-1], files)
                traced[name] = servers[-1]
        time.sleep(3)
        chosen = {n: c for n, c in cases(files).items()
                  if n in args.only.split(",") or not args.only and not n.startswith("preview-")}
        print(f"{'':20}{'':5}{'time ms':>10}{'p95':>9}{'CPU ms':>10}{'p95':>9}{'MB sent':>10}{'syscalls':>10}")
        for case, (before, act) in chosen.items():
            seen = {s.name: {"ms": [], "cpu_ms": [], "bytes": 0} for s in timed}
            for run in range(-1, args.runs):  # the first one only warms up
                for server in timed if run % 2 else timed[::-1]:
                    arg = before(server) if before else None
                    cpu, start = server.cpu(), time.perf_counter()
                    size = act(server, arg)
                    took = time.perf_counter() - start
                    time.sleep(0.05)
                    if run >= 0:
                        seen[server.name]["ms"].append(took * 1000)
                        seen[server.name]["cpu_ms"].append((server.cpu() - cpu) * 1000)
                    seen[server.name]["bytes"] = size
            for server in timed:
                r = seen[server.name]
                calls = r["syscalls"] = syscalls(traced[server.name], before, act) if traced else {}
                print(f"{case:20}{server.name:5}{statistics.median(r['ms']):10.1f}{p95(r['ms']):9.1f}"
                      f"{statistics.median(r['cpu_ms']):10.1f}{p95(r['cpu_ms']):9.1f}{r['bytes'] / 1e6:10.1f}"
                      f"{sum(calls.values()):10}", flush=True)
            result[case] = seen
        if args.json:
            with open(args.json, "w") as f:
                json.dump(result, f, indent=1)
    finally:
        for server in servers:
            server.stop()
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
