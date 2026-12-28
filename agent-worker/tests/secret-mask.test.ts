import { describe, it, expect, afterEach, vi } from "vitest";
import * as fs from "node:fs";
import * as path from "node:path";
import { toModelText } from "../src/model-text.js";
import { cutMasked, maskSecrets, maskText, maskValue, maskingEnabled } from "../src/secret-mask.js";

interface Cases {
  harmless: string[];
  /** Passwords that the rules miss, each named in the docs. */
  open: string[];
  secrets: string[];
  /** Texts of one group hold the same password in different formats. */
  one_code: string[][];
}
const cases: Cases = JSON.parse(
  fs.readFileSync(path.join(__dirname, "../../tests/fixtures/secret_mask_cases.json"), "utf-8"),
);
const SECRET = /⟦([^|⟧]*)\|([^⟧]*)⟧/g;
const join = (line: string) => line.replaceAll("{+}", "");
const input = (line: string) => join(line).replace(SECRET, "$2");
const output = (line: string) => join(line).replace(SECRET, "[MASKED:$1]");

/** The codes in a text, in order. */
const codes = (text: string) => [...text.matchAll(/\[MASKED:[a-z0-9-]+#([0-9a-f]{6})\]/g)].map((m) => m[1]);

afterEach(() => {
  vi.unstubAllEnvs();
});

describe("shared cases", () => {
  it("are enough", () => {
    expect(cases.harmless.length).toBeGreaterThanOrEqual(40);
    expect(cases.secrets.length).toBeGreaterThanOrEqual(30);
  });

  it.each(cases.harmless)("stays: %s", (line) => {
    expect(maskSecrets(join(line))).toBe(join(line));
  });

  it("harmless lines stay inside JSON too, also behind other lines", () => {
    for (const line of cases.harmless.map(join)) {
      const lines = JSON.stringify({ log: `the "first" line\n${line}\nERROR connect to "db-01" refused`, host: "db-01" });
      for (const text of [JSON.stringify([line, "x"]), lines, JSON.stringify({ m: lines, a: "b" })]) {
        expect(maskSecrets(text)).toBe(text);
      }
    }
  });

  it("lines of real programs stay, also in JSON and in JSON inside JSON", () => {
    const file = path.join(__dirname, "../../tests/fixtures/secret_mask_logs.txt");
    const lines = fs.readFileSync(file, "utf-8").replace(/\n$/, "").split("\n");
    expect(lines.length).toBeGreaterThanOrEqual(600);
    for (const line of lines) {
      const inJson = JSON.stringify({ m: line, n: 1 });
      const fromGo = goJson({ m: line, n: 1 });
      for (const text of [line, inJson, JSON.stringify({ m: inJson, n: 1 }), fromGo, goJson({ m: fromGo, n: 1 })]) {
        expect(maskSecrets(text)).toBe(text);
      }
    }
  });

  // A log that says that there is no password must not get a mark that claims one.
  it("a missing value stays, whatever stands behind it", () => {
    const names = ["password", "DB_PASSWORD", "dbPassword", "token", "access_token", "client_secret", "api_key", "API_KEY"];
    const values = ["", '""', "''", "null", "nil", "None", "undefined", "<nil>", "(none)", "***", "[FILTERED]", "false", "$X", "%s", "?"];
    const formats = [
      (k: string, v: string) => `user=app2 ${k}=${v} host=db-01.example.com:5432 id=ab12cd34`,
      (k: string, v: string) => `"GET /ws?a=1&${k}=${v} HTTP/1.1" 401 "curl/8.5.0"`,
      (k: string, v: string) => `"http://x.example.com/ws?${k}=${v}" 401 ab12cd34`,
      (k: string, v: string) => `Conf(user=app2, ${k}=${v}) at Pool2x.java:42`,
      (k: string, v: string) => `{user=app2, ${k}=${v}} from 10.0.0.5`,
      (k: string, v: string) => `user=app2|${k}=${v}|host=db-01x2|id=ab12cd34`,
      (k: string, v: string) => `${k}=${v}; host=db-01x2; id=ab12cd34`,
      (k: string, v: string) => `{"${k}"=>${v}, "host"=>"db-01x2"}`,
      (k: string, v: string) => `docker run -e ${k}=${v} postgres:16.2`,
    ];
    for (const name of names) for (const value of values) for (const format of formats) {
      const line = format(name, value);
      for (const text of [line, JSON.stringify({ m: line, n: 1 }), goJson({ m: line, n: 1 })]) expect(maskSecrets(text)).toBe(text);
    }
  });

  it.each(cases.secrets)("is masked: %s", (line) => {
    expect(maskSecrets(input(line))).toBe(output(line));
  });

  it.each(cases.open)("stays readable, and the docs say so: %s", (line) => {
    expect(maskSecrets(line)).toBe(line);
    const docs = fs.readFileSync(path.join(__dirname, "../../docs/secret-masking.md"), "utf-8").replaceAll("\\|", "|");
    const value = /^\{"password":"(.*)"\}$/.exec(line)?.[1] ?? line;
    expect(docs).toContain("`" + value + "`");
  });

  it("stay the same when masked twice, also all in one text", () => {
    const all = [...cases.harmless, ...cases.open, ...cases.secrets, ...cases.one_code.flat()].map(input);
    for (const line of [...all, all.join("\n")]) {
      const once = maskText(line);
      expect(maskText(once)).toBe(once);
      expect(maskSecrets(once)).toBe(once); // the API masks again, without codes
    }
  });
});

/** JSON as Go writes it: & is \u0026. */
function goJson(value: unknown): string {
  return JSON.stringify(value).replace(/[&<>]/g, (c) => "\\u00" + c.charCodeAt(0).toString(16));
}

/** 16 random characters, as a password generator makes them. */
function randomPassword(random: () => number): string {
  const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#$%^&*";
  return Array.from({ length: 16 }, () => letters[Math.floor(random() * letters.length)]).join("");
}

/** The same numbers in every run. */
function seeded(seed: number): () => number {
  return () => {
    seed = (seed * 48271) % 2147483647;
    return seed / 2147483647;
  };
}

describe("a quote that ends a text", () => {
  it.each([
    ["behind other quoted texts", (p: string) => `user="app" password=${JSON.stringify(p)} host="db-01"`],
    ["with an apostrophe before it", (p: string) => `can't log in: password='${p}' host='db-01'`],
    ["with half a text before it", (p: string) => `failed" user="app" password="${p}" host="db-01"`],
    ["in a command inside quotes", (p: string) => `sh -c "PGPASSWORD='${p}' psql -h 'db-01'"`],
    ["in a log field", (p: string) => `msg="login user='app' password='${p}' failed" host="db-01"`],
  ])("is not mixed up with the one before a password: %s", (_name, format) => {
    const random = seeded(3);
    for (let i = 0; i < 300; i++) {
      const line = format(randomPassword(random));
      for (const text of [line, JSON.stringify({ log: line })]) {
        const plain = text === line ? format("¤") : JSON.stringify({ log: format("¤") });
        expect(maskSecrets(text)).toBe(plain.replace("¤", "[MASKED:password]"));
      }
    }
  });
});

describe("special characters in a password", () => {
  const encode = (p: string) => encodeURIComponent(p).replace(/[!*'()]/g, (c) => `%${c.charCodeAt(0).toString(16)}`);
  const formats: Record<string, (p: string) => string> = {
    ".env": (p) => `A=1\nDB_PASSWORD=${p}\nB=2`,
    YAML: (p) => `db:\n  password: ${p}\n  port: 5432`,
    ini: (p) => `[client]\npassword = ${p}\nport = 1`,
    properties: (p) => `spring.datasource.password=${p}\nb=2`,
    JSON: (p) => JSON.stringify({ user: "app", password: p, port: 5432 }),
    "JSON from Go": (p) => JSON.stringify({ password: p }).replaceAll("&", "\\u0026"),
    "YAML in JSON": (p) => JSON.stringify({ config: `user: app\npassword: ${p}\nport: 1\n` }),
    "JSON in JSON": (p) => JSON.stringify({ body: JSON.stringify({ password: p, port: 1 }) }),
    URL: (p) => `dsn postgres://app:${encode(p)}@db-01:5432/shop`,
    "log line": (p) => `WARN login user=app password=${p} failed`,
    "connection string": (p) => `Server=db-01;Uid=sa;Pwd=${p};Encrypt=true`,
    "Kubernetes Secret": (p) => `kind: Secret\ndata:\n  pw: ${Buffer.from(p).toString("base64")}\n`,
  };

  it("masks the whole password in every format, with one code", () => {
    const random = seeded(7);
    for (let i = 0; i < 1000; i++) {
      const password = randomPassword(random);
      const found = new Set<string>();
      for (const [name, format] of Object.entries(formats)) {
        const masked = maskText(format(password));
        // What is left is the text around the password.
        const around = format("~").replace("fg==", "~").replace("%7E", "~").split("~");
        const mark = masked.slice(around[0].length, masked.length - around[1].length);
        expect(mark, `${name}: ${password}`).toMatch(/^\[MASKED:[a-z0-9-]+#[0-9a-f]{6}\]$/);
        found.add(codes(mark)[0]);
      }
      expect(found.size, password).toBe(1);
    }
  });

  it("masks it in structured data too, also with blanks", () => {
    const random = seeded(8);
    for (let i = 0; i < 1000; i++) {
      const password = `${randomPassword(random)} ${randomPassword(random)}`;
      const text = toModelText(maskValue({ user: "app", password, port: 5432 }));
      expect(text).toMatch(/^user: app\npassword: \[MASKED:password#[0-9a-f]{6}\]\nport: 5432$/);
      expect(codes(text)).toEqual(codes(maskText(JSON.stringify({ password }))));
    }
  });
});

describe("cutMasked", () => {
  // What stands behind a cut in a preview.
  const behind = [
    "",
    '\n  [1] {"a":"b","c":"d"}',
    '… [line truncated, 9999 chars]\nnext: "x"',
    "\n\n... [truncated]\nFull output saved to: /w/x.json",
  ];
  const texts = [...cases.secrets, ...cases.one_code.flat()].map(input);

  it.each(texts)("leaves nothing that is masked again, at every position: %s", (text) => {
    const masked = maskText(text);
    for (let length = 0; length <= masked.length; length++) {
      const cut = cutMasked(masked, length);
      expect(cut.length).toBeLessThanOrEqual(length);
      expect(masked.startsWith(cut)).toBe(true);
      expect(cut).not.toMatch(/\[MASKED(?::[^\]]*)?$/);
      for (const rest of behind) expect(maskText(cut + rest)).toBe(cut + rest);
    }
  });

  it("cuts other text at the length", () => {
    expect(cutMasked("abcdef", 3)).toBe("abc");
    expect(cutMasked("abc", 3)).toBe("abc");
    expect(cutMasked("x [MASKED:password#123abc] y", 26)).toBe("x [MASKED:password#123abc]");
    expect(cutMasked("x [MASKED:password#123abc] y", 25)).toBe("x ");
  });
});

describe("the code in a mark", () => {
  it.each(cases.one_code.map((group, i) => [i, group] as const))("is one for the same password: group %i", (_i, group) => {
    const all = group.map((line) => {
      const masked = maskText(input(line));
      expect(masked.replace(/#[0-9a-f]{6}\]/g, "]")).toBe(output(line));
      return codes(masked);
    });
    expect(new Set(all.flat()).size).toBe(1);
  });

  it("differs when only the end of the password differs", () => {
    const text = maskText("password: Summer26&Kq9zLm4\npassword: Summer26&DIFFERENT1\npassword: Summer26");
    expect(new Set(codes(text)).size).toBe(3);
  });

  it("is equal for equal values, wherever they stand", () => {
    const text = maskText(
      "DB_PASSWORD=hunt%er2\n" +
        "postgres://app:hunt%25er2@db/x\n" +
        `kind: Secret\ndata:\n  pw: ${Buffer.from("hunt%er2").toString("base64")}\n`,
    );
    expect(text).not.toContain("hunt");
    expect(new Set(codes(text)).size).toBe(1);
    expect(codes(text)).toHaveLength(3);
  });

  it("differs for different values, also when only a line break differs", () => {
    const base64 = (v: string) => Buffer.from(v).toString("base64");
    const text = maskText(
      `DB_PASSWORD=hunter2\nDB_PASSWORD=hunter3\nkind: Secret\ndata:\n  pw: ${base64("hunter2\n")}\n`,
    );
    expect(new Set(codes(text)).size).toBe(3);
  });

  it("changes with the process, so nobody can look a value up", async () => {
    const [before] = codes(maskText("DB_PASSWORD=hunter2"));
    vi.resetModules();
    const other = await import("../src/secret-mask.js");
    const [after] = codes(other.maskText("DB_PASSWORD=hunter2"));
    expect(after).not.toBe(before);
  });
});

describe("maskValue", () => {
  it("uses the names of fields and keeps the original", () => {
    const args = { command: "redis-cli -a hunter2 ping", options: { password: "hunter2", host: "db-01", retries: 3 } };
    const masked = maskValue(args);
    expect(JSON.stringify(masked)).not.toContain("hunter2");
    expect(masked.options.host).toBe("db-01");
    expect(masked.options.retries).toBe(3);
    expect(args.options.password).toBe("hunter2");
  });

  it("knows name/value pairs and Kubernetes Secrets", () => {
    const masked = JSON.stringify(
      maskValue([
        { name: "DB_PASSWORD", value: "hunter2" },
        { name: "DB_HOST", value: "db-01" },
        { kind: "Secret", data: { user: "YXBw" } },
        { kind: "ConfigMap", data: { mode: "ZmFzdA==" } },
      ]),
    );
    expect(masked).not.toContain("hunter2");
    expect(masked).not.toContain("YXBw");
    expect(masked).toContain("db-01");
    expect(masked).toContain("ZmFzdA==");
  });

  it("returns the same object when there is no secret", () => {
    const args = { command: "df -h", hosts: ["web-01"], nothing: null };
    expect(maskValue(args)).toBe(args);
  });
});

describe("AKMATORI_MASK_SECRETS", () => {
  it("is on by default", () => {
    vi.stubEnv("AKMATORI_MASK_SECRETS", undefined as unknown as string);
    expect(maskingEnabled()).toBe(true);
    vi.stubEnv("AKMATORI_MASK_SECRETS", "1");
    expect(maskingEnabled()).toBe(true);
  });

  it.each(["0", "false", "no", " OFF "])("%s turns it off", (value) => {
    vi.stubEnv("AKMATORI_MASK_SECRETS", value);
    expect(maskText("DB_PASSWORD=hunter2")).toBe("DB_PASSWORD=hunter2");
    expect(maskValue({ password: "hunter2" })).toEqual({ password: "hunter2" });
  });
});

describe("time", () => {
  const MB = 1024 * 1024;
  const fill = (unit: string) => unit.repeat(Math.ceil(MB / unit.length)).slice(0, MB);
  const best = (text: string) => {
    let ms = Infinity;
    for (let i = 0; i < 5; i++) {
      const start = performance.now();
      maskText(text);
      ms = Math.min(ms, performance.now() - start);
    }
    return ms;
  };
  const log =
    "2026-12-27T09:14:03.201Z INFO  upload-api req=8f14e45f path=/media/a.jpg status=201 took=12ms host=web-01:8085\n";
  const pem = "-----BEGIN RSA PRIVATE" + " KEY-----\n";

  it("is below 100 ms for a log of 1 MB", () => {
    const ms = best(fill(log.repeat(20) + "db login user=app password=hunter2 failed\n"));
    console.log(`1 MB of log with a secret in every 21st line: ${ms.toFixed(0)} ms`);
    expect(ms).toBeLessThan(100);
  });

  it("is measured for 1 MB in which most lines are about secrets", () => {
    const ms = best(fill([...cases.harmless, ...cases.secrets].map(input).join("\n") + "\n"));
    console.log(`1 MB of the shared cases: ${ms.toFixed(0)} ms`);
    expect(ms).toBeLessThan(1000);
  });

  // Text that makes a careless scanner start again and again: the time must
  // grow with the length, not with its square (which would be minutes here).
  it.each([
    ["letters", "a"],
    ["password=", "password="],
    ["open quotes", "password='"],
    ["brackets", "password=)"],
    ["URLs", "a://a:"],
    ["programs", "mysql -p"],
    ["programs in quotes", 'echo "mysql -p";'],
    ["placeholders", "password=${a}"],
    ["open defaults", "${DB_PASSWORD:-"],
    ["quotes in quotes", `"DB_PASSWORD='x`],
    ["BEGIN lines", pem],
    ["Secrets", "kind: Secret\n"],
    ["JSON", '{"kind":"Secret"'],
    ["backslashes", "\\"],
  ])("does not explode for 1 MB of %s", (_name, unit) => {
    expect(best(fill(unit))).toBeLessThan(1000);
  });
});
