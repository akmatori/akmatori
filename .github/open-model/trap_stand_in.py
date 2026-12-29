"""Stand-in for an LLM that makes each wrong gateway call once. It is not a model and finds nothing.

Uses demo/ci/llm_stand_in.py for the protocol. Its transcript shows that the
build has the new error texts, and that count_traps.py and failed_calls.py find them.
"""
import json, sys

sys.path.insert(0, "/")
import llm_stand_in as base

SSH = '"ssh.execute_command", {command: "uptime", servers: ["media-01"]}, "media-servers"'
CALLS = [
    ("runbooks.search", {"query": "upload-api"}),                                                     # by its own name
    ("gateway_call", {"tool_name": "runbooks.search", "args": {"query": "upload-api"}}),              # right
    ("gateway_call", {"tool_name": "ssh.execute_command", "args": {"command": "uptime"}, "servers": ["media-01"]}),
    ("bash", {"command": 'gateway_call("ssh.execute_command", {"command": "uptime"})'}),              # wrong again
    ("gateway_call", {"tool_name": "ssh.execute_command", "instance": "media-servers",
                      "args": {"command": "uptime", "servers": ["media-01"]}}),                       # right
    ("execute_script", {"code": f"const r = gateway_call({SSH});\nconsole.log(r);"}),                 # no await
    ("execute_script", {"code": f"const r = await gateway_call({SSH});\nconsole.log(JSON.stringify(r));"}),
    ("execute_script", {"code": 'return await gateway_call({ tool_name: "ssh.execute_command", instance: "media-servers", '
                                'args: { command: "uptime" } });'}),                                  # object form, works
    ("execute_script", {"code": 'return await gateway_call("ssh.execute_command", "uptime");'}),      # args is no object
    ("execute_script", {"code": 'return await gateway_call({ tool_name: "ssh.execute_command", args: { command: "uptime" }, '
                                'servers: ["media-01"] });'}),                                        # field next to args
    ("execute_script", {"code": f"gateway_call({SSH}).then((r) => console.log(r));\nreturn 'done';"}),  # still running
    ("memory.search", {"query": "upload-api"}),                                                       # never made right
]


def answer(request):
    done = sum(m["role"] == "tool" for m in request["messages"])
    if "gateway_call" not in [t["function"]["name"] for t in request.get("tools") or []]:
        return {"content": "LLM stand-in, no answer"}, "stop"
    if done < len(CALLS):
        name, args = CALLS[done]
        return {"tool_calls": [{"index": 0, "id": f"call_{done}", "type": "function",
                                "function": {"name": name, "arguments": json.dumps(args)}}]}, "tool_calls"
    return {"content": "LLM STAND-IN, NOT A MODEL. It made each wrong call once."}, "stop"


base.answer = answer
base.ThreadingHTTPServer(("", 8000), base.Handler).serve_forever()
