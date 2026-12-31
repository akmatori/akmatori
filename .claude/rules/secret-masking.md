---
paths:
  - "**/secretmask/**"
  - "**/agent-worker/src/secret-mask*.ts"
  - "**/agent-worker/src/tool-output-*.ts"
  - "**/internal/database/models_agent_runs.go"
  - "**/tests/fixtures/secret_mask_cases.json"
---

# Secret masking

User docs: `docs/secret-masking.md`. Evidence wins over secrecy: miss a rare format rather than damage
a normal log line.

- the rules exist three times: `agent-worker/src/secret-mask.ts`, `internal/secretmask/secretmask.go`
  and its copy in `mcp-gateway/internal/secretmask/` (a test compares the two Go files byte by
  byte). Same functions in the same order; change all three together
- `tests/fixtures/secret_mask_cases.json` is run by all three. For each new rule add the secret AND the
  harmless lines that look like it. `{+}` splits a token so that secret scanners stay quiet
- hand-written scanner, linear in the length of the text. No regular expression over the whole text:
  a tool result can be one line of several MB. Tests keep 1 MB of log below 100 ms
- text that is masked is cut only with `cutMasked`: the rest of a mark would get a wrong code
- the lists of gaps in `docs/secret-masking.md` and `open` in the shared cases belong together; a test compares them
- `tests/fixtures/secret_mask_logs.txt` has lines as real programs write them, one per line. All three run
  them raw, in JSON and in JSON inside JSON. A new harmless line that gets damaged goes there first
- a value without quotes ends at a blank in `NAME=value` and YAML lines; elsewhere `, ; & | < "` end it
  only when the text around says so (`isNextField`, `isTail`, `quoteCloses`). Cutting it too early
  leaves a part readable AND gives a wrong code. Test new rules with random passwords in all formats
  (`special characters in a password` in `secret-mask.test.ts`)
- a quote after the separator may END a text: `grep 'password=' file; echo 'x'`. `closesText` follows the
  open quotes of the line for that. Test harmless lines with quotes, raw and inside JSON
- `${NAME:-x}`: only `x` can be a secret (`expansion`). `endsPattern` and `endReplacement` know the
  patterns of awk, sed and grep. The agent uses such commands, so test them for each new rule
- arguments count only behind a program that is the command (`startsCommand`), not in `journalctl -u mysql -p err`
- structured results are masked BEFORE `toModelText`, which drops the quotes
- mark: `[MASKED:<kind>#<code>]`; code = HMAC of the value with a key per worker process, over the
  plain value (without JSON escapes, URL-decoded, base64-decoded in a Kubernetes Secret), so that
  a password gets one code in the formats of `one_code`. A value that is masked only in part has the
  code of that part. Go marks have no code. A mark is never masked again
- worker, before the text is cut (half a key has no known format): `limitToolOutput`, the
  `tool_result` hook, the gateway preview. The files in `tool_outputs/` keep the original.
  `secret-mask-extension.ts` covers the system prompt, messages, arguments of earlier calls and
  compaction; `AgentRunner.runMasked` covers all output frames and the result
- API: `database.RunText` for `full_log`, `response`, `error_message`, `fallback_reason`: the head of
  the log holds the alert text, which the worker never sent back
- `AKMATORI_MASK_SECRETS=0` (API and worker) turns it off, except for memories
