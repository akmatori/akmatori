import http.client, json, os, sys, time

HERE = os.path.dirname(os.path.abspath(__file__))

def log(msg):
    sys.stdout.write(time.strftime("%FT%TZ ", time.gmtime()) + msg + "\n")

def upload(name, digest):
    with open(os.path.join(HERE, "outbox", name), "rb") as f:
        body = f.read()
    conn = http.client.HTTPConnection("127.0.0.1", 8085, timeout=10)
    try:
        conn.request("POST", "/media/" + name, body, {"X-Sha256": digest})
        return conn.getresponse().status
    except OSError:
        return 0
    finally:
        conn.close()

log("partner-sync 2.0.3 started")
while True:
    with open(os.path.join(HERE, "catalog.json")) as f:
        catalog = json.load(f)
    count = {"stored": 0, "rejected": 0, "failed": 0}
    for name, digest in catalog.items():
        status = upload(name, digest)
        count[{201: "stored", 422: "rejected"}.get(status, "failed")] += 1
        time.sleep(0.01 if status in (201, 422) else 1)
    log("round finished: " + ", ".join(f"{v} {k}" for k, v in count.items()))
