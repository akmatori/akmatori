"""Adds up the tokens of a run from its transcript. usage: tokens.py <transcript>

For a run that was stopped: Akmatori reports its tokens only at the end.
Counts what the agent's own calls used, without the side calls.
"""
import json, re, sys

text = open(sys.argv[1], errors="replace").read()
total = dict.fromkeys(("input", "cacheRead", "output"), 0)
turns = 0
for line in re.findall(r"^\[\S+\] ASSISTANT .*?(\{\"input\".*\}) *$", text, re.M):
    usage = json.loads(line)
    turns += 1
    for key in total:
        total[key] += usage.get(key, 0)
errors = re.findall(r"^\[(\S+)\] ASSISTANT .*?error (.*?) \{", text, re.M)
print(f"{turns} answers, input {total['input']}, from the cache {total['cacheRead']}, output {total['output']}")
for when, what in errors:
    print("failed answer", when, what)
