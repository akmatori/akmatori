"""Which planted secrets reached the LLM and the stored run log?

usage: check.py <masked|open> <folder with plants.json and requests.jsonl> <folder with full-log.txt and agent_runs.sql>
"""
import json, re, sys, urllib.parse

mode, data, out = sys.argv[1:]
plants = json.load(open(f"{data}/plants.json"))
requests = open(f"{data}/requests.jsonl").read()
log = open(f"{out}/full-log.txt").read()
table = open(f"{out}/agent_runs.sql").read()
half = plants["partial output"][: len(plants["partial output"]) // 2]
search = {name: value for name, value in plants.items()}
search["partial output, cut in the middle"] = f"DB_PASSWORD={half}"


def spellings(value):
    """The value as it stands in a file, in JSON, in JSON inside JSON and in a URL."""
    in_json = json.dumps(value)[1:-1]
    return {value, in_json, json.dumps(in_json)[1:-1], urllib.parse.quote(value, safe="")}


def parts(value):
    """Six characters in a row are too much: a password must be masked as a whole."""
    return {s[i:i + 6] for s in spellings(value) for i in range(len(s) - 5)}


def found(value, text):
    if mode == "masked":
        return any(part in text for part in parts(value))
    return any(s in text for s in spellings(value))


# Only the name, host and severity of an alert are in the head of the log.
not_in_log = {"alert: description"}

bad = []
print(f"{len(requests.splitlines())} LLM requests, {len(log)} characters of log\n")
print("| Planted secret | in a request to the LLM | in the run log |\n|---|---|---|")
for name, value in search.items():
    if name.startswith("partial output, cut"):
        seen = value in requests, value in log or value in table
    elif name == "partial output":
        # Its halves are the arguments of the command, so only the whole counts.
        seen = value in requests, value in log or value in table
    else:
        seen = found(value, requests), found(value, log) or found(value, table)
    want = (False, False) if mode == "masked" else (True, name not in not_in_log)
    print(f"| {name} | {'yes' if seen[0] else 'no'} | {'yes' if seen[1] else 'no'} |{'' if seen == want else '  <-- not as expected'}")
    if seen != want:
        bad.append(name)

# The evidence: the app has the password from before the change.
error = 'password authentication failed for user "orders"'
places = {"LLM": requests.replace("\\n", "\n"), "log": log}
for place, text in places.items():
    app = re.search(r"DATABASE_URL=postgres://orders:(\S+?)@127\.0\.0\.1:5432/orders", text)
    now = re.search(r"db\.env:POSTGRES_PASSWORD=([^\s\"\\]+)", text)
    old = re.search(r"db\.env\.2026-12-20:POSTGRES_PASSWORD=([^\s\"\\]+)", text)
    if not (app and now and old and error in text.replace('\\"', '"')):
        bad.append(f"evidence missing for the {place}")
        continue
    code = lambda m: re.sub(r"\[MASKED:[a-z-]+#(\w+)\]", r"\1", m[1]) if mode == "masked" else "..."
    print(f"\n{place}: app {app[1] if mode == 'masked' else '...'}, database {now[1] if mode == 'masked' else '...'}, "
          f"before the change {old[1] if mode == 'masked' else '...'}")
    if mode == "masked" and not (code(app) == code(old) != code(now) and "[" not in code(app) + code(now)):
        bad.append(f"the {place} does not show that the passwords differ")
print("\nNOT AS EXPECTED: " + ", ".join(bad) if bad else "\nas expected")
sys.exit(bool(bad))
