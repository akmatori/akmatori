"""Takes the files of one job back out of its GitHub log. usage: unpack.py <log> <new folder>

The log ends with out.tar.xz as base64. Checks its sha256 against the line
that the job printed before it. Works with the raw log and with the JSON
that the GitHub MCP tool saves.
"""
import base64, hashlib, io, json, re, sys, tarfile

raw = open(sys.argv[1], encoding="utf-8", errors="replace").read()
if raw.lstrip().startswith(("{", "[")):
    data = json.loads(raw)
    while isinstance(data, list):
        data = data[0]
    if "text" in data:
        data = json.loads(data["text"])
    raw = data["logs_content"]
lines = [re.sub(r"^﻿?\d{4}-\d\d-\d\dT[\d:.]+Z ", "", line) for line in raw.replace("\r", "").split("\n")]
begin, end = lines.index("----- BEGIN FILES -----"), lines.index("----- END FILES -----")
blob = base64.b64decode("".join(lines[begin + 1:end]))
want = [line.split()[0] for line in lines[:begin] if line.endswith("  out.tar.xz") and len(line.split()[0]) == 64][-1]
assert hashlib.sha256(blob).hexdigest() == want, "sha256 differs"
with tarfile.open(fileobj=io.BytesIO(blob)) as tar:
    tar.extractall(sys.argv[2], filter="data")
with open(sys.argv[2] + "/job.log", "w") as f:  # the log without the block of files
    f.write("\n".join(lines[:begin]))
print("ok, sha256", want)
