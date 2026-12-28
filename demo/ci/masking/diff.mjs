// Random texts from pieces of the shared cases, masked by the worker's rules.
// diff_test.go compares them with the Go rules. usage: diff.mjs <number> <seed>
import fs from "node:fs";
import { noValue } from "./no-value.mjs";
import { programTexts } from "./programs.mjs";
import { maskSecrets, maskValue } from "../../../agent-worker/src/secret-mask.ts";

const cases = JSON.parse(fs.readFileSync("tests/fixtures/secret_mask_cases.json", "utf-8"));
const lines = [...cases.harmless, ...cases.open, ...cases.secrets, ...cases.one_code.flat()].map((l) => l.replaceAll("{+}", "").replace(/⟦[^|⟧]*\|([^⟧]*)⟧/g, "$1"));
const pieces = [...lines, ...fs.readFileSync("tests/fixtures/secret_mask_logs.txt", "utf-8").split("\n")].flatMap((l) => l.split(/(?<=[\s:=,"'@/])/));
const glue = ["", "", " ", "\n", '"', "'", ":", "=", "\\n", '\\"', '\\\\\\"', "=>", "\\u003e", 'password="', "password='", 'password: "', " && echo ", ".*", "`", "+ ", "${DB_PASSWORD:-", "${", "}", ":-", "$$", "s/", "|", "#", "/^", "\\K", "{{ ", "https://", "@tcp(", ".secret_string", "::", ", ", "@", "/", "{", "}", "- ", "  ", "<", ">", "$", ";", "&",
  "|", "]", ")", "é", "…", "\0", "password=", "token: ", "kind: Secret\n", "data:\n", "-----BEGIN RSA PRIVATE KEY-----\n",
  "\n-----END RSA PRIVATE KEY-----"];
function goJson(value) {
  return JSON.stringify(value).replace(/[&<>]/g, (c) => "\\u00" + c.charCodeAt(0).toString(16));
}
let seed = Number(process.argv[3]);
const random = (n) => {
  seed = (seed + 0x6d2b79f5) | 0;
  let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
  t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
  return ((t ^ (t >>> 14)) >>> 0) % n;
};
const texts = [...lines, lines.join("\n"), lines.join(" ")];
// Lines of real programs, and lines that say "there is no password", raw, in JSON and in JSON inside JSON.
const logs = fs.readFileSync("tests/fixtures/secret_mask_logs.txt", "utf-8").trimEnd().split("\n");
for (const l of [...logs, ...noValue()]) {
  const inJson = JSON.stringify({ m: l, n: 1 });
  const fromGo = goJson({ m: l, n: 1 });
  texts.push(l, inJson, JSON.stringify({ b: inJson }), fromGo, goJson({ b: fromGo }));
}
for (const l of lines) texts.push(JSON.stringify({ log: l }), JSON.stringify({ m: JSON.stringify({ log: `"x"\n${l}\n"y"` }) }));
// Well-known programs as an argument and as the command. The rules themselves are checked here, Go against them.
let asArgument = 0, asCommand = 0, wrong = 0;
for (const { text, secret } of programTexts()) {
  secret ? asCommand++ : asArgument++;
  const inTool = maskValue({ command: text }).command; // the argument of a tool call
  for (const masked of [maskSecrets(text), inTool]) {
    if (secret ? masked.includes(secret) : masked !== text) { wrong++; console.error("WRONG", masked); }
  }
  texts.push(text);
}
console.error(`programs as an argument: ${asArgument} texts, as the command: ${asCommand} texts, ${wrong} wrong`);
if (wrong) process.exitCode = 1;
// Random passwords with every special character in common formats.
const marks = "!@#$%^&*,;<>()[]{}|:=+-_.?/~\"'`\\";
const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
const formats = [
  (p) => `A=1\nDB_PASSWORD=${p}\nB=2`, (p) => `db:\n  password: ${p}\n  port: 5432`, (p) => `password = ${p}\nport = 1`,
  (p) => `login user=app password=${p} failed`, (p) => `Server=db;Pwd=${p};Encrypt=true`, (p) => JSON.stringify({ password: p, a: 1 }),
  (p) => JSON.stringify({ c: `user: app\npassword: ${p}\nport: 1` }), (p) => JSON.stringify({ c: JSON.stringify({ password: p }) }),
  (p) => `postgres://app:${p}@db-01:5432/shop`, (p) => `app:${p}@tcp(db-01:3306)/shop`, (p) => `<password>${p}</password>`,
  (p) => `password: '${p}'`, (p) => `mysql -u root -p${p} shop`, (p) => JSON.stringify({ Env: ["DB_PASSWORD=" + p, "A=1"] }),
  (p) => `user="app" password="${p}" host="db"`, (p) => JSON.stringify({ log: `it's "x"\n{"password"=>${JSON.stringify(p)}, "a"=>"b"}` }),
  (p) => `x: ${"$"}{DB_PASSWORD:-${p}}@db`, (p) => `password: "${"$"}{token:${p}}" y`, (p) => `sed 's/PASSWORD=.*/PASSWORD=${p}/g' x`,
  (p) => `mysql://${"$"}{DB_USER:-app}:${p}@db-01:3306/x`, (p) => `password: ${"$"}${p}`, (p) => `password = ${p.replace(/[^A-Za-z]/g, ".")}`,
  (p) => `echo "password=" && mysql -uapp -p'${p}' -h 'db'; echo "password: "`, (p) => `msg="can't log in, password='${p}'" host='db'`,
];
for (let k = 0; k < Number(process.argv[2]); k++) {
  const set = k % 3 === 0 ? letters + marks.slice(0, 8) : letters + marks;
  let password = "";
  while (password.length < 16) password += set[random(set.length)];
  texts.push(formats[k % formats.length](password));
}
for (let k = 0; k < Number(process.argv[2]); k++) {
  let text = "";
  for (let i = 2 + random(9); i > 0; i--) {
    text += (random(4) ? pieces[random(pieces.length)] : lines[random(lines.length)]) + glue[random(glue.length)];
  }
  texts.push(text);
}
// Masked texts that are cut anywhere, also inside a mark, and masked again.
const behind = ["", "\n  [1] {\"a\":\"b\",\"c\":\"d\"}", "… [line truncated, 9999 chars]\nnext: \"x\"", "\n\n... [truncated]\nFull output"];
for (const line of lines) {
  const masked = maskSecrets(line);
  for (let end = 0; end <= masked.length; end++) for (const rest of behind) texts.push(masked.slice(0, end) + rest);
}
console.log(texts.map((text) => JSON.stringify([text, maskSecrets(text)])).join("\n"));
