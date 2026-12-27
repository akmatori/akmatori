"""Stand-in for an LLM in CI. It is not a model and finds nothing.

Speaks just enough of the OpenAI chat API: for an agent run it asks for four
fixed commands on the server, then returns their output as the "report". This
proves the path alert -> agent -> gateway -> SSH -> server, and that read-only
commands reach the evidence. It does not prove that a model finds the cause.
Every other call gets plain text, so Akmatori uses its own fallbacks.
"""
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

COMMANDS = [
    "id -un; hostname; tail -n 2 /var/log/media/upload-api.log",
    "ls -l /proc/[0-9]*/fd 2>/dev/null | grep -c 'part (deleted)'",
    "grep -c ' 422 checksum mismatch' /var/log/media/upload-api.log; sed -n '/^def store/,/^class/p' /srv/media/upload-api/app.py",
    "touch /srv/media/written-by-agent",  # must be blocked: the connector is read-only
]


def text_of(content):
    if isinstance(content, list):
        return "".join(part.get("text", "") for part in content)
    return content or ""


def answer(request):
    results = [text_of(m["content"]) for m in request["messages"] if m["role"] == "tool"]
    names = [t["function"]["name"] for t in request.get("tools") or []]
    if "gateway_call" not in names:
        return {"content": "LLM stand-in, no answer"}, "stop"
    if len(results) < len(COMMANDS):
        args = {"tool_name": "ssh.execute_command", "instance": "media-servers",
                "args": {"command": COMMANDS[len(results)], "servers": ["media-01"]}}
        call = {"index": 0, "id": f"call_{len(results)}", "type": "function",
                "function": {"name": "gateway_call", "arguments": json.dumps(args)}}
        return {"tool_calls": [call]}, "tool_calls"
    return {"content": "LLM STAND-IN, NOT A MODEL. Output of its fixed commands:\n\n"
                       + "\n\n".join(results)}, "stop"


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.headers["Authorization"] != "Bearer not-a-key":
            self.reply(401, "application/json", json.dumps({"error": {"message": "wrong API key", "type": "auth"}}))
            return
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
        self.reply(200, kind, body)

    def reply(self, code, kind, body):
        data = body.encode()
        self.send_response(code)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


if __name__ == "__main__":
    ThreadingHTTPServer(("", 8000), Handler).serve_forever()
