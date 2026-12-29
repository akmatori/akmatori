"""Sorts every failed tool result of the transcripts into one group, so that no problem is overlooked.

usage: failed_calls.py <transcript of job 1> <of job 2> ...
Prints a table with the number per job, then every failed result with its time and call,
and last the results that hold a word like "error" but are not counted as failed (to read by hand).
"""
import collections, re, sys  # standard library only

GROUPS = [  # first match wins; tested on "tool | call | result"
    # The new texts of 38b4e95 come first: they also begin with "Script execution error".
    ("new text, script: call without await", r"^execute_script \| .* \| .*Missing await: "),
    ("new text, script: calls still running at the end", r"^execute_script \| .* \| .*Still running: "),
    ("new text, script: other wrong form of gateway_call", r"^execute_script \| .* \| .*Invalid gateway_call: "),
    ("new text: field next to args", r"^(?:execute_script|gateway_call) \| .* \| .*Misplaced field: "),
    ("tool called by its own name", r"^\S+ \| .* \| Tool \S+ not found"),
    ("refused although it only reads: pipe sign inside quotes", r"command blocked: '(?:upload'|4317|nofile'|Name'?|api)' is not"),
    ("refused although it only reads: word not on the list", r"command blocked: '(?:ulimit|for|xargs|true|python3)' is not"),
    ("refused, it would write", r"command blocked"),
    ("arguments in the wrong form", r"Validation failed for tool"),
    ("script: object form of gateway_call", r"Invalid tool call params"),
    ("script: call without await is lost", r"\[object Promise\]|Tool types: \{\}|^execute_script \| execute_script \{\"code\": \"gateway_call.* \| \(no output\)"),
    ("script: Python instead of JavaScript", r"Script (?:compilation|execution) error|import statements are not"),
    ("gateway_call written as a shell command", r"^bash \| bash \{\"command\": \"(?:gateway_call|execute_script).*(?:syntax error|command not found)"),
    ("ssh from its own container", r"Permission denied \(publickey\)"),
    ("tool not meant for this run", r"only for cron runs"),
    ("looks for the server in its own container", r"^(?:bash|read) \|.*(?:/srv/media|/var/log|/usr/local/sbin|/proc/1000|systemctl|upload-api).*(?:No such file|cannot (?:open|access)|ENOENT|not found|exited with code)"),
    ("guesses at the gateway's web address", r"404 page not found|No health endpoint|Ping failed"),
    ("server: program or file is not there, or wrong option", r"^(?:gateway_call|execute_script) \|"),
    ("own container: program or file is not there, or wrong option", r"^(?:bash|read) \|"),
]
FAILED = re.compile(
    r"Missing await: |Still running: |Invalid gateway_call: |Misplaced field: "
    r"|not found|command blocked|Validation failed|MCP Error|Script (?:compilation|execution) error|import statements are not"
    r"|\[object Promise\]|Tool types: \{\}|Permission denied|ENOENT|No such file|syntax error|cannot (?:open|access)"
    r"|exited with code|success\"?: ?false|Is a directory|unknown sort|Ping failed|No health endpoint")

counts, rows, rest = collections.defaultdict(collections.Counter), [], []
total = collections.Counter()
for path in sys.argv[1:]:
    job = re.search(r"job-(\d+)", path)[1]
    calls = []
    for block in re.split(r"(?m)^(?=\[\d{4}-\d\d-\d\dT[\d:.]+Z\] )", open(path, errors="replace").read()):
        head = re.match(r"\[\d{4}-\d\d-\d\dT([\d:]+)\.\d+Z\] (\S+) *(\S*)", block)
        if not head:
            continue
        if head[2] == "ASSISTANT":
            calls = re.findall(r"(?ms)^  \(call\) (.*?)(?=^  \(call\) |\Z)", block)
        elif head[2] == "TOOLRESULT":
            total[job] += 1
            call = " ".join((calls.pop(0) if calls else "?").split())
            result = " ".join(block.split("\n", 1)[1].split()) if "\n" in block else ""
            silent = call.startswith('execute_script {"code": "gateway_call') and result == "(no output)"
            # files that the agent reads (its instructions, its own log) contain such words without a failure
            quoted = "SKILL.md" in call or "AGENTS.md" in call or ".jsonl" in call or call.startswith("get_tool_detail")
            if quoted or not (FAILED.search(result) or silent):
                if re.search(r"(?i)error|fail(?!ed\"?: ?0)|denied|invalid|refused|timed out|unknown", result):
                    rest.append((job, head[1], call, result))
                continue
            line = f"{head[3]} | {call} | {result}"
            group = next(name for name, pattern in GROUPS if re.search(pattern, line))
            counts[group][job] += 1
            rows.append((group, job, head[1], call, result))

jobs = sorted(total)
print("| Failed tool results | " + " | ".join(f"Job {j}" for j in jobs) + " |\n|---|" + "---|" * len(jobs))
for name, _ in GROUPS:
    if counts[name]:
        print(f"| {name} | " + " | ".join(str(counts[name][j] or "") for j in jobs) + " |")
print("| **failed, of all tool results** | " + " | ".join(f"{sum(c[j] for c in counts.values())} of {total[j]}" for j in jobs) + " |")
for name, _ in GROUPS:
    if counts[name]:
        print(f"\n## {name}")
        for group, job, time, call, result in rows:
            if group == name:
                print(f"- job {job}, {time}: `{call[:330]}`\n  - {result[:200]}")
print("\n## Not counted as failed, but with a word like error")
for job, time, call, result in rest:
    hit = re.search(r"(?i)error|fail(?!ed\"?: ?0)|denied|invalid|refused|timed out|unknown", result)
    print(f"- job {job}, {time}: `{call[:160]}`\n  - ...{result[max(0, hit.start() - 80):hit.end() + 80]}")
