"""Sets up Akmatori over its API, sends the alert and waits for the report.

usage: investigate.py <folder with plants.json> <private key> <folder for the results>
"""
import json, secrets, sys, time, urllib.error, urllib.request

data, key, out = sys.argv[1:]
plants = json.load(open(f"{data}/plants.json"))
URL, token = "http://localhost:8080", None


def api(method, path, body=None, headers=None):
    headers = {"Content-Type": "application/json", **(headers or {})}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    request = urllib.request.Request(URL + path, json.dumps(body).encode() if body is not None else None, headers, method=method)
    try:
        answer = urllib.request.urlopen(request, timeout=30).read()
    except urllib.error.HTTPError as e:
        sys.exit(f"{method} {path}: {e.code} {e.read()[:500]}")
    return json.loads(answer) if answer.strip()[:1] in (b"{", b"[") else answer


def wait(text, test):
    for _ in range(90):
        try:
            result = test()
        except (OSError, SystemExit, ValueError):
            result = None
        if result:
            return result
        time.sleep(2)
    sys.exit(f"timeout: {text}")


wait("API", lambda: "setup_required" in api("GET", "/auth/setup-status"))
password = secrets.token_urlsafe(18)
token = api("POST", "/auth/setup", {"password": password, "confirm_password": password})["token"]
row = next(c for c in api("GET", "/api/settings/llm")["configs"] if c["provider"] == "custom")
api("PUT", f"/api/settings/llm/{row['id']}", {"api_key": "not-a-key", "model": "stand-in", "base_url": "http://llm-stand-in:8000/v1"})
api("PUT", f"/api/settings/llm/{row['id']}/activate")
wait("agent worker", lambda: api("GET", "/api/system/status")["worker"]["connected"])

ssh = next(t["id"] for t in api("GET", "/api/tool-types") if t["name"] == "ssh")
tool = api("POST", "/api/tools", {"tool_type_id": ssh, "name": "app-servers", "logical_name": "app-servers", "settings": {
    "ssh_hosts": [{"hostname": "app-01", "address": "app-01", "user": "ops", "port": 22, "allow_write_commands": False}]}})
api("POST", f"/api/tools/{tool['id']}/ssh-keys", {"name": "ops", "private_key": open(key).read(), "is_default": True})
hook = secrets.token_hex(24)
source = api("POST", "/api/alert-sources", {"source_type_name": "alertmanager", "name": "monitoring", "webhook_secret": hook})

labels = {"alertname": "OrdersDatabaseDown", "job": "postgres", "severity": "critical",
          "instance": f"postgres://probe:{plants['alert: host']}@app-01:5432/orders"}
alert = {"version": "4", "status": "firing", "groupKey": "{}", "groupLabels": {}, "commonLabels": labels, "commonAnnotations": {},
         "alerts": [{"status": "firing", "labels": labels, "startsAt": time.strftime("%FT%TZ", time.gmtime()),
                     "fingerprint": secrets.token_hex(8), "annotations": {
                         "summary": "orders answers 500",
                         "description": f"Check failed: host=app-01 user=probe password={plants['alert: description']} dbname=orders"}}]}
api("POST", f"/webhook/alert/{source['uuid']}", alert, {"X-Alertmanager-Secret": hook})

incident = wait("incident", lambda: api("GET", "/api/incidents")["data"])[0]["uuid"]
done = wait("report", lambda: (lambda i: i["status"] not in ("pending", "running") and i)(api("GET", f"/api/incidents/{incident}")))
print("incident", incident, done["status"], [(r["status"], r.get("error_message")) for r in done["runs"]])
json.dump(done, open(f"{out}/incident.json", "w"), indent=1)
open(f"{out}/full-log.txt", "w").write(done["full_log"])
