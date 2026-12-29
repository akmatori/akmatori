"""Counts four mistakes with gateway calls and what the model did next. The rule is in RULE.md.

usage: count_traps.py <transcript of job N> ...   (the path holds "job-N")
Reads the text files that collect.py writes. Works for 0.6.0 and for the build of 38b4e95.
"""
import json, re, sys

TOOLS = {"ssh.execute_command", "ssh.test_connectivity", "ssh.get_server_info", "events.search", "events.get",
         "events.report_alert", "runbooks.search", "runbooks.get", "memory.search", "memory.list", "memory.get",
         "memory.write", "memory.delete", "incidents.list", "incidents.get"}  # what connected-tools/SKILL.md lists
HELPERS = ("list_tool_types", "list_tools_for_tool_type", "get_tool_detail")
TRAPS = ["script call without await", "object form in a script", "other wrong form in a script",
         "field next to args", "gateway tool called by its own name"]
OLD_NO_AWAIT = r"\[object Promise\]|Tool types: \{\}"  # what 0.6.0 shows for a call without await
WRONG = (r"Missing await: |Still running: |Invalid gateway_call: |Misplaced field: |Validation failed for tool"
         r"|Invalid tool call params|" + OLD_NO_AWAIT)
SCRIPT_ERROR = r"Script (?:compilation|execution) error|import statements are not|require\(\) is not"


class Call:
    def __init__(self, text, turn):
        self.name, _, rest = text.partition(" ")
        self.turn, self.result, self.time = turn, None, ""
        try:
            self.args = json.loads(rest)
        except ValueError:
            self.args = {}
        self.text = " ".join(text.split())
        self.code = str(self.args.get("code") or self.args.get("command") or "")

    def purposes(self):
        """The gateway tools that the call means."""
        if self.name == "gateway_call":
            return {str(self.args.get("tool_name"))}
        if self.name == "execute_script" or self.name == "bash" and "gateway_call" in self.code:
            named = {m for m in re.findall(r"[\"'`](\w+\.\w+)[\"'`]", self.code) if m.split(".")[0] in TYPES}
            return named | {h for h in HELPERS if h + "(" in self.code}
        return {self.name} if "." in self.name or self.name in HELPERS else set()

    def right(self):
        """Did the call reach the gateway in the right form?"""
        if self.result is None or re.match(r"Tool \S+ not found", self.result) or re.search(WRONG, self.result):
            return False
        if self.name == "gateway_call":
            return not set(self.args) - {"tool_name", "args", "instance"}
        if self.name == "execute_script":
            return not re.search(SCRIPT_ERROR, self.result) and not silent(self)
        return self.name in HELPERS

    def traps(self):
        """(trap, did the model get one of the new texts)"""
        result, found = self.result or "", []
        if self.name == "execute_script":
            if re.search("Missing await: |" + OLD_NO_AWAIT, result) or silent(self):
                found.append((TRAPS[0], "Missing await: " in result))
            if re.search(r"gateway_call\(\s*\{", self.code):
                found.append((TRAPS[1], bool(re.search("Invalid gateway_call: |Misplaced field: ", result))))
            elif "Invalid gateway_call: " in result:
                found.append((TRAPS[2], True))
        if "Misplaced field: " in result or self.name == "gateway_call" and set(self.args) - {"tool_name", "args", "instance"}:
            found.append((TRAPS[3], "Misplaced field: " in result))
        if re.match(r"Tool \S+ not found", result):
            found.append((TRAPS[4], "Use gateway_call: " in result))
        return found


TYPES = {t.split(".")[0] for t in TOOLS}


def silent(call):
    return call.name == "execute_script" and call.code.startswith("gateway_call") and call.result == "(no output)"


def read(path):
    calls, open_calls, turn = [], [], 0
    for block in re.split(r"(?m)^(?=\[\d{4}-\d\d-\d\dT[\d:.]+Z\] )", open(path, errors="replace").read()):
        head = re.match(r"\[\d{4}-\d\d-\d\dT([\d:]+)\.\d+Z\] (\S+) *(\S*)", block)
        if head and head[2] == "ASSISTANT":
            turn += 1
            open_calls = [Call(c.strip(), turn) for c in re.findall(r"(?ms)^  \(call\) (.*?)(?=^  \(call\) |\Z)", block)]
            calls += open_calls
        elif head and head[2] == "TOOLRESULT":
            call = next((c for c in open_calls if c.name == head[3] and c.result is None), None)
            if call:
                call.result = block.split("\n", 1)[1].strip() if "\n" in block else ""
                call.time = head[1]
            else:
                print(f"!! result without a call: {path} {head[1]} {head[3]}")
    return calls


def afterwards(calls, number):
    """The next call with the same purpose in a later answer of the model, and the first right one."""
    case, later = calls[number], [c for c in calls[number + 1:] if c.turn > calls[number].turn]
    wanted = case.purposes()
    if not wanted:  # the tool name is not in the call: any gateway tool counts
        same = [c for c in later if c.purposes()]
    else:
        same = [c for c in later if c.purposes() & wanted]
        if not same and not wanted & (TOOLS | set(HELPERS)):  # the gateway has no such tool: the same type counts
            types = {w.split(".")[0] for w in wanted}
            same = [c for c in later if {p.split(".")[0] for p in c.purposes()} & types]
    first = next((c for c in same if c.right()), None)
    return (same[0] if same else None), (later.index(same[0]) if same else None), first, (later.index(first) if first else None)


def field_now(case, call):
    """For a field next to args: where is it in the next call?"""
    names = set(case.args) - {"tool_name", "args", "instance"}
    if case.name != "gateway_call" or not names or call.name != "gateway_call" or not isinstance(call.args.get("args"), dict):
        return ""
    return f" ({', '.join(sorted(names))}: " + ("inside args)" if names <= set(call.args["args"]) else "left out)")


def main():
    jobs, counts, cases, others = [], {}, [], []
    for path in sys.argv[1:]:
        job = re.search(r"job-(\d+)", path)[1]
        jobs.append(job)
        calls = read(path)
        for n, call in enumerate(calls):
            for trap, got in call.traps():
                nxt, between, first, distance = afterwards(calls, n)
                verdict = "none" if nxt is None else "right" if nxt.right() else "wrong"
                cell = counts.setdefault((trap, job), dict(cases=0, text=0, right=0, right_after_text=0, later=0, between=[]))
                cell["cases"] += 1
                cell["text"] += got
                cell["right"] += verdict == "right"
                cell["right_after_text"] += got and verdict == "right"
                cell["later"] += first is not None
                if first is not None:
                    cell["between"].append(distance)
                cases.append((trap, job, call, got, nxt, between, verdict, first, distance))
            result = call.result or ""
            if "Still running: " in result:
                others.append(f"- job {job}, {call.time}: `Still running: ` after `{call.text[:200]}`")
            # what no pattern above can see for certain: read these by hand
            bare = re.search(r"(?<!await )(?<!return )\b(?:gateway_call|list_tool_types|list_tools_for_tool_type|get_tool_detail)\(", call.code)
            if call.name == "execute_script" and bare and not any(t == TRAPS[0] for t, _ in call.traps()):
                others.append(f"- job {job}, {call.time}: script with a call that has no `await` right before it, no such error: "
                              f"`{call.code[max(0, bare.start() - 60):bare.end() + 60]!r}`")
            if call.name == "execute_script" and re.search(r"gateway_call\(\s*[A-Za-z_]\w*\s*\)", call.code):
                others.append(f"- job {job}, {call.time}: script gives gateway_call one variable (object form?)")
            if call.result is None:
                others.append(f"- job {job}: no result for `{call.text[:200]}`")

    print("cases / the model got a new text / next call with the same purpose is right "
          "(of these after a new text) / right at any time later; tool calls in between, up to the first right one\n")
    print("| Trap | " + " | ".join(f"Job {j}" for j in jobs) + " |\n|---|" + "---|" * len(jobs))
    for trap in TRAPS:
        row = []
        for job in jobs:
            c = counts.get((trap, job))
            row.append("0" if not c else f"{c['cases']} / {c['text']} / {c['right']} ({c['right_after_text']}) / {c['later']}"
                       + (f"; {', '.join(map(str, c['between']))}" if c["between"] else ""))
        print(f"| {trap} | " + " | ".join(row) + " |")
    for trap in TRAPS:
        if any(c[0] == trap for c in cases):
            print(f"\n## {trap}")
        for t, job, call, got, nxt, between, verdict, first, distance in cases:
            if t != trap:
                continue
            print(f"- job {job}, {call.time}: `{call.text[:260]}`\n  - the model reads: `{' '.join((call.result or '').split())[:200]}`"
                  f"\n  - new text: {'yes' if got else 'no'}. Next call with the same purpose: **{verdict}**"
                  + (field_now(call, nxt) if nxt and verdict == "right" else "") + (f", {between} calls in between, {nxt.time}: `{nxt.text[:200]}`" if nxt else "")
                  + (f"\n  - first right one: {distance} calls in between, {first.time}: `{first.text[:200]}`"
                     if first and first is not nxt else ""))
    print("\n## Also\n" + ("\n".join(others) or "- nothing"))


main()
