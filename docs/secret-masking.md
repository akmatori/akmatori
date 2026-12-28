# Secret masking

Akmatori replaces many passwords, private keys and tokens by marks before text goes to the LLM and into
the run log. [It misses some](#what-it-does-not-catch). A mark takes the place of what the rules take
for the value, and the text around it stays:

```text
DB_PASSWORD=[MASKED:password#1f3a9c]
FATAL:  password authentication failed for user "app"
```

- **The word after `MASKED:`** is the kind of secret.
- **The code after `#`** is made from the masked text. It helps to see, for example, that an app uses
  another password than the database. When both values are masked whole, equal codes almost always mean
  equal values, and different codes usually mean different values. When
  [only a part is masked](#when-only-a-part-is-masked), codes can mislead.
- **The code is an HMAC,** cut to 6 characters. The agent worker makes a new random key for it at each
  start and does not store it. So don't compare codes from before and after a restart.
- **Marks without a code** come from the API and the MCP Gateway, for example in the alert text at the
  head of the log and in memories.

When a line is unclear, the rules are meant to leave it alone, so that the investigation keeps its
evidence. [Some harmless values are masked all the same](#harmless-values-that-are-masked).

## What it looks for

These are examples. For most rows there are also forms that are missed, see below.

| Kind | Examples |
|---|---|
| Settings with a telling name | `DB_PASSWORD=...`, `password: ...`, `"api_key": "..."`, `client_secret`, `auth_token`, `Pwd=...;`, `<password>...</password>`, and `name: DB_PASSWORD` with `value: ...` in a manifest |
| Passwords in URLs | `postgres://app:...@db/shop`, `redis://:...@cache`, `app:...@tcp(db:3306)/shop` |
| Private keys | PEM and OpenPGP blocks, also in base64 as in a kubeconfig. The BEGIN and END lines of a block usually stay |
| Kubernetes Secrets | the values under `data` and `stringData` when `kind: Secret` is in the text, YAML and JSON |
| Tokens with a known form | JWT, AWS key IDs, GitHub, GitLab, Slack, Google, Stripe, Vault, npm, Grafana, OpenAI, Anthropic and others |
| HTTP | `Authorization: Bearer ...`, `Authorization: Basic ...`, Slack and Discord webhook URLs |
| Arguments of well-known programs | `mysql -p...`, `redis-cli -a`, `sshpass -p`, `curl -u user:...`, `mongosh -p`, `docker login -p`, `ldapsearch -w`, `kubectl --token` |
| Others | password hashes as in `/etc/shadow`, `IDENTIFIED BY '...'`, `requirepass` |

The rules also look for passwords with special characters. Our tests check with random passwords from
letters, digits and `!@#$%^&*` that one password gets one code in a `.env` file, YAML, JSON and a URL,
also where `&` is written as `%26` or `\u0026`.

Empty values and common placeholders in plain text stay, for example `${DB_PASSWORD}`, `<no value>`,
`changeme` and `***`.

## Where it works

- **Text for the LLM:** the alert or question, follow-ups, the system prompt, tool results, the
  arguments of earlier tool calls, and short calls such as titles and summaries.
- **The run log:** output of tools, also partial output, their arguments, errors, and the final answer.
- **Memories:** the description, the text and the evidence note that an agent or the memory pass saves.

Tools run with the arguments as the agent wrote them. The credentials in the connector settings are not
changed.

## What it does not catch

**Do not rely on it to keep all secrets away from a hosted LLM.** The lists below are examples, not a
complete list. A value in them can be masked all the same, for example when it is a GitHub token.

These usually stay readable:

- a password in a sentence ("the password is ..."), or in a setting with a name that says nothing
- a secret that is encoded, compressed or encrypted (except base64 where the table above says so),
  or split over several lines, commands or tool results
- token formats that are not in the table, such as your own
- a value in a table, where only blanks stand between the name and the value
- arguments of other programs, such as `deploy --password Jd83nsLq`
- `-p` and similar short arguments after a program name that the rules take for an ordinary word:
  `the script calls mysql -uapp -pJd83nsLq`, `watch -d mysql -uapp -pJd83nsLq`
- a password after `-p` that starts with `-`: `mysql -uapp -p'-Jd83nsLq'`
- a default that is no known token, for a variable whose name says nothing:
  `redis://:${PW:-Jd83nsLq}@cache-01:6379/0`
- names, email addresses, IP addresses, host names and customer data
- cookies and session IDs
- what is in a picture

**Some values look like something else.** They usually stay readable, or a part of them does.

Passwords, also in quotes and in JSON:

| The password | Example |
|---|---|
| looks like a variable or a placeholder | `$secretword`, `${abc}1`, `$(abc1`, `{{ abc1`, `{abc:1`, `<abc>1`, `(abc)`, `%abc%`, `*abc`, `!abc`, `[abc]`, `***abc`, `xxxx`, `ab://c1`, `.*abc`, `:abc`, `&abc`, `__ABC__`, `$ab-c:d1`, `$ab->c1`, `[^abc`, `('abc` |
| looks like a path, a reference or an algorithm, or starts like a date or a hexadecimal number | `/abc/def`, `@/abc/def`, `vault:abc/d1`, `hmac-sha256:abc`, `ENC(abc12)`, `abc/def/ghi`, `sha512crypt`, `2026-01-02Xy`, `0x1f2e3d` |
| is a status word, a default or an example from a manual, a rule for a form, or the name of a setting or an error | `min:abc12`, `postgres://app:new_password@db/shop`, `missing`, `changeme`, `change-my-mind`, `your-secret`, `password`, `adminPassword`, `BadLuckError` |
| has fewer than 4 characters | `ab1` |

Passwords in quotes:

| The password | Example |
|---|---|
| has blanks and a word that is common in messages, such as `is`, `for`, `from`, `not`, `must` or `failed` | `"password": "winter is coming 2026"` |
| starts with a blank, after a name without quotes | `password: " Jd83nsLq"` |

Passwords without quotes:

| The password | Example |
|---|---|
| looks like source code or a reference | `password: !abc def12`, `password=abc(1)`, `password=abc.def`, `password=abc\|\|def`, `password=vault:abc123` |
| has only digits, and fewer than 6 | `login password=12345 failed`, `mysql -p3307 shop` |
| stands after `password:` in the middle of a line, with more text behind it, and has no digit, no letter from A to Z or fewer than 6 characters, or only small letters and digits joined by `-`, `.` or `/`, or starts like `abc=` or `abc:` | `login password: YjKJRhnASAmaMBp host: db`, `login password: 密码12345 host: db`, `login password: red-fox-12 host: db`, `login password: abc=Jd83nsLq failed`, `login password: ab:cd12 failed` |
| stands after `password:` at the start of a line, with a comma or a semicolon behind it, and has only letters, `_`, `.` and `$` | `password: WinterIsHere,` |
| stands after `password:` with other text before it, and ends with a colon | `login password: hunter2:` |
| stands after `password:` at the end of a line with other text before it, and has only small letters, or small letters and digits joined by `-`, `.` or `/` | `login password: red-fox-12` |
| has a blank after the `=` and none before it: that is how a log shows an empty value (`GET /ws?token= HTTP/1.1`). Tokens and keys too | `password= Jd83nsLq` |
| stands after `==` | `password == Jd83nsLq` |
| stands directly after a colon, and the name has a colon or a slash before it, or the value is a word or a number and another colon. Tokens too | `app:password:Jd83nsLq`, `shop/token:Jd83nsLq12ab`, `login password:abc:12 failed` |
| stands where a search pattern ends: after `/`, `\|` or `#` when the same character is before the name, or after a `)` that closes a bracket before the name | `path/PASSWORD=/abc12x`, `(password=)Jd83nsLq` |
| is the value of a variable in the dump of a container that the kubelet logs | `EnvVar{Name:DB_PASSWORD,Value:Jd83nsLq,ValueFrom:nil,}` |
| stands after `identified by` without `user`, `role` or `to` before it, or after `requirepass` with another word before it | `app identified by 'Jd83nsLq'`, `redis requirepass Jd83nsLq` |
| stands after `PASS:`, with more text behind it: that is how a test result looks | `PASS: Jd83nsLq (0.02s)` |
| has blanks around the `=`, more text behind it, and no digit | `password = WinterIsHere for app` |
| has blanks | `password: two words`: the first word at most is masked |
| starts or ends with a quote, or has a backslash before `n`, `r` or `t` | `login password=abc1\ndef failed` |
| ends with a bracket, a comma or a semicolon, in the middle of a line | `login password=abcd1234) failed` |
| holds `&`, `\|`, `,` or `;` and then something like the next setting (`ef=`), also on a line of its own. The part from there on stays readable. If the part before it is not masked either, for example because it has no digit and blanks stand around the `=`, all of it does. `DB_PASSWORD=abcd&ef=gh` and `password: abcd&ef=gh` on a line of their own are masked whole | `password=abcd&ef=gh`, `login password=abcd&ef=gh failed`, `db.password = abcd&ef=gh12` |
| is in a URL and holds `@`, `/`, `?` or `#` that are not written as `%40`, `%2F`, `%3F`, `%23` | `postgres://app:12#abcd@db/shop` |
| is in a URL or a Go address for MySQL, and holds a quote or a backslash | `app:ab'cd12@tcp(db:3306)/shop` |

Tokens, secrets and keys without a known form:

| The value | Example |
|---|---|
| has no digit, only digits, or fewer than 8 characters. `API_KEY=abcdef` on a line of its own is masked all the same | `auth_token: abcdefghij` |
| looks like the name of an object or a setting | `client_secret: red-fox-12`, `client_secret: shop/db2x9`, `client_secret: password2` |
| looks like an error code | `auth_token: ABC_DEF_123` |
| has blanks | `"api_key": "two words 12"` |
| has a name that ends with `_KEY` and is not known, unless the line is `NAME=value` and the value has 20 characters or more | `MY_KEY=Abc123def456` |
| has another name | `LDAP_BIND_PW=Jd83nsLq`, `credentials: Jd83nsLq` |

### When only a part is masked

The code stands for that part. Then equal passwords can have different codes, and different passwords
the same code. The agent is told not to compare a mark that has other characters attached to it.

### Harmless values that are masked

Some harmless values look like a secret, for example a name with digits after `secret` or `token`
(`"secret": "dbcredsv2"`), a word with digits after `password:` (`password: attempt2 failed`), or what is
glued to `DB_PASSWORD=` without a blank (`DB_PASSWORD=null|host=db-01`). The log on the server itself is
not changed.

### Places that keep the original text

- **Files in the workspace** of a run, for example `tool_outputs/`, and the stored session of the
  agent. They are on your disk. When the agent reads a text file, the result is masked like other
  tool results. A script of the agent works with the original file, and can change a secret so that
  the rules no longer see it.
- **Alerts, events and messages** as they came in: in the database, in the UI, and where Akmatori posts
  an alert to Slack or another channel.
- **Memories that you write yourself,** in the database and in the UI.
- **The thinking of the model** that goes back to its provider, and pictures.
- **The logs of Akmatori's own containers.** Akmatori does not run the rules over them. Only single texts
  in them are masked, such as the error of a failed run.
- **Run logs from before the update.** They are not changed.

If the text of an investigation must not go to an LLM provider, use an LLM that you host yourself,
also as the fallback. Connectors and channels still send data to the services that you connect.

## When the agent needs the value

When the rules recognise a secret, the agent sees the mark and not the value, also in skills, runbooks
and memories. A skill that tells the agent to use a token may no longer work: put the token into the
connector instead.

## Turn it off

Masking is on by default. To turn it off, for example with your own LLM:

- **Docker Compose:** set `AKMATORI_MASK_SECRETS=0` in `.env`, then `docker compose up -d`.
- **Helm:** `--set maskSecrets=0`.

The switch has no effect on memories that an agent or the memory pass saves: the rules still run on their
description, text and evidence note. This does not include the summary that Akmatori writes for a context
file that you upload: with masking off, it can hold secrets from the file.
