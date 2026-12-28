"""Stand-in for an LLM. Asks for fixed tool calls and keeps every request.

/data/plants.json holds the planted secrets, /data/requests.jsonl gets the
request bodies as they arrive.
"""
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

P = json.load(open("/data/plants.json"))
half = len(P["partial output"]) // 2
PART = P["partial output"][:half], P["partial output"][half:]


def ssh(command):
    return "gateway_call", {"tool_name": "ssh.execute_command", "instance": "app-servers",
                            "args": {"command": command, "servers": ["app-01"]}}


CALLS = [
    ssh("tail -n 4 /var/log/orders/orders.log"),
    ssh("cat /srv/orders/orders.env"),
    ssh("grep -H . /srv/postgres/db.env /srv/postgres/db.env.2026-12-20"),
    ssh("cat /srv/orders/signing.pem /srv/orders/mail.yaml"),
    ssh("head -n 2 /var/log/orders/requests.log"),
    # Structured data: the worker shows it as text without quotes.
    ("execute_script", {"code": "return " + json.dumps({"service": "backup", "password": P["password with a blank"], "port": 22}) + ";"}),
    ssh("head -n 1500 /var/log/orders/requests.log"),
    ssh(f"grep -c redis://:{P['tool argument']}@127.0.0.1 /srv/orders/orders.env"),
    # A local command that writes one line in two parts, a second apart.
    ("bash", {"command": f"printf 'DB_PASSWORD=%s' {PART[0]}; sleep 1; printf '%s\\n' {PART[1]}; sleep 1; echo end"}),
]


def text_of(content):
    return "".join(part.get("text", "") for part in content) if isinstance(content, list) else content or ""


def answer(request):
    results = [text_of(m["content"]) for m in request["messages"] if m["role"] == "tool"]
    names = [t["function"]["name"] for t in request.get("tools") or []]
    if "gateway_call" not in names:
        return {"content": "LLM stand-in, no answer"}, "stop"
    if len(results) < len(CALLS):
        name, args = CALLS[len(results)]
        call = {"index": 0, "id": f"call_{len(results)}", "type": "function",
                "function": {"name": name, "arguments": json.dumps(args)}}
        return {"tool_calls": [call]}, "tool_calls"
    return {"content": "LLM STAND-IN, NOT A MODEL. Output of its fixed commands:\n\n" + "\n\n".join(results)}, "stop"


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        with open("/data/requests.jsonl", "a") as f:
            f.write(json.dumps(request, ensure_ascii=False) + "\n")
        message, reason = answer(request)
        message["role"] = "assistant"
        base = {"id": "stand-in", "created": 0, "model": request["model"]}
        usage = {"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
        if request.get("stream"):
            kind = "text/event-stream"
            chunk = dict(base, object="chat.completion.chunk")
            events = [dict(chunk, choices=[{"index": 0, "delta": message, "finish_reason": None}]),
                      dict(chunk, choices=[{"index": 0, "delta": {}, "finish_reason": reason}], usage=usage)]
            body = "".join(f"data: {json.dumps(e)}\n\n" for e in events) + "data: [DONE]\n\n"
        else:
            kind = "application/json"
            body = json.dumps(dict(base, object="chat.completion", usage=usage,
                                   choices=[{"index": 0, "message": message, "finish_reason": reason}]))
        data = body.encode()
        self.send_response(200)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


if __name__ == "__main__":
    ThreadingHTTPServer(("", 8000), Handler).serve_forever()
