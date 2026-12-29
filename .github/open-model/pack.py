"""Packs the saved files for the job log and keeps the log small. usage: pack.py <out folder> [<incidents folder>]

Prints a line for everything that it leaves out. The report, the transcript,
the full log and the incident are never left out.
"""
import os, sys, tarfile

OUT = sys.argv[1]
KEEP = ("report", "transcript", "full-log", "incident", "alerts")
FILE_LIMIT, ARCHIVE_LIMIT = 100_000, 750_000  # bytes; base64 adds a third, the log stays under 2 MB

if len(sys.argv) > 2:
    with tarfile.open(os.path.join(OUT, "workspaces.tar"), "w") as tar:
        for folder, _, names in sorted(os.walk(sys.argv[2])):
            for name in sorted(names):
                path = os.path.join(folder, name)
                size = os.lstat(path).st_size
                if size > FILE_LIMIT:
                    print(f"LEFT OUT of workspaces.tar: {path}, {size} bytes")
                else:
                    tar.add(path, os.path.relpath(path, sys.argv[2]), recursive=False)


def pack(names, target):
    with tarfile.open(target, "w:xz") as tar:
        for name in names:
            tar.add(os.path.join(OUT, name), "out/" + name)
    return os.path.getsize(target)


names = sorted(os.listdir(OUT))
while pack(names, "out.tar.xz") > ARCHIVE_LIMIT:
    sizes = {name: pack([name], "one.tar.xz") for name in names if not name.startswith(KEEP)}
    if not sizes:
        break
    largest = max(sizes, key=sizes.get)
    print(f"LEFT OUT: {largest}, {os.path.getsize(os.path.join(OUT, largest))} bytes")
    names.remove(largest)
print(f"packed {len(names)} files, {os.path.getsize('out.tar.xz')} bytes")
