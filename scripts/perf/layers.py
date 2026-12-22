#!/usr/bin/env python3
"""How much somebody loads who updates an image: the layers of a tag that the tag before does not have.

Usage: scripts/perf/layers.py [--arch amd64] <image> <tag> <tag>...
For example: scripts/perf/layers.py ghcr.io/svenbuild/fylvo 1.3.0 1.3.1 1.3.2
             scripts/perf/layers.py 127.0.0.1:5000/fylvo 1 2      (a registry on this computer, over http)
"""
import argparse
import json
import urllib.request

ACCEPT = ",".join("application/vnd." + t for t in (
    "oci.image.index.v1+json", "oci.image.manifest.v1+json",
    "docker.distribution.manifest.list.v2+json", "docker.distribution.manifest.v2+json"))


def get(url, headers={}):
    with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=60) as r:
        return json.load(r)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--arch", default="amd64")
    parser.add_argument("image")
    parser.add_argument("tags", nargs="+")
    args = parser.parse_args()
    host, _, name = args.image.partition("/")
    headers, scheme = {"Accept": ACCEPT}, "http" if host.startswith("127.0.0.1") else "https"
    if scheme == "https":
        token = get(f"https://{host}/token?scope=repository:{name}:pull&service={host}")["token"]
        headers["Authorization"] = "Bearer " + token
    before = set()
    for tag in args.tags:
        manifest = get(f"{scheme}://{host}/v2/{name}/manifests/{tag}", headers)
        if "manifests" in manifest:
            digest = next(m["digest"] for m in manifest["manifests"] if m["platform"]["architecture"] == args.arch)
            manifest = get(f"{scheme}://{host}/v2/{name}/manifests/{digest}", headers)
        layers = manifest["layers"]
        new = sum(l["size"] for l in layers if l["digest"] not in before)
        print(f"{tag:12} {len(layers):3} layers {sum(l['size'] for l in layers) / 1e6:8.1f} MB, to load {new / 1e6:8.1f} MB")
        before = {l["digest"] for l in layers}


if __name__ == "__main__":
    main()
