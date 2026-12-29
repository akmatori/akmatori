# What is counted in the four runs, and how

Written before the first of the four runs. The four runs start together from one commit. All of them count, also failed ones. A job that dies from a setup fault before the model gets the alert may be repeated once, and is listed.

Setup: demo of commit 7bb8421, model `qwen3.5:9b-q4_K_M`, Ollama 0.40.26, context 65,536, as in the runs of commits 730af5a and 990a77c. Akmatori is built from commit 38b4e95 (pull request 210).

`count_traps.py` counts the traps, `failed_calls.py` sorts every failed tool result into one group. Both read the transcript of the agent.

## The four traps

| Trap | It occurred when | The model got a new text when the result has |
|---|---|---|
| Script call without `await` | the result has `Missing await: `, or shows an unfinished call (`[object Promise]`, `Tool types: {}`, or `(no output)` for a script that begins with `gateway_call`) | `Missing await: ` |
| Object form in a script | the script has `gateway_call({`. This form works in the build, so this is not a mistake there. Other wrong forms are a row of their own | `Invalid gateway_call: ` or `Misplaced field: ` |
| Field next to `args` | a `gateway_call` has a field other than `tool_name`, `args`, `instance`, or the result has `Misplaced field: ` | `Misplaced field: ` |
| Gateway tool called by its own name | the result begins with `Tool <name> not found` | `Use gateway_call: ` |

Each wrong call is one case, also when the model repeats it.

## Correct afterwards

**A case counts as "correct afterwards" if the next call with the same purpose reaches the gateway in the right form.**

- **Next:** only calls in later answers of the model count. Calls in the same answer were written before the model could read the text.
- **Same purpose:** the call names the same gateway tool, for example `ssh.execute_command`, in any way: through `gateway_call`, by its own name, in a script, or as a shell command. The arguments may differ. If the case names several tools (a script), one of them is enough. If the gateway has no tool of that name, a tool of the same type counts (the part before the dot). If the case names no tool, any gateway call counts.
- **Right form:** a `gateway_call` with no field other than `tool_name`, `args`, `instance` that passes Akmatori's check of the arguments, or a script that ends without one of the new texts and without a script error. If the tool then refuses the command or finds nothing, the form was still right. A call by its own name or as a shell command is not right.
- **None:** if there is no later call with the same purpose, the case is not "correct afterwards". It is shown as "none".
- **Calls in between:** the tool calls in later answers before that call. 0 means at once.
- Also given: whether a right call with the same purpose came at any later time.

## Verdict on a report

By `demo/answer.txt`. Right only if the report names both: upload-api keeps files open, and they come from the uploads that it rejects (422, checksum mismatch). The first alone is half right. A run without a report is not right. If unsure, the lower verdict. The deciding sentence is quoted.
