#!/usr/bin/env python3
"""Measures remote downloads: how long it takes from "transferring" to "completed", and with --busy how long
others wait for a folder while a download runs.

Like linux.py it compares two server programs, asked in turn. It needs aria2 and, for the check of
addresses, a public one that leads to this computer, so it runs in the image without a network. Little
memory shows what a big file does on a small server, where it does not fit into the page cache:

docker run --rm --network none --cap-add NET_ADMIN --cpus 2 --memory 512m --memory-swap 512m \\
  -v "$PWD/scripts/perf:/perf:ro" -v <old program>:/old:ro -v <new program>:/new:ro --entrypoint sh <image> \\
  -c 'ip addr add 11.22.33.44/32 dev lo; exec python3 -B /perf/fetch.py /old /new [runs] [MiB] [--busy]'
"""
import functools
import http.server
import os
import random
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse

from linux import MIB, Server, p95, prepare, uri


class Files(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path != "/slow.mkv":
            return super().do_GET()
        # For four seconds, a little at a time.
        self.send_response(200)
        self.send_header("Content-Length", str(200 * 65536))
        self.end_headers()
        for _ in range(200):
            self.wfile.write(bytes(65536))
            time.sleep(0.02)


def written(server):
    with open(f"/proc/{server.process.pid}/io") as f:
        return next(int(line.split()[1]) for line in f if line.startswith("wchar"))


def fetch(server, folder):
    """Returns the seconds and the bytes written by the server since the file is there."""
    server.api("POST", "/file/create", {"uri": uri(folder), "type": "folder"})
    tasks = server.api("POST", "/workflow/download", {"src": ["http://11.22.33.44:9000/film.mkv"], "dst": uri(folder)})
    task, start, asked = tasks[0]["id"], None, time.perf_counter()
    while True:
        last, asked = asked, time.perf_counter()
        found = [t for kind in ("downloading", "downloaded")
                 for t in server.api("GET", f"/workflow?page_size=10&category={kind}")["tasks"] if t["id"] == task]
        phase = (found[0].get("summary") or {}).get("phase") if found else None
        if start is None:
            before = written(server)
            if phase == "transfer":
                start = time.perf_counter()
        if found and found[0]["status"] == "completed":
            # Began and ended between two questions: at most since the last one.
            return time.perf_counter() - (start or last), written(server) - before
        if found and found[0]["status"] == "error":
            raise RuntimeError(found[0]["error"])
        time.sleep(0.01)


def connections():
    """How many connections to aria2 are open."""
    with open("/proc/net/tcp") as f:
        return sum(1 for line in f if line.split()[2].endswith(":1A90") and line.split()[3] == "01")


def busy(server, folder):
    """Opens a folder again and again for two seconds while a download runs. Returns the median and the
    95th percentile of the time for it, how often a second the state of the task was written, and how
    many connections to aria2 were open then."""
    server.api("POST", "/file/create", {"uri": uri(folder), "type": "folder"})
    task = server.api("POST", "/workflow/download", {"src": ["http://11.22.33.44:9000/slow.mkv"], "dst": uri(folder)})[0]["id"]
    time.sleep(1.2)
    log = os.path.join(server.dir, "server.log")
    times, before, start = [], os.path.getsize(log), time.perf_counter()
    while time.perf_counter() - start < 2:
        at = time.perf_counter()
        server.api("GET", f"/file?uri={urllib.parse.quote(uri('small'), safe='')}&page_size=50")
        times.append((time.perf_counter() - at) * 1000)
        time.sleep(0.01)
    with open(log, "rb") as f:
        f.seek(before)
        changes = f.read().count(b"status changed from")
    still_open = connections()
    while True:
        found = next(t for kind in ("downloading", "downloaded")
                     for t in server.api("GET", f"/workflow?page_size=10&category={kind}")["tasks"] if t["id"] == task)
        if found["status"] == "completed":
            return statistics.median(times), p95(times), changes / 2, still_open
        if found["status"] == "error":
            raise RuntimeError(found["error"])
        time.sleep(0.1)


def start_aria2(work):
    aria2 = subprocess.Popen(["aria2c", "--enable-rpc", "--quiet"], cwd=work)
    time.sleep(0.5)
    return aria2


def compare_busy(servers, runs, work):
    seen = {s.name: [] for s in servers}
    for run in range(runs):
        for server in servers if run % 2 else servers[::-1]:
            # Another one each time: what one server leaves open would be missing for the next.
            aria2 = start_aria2(work)
            try:
                seen[server.name].append(busy(server, f"busy-{run}"))
            finally:
                aria2.terminate()
                aria2.wait()
    for name, values in seen.items():
        middle, slow, changes, still_open = (statistics.median(v) for v in zip(*values))
        print(f"{name:5} folder {middle:7.1f} ms, 95 of 100 within {slow:7.1f} ms, worst run {max(v[1] for v in values):7.1f} ms, "
              f"task written {changes:6.1f} times a second, connections to aria2 {still_open:5.0f}")


def main():
    with_others = "--busy" in sys.argv
    old, new, *rest = [a for a in sys.argv[1:] if a != "--busy"]
    runs, size = int((rest[:1] or [10])[0]), int((rest[1:2] or [1024])[0])
    work = tempfile.mkdtemp(prefix="fylvo-perf-")
    servers = []
    part = random.Random(4711).randbytes(16 * MIB)
    os.mkdir(work + "/www")
    with open(work + "/www/film.mkv", "wb") as f:
        for _ in range(size // 16):
            f.write(part)
    web = http.server.ThreadingHTTPServer(("0.0.0.0", 9000), functools.partial(Files, directory=work + "/www"))
    threading.Thread(target=web.serve_forever, daemon=True).start()
    aria2 = None
    try:
        for i, (name, program) in enumerate((("old", old), ("new", new))):
            servers.append(Server(name, program, 5431 + i, work))
            prepare(servers[-1], {f"small/{n}.txt": b"a" for n in range(50)} if with_others else {})
        if with_others:
            return compare_busy(servers, runs, work)
        aria2 = start_aria2(work)
        seen = {s.name: [] for s in servers}
        for run in range(runs):
            for server in servers if run % 2 else servers[::-1]:
                os.sync()
                seen[server.name].append(fetch(server, f"run-{run}"))
                status, _, got = server.exchange("GET", f"/dav/run-{run}/film.mkv", server.dav)
                if (status, got) != (200, size // 16 * 16 * MIB):
                    raise RuntimeError(f"the file is not whole: {status}, {got} bytes")
                server.exchange("DELETE", f"/dav/run-{run}", server.dav)
        for name, values in seen.items():
            times = [s * 1000 for s, _ in values]
            print(f"{name:5} {statistics.median(times):9.1f} ms, worst {p95(times):9.1f} ms, "
                  f"written {statistics.median(b for _, b in values) / MIB:8.1f} MiB, all {[round(t) for t in times]}")
    finally:
        if aria2:
            aria2.terminate()
        for server in servers:
            server.stop()
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
