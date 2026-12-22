"""Splits the installed system of the image into parts (Dockerfile, stage "system"), each of which
becomes a layer of its own. A new version of one package then changes one layer, and who updates
loads that one, not all of them."""
import os
import re
import shutil
import subprocess

PARTS = {
    "libreoffice": "libreoffice",
    "graphics": "llvm|mesa|spirv|glslang",
    "qt": "qt6",
    "gtk": "gtk|gst|flite|directfb",
    "python": "py|supervisor",
}


def installed(pattern):
    """The files of the packages whose name begins like the pattern."""
    package = folder = ""
    with open("/lib/apk/db/installed") as database:
        for line in database:
            key, value = line[:2], line[2:].rstrip("\n")
            if key == "P:":
                package = value
            elif key == "F:":
                folder = value
            elif key == "R:" and re.match(pattern, package):
                yield os.path.join("/", folder, value)


# What would be another one after every build, with the same packages: the log, and the cache of
# the fonts, which holds the times of their folders and is only good for these.
os.remove("/var/log/apk.log")
for folder, _, _ in os.walk("/usr/share/fonts"):
    os.utime(folder, (0, 0))
subprocess.run(["fc-cache", "-f"], check=True)

os.mkdir("/parts")
for folder in ("/usr/share/fonts", "/var/cache/fontconfig"):
    os.makedirs("/parts/fonts" + os.path.dirname(folder))
    shutil.move(folder, "/parts/fonts" + folder)
for name, pattern in PARTS.items():
    os.mkdir("/parts/" + name)
    # Moved, not copied: that keeps rights of every kind. The folders stay, they belong to others too.
    for path in list(installed(pattern)):
        if os.path.lexists(path):
            os.makedirs("/parts/" + name + os.path.dirname(path), exist_ok=True)
            os.rename(path, "/parts/" + name + path)
