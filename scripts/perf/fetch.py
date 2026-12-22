#!/usr/bin/env python3
"""Measures what happens to a remote download after the download: from "transferring" to "completed".

Like linux.py it compares two server programs, asked in turn. It needs aria2 and, for the check of
addresses, a public one that leads to this computer, so it runs in the image without a network. Little
memory shows what a big file does on a small server, where it does not fit into the page cache:

docker run --rm --network none --cap-add NET_ADMIN --cpus 2 --memory 512m --memory-swap 512m \\
  -v "$PWD/scripts/perf:/perf:ro" -v <old program>:/old:ro -v <new program>:/new:ro --entrypoint sh <image> \\
  -c 'ip addr add 11.22.33.44/32 dev lo; exec python3 -B /perf/fetch.py /old /new [runs] [MiB]'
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

from linux import MIB, Server, p95, prepare, uri


class Files(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *_):
        pass


def written(server):
    with open(f"/proc/{server.process.pid}/io") as f:
        return next(int(line.split()[1]) for line in f if line.startswith("wchar"))


def fetch(server, folder):
    """Returns the seconds and the bytes written by the server since the file is there."""
    server.api("POST", "/file/create", {"uri": uri(folder), "type": "folder"})
    tasks = server.api("POST", "/workflow/download", {"src": ["http://11.22.33.44:9000/film.mkv"], "dst": uri(folder)})
    task, start = tasks[0]["id"], None
    while True:
        found = [t for kind in ("downloading", "downloaded")
                 for t in server.api("GET", f"/workflow?page_size=10&category={kind}")["tasks"] if t["id"] == task]
        phase = (found[0].get("summary") or {}).get("phase") if found else None
        if start is None:
            before = written(server)
            if phase == "transfer":
                start = time.perf_counter()
        if found and found[0]["status"] == "completed":
            # Between two questions: shorter than one of them takes.
            return time.perf_counter() - start if start else 0, written(server) - before
        if found and found[0]["status"] == "error":
            raise RuntimeError(found[0]["error"])
        time.sleep(0.01)


def main():
    old, new = sys.argv[1:3]
    runs, size = int((sys.argv[3:4] or [10])[0]), int((sys.argv[4:5] or [1024])[0])
    work = tempfile.mkdtemp(prefix="fylvo-perf-")
    servers = []
    part = random.Random(4711).randbytes(16 * MIB)
    os.mkdir(work + "/www")
    with open(work + "/www/film.mkv", "wb") as f:
        for _ in range(size // 16):
            f.write(part)
    web = http.server.ThreadingHTTPServer(("0.0.0.0", 9000), functools.partial(Files, directory=work + "/www"))
    threading.Thread(target=web.serve_forever, daemon=True).start()
    aria2 = subprocess.Popen(["aria2c", "--enable-rpc", "--quiet"], cwd=work)
    try:
        for i, (name, program) in enumerate((("old", old), ("new", new))):
            servers.append(Server(name, program, 5431 + i, work))
            prepare(servers[-1], {})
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
                  f"written {statistics.median(b for _, b in values) / MIB:8.1f} MiB")
    finally:
        aria2.terminate()
        for server in servers:
            server.stop()
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
