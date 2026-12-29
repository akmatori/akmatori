"""Prints the facts of one job from its files, so that no number is typed by hand. usage: facts.py <folder of the job>

The folder holds job.log and the files of out/ (see unpack.py).
"""
import glob, json, os, re, sys
from datetime import datetime

folder = sys.argv[1]
path = lambda name: next(iter(glob.glob(f"{folder}/{name}") + glob.glob(f"{folder}/out/{name}")), None)
read = lambda name: open(path(name), errors="replace").read() if path(name) else ""
job, ollama, api, agent = read("job.log"), read("ollama.log"), read("akmatori-api.log"), read("akmatori-agent.log")
stamp = r"^(\d{4}-\d\d-\d\dT[\d:]+)\.\d+Z (?:.*)"


def show(title, pattern, text, limit=40):
    found = [m.group(0)[:260] for m in re.finditer(pattern, text, re.M)]
    print(f"\n## {title}: {len(found)}")
    for line in found[:limit]:
        print("  " + line)
    if len(found) > limit:
        print(f"  ... {len(found) - limit} more")


for line in job.split("\n"):
    if line.startswith(("SPEED ", "TOOL CALL ", "ESTIMATE ", "RESULT ", '{"name":"', "deleted .part", "lines: ")) or "Model name" in line:
        print(line[:900])
turns = [m for m in re.finditer(r"prompt eval time = +([\d.]+) ms / +(\d+) tokens .*?\n(?:.*\n)*?.*?eval time = +([\d.]+) ms / +(\d+) tokens", ollama)]
print("\n## requests to the model (prompt tokens read, s | tokens written, s)")
for m in turns:
    print(f"  {int(m[2]):6} {float(m[1]) / 1000:7.0f} s | {int(m[4]):5} {float(m[3]) / 1000:7.0f} s")
sizes = [int(n) for n in re.findall(r"stop processing: n_tokens = (\d+), truncated = 0", ollama)]
print(f"\nlargest conversation: {max(sizes, default=0)} tokens; not truncated: {len(sizes)} requests")
show("cut prompts (must be 0)", r".*(truncating input|slot context shift|truncated = 1).*", ollama)
show("control: the debug level is on", r".*level=DEBUG source=sched.go.*", ollama, 1)
show("model server warnings", r".*level=(WARN|ERROR).*", ollama)
show("model server answers", r".*\[GIN\].*(chat/completions|generate).*", ollama)
show("side calls that failed", r".*(llm call failed|LLM call failed).*", api)
show("agent worker", r".*(Received message|completed|error|Error:|timed out|retry).*", "\n".join(l for l in agent.split("\n") if "503" not in l))
memory = [int(m) for m in re.findall(r"^Mem: +\d+ +(\d+)", read("samples"), re.M)]
swap = [int(m) for m in re.findall(r"^Swap: +\d+ +(\d+)", read("samples"), re.M)]
print(f"\n## memory used: at most {max(memory, default=0)} MiB of 16 GB, swap at most {max(swap, default=0)} MiB")
transcripts = "".join(read(os.path.basename(f)) for f in glob.glob(f"{folder}/**/transcript-*.txt", recursive=True))
show("tool calls of the agent", r"^  \(call\) .*", transcripts, 80)
show("run without a report", r".*No report: .*", read("report-0.txt") + "\n" + read("full-log-0.txt") + "\n" + read("incident-0.json"))
show("transcript: internet or the answer (must be 0)", r".*(github|githubusercontent|answer\.txt|https?://(?!127|localhost)|curl|wget|akmatori-demo|demo\.sh).*", transcripts)
