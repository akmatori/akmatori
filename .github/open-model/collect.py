"""Saves the incident after the run and prints it into the job log.

usage: collect.py <Akmatori URL> <file with the admin password> <incidents folder> <output folder>
Works for a finished, a failed and an unfinished investigation.
"""
import glob, json, os, shutil, sys, urllib.request
from datetime import datetime

URL, PASSWORD, WORKSPACES, OUT = sys.argv[1:5]
token = None


def call(path, body=None):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    request = urllib.request.Request(URL + path, json.dumps(body).encode() if body else None, headers)
    with urllib.request.urlopen(request, timeout=60) as answer:
        return json.load(answer)


def save(name, content):
    with open(os.path.join(OUT, name), "w") as f:
        f.write(content if isinstance(content, str) else json.dumps(content, indent=1))


def when(text):
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


def starts(value):
    """Every startsAt in an alert payload, however deep it is nested."""
    if isinstance(value, dict):
        return [v for k, v in value.items() if k == "startsAt"] + [x for v in value.values() for x in starts(v)]
    return [x for v in value for x in starts(v)] if isinstance(value, list) else []


def block(title, text, lines=None, size=250_000):
    """Prints a text into the job log; with a limit in lines, the rest is only in the archive at the end."""
    kept = text if lines is None else "\n".join(text.split("\n")[:lines]).encode()[:size].decode(errors="ignore")
    if kept != text:
        kept += f"\nLEFT OUT HERE: the rest, {len(text) - len(kept)} of {len(text)} characters. The file in the archive at the end is complete."
    text = kept
    print(f"----- BEGIN {title} -----\n{text}\n----- END {title} -----", flush=True)


def transcript(path):
    """The agent's own session file as text: every thought, call and result."""
    lines = []
    for raw in open(path):
        try:
            entry = json.loads(raw)
        except ValueError:  # the run was stopped while the agent wrote this line
            lines.append("(incomplete line) " + raw[:600])
            continue
        message = entry.get("message")
        if not message:
            lines.append(f"[{entry.get('timestamp', '')}] ({entry.get('type')}) {raw.strip()[:600]}")
            continue
        usage = message.get("usage")
        lines.append(f"\n[{entry.get('timestamp', '')}] {message['role'].upper()} {message.get('toolName', '')} "
                     f"{message.get('stopReason', '')} {message.get('errorMessage', '')} {json.dumps(usage) if usage else ''}")
        content = message.get("content")
        for part in [{"type": "text", "text": content}] if isinstance(content, str) else content or []:
            if part["type"] == "thinking":
                lines.append("  (thinking) " + part["thinking"])
            elif part["type"] == "toolCall":
                lines.append(f"  (call) {part['name']} {json.dumps(part['arguments'], ensure_ascii=False)}")
            else:
                lines.append("  " + part.get("text", json.dumps(part)[:300]))
    return "\n".join(lines)


os.makedirs(OUT, exist_ok=True)
for path in sorted(glob.glob(os.path.join(WORKSPACES, "*", ".sessions", "**", "*.jsonl"), recursive=True)):
    name = "transcript-" + os.path.basename(path).removesuffix(".jsonl") + ".txt"
    try:
        save(name, transcript(path))
        shutil.copy(path, os.path.join(OUT, name.replace(".txt", ".jsonl")))  # the original, too large for workspaces.tar
        block(name, open(os.path.join(OUT, name)).read(), 1500)
    except (ValueError, KeyError, TypeError) as error:
        print(f"cannot render {path}: {error!r}")

with open(PASSWORD) as f:
    token = call("/auth/login", {"username": "admin", "password": f.read().strip()})["token"]
incidents = call("/api/incidents")["data"]
print(f"incidents: {len(incidents)}")
for n, uuid in enumerate(i["uuid"] for i in incidents):
    incident, alerts = call("/api/incidents/" + uuid), call(f"/api/incidents/{uuid}/alerts")
    save(f"incident-{n}.json", incident)
    save(f"alerts-{n}.json", alerts)
    save(f"full-log-{n}.txt", incident.get("full_log") or "")
    save(f"report-{n}.txt", incident.get("response") or "")
    block(f"FULL LOG {n}", incident.get("full_log") or "(empty)", 1000)
    block(f"REPORT {n}", incident.get("response") or "(no report)")
    print(f"RESULT {n} status={incident['status']} title={incident.get('title')!r}")
    sent = starts([a.get("raw_payload") for a in alerts])
    print(f"RESULT {n} alert sent {sent}, incident created {incident.get('created_at')}")
    for run in incident.get("runs") or []:
        keys = ("provider", "model", "thinking_level", "status", "outcome", "input_tokens", "cache_read_tokens",
                "output_tokens", "tokens_used", "execution_time_ms", "error_message", "started_at", "completed_at")
        print(f"RESULT {n} run " + json.dumps({k: run.get(k) for k in keys}))
        if sent and run.get("completed_at"):
            print(f"RESULT {n} from alert to report: {(when(run['completed_at']) - when(sent[0])).total_seconds():.0f} s")
