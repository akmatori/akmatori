"""Measures the model server before the demo and decides if 3 hours can be enough.

usage: speed.py <base url of Ollama> <model> <epoch when the investigation must stop>
Prints tokens/s for prompt and output with 2 and 4 threads, then one tool call
through the OpenAI endpoint, as Akmatori calls it. Exit code 1: too slow.
"""
import json, random, sys, time, urllib.request

URL, MODEL, STOP = sys.argv[1], sys.argv[2], int(sys.argv[3])
# A guess for one investigation, fixed before the first run: tokens that the
# server must read (without what its cache holds) and tokens that it writes.
READ, WRITE = 45000, 9000


def post(path, body, timeout=1500):
    request = urllib.request.Request(URL + path, json.dumps(body).encode(), {"Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=timeout) as answer:
        return json.load(answer)


def text(seed):
    words = random.Random(seed)
    return "\n".join(f"line {n}: worker {words.randrange(99)} moved {words.randrange(9999)} boxes to shelf {words.randrange(99)}"
                     for n in range(80))


def speed(threads):
    r = post("/api/generate", {"model": MODEL, "stream": False, "prompt": text(threads) + "\nSummarise the lines.",
                               "options": {"num_thread": threads, "num_predict": 64}})
    read = r["prompt_eval_count"] / r["prompt_eval_duration"] * 1e9
    write = r["eval_count"] / r["eval_duration"] * 1e9
    print(f"SPEED {MODEL} threads={threads} prompt: {r['prompt_eval_count']} tokens, {read:.1f} tokens/s; "
          f"output: {r['eval_count']} tokens, {write:.1f} tokens/s", flush=True)
    return read, write


def tool_call():
    tool = {"type": "function", "function": {
        "name": "gateway_call", "description": "Call an infrastructure tool.",
        "parameters": {"type": "object", "required": ["tool_name", "args"], "properties": {
            "tool_name": {"type": "string"}, "instance": {"type": "string"}, "args": {"type": "object"}}}}}
    question = ('Use gateway_call with tool_name "ssh.execute_command", instance "office" and args '
                '{"command": "uptime", "servers": ["printer-7"]}.')
    began = time.time()
    r = post("/v1/chat/completions", {"model": MODEL, "stream": False, "tools": [tool], "reasoning_effort": "medium",
                                      "max_completion_tokens": 2000, "messages": [{"role": "user", "content": question}]})
    message = r["choices"][0]["message"]
    calls = message.get("tool_calls") or []
    print(f"TOOL CALL {MODEL} {'yes' if calls else 'NO'} after {time.time() - began:.0f} s, usage {json.dumps(r.get('usage'))}")
    print(json.dumps(calls or message)[:1500], flush=True)


speed(2)
read, write = speed(4)
tool_call()  # no num_thread here: this loads the model with the settings of the run
need, left = READ / read + WRITE / write, STOP - time.time()
print(f"ESTIMATE {READ} tokens read and {WRITE} written need {need / 60:.0f} min, {left / 60:.0f} min are left")
sys.exit(1 if need > left else 0)
