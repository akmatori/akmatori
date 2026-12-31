/**
 * Masks known secret formats in text that goes to the LLM or into a run log.
 *
 * Only the value is replaced, by a mark such as `[MASKED:password#1f3a9c]`.
 * The code is an HMAC of the value under a random key of this process: equal
 * values get equal codes, so "the app sends another password than the
 * database expects" stays visible, and a code cannot be turned back.
 *
 * The rules prefer evidence over secrecy: a line that only talks about a
 * password ("password: authentication failed") stays as it is, and a rare
 * format is missed rather than a normal log line damaged.
 *
 * The scanner walks the text by hand instead of using regular expressions, so
 * the time grows with the length of the text and never faster. The same rules
 * exist in Go (internal/secretmask, mcp-gateway/internal/secretmask), written
 * function by function in the same order. All three run
 * tests/fixtures/secret_mask_cases.json: change them together.
 */

import { createHmac, randomBytes } from "node:crypto";

/** One secret in a text. `value` is what the code is made from. */
interface Span {
  start: number;
  end: number;
  kind: string;
  value: string;
}

// ---------------------------------------------------------------------------
// Characters
// ---------------------------------------------------------------------------

const WORD = 1; // A-Z a-z 0-9 _
const NAME = 2; // WORD and - .
const BASE64 = 4; // A-Z a-z 0-9 + / = - _
const PEM = 8; // A-Z a-z 0-9 + / =
const FLAGS = new Uint8Array(128);
for (const c of "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.+/=") {
  const code = c.charCodeAt(0);
  if (/\w/.test(c)) FLAGS[code] |= WORD;
  if (/[\w.-]/.test(c)) FLAGS[code] |= NAME;
  if (/[\w+/=-]/.test(c)) FLAGS[code] |= BASE64;
  if (/[A-Za-z0-9+/=]/.test(c)) FLAGS[code] |= PEM;
}

/** True when the character at i is in the set; false outside the text. */
function is(s: string, i: number, set: number): boolean {
  const c = s.charCodeAt(i); // NaN outside the text
  return c < 128 && (FLAGS[c] & set) !== 0;
}

function isQuote(c: string): boolean {
  return c === '"' || c === "'" || c === "`";
}

function isSpace(c: string | undefined): boolean {
  return c === " " || c === "\t" || c === "\n" || c === "\r" || c === "\f";
}

/** Position after the last character before `end` that is no white space, `from` at least. */
function trimEnd(s: string, from: number, end: number): number {
  while (end > from && isSpace(s[end - 1])) end--;
  return end;
}

function skipBlanks(s: string, i: number): number {
  while (s[i] === " " || s[i] === "\t") i++;
  return i;
}

/** A line end: a real one, the end of the text, or a line break inside JSON (\n). */
function isLineEnd(s: string, i: number): boolean {
  if (i >= s.length || s[i] === "\n" || s[i] === "\r") return true;
  return s[i] === "\\" && (s[i + 1] === "n" || s[i + 1] === "r");
}

/** First position from i on without a backslash. */
function skipSlashes(s: string, i: number): number {
  while (s[i] === "\\") i++;
  return i;
}

/** The n, r or t of an escaped line break or tab: a word may start after it. */
function isEscapeLetter(s: string, i: number): boolean {
  return i > 0 && s[i - 1] === "\\" && (s[i] === "n" || s[i] === "r" || s[i] === "t");
}

// ---------------------------------------------------------------------------
// Names of settings that hold a secret
// ---------------------------------------------------------------------------

const PASSWORD = 1;
/** A name that is only used for secrets: client_secret, api_key, auth_token. */
const SECRET = 2;
/** The bare words "token", "secret" and "pass": common in normal text too. */
const WEAK = 3;
/** Any other SOMETHING_KEY: only as a setting, and only a long random value. */
const ENV_KEY = 4;

interface KeyType {
  type: number;
  kind: string;
}

const KEY_NAMES = [
  "apikey", "secretkey", "accesskey", "privatekey", "encryptionkey", "signingkey", "masterkey",
  "accountkey", "sharedkey", "authkey", "appkey", "licensekey", "secretkeybase",
];
/** CACHE_KEY, PUBLIC_KEY: names of things, not secrets. */
const HARMLESS_KEYS = [
  "cache", "partition", "sort", "primary", "foreign", "public", "object", "bucket", "routing", "idempotency",
  "group", "lookup", "row", "shard", "hash", "host", "s3",
];
/** "next_token", "eos_token": positions and markers, not secrets. */
const HARMLESS_TOKENS = [
  "next", "page", "continuation", "continue", "sync", "cursor", "resume", "fencing", "lock",
  "pad", "eos", "bos", "unk", "sep", "cls", "mask", "stop", "start", "end", "per", "max", "unexpected",
];

/** The last letters of all names that the rules know. */
const LAST_LETTERS = new Uint8Array(128);
for (const c of "dehnstyDEHNSTY") LAST_LETTERS[c.charCodeAt(0)] = 1;
function isLastLetter(code: number): boolean {
  return code < 128 && LAST_LETTERS[code] !== 0;
}

const PASSWORD_KEY: KeyType = { type: PASSWORD, kind: "password" };
const WEAK_PASSWORD_KEY: KeyType = { type: WEAK, kind: "password" };
const SECRET_NAME: KeyType = { type: SECRET, kind: "secret" };
const WEAK_SECRET_KEY: KeyType = { type: WEAK, kind: "secret" };
const TOKEN_KEY: KeyType = { type: SECRET, kind: "token" };
const WEAK_TOKEN_KEY: KeyType = { type: WEAK, kind: "token" };
const KEY_KEY: KeyType = { type: SECRET, kind: "key" };
const ENV_KEY_KEY: KeyType = { type: ENV_KEY, kind: "key" };

/** What the name of a setting says about its value; undefined: nothing. */
function keyType(name: string): KeyType | undefined {
  const lower = name.toLowerCase();
  switch (lower.charCodeAt(lower.length - 1)) {
    case 100: // d
      if (/validate[-_]password$/.test(lower)) return undefined; // MySQL: a plugin
      if (lower.endsWith("password") || lower.endsWith("passwd")) return PASSWORD_KEY;
      return lower.endsWith("pwd") ? shortPassword(name, lower, 3) : undefined;
    case 101: // e
      if (lower.endsWith("passphrase")) return PASSWORD_KEY;
      return lower.endsWith("base") && isKeyName(lower) ? KEY_KEY : undefined;
    case 115: // s
      return lower.endsWith("pass") ? shortPassword(name, lower, 4) : undefined;
    case 116: // t
      if (!lower.endsWith("secret") || lower.includes("hash")) return undefined;
      return lower === "secret" ? WEAK_SECRET_KEY : SECRET_NAME;
    case 110: { // n
      if (!lower.endsWith("token") || lower.includes("hash")) return undefined;
      if (lower === "token") return WEAK_TOKEN_KEY;
      const before = lower.slice(0, -5).replace(/[-_.]+$/, "");
      return HARMLESS_TOKENS.some((w) => before.endsWith(w)) ? undefined : TOKEN_KEY;
    }
    case 121: // y
      if (!lower.endsWith("key")) return undefined;
      if (isKeyName(lower)) return KEY_KEY;
      return name.endsWith("_KEY") && !HARMLESS_KEYS.some((w) => lower.endsWith(w + "_key")) ? ENV_KEY_KEY : undefined;
    default:
      return undefined;
  }
}

function isKeyName(lower: string): boolean {
  if (lower.endsWith("s3access.key")) return false; // Elastic: the object in an access log of S3
  const joined = lower.replace(/[-_.]/g, "");
  return KEY_NAMES.some((w) => joined.endsWith(w));
}

/** "pwd" and "pass" count only as a word of their own: db_pass, dbPwd, not "bypass". */
function shortPassword(name: string, lower: string, length: number): KeyType | undefined {
  const at = lower.length - length;
  if (at === 0) return length === 3 ? PASSWORD_KEY : WEAK_PASSWORD_KEY;
  // nginx: proxy_pass, fastcgi_pass, ...: an address, not a password.
  if (/(?:proxy|fastcgi|uwsgi|scgi|grpc|memcached)_pass$/.test(lower)) return undefined;
  if (/(?:fast|multi|one|first|second|last|single)[-_]?pass$/.test(lower)) return undefined; // Okta FastPass, first_pass=12ms
  const before = name[at - 1];
  const camelCase = before >= "a" && before <= "z" && name[at] === "P";
  return before === "_" || before === "-" || before === "." || camelCase ? PASSWORD_KEY : undefined;
}

// ---------------------------------------------------------------------------
// Values that are not secrets
// ---------------------------------------------------------------------------

/** Words that stand in a value's place: states, types, defaults, examples. */
const HARMLESS_WORDS = new Set(
  (
    "yes no true false on off none null nil undefined unset empty unknown n/a na set ok valid invalid incorrect wrong " +
    "missing required optional expired revoked rejected denied failed failure error mismatch mismatched accepted " +
    "enabled disabled default changeme change-me hidden redacted masked removed omitted sensitive example " +
    "password passwd pass pwd secret token string str text bytes byte number int integer bool boolean object any " +
    "prompt plain plaintext basic bearer unauthorized forbidden unauthenticated authentication authorization " +
    "generated auto always never ifnotpresent unexpected not was is has must should cannot " +
    "protected present provided filtered censored value not_set not-set notset " +
    "value_specified_in_no_log_parameter hidden_due_to_security_reasons " +
    "success successful succeeded passed verified confirmed unchanged changed updated rotated reset"
  ).split(" "),
);
/** A quoted sentence with one of these words is a message, not a password. */
const SENTENCE_WORDS = new Set(
  (
    "is are was were be been must should may can cannot can't not no does did has have required invalid incorrect wrong " +
    "failed expired missing least characters character field authentication authenticate for from " +
    "too please enter contain contains match matches blank empty already"
  ).split(" "),
);

/** What the docs of a program write for a key. Left in a config, it is the fault: your-api-key, change_me, sk-... */
const STAND_IN = /^(?:(?:your|change|replace|insert|enter)(?:[-_](?:[a-z]+|base64))+|(?:[a-z]+[-_])+\.{3}\w{0,6})$/i;
const VARIABLE_MARK = /^(?:__|@@?|%%)[A-Z][A-Z0-9_]*(?:__|@@?|%%)$/; // __DB_PASSWORD__, @DB_PASSWORD@
const VALIDATION = /^(?:required|nullable|sometimes|string|confirmed|min|max|min_length|max_length)[|:,=]/; // "password": "required|min:8"
const EXCEPTION = /^[A-Za-z_$][\w$.]*(?:Exception|Error|Failure)$/;
const KEY_PATH = /^(?:[a-z]+|[0-9]+|v[0-9]+)(?::[\w.-]+)+$/; // a key in Redis: token:42:session
const GO_NIL = /^(?:nil|\*?(?:true|false|[0-9]+))?,[A-Za-z]\w*:/; // {Token:nil,Secret:nil,ConfigMap:...}
const NEXT_GO_FIELD = /^[A-Za-z_]\w*:[^:/]/; // {Password: Host:db-01}: the password is empty
const GO_VALUE = /^(?:&\*?[A-Za-z_][\w.]*\{|\[\][a-z]\w*[({])/; // &v1.SecretKeySelector{, []byte(x)
const NUMBERED_NAME = /^([A-Za-z][A-Za-z_-]*?)[-_]?[0-9]$/; // password2
const REFERENCE_CALL = /^\(*\\?[A-Za-z_$][\w$.]*(?:\\\w+)*(?:::\w+)*[([{]/; // os.getenv("X"), Optional[str], Token{a64f992
/** settings.DB_PASSWORD, .Values.auth.password, data.aws_secretsmanager_secret_version.db.secret_string. A part of a random token is long too, but has no words. */
const REFERENCE_PATH =
  /^[.!]?(?:[A-Za-z_$][\w$]{0,23}|[a-z]+(?:_[a-z0-9]+)+|[a-z]+(?:[A-Z][a-z]+)+|[A-Z]+(?:_[A-Z0-9]+)+)(?:(?:\.|::)(?:[A-Za-z_$][\w$]{0,23}|[a-z]+(?:_[a-z0-9]+)+|[a-z]+(?:[A-Z][a-z]+)+|[A-Z]+(?:_[A-Z0-9]+)+))+\.?$/;
/** $VAR, $$VAR in Compose, $A.$B, "$VAR{{ end" */
const SHELL_VARIABLES = /^(?:\$\$?(?:[A-Za-z_]\w*|\{[^{}]*\})(?:\.[A-Za-z_]\w*)*[^\w$]{0,2})+(?:\{\{-?)?$/;
/** Names in Argo CD: $slack-token, $db-secret:password */
const DOLLAR_KEY = /^\$[a-z][a-z0-9]*(?:[-.][a-z0-9]+)*(?::[\w.-]+)?$/;
const PHP_VALUE = /^\$\$?[A-Za-z_]\w*(?:->|\[\\*["'$]|[)\]]+(?:->|[;,)]|$))/; // $_POST['password'], $this->password
const CODE_OPERATOR = /\?[.?]|\|\||&&|[=!]==|=>/; // a ?? b
const DOTTED_WORDS = /^[A-Za-z]{2,}\.[A-Za-z]{2,}[.@/]/; // com.apple.xpc.activity/4505
const VARIABLE = /^[A-Za-z_]\w*(?:_|[a-z][A-Z])\w*$/; // db_password, dbPassword
const OBJECT_NAME = /^[a-z0-9]+(?:[-.][a-z0-9]+)+$/; // a Kubernetes object: db-credentials
const WHITE_SPACE = /[ \t\n\r\f]/;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const HEX_NUMBER = /^0x[0-9a-f]*$/i;
const DATE = /^\d{4}-\d\d-\d\d/;
const ALGORITHM = /^(?:scram-|hmac-)?(?:sha|md|aes|rsa|utf|x86|base)[-_]?\d[\w-]*$/i;
const RESOURCE_PATH = /^[a-z]{3,}(?:\/[\w.-]+){2,}$/; // projects/shop/secrets/db
/** password=.*, password=[^ ]+, password=%s\n, password=\K.*, password=\1*** */
const SEARCH_PATTERN =
  /^(?:(?:\\*\()*(?:\.+|\\+[SwWdDs]|\[+[^\]]+\]+)\\*[*+?{]|(?:\\+\*)+$|\\+[SwWdDs](?:[)/]|$)|\\+[1-9](?:\W|$)|%[a-z]\\+[nrt])/;
/** These start no value: (?<=x), [^&]+, \K.*, ("|')? */
const PATTERN_START = /^(?:\(\?(?:[:=!<P]|[a-z]+\))|\[\^|\(+(?:\\*["']|\\*\*|\\+[.$SsWwDd])|\(*\[[^\]]*\w-\w[^\]]*\]\\*[*+?{]|\\+K)/;
const QUOTED_SHELL = /^\\*["']\$\$?[({]/; // PASSWORD="$(cat "$FILE")"
const CUT_ESCAPE = /^\\+(?:u[0-9a-f]{0,4})?…?$/; // a preview ends inside \u003e
const ONLY_QUOTES = /^[\\"'`]+$/;
const JOINED_TEXT = /^\\*["'`][ \t]*(?:\+|\.|\|\|)[ \t]*[\w$.()[\]]+[ \t]*(?:\+|\.|\|\|)[ \t]*\\*["'`]$/; // '" + password + "'
const REFERENCE = /^(?:arn:aws|os\.environ\/|urn:|ENC\(|hmac-sha[0-9]+:|(?:vault|env|file|ref|secret|secrets|op|ssm|awssm|gcpsm):[\w.-]*\/)/i; // vault:secret/data/db#password, Vault audit: hmac-sha256:9cc3...
const QUOTED_CALL = /^[A-Za-z_$][\w$.:]*[(\[](?:\w+=)?\\*["'`](?:\*+|[\w./:-]*)(?:\\*["'`]|$)/; // env('DB2_PASSWORD')
const CALL_CHAIN = /^[A-Za-z_$][\w$]*(?:\.[A-Za-z_]\w*)+\([^()]*\)\.[A-Za-z]/; // crypto.randomBytes(16).toString
const ERROR_CODE = /^[A-Z]+(?:_[A-Z]+)+(?:_?[0-9]+)?$/; // TOKEN_EXPIRED_401, MY_ENV_VAR1
const NAMESPACED = /^[a-z0-9]+(?:[-.][a-z0-9]+)*\/[a-z0-9]+(?:[-.][a-z0-9]+)*$/; // a Kubernetes object: shop/db-credentials
const NEXT_FIELD = /^[a-z][a-z_]*=[^=]/; // token: expires_in=3600
const SCHEME = /^(?:vault|env|file|arn|ref|secret|secrets|op|ssm|awssm|gcpsm):/i;

/** True when all characters are the same filler: "****", "xxxxx", "...". */
function isFiller(v: string): boolean {
  if (!"*xX.-_•#?".includes(v[0])) return false;
  for (let i = 1; i < v.length; i++) if (v[i] !== v[0]) return false;
  return true;
}

/** Small and capital letters and digits: passwords look like that, names and words do not. */
function isMixed(v: string): boolean {
  return /[a-z]/.test(v) && /[A-Z]/.test(v) && /[0-9]/.test(v);
}

/** True for a value that points to a secret or stands in for one. */
function isPlaceholder(v: string): boolean {
  if (v === "" || isFiller(v) || v.startsWith("***") || v.startsWith("…")) return true; // …: a preview ends here
  if (v.includes("[") && (v.includes("[MASKED:") || v.includes("[REDACTED"))) return true;
  if (".\\[(%\"'`".includes(v[0])) {
    if ((SEARCH_PATTERN.test(v) && !isMixed(v.split("/", 1)[0])) || JOINED_TEXT.test(v) || CUT_ESCAPE.test(v) || PATTERN_START.test(v) || QUOTED_SHELL.test(v) || ONLY_QUOTES.test(v)) return true;
  }
  const inner = v.length <= 40 && /^[$#@*_-]+([A-Za-z]+)[$#@*_-]+$/.exec(v); // $REDACTED$
  if (inner && HARMLESS_WORDS.has(inner[1].toLowerCase())) return true;
  switch (v[0]) {
    case "$": // ${VAR}, $(cat file), $VAR; a hash starts with $6$
      return v.length < 3 || /^\$\$?(?:[eE]nv:|\{[A-Za-z0-9_!#@*?{]|\((?:[a-z<"'(]|[A-Z][A-Z0-9_]*\))|[0-9](?:\*\*|[<"'/]|$))/.test(v)
        || DOLLAR_KEY.test(v) || (SHELL_VARIABLES.test(v) && !(v.length >= 8 && isMixed(v))) || (PHP_VALUE.test(v) && !isMixed(v.split(/[-[\])]/, 1)[0]));
    case "<": // <no value>, <set to the key ...
      return v.endsWith(">") || /^<(?:\/|<\\*"\*|[A-Za-z]*(?:$|[A-Za-z_:-]*>))/.test(v);
    case "{": // {{ .Values.x }}, {"a": 1}, {user: x}
      return /^\{(?:$|\}[,;]?$|\{(?:[ .(-]|\w+(?:\}\}|[ .(]|$)|resolve:)|["'\\ ]|[A-Za-z_][\w.]*(?:[:=}]|\([\w., ]*\)\}))/.test(v);
    case "(": // (hidden), (value) =>
      return /^\([A-Za-z_ ,]*\)?$/.test(v);
    case "|": // YAML block, or a pipe
      return /^\|(?:[-+0-9]*|[A-Za-z]*)$/.test(v);
    case "%":
      return /^%(?:env\(.*\)%$|[({]\w+[)}]|[a-z]$|[\w.]+%(?:$|&)|[A-Z][A-Z0-9_]*-[0-9]-\w+:?$)/.test(v);
    case "[":
      return /^\[(?:\\*["']|[A-Za-z]+$)/.test(v) || (v.endsWith("]") && (/["', ]/.test(v) || !isMixed(v)));
    case "&": // YAML anchor
      return /^&[a-z][a-z0-9_-]*$/.test(v);
    case "*": // YAML alias; a MySQL hash is longer
      return v.length < 41 && /^\*[A-Za-z_][\w-]*$/.test(v) && !isMixed(v);
    case ":": // a parameter in SQL, a symbol in Ruby: :password
      return /^:[A-Za-z_]\w*$/.test(v) && !isMixed(v);
    case "!": // YAML tag: !vault
      return /^!!?[A-Za-z:]+$/.test(v);
  }
  if (STAND_IN.test(v) || VARIABLE_MARK.test(v)) return true;
  if (/\{\{(?:$|[ .(-]|\w+(?:\}\}|[ .(]|$)|resolve:)|%\(\w+\)s|[$#]\{[A-Za-z_]\w*[}:(]|[a-z]{2}:\/\//.test(v)) return true;
  if (VALIDATION.test(v)) return true;
  if (v.length > 40) return false; // longer than every word
  // def login(user, password=None):
  const core = v.replace(/[)\]}"'`:;,]+$/, "");
  if (core !== v && isPlaceholder(core)) return true;
  let end = v.length;
  while (end > 1 && ".!?:".includes(v[end - 1])) end--;
  return HARMLESS_WORDS.has(v.slice(0, end).toLowerCase());
}

/** True for /run/secrets/db, ./key.pem, ~/.pgpass, C:\keys. A password or an AWS key may start with a slash too. */
function isPath(v: string): boolean {
  if (v[0] === "@") v = v.slice(1); // vault kv put x password=@/tmp/pw
  if (/^[A-Za-z]:\\/.test(v)) return true;
  if (!/^(?:~|\.{1,2})?\/[\w./~@+:%=,-]*$/.test(v)) return false;
  if (isMixed(v) && v.lastIndexOf("/") === v.indexOf("/")) return false;
  return !(v.length >= 40 && !v.includes(".") && /[A-Z]/.test(v) && /[0-9]/.test(v));
}

/** Source code instead of a value. In a password the same characters stand by chance. */
function isCode(v: string, key: KeyType): boolean {
  const mixed = key.type === PASSWORD && (isMixed(v) || /[!@#%^*+~]/.test(v));
  if (QUOTED_CALL.test(v) || CALL_CHAIN.test(v) || GO_VALUE.test(v)) return true;
  if (REFERENCE_CALL.test(v)) {
    return !mixed || /[()[\]{}]$/.test(v);
  }
  if (REFERENCE_PATH.test(v)) return !mixed || !v.split(".").some(isMixed);
  return CODE_OPERATOR.test(v) && !mixed;
}

/** True for a value that looks made by a machine, not like a word. */
function looksRandom(v: string): boolean {
  if (v.length < 8 || ALGORITHM.test(v) || DATE.test(v) || NEXT_FIELD.test(v) || ERROR_CODE.test(v) || v.startsWith("0x")) return false;
  const lower = /[a-z]/.test(v);
  const upper = /[A-Z]/.test(v);
  if (/[0-9]/.test(v)) return lower || upper;
  return lower && upper && v.length >= 20 && !/[-_.]/.test(v);
}

/** db-credentials, registry-01.example.com, shop/db-credentials */
function isObjectName(v: string): boolean {
  return (OBJECT_NAME.test(v) && !UUID.test(v)) || NAMESPACED.test(v);
}

function isSentence(v: string): boolean {
  if (!WHITE_SPACE.test(v)) return false;
  return v.toLowerCase().split(/[ \t\n\r\f.,:;!]+/).some((w) => SENTENCE_WORDS.has(w));
}

/** Where a value was found. */
interface Place {
  quoted: boolean;
  /** NAME=value at the start of a line, or a name/value seen: surely a setting. */
  setting: boolean;
  /** Written with ":", as in YAML, but also in prose. */
  colon: boolean;
  /** Nothing but the value follows on the line. */
  wholeLine: boolean;
  /** Blanks around the separator, as in "password = x". */
  spaced: boolean;
  /** A comma, semicolon or bracket follows: password: BinaryLike, */
  listed: boolean;
  /** The name starts the line. */
  lineStart: boolean;
}

/** A value that surely belongs to its name: a field, an XML element. */
const FIELD: Place = {
  quoted: true, setting: true, colon: false, wholeLine: true, lineStart: true, spaced: false, listed: false,
};

const NUMBER: Place = { ...FIELD, quoted: false, setting: false };

/** Decides whether the value of a setting with this name is a secret. */
function isSecretValue(v: string, key: KeyType, at: Place): boolean {
  if (isPlaceholder(v)) return false;
  if (vendorKind(v) !== "") return true;
  if (isPath(v) || RESOURCE_PATH.test(v) || REFERENCE.test(v) || EXCEPTION.test(v)) return false;
  if (!at.quoted) {
    if (at.colon && !at.lineStart && !at.setting && v.endsWith(":")) return false; // "error: password: token: ..."
    if (SCHEME.test(v)) return false;
    if (!(at.setting && !at.colon) && isCode(v, key)) return false; // NAME=value is no code
    if (at.spaced && at.listed && REFERENCE_CALL.test(v)) return false; // password = sha256Of(input, salt)
    // Source code: "password = await read()", "password: BinaryLike,".
    if (/^[.A-Za-z_$][\w.$]*$/.test(v) && !/[0-9]/.test(v) && at.spaced && (at.colon ? at.listed : !at.wholeLine)) return false;
  }
  // password=db_password, token: accessToken: the name of a variable.
  if (v.length <= 100 && VARIABLE.test(v) && !at.setting && keyType(v)) return false;
  const digitsOnly = /^[0-9]+$/.test(v);

  if (key.type === PASSWORD) {
    if (digitsOnly) return v.length >= (at.quoted || at.setting ? 4 : 6);
    if (v.length < 4 || HEX_NUMBER.test(v) || DATE.test(v) || (ALGORITHM.test(v) && !isMixed(v))) return false;
    if (at.quoted) return !isSentence(v);
    if (at.setting || !at.colon) return true;
    // "password: x" may be prose: "FATAL: password: authentication failed".
    if (at.wholeLine) return at.lineStart || (!/^[a-z]+$/.test(v) && !isObjectName(v) && !NEXT_FIELD.test(v));
    return v.length >= 6 && /[0-9]/.test(v) && /[A-Za-z]/.test(v) && !isObjectName(v) && !NEXT_FIELD.test(v);
  }

  if (digitsOnly || WHITE_SPACE.test(v) || DOTTED_WORDS.test(v)) return false;
  // secret: regcred-production, secretKey: db-password-2: names of objects.
  if (key.kind !== "token" && isObjectName(v)) return false;
  const numbered = v.length <= 64 && NUMBERED_NAME.exec(v); // secretKey: password2
  if (numbered && keyType(numbered[1])) return false;
  if (key.type === ENV_KEY && !(at.setting && v.length >= 20)) return false;
  if (at.setting && key.type === SECRET) return v.length >= 6;
  return looksRandom(v);
}

// ---------------------------------------------------------------------------
// Tokens that show what they are
// ---------------------------------------------------------------------------

const ALNUM = 0;
const ALNUM_ = 1;
const ALNUM_DASH = 2;
const ALNUM_DASH_DOT = 3;

/** prefix, characters after it, how many at least, kind. Longer prefixes first. */
const VENDOR_TOKENS: ReadonlyArray<readonly [string, number, number, string]> = [
  ["AIza", ALNUM_DASH, 35, "google-key"],
  ["ATATT3", ALNUM_DASH, 40, "atlassian-token"],
  ["GOCSPX-", ALNUM_DASH, 20, "google-key"],
  ["NRAK-", ALNUM, 20, "newrelic-key"],
  ["SG.", ALNUM_DASH_DOT, 40, "sendgrid-key"],
  ["akm_", ALNUM_, 20, "akmatori-key"],
  ["dckr_pat_", ALNUM_DASH, 20, "docker-token"],
  ["dop_v1_", ALNUM, 40, "digitalocean-token"],
  ["ghp_", ALNUM_, 30, "github-token"],
  ["gho_", ALNUM_, 30, "github-token"],
  ["ghu_", ALNUM_, 30, "github-token"],
  ["ghs_", ALNUM_, 30, "github-token"],
  ["ghr_", ALNUM_, 30, "github-token"],
  ["github_pat_", ALNUM_, 30, "github-token"],
  ["glpat-", ALNUM_DASH_DOT, 16, "gitlab-token"],
  ["gldt-", ALNUM_DASH_DOT, 16, "gitlab-token"],
  ["glrt-", ALNUM_DASH_DOT, 16, "gitlab-token"],
  ["glcbt-", ALNUM_DASH_DOT, 16, "gitlab-token"],
  ["glptt-", ALNUM_DASH_DOT, 16, "gitlab-token"],
  ["glsa_", ALNUM_, 30, "grafana-token"],
  ["gsk_", ALNUM, 40, "groq-key"],
  ["hf_", ALNUM, 30, "huggingface-token"],
  ["hvb.", ALNUM_DASH, 20, "vault-token"],
  ["hvs.", ALNUM_DASH, 20, "vault-token"],
  ["npm_", ALNUM, 30, "npm-token"],
  ["nvapi-", ALNUM_DASH, 40, "nvidia-key"],
  ["pypi-", ALNUM_DASH, 50, "pypi-token"],
  ["rk_live_", ALNUM, 16, "stripe-key"],
  ["rk_test_", ALNUM, 16, "stripe-key"],
  ["shpat_", ALNUM, 30, "shopify-token"],
  ["sk-admin-", ALNUM_DASH, 16, "api-key"],
  ["sk-ant-", ALNUM_DASH, 16, "api-key"],
  ["sk-lf-", ALNUM_DASH, 16, "api-key"],
  ["sk-or-", ALNUM_DASH, 16, "api-key"],
  ["sk-proj-", ALNUM_DASH, 16, "api-key"],
  ["sk-svcacct-", ALNUM_DASH, 16, "api-key"],
  ["sk-", ALNUM, 20, "api-key"],
  ["sk_live_", ALNUM, 16, "stripe-key"],
  ["sk_test_", ALNUM, 16, "stripe-key"],
  ["whsec_", ALNUM, 16, "stripe-key"],
  ["xai-", ALNUM, 40, "api-key"],
  ["xapp-", ALNUM_DASH, 20, "slack-token"],
  ["xoxa-", ALNUM_DASH, 10, "slack-token"],
  ["xoxb-", ALNUM_DASH, 10, "slack-token"],
  ["xoxe-", ALNUM_DASH, 10, "slack-token"],
  ["xoxe.", ALNUM_DASH_DOT, 10, "slack-token"],
  ["xoxp-", ALNUM_DASH, 10, "slack-token"],
  ["xoxr-", ALNUM_DASH, 10, "slack-token"],
  ["xoxs-", ALNUM_DASH, 10, "slack-token"],
  ["ya29.", ALNUM_DASH, 20, "google-token"],
];
/** The first two characters of all tokens: rules out almost every word at once. */
const TOKEN_STARTS = new Uint8Array(128 * 128);
for (const start of [...VENDOR_TOKENS.map((t) => t[0]), "AKIA", "ASIA", "eyJ", "LS0t"]) {
  TOKEN_STARTS[start.charCodeAt(0) * 128 + start.charCodeAt(1)] = 1;
}

/** End of the run of characters of one of the sets above. */
function runEnd(s: string, i: number, set: number): number {
  for (; ; i++) {
    if (is(s, i, WORD) && (set !== ALNUM || s[i] !== "_")) continue;
    if (set >= ALNUM_DASH && s[i] === "-") continue;
    if (set === ALNUM_DASH_DOT && s[i] === "." && is(s, i + 1, WORD)) continue;
    return i;
  }
}

/** A token at word start i: [end, kind], or undefined. */
function tokenAt(s: string, i: number): [number, string] | undefined {
  const first = s.charCodeAt(i);
  const second = s.charCodeAt(i + 1);
  if (first >= 48 && first <= 57) return telegramToken(s, i);
  if (!(first < 128 && second < 128) || TOKEN_STARTS[first * 128 + second] === 0) return undefined;
  const c = s[i];
  for (const [prefix, set, min, kind] of VENDOR_TOKENS) {
    if (!s.startsWith(prefix, i)) continue;
    const from = i + prefix.length;
    const end = runEnd(s, from, set);
    if (end - from >= min && !isFiller(s.slice(from, end))) return [end, kind];
  }
  if (c === "A" && (s.startsWith("AKIA", i) || s.startsWith("ASIA", i))) {
    const end = runEnd(s, i, ALNUM_);
    if (end - i === 20 && /^[0-9A-Z]+$/.test(s.slice(i, end))) return [end, "aws-key-id"];
  }
  if (c === "L" && s.startsWith("LS0tLS1CRUdJTi", i)) {
    // A whole PEM file in base64, as in a kubeconfig. Certificates stay.
    const end = pemEnd(s, i);
    return Buffer.from(s.slice(i, i + 80), "base64").toString("latin1").includes("PRIVATE KEY") ? [end, "private-key"] : undefined;
  }
  if (c === "e" && s.startsWith("eyJ", i)) {
    const head = runEnd(s, i, ALNUM_DASH);
    if (head - i >= 13 && s[head] === ".") {
      const body = runEnd(s, head + 1, ALNUM_DASH);
      if (body - head > 10) return [s[body] === "." ? runEnd(s, body + 1, ALNUM_DASH) : body, "jwt"];
    }
  }
  return undefined;
}

/** A Telegram bot: 123456789:AA... */
function telegramToken(s: string, i: number): [number, string] | undefined {
  let colon = i;
  while (colon - i <= 10 && s.charCodeAt(colon) >= 48 && s.charCodeAt(colon) <= 57) colon++;
  if (colon - i < 8 || colon - i > 10 || !s.startsWith(":AA", colon)) return undefined;
  const end = runEnd(s, colon + 1, ALNUM_DASH);
  return end - colon >= 35 ? [end, "telegram-token"] : undefined;
}

/** The kind of a value that is exactly one vendor token, else "". */
function vendorKind(v: string): string {
  const token = tokenAt(v, 0);
  return token && token[0] === v.length ? token[1] : "";
}

// ---------------------------------------------------------------------------
// name=value, name: value
// ---------------------------------------------------------------------------

/** Longest quoted value that is looked at. */
const MAX_QUOTED = 4096;
/** In a longer value that is no secret, no further name=value is looked at. */
const MAX_BARE = 1024;
/** Longest x that is looked at in ${DB_PASSWORD:-x}. */
const MAX_DEFAULT = 256;

/**
 * Position of the quote that closes a text opened with `slashes` backslashes
 * and `quote` (JSON inside JSON has \" or \\\"), or -1 on this line.
 */
function closingQuote(s: string, from: number, quote: string, slashes: number): number {
  const stop = Math.min(s.length, from + MAX_QUOTED);
  for (let i = from; i < stop; i++) {
    const c = s[i];
    if (c === "\n") return -1;
    if (c === "\\") {
      let run = i;
      while (s[run] === "\\") run++;
      if (s[run] === quote) {
        if (slashes === 0 ? (run - i) % 2 === 0 : run - i <= slashes) return slashes === 0 ? run : i;
        i = run;
      } else if (run - i <= slashes && (s[run] === "n" || s[run] === "r")) {
        return -1; // the line ends in the text around the quotes
      } else {
        i = run - 1;
      }
    } else if (c === quote) {
      if (c !== "'" || slashes > 0 || s[i + 1] !== "'") return i;
      i++; // '' in YAML and SQL is one quote
    }
  }
  return -1;
}

/** True when only closing marks stand between i and the next blank. */
function isTail(s: string, i: number): boolean {
  const stop = i + 8;
  while (i < stop && i < s.length && ",;)]}>\"'`\\&.".includes(s[i])) i++;
  return i >= s.length || s.charCodeAt(i) <= 32;
}

/** True when name=, name: or "name": starts at i, perhaps after a bracket. */
function isNextField(s: string, i: number): boolean {
  let quoted = false;
  for (const stop = i + 8; i < stop && "{[(\\\"'".includes(s[i] ?? "x"); i++) quoted = isQuote(s[i]);
  if (s[i - 1] === "\\") return false; // a written line break
  let end = i;
  while (end - i < 64 && is(s, end, NAME)) end++;
  if (end === i) return false;
  if (quoted) {
    while (s[end] === "\\") end++;
    if (!isQuote(s[end++])) return false;
  }
  return s[end] === "=" || (s[end] === ":" && (quoted || s[end + 1] === " " || isQuote(s[end + 1])));
}

/** Mode of a whole line of a file: .env or YAML. Only white space ends a value. */
const LINE = -1;
/**
 * Mode of any other text: a comma, a quote and others may end a value or belong
 * to it. The bits say which quotes stand before the value on its line: only
 * those can close there. All of them:
 */
const TEXT = 7;

/** The bit of a quote in a mode. */
function quoteBit(code: number): number {
  return code === 34 ? 1 : code === 39 ? 2 : code === 96 ? 4 : 0;
}

/** What follows a "<" that ends a value: </td>, <br>, or nothing. */
const CLOSING_TAG = /^(?:$|\/[A-Za-z]|br[ />])/;

/** End of a value without quotes. A password may hold every character that could end it. */
function bareEnd(s: string, i: number, mode: number): number {
  for (; i < s.length; i++) {
    const code = s.charCodeAt(i);
    if (code <= 32 || code === 127 || code === 0xfffd) return i; // U+FFFD: a NUL byte, replaced
    const c = s[i];
    if (c === "\\") {
      let run = i;
      while (s[run] === "\\") run++;
      const next = s[run];
      const isBreak = next === "n" || next === "r" || next === "t";
      if (isBreak && (mode !== LINE || isNextField(s, run + 1))) return i;
      if (mode !== LINE && /^u00(?:[01]|20)/.test(s.slice(run, run + 5))) return i;
      if (mode !== LINE && next === "u") { // & and < in JSON from Go
        if (s.startsWith("u0026", run) && isNextField(s, run + 5)) return i;
        if (s.startsWith("u003c", run) && CLOSING_TAG.test(s.slice(run + 5, run + 8))) return i;
      }
      if (mode !== LINE && isQuote(next)) {
        if (quoteCloses(s, run, mode)) return i;
        run++;
      }
      i = run - 1;
    } else if (mode === LINE) {
      continue;
    } else if (c === "," || c === ";") {
      if (isTail(s, i + 1) || isLineEnd(s, i + 1) || isNextField(s, i + 1)) return i;
    } else if (c === "&" || c === "|") {
      if (isNextField(s, i + 1)) return i;
    } else if (c === "<") {
      if (CLOSING_TAG.test(s.slice(i + 1, i + 4))) return i;
    } else if (isQuote(c) && quoteCloses(s, i, mode)) {
      return i;
    }
  }
  return i;
}

function quoteCloses(s: string, i: number, mode: number): boolean {
  return (mode & quoteBit(s.charCodeAt(i))) !== 0 ? isQuoteEnd(s, i + 1) : isTail(s, i + 1);
}

/** True when the quote before i ends a text: "msg": "password=x", "a": 1 */
function isQuoteEnd(s: string, i: number): boolean {
  return ",:;)]}>".includes(s[i] ?? ",") || isTail(s, i);
}

/** Drops closing brackets that were opened before the value: (using password: YES) */
function trimBrackets(s: string, from: number, end: number): number {
  let last = end;
  while (last > from && (s[last - 1] === ")" || s[last - 1] === "]" || s[last - 1] === "}")) last--;
  if (last === end) return end;
  const value = s.slice(from, last);
  if (!value.includes("(") && !value.includes("[") && !value.includes("{")) return last;
  // Conf(password=(none)): one bracket belongs to the value.
  for (let stop = last + 1; stop < end && stop - from <= 40; stop++) if (isPlaceholder(s.slice(from, stop))) return stop;
  return end;
}

interface Value {
  start: number;
  end: number;
  quoted: boolean;
  /** The value itself, without the escapes of JSON and YAML: equal passwords get equal codes. */
  text: string;
}

const HTML_ESCAPE = /\\u00(?:26|3[ce])/;

/** Takes one level of JSON escapes away: \u0026 is &, \" is " */
function unescape(v: string): string {
  if (!v.includes("\\")) return v;
  v = v.replace(/\\(u[0-9a-fA-F]{4}|[^])/g, (all, c: string) => {
    if (c.length === 5) return String.fromCharCode(parseInt(c.slice(1), 16));
    if (c === "n") return "\n";
    if (c === "r") return "\r";
    if (c === "t") return "\t";
    return is(c, 0, WORD) ? all : c;
  });
  return HTML_ESCAPE.test(v) ? unescape(v) : v; // JSON inside JSON from Go
}

/** The value between two quotes that have `slashes` backslashes before them. */
function unquote(v: string, quote: string, slashes: number): string {
  if (quote === '"') v = unescape(v);
  for (let rest = slashes; rest > 0; rest >>= 1) v = unescape(v);
  if (HTML_ESCAPE.test(v)) v = unescape(v);
  return quote === "'" ? v.replace(/''|\\'/g, "'") : v;
}

/** Reads the value that starts at i. */
function readValue(s: string, i: number, mode: number): Value | undefined {
  let q = i;
  if (/[ubrfUBRF]/.test(s[q] ?? "") && isQuote(s[skipSlashes(s, q + 1)])) q++; // Python: b'...'
  const slashesFrom = q;
  while (s[q] === "\\") q++;
  if (isQuote(s[q])) {
    const slashes = q - slashesFrom;
    const end = closingQuote(s, q + 1, s[q], slashes);
    if (end >= 0 && (mode !== LINE || isTail(s, skipSlashes(s, end) + 1))) {
      return { start: q + 1, end, quoted: true, text: unquote(s.slice(q + 1, end), s[q], slashes) };
    }
    if (mode !== LINE) i = q + 1; // cut off
  } else if (isLineEnd(s, i)) {
    return undefined;
  }
  let end = bareEnd(s, i, mode);
  if (mode !== LINE) end = trimBrackets(s, i, end);
  if (end <= i) return undefined;
  const raw = s.slice(i, end);
  return { start: i, end, quoted: false, text: mode === LINE ? raw : unescape(raw) };
}

/** 2 at the start of a line, 1 after a line break inside JSON (\n), else 0. Blanks, "export" and "- " may stand before. */
function lineStartAt(s: string, i: number): number {
  let p = i - 1;
  for (let word = 0; word < 2; word++) {
    while (p >= 0 && (s[p] === " " || s[p] === "\t" || s[p] === "-")) p--;
    if (p < 0 || s.charCodeAt(p) < 32) return 2; // also NUL: /proc/<pid>/environ
    if (isEscapeLetter(s, p)) return 1;
    if (word === 0 && p >= 5 && s.slice(p - 5, p + 1) === "export") p -= 6;
    else return 0;
  }
  return 0;
}

/** Word before i on the same line, lower case. */
function wordBefore(s: string, i: number): string {
  let end = i;
  while (end > 0 && (s[end - 1] === " " || s[end - 1] === "\t")) end--;
  let from = end;
  while (from > 0 && end - from < 16 && is(s, from - 1, WORD)) from--;
  return s.slice(from, end).toLowerCase();
}

/** "unexpected token: x", "invalid token: x": the parser names a piece of text. */
const PARSER_WORDS = new Set(["unexpected", "invalid", "near", "illegal", "unknown", "bad", "parse", "syntax", "of", "at"]);

/** What scan() has seen before a separator. */
interface Seen {
  /** The last `name: DB_PASSWORD`, which says what the next `value:` is. */
  key?: KeyType;
  end: number;
  /** The quotes on this line so far, as the bits of a mode. */
  quotes: number;
  /** The quotes that are open at readTo, outer ones first. See closesText(). */
  open: number[];
  readTo: number;
  /** End of a long text without blanks that is no secret: password=${a}password=${a}... It is read once. */
  skipTo: number;
}

/** A quote and the backslashes before it as one number. After \\\\ it is a quote without any. */
function quoteLevel(quote: number, slashes: number): number {
  return quote + (slashes % 2 === 0 ? 0 : slashes * 128);
}

/**
 * True when the quote at i, perhaps after backslashes, ends a text that began
 * earlier on the line: grep 'password=' app.env; echo 'done'. The name before
 * it has no value then.
 */
function closesText(s: string, i: number, seen: Seen): boolean {
  let q = i;
  while (s[q] === "\\") q++;
  if (!isQuote(s[q]) || is(s, q + 1, WORD)) return false;
  readQuotes(s, i, seen);
  return seen.open.includes(quoteLevel(s.charCodeAt(q), q - i));
}

/** True for a quote with a blank behind it: the text before it began in a part that was cut off. */
function isBetweenTexts(s: string, i: number): boolean {
  let q = skipSlashes(s, i);
  if (!isQuote(s[q])) return false;
  for (const stop = q++ + 8; q < stop && ",;:)]}>.".includes(s[q] ?? "x"); ) q++;
  return s[q] === " " || s[q] === "\t";
}

/** Notes in seen.open which quotes are open at i. */
function readQuotes(s: string, i: number, seen: Seen): void {
  let p = seen.readTo;
  for (; p < i; p++) {
    const code = s.charCodeAt(p);
    if (code === 34 || code === 39 || code === 92 || code === 96) p = readQuote(s, p, seen.open);
    else if (code === 10) seen.open.length = 0;
  }
  seen.readTo = p;
}

/** Reads a quote or a run of backslashes. Returns the position of its last character. */
function readQuote(s: string, from: number, open: number[]): number {
  let code = s.charCodeAt(from);
  let p = from;
  while (code === 92) code = s.charCodeAt(++p);
  const slashes = p - from;
  if (slashes > 0 && (code === 110 || code === 114)) {
    // A line break written out as \n ends the line inside the text around it.
    let keep = open.length;
    while (keep > 0 && !(open[keep - 1] % 128 === 34 && open[keep - 1] >> 7 < slashes)) keep--;
    if (keep > 0) open.length = keep;
  }
  if (quoteBit(code) === 0) return p - 1;
  let afterWord = is(s, from - 1, WORD) && !isEscapeLetter(s, from - 1);
  if (afterWord && "ubrfUBRF".includes(s[from - 1]) && !is(s, from - 2, WORD)) afterWord = false; // Python: b'...'
  if (code === 39 && afterWord && is(s, p + 1, WORD)) return p; // can't
  const level = quoteLevel(code, slashes);
  const at = open.indexOf(level);
  if (at >= 0) open.length = at;
  else if (!afterWord) open.push(level);
  return p;
}

/** True when only blanks, quotes, commas and line breaks are between two fields. */
function isGap(s: string, from: number, to: number): boolean {
  if (to < from || to - from > 200) return false;
  for (let i = from; i < to; i++) {
    if (!" \t\r\n\"',\\-".includes(s[i]) && !isEscapeLetter(s, i)) return false;
  }
  return true;
}

/** ${DB_PASSWORD:-x} and ${DB_PASSWORD=x} in a shell or Compose, ${DB_PASSWORD:x} in Spring: only x can be a secret. */
function expansion(s: string, i: number, name: string, out: Span[]): number {
  const key = keyType(name);
  if (!key) return i + 1;
  let start = i + 1;
  let shell = s[i] === "=";
  if (!shell && "?+".includes(s[start] ?? "?")) return start; // a message, or what stands in for the value
  if (!shell && (s[start] === "-" || s[start] === "=")) {
    shell = true;
    start++;
  }
  let end = start;
  let depth = 0;
  for (const stop = Math.min(s.length, start + MAX_DEFAULT); end < stop; end++) {
    const code = s.charCodeAt(end);
    if (code === 10 || (code === 125 && depth-- === 0)) break; // line break, }
    if (code === 123 && end > start && (s[end - 1] === "$" || s[end - 1] === "#")) depth++; // ${ or #{
  }
  if (s[end] !== "}") {
    if (end - start >= MAX_DEFAULT) return i + 1;
    const v = readValue(s, start, TEXT); // cut off
    if (!v) return i + 1;
    start = v.start;
    end = v.end;
  }
  const q = skipSlashes(s, start);
  if (isQuote(s[q]) && end - 1 > q && s[end - 1] === s[q]) {
    start = q + 1;
    end--;
    while (s[end - 1] === "\\" && end > start) end--;
  }
  const value = unescape(s.slice(start, end));
  if (!shell && /^ ?-?[0-9]+(?::-?[0-9]+)?$/.test(value)) return i + 1; // ${TOKEN:0:8}
  if (!isSecretValue(value, key, FIELD)) return i + 1;
  out.push({ start, end, kind: vendorKind(value) || key.kind, value });
  return end;
}

/**
 * True when a pattern that began before the name ends at i, so there is no
 * value: awk '/^DB_PASSWORD=/{print}', sed -E 's/(PASSWORD=).+/x/', (user=app, password=)
 */
function endsPattern(s: string, from: number, i: number): boolean {
  const c = s[skipSlashes(s, i)];
  if (c === ")") {
    let open = 0;
    for (let p = from - 1; p >= 0 && p >= from - 64 && s[p] !== "\n"; p--) {
      if (s[p] === ")") open--;
      else if (s[p] === "(" && ++open > 0) return true;
    }
    return false;
  }
  return (c === "/" || c === "|" || c === "#") && s[patternStart(s, from) - 1] === c;
}

/** Skips the ^, \b and ( that may stand before a name in a pattern. */
function patternStart(s: string, from: number): number {
  while (from > 0 && "^(\\".includes(s[from - 1])) from--;
  return from;
}

/** In sed 's/PASSWORD=.+/PASSWORD=x/g' the value ends at the last slash. */
function endReplacement(s: string, from: number, v: Value): void {
  const mark = s[patternStart(s, from) - 1];
  if (mark !== "/" && mark !== "|" && mark !== "#") return;
  const end = s.lastIndexOf(mark, v.end - 1);
  if (end < v.start || !/^[gimpeI]{0,3}$/.test(s.slice(end + 1, v.end))) return;
  if (!s.slice(Math.max(0, from - 256), from).includes("s" + mark)) return;
  v.text = v.text.slice(0, Math.max(0, v.text.lastIndexOf(mark)));
  v.end = end;
}

/** Looks at the separator (":" or "=") at i. Returns where to go on. */
function keyValue(s: string, i: number, seen: Seen, out: Span[]): number {
  const colon = s[i] === ":";
  if (colon && (s[i + 1] === "/" || s[i + 1] === ":" || s[i - 1] === ":")) return i + 1;

  // The name: "password", 'password', ['password'], \"password\", --password.
  const before = s.charCodeAt(i - 1);
  if (is(s, i - 1, WORD) && !isLastLetter(before)) return i + 1; // most separators
  let end = i;
  while (end > 0 && (s[end - 1] === " " || s[end - 1] === "\t")) end--;
  const blankBefore = end < i;
  let closers = 0;
  if (end > 0 && is(s, end - 1, WORD) && !isLastLetter(s.charCodeAt(end - 1))) return i + 1;
  for (; end > 0 && closers < 8; end--, closers++) {
    const c = s.charCodeAt(end - 1);
    if (c !== 34 && c !== 39 && c !== 96 && c !== 92 && c !== 93) break; // " ' ` \ ]
  }
  if (!isLastLetter(s.charCodeAt(end - 1))) return i + 1;
  let from = end;
  while (from > 0 && end - from < 64 && is(s, from - 1, NAME)) from--;
  if (from < end && isEscapeLetter(s, from)) from++;
  while (from < end && (s[from] === "-" || s[from] === ".")) from++;
  if (from === end || s.startsWith("[MASKED:", from - 8)) return i + 1;
  const name = s.slice(from, end);
  const lower = name.length <= 19 ? name.toLowerCase() : "";

  if (closers === 0 && !blankBefore && s[from - 1] === "{" && s[from - 2] === "$") return expansion(s, i, name, out);
  let at = i + 1;
  if (colon && s[at] === "=") at++; // :=
  // == and => are operators only with a blank or a quote; a password may start with > too.
  let compared = false;
  const escaped = skipSlashes(s, at);
  if (!colon && escaped > at && s.startsWith("u003e", escaped) && (closers > 0 || isQuote(s[skipSlashes(s, escaped + 5)]))) {
    at = escaped + 5; // => in JSON from Go
  } else if (!colon && (s[at] === "=" || s[at] === ">") && (blankBefore || closers > 0 || isQuote(s[skipSlashes(s, at + 1)]) || s[at + 1] === " ")) {
    compared = s[at] === "=";
    at++;
  }
  let valueAt = skipBlanks(s, at);
  const spaced = blankBefore || valueAt > at;
  // "GET /ws?token= HTTP/1.1", "password= host=db-01": the value is empty, which may be the fault.
  if (!colon && !blankBefore && at === i + 1 && valueAt > at) return i + 1;
  // Source code: if token == self.token2
  if (compared && !isQuote(s[skipSlashes(s, valueAt)])) return i + 1;
  // arn:aws:secretsmanager:eu-central-1:123456789012:secret:db-AbCdEf, the image shop/token:2026.12
  if (colon && closers === 0 && valueAt === i + 1 && (s[from - 1] === ":" || s[from - 1] === "/")) return i + 1;

  if (i < seen.skipTo) return i + 1;
  const empty = closesText(s, valueAt, seen) || (closers === 0 && isBetweenTexts(s, valueAt));
  if (lower === "name" || lower === "key") {
    const v = empty ? undefined : readValue(s, valueAt, TEXT);
    seen.key = v && keyType(v.text);
    seen.end = v ? v.end : i;
    if (v && v.end - i > MAX_BARE) seen.skipTo = v.end;
    return i + 1;
  }
  if (empty) return i + 1;
  if (lower === "authorization" || lower === "proxy-authorization") return authorization(s, valueAt, i + 1, out);
  if (lower === "auth" && closers > 0) {
    // .dockerconfigjson: "auth": base64 of user:password
    const v = readValue(s, valueAt, TEXT);
    if (v?.quoted && v.end - v.start >= 8 && decodeBase64(v.text).includes(":")) {
      out.push({ start: v.start, end: v.end, kind: "registry-auth", value: v.text });
    }
    return i + 1;
  }

  let key = keyType(name);
  let setting = false;
  if (lower === "value" && seen.key && isGap(s, seen.end, from)) {
    key = seen.key;
    setting = true;
  }
  if (!key) return i + 1;
  if (s.startsWith("checksum/", from - 9)) return i + 1; // Helm: an annotation that restarts the pods
  if (key.type === WEAK && colon && closers === 0 && PARSER_WORDS.has(wordBefore(s, from))) return i + 1;

  if (closers === 0 && endsPattern(s, from, valueAt)) return i + 1;

  const start = lineStartAt(s, from);
  const lineStart = start > 0;
  const upper = lineStart && /^[A-Z][A-Z0-9_]*$/.test(name);
  // The grammar of the file is known: .env, or YAML "name: value".
  const wholeValue = start === 2 && closers === 0 && (colon ? valueAt > at : upper && !spaced);
  if (wholeValue && colon && /^![A-Za-z:]+[ \t]/.test(s.slice(valueAt, valueAt + 40))) return i + 1; // !Ref DbPassword, !vault |
  let v: Value | undefined;
  let whole = false;
  if (!colon && !spaced && closers === 0 && from > 0 && isQuote(s[from - 1]) && /^[A-Z][A-Z0-9_]*$/.test(name)) {
    // "DB_PASSWORD=x": the quotes are around both. 'PASSWORD=|TOKEN=' is a search.
    if (s[valueAt] === "|" && isNextField(s, valueAt + 1)) return i + 1;
    let slashes = 0;
    while (s[from - 2 - slashes] === "\\") slashes++;
    const close = closingQuote(s, valueAt, s[from - 1], slashes);
    const end = blankInside(s, valueAt, close, slashes);
    // sh -c "PGPASSWORD='x' psql"
    const q = skipSlashes(s, valueAt);
    const inner = isQuote(s[q]) ? closingQuote(s, q + 1, s[q], q - valueAt) : -1;
    const behind = skipSlashes(s, inner) + 1;
    if (inner >= 0 && inner < close && (isTail(s, behind) || isQuote(s[skipSlashes(s, behind)]))) {
      v = { start: q + 1, end: inner, quoted: true, text: unquote(s.slice(q + 1, inner), s[q], q - valueAt) };
    }
    if (!v && end > valueAt) v = { start: valueAt, end, quoted: false, text: unquote(s.slice(valueAt, end), s[from - 1], slashes) };
    whole = end === close;
    setting = true;
  }
  if (!v) {
    if (upper && !colon && !spaced) setting = true;
    if (wholeValue && colon) valueAt = skipYamlTag(s, valueAt);
    v = readValue(s, valueAt, wholeValue ? LINE : seen.quotes);
    if (!v) return i + 1;
    if (lineStart && closers === 0 && !v.quoted && !wholeValue) {
      // name=value on a line of its own: closing marks at the end belong to the value.
      let end = v.end;
      while (",;)]}".includes(s[end] ?? " ")) end++;
      if (end > v.end && (isLineEnd(s, end) || (start === 1 && isQuote(s[end]) && isQuoteEnd(s, end + 1)))) {
        v.text += s.slice(v.end, end);
        v.end = end;
      }
    }
  }
  if (!v.quoted) endReplacement(s, from, v);
  let rest = v.end;
  while (rest < s.length && (" \t,;)}]\"'".includes(s[rest]) || (s[rest] === "\\" && !isLineEnd(s, rest)))) rest++;
  const wholeLine = isLineEnd(s, rest) || s[rest] === "#";
  if (upper && colon && wholeLine && name.includes("_")) setting = true; // DB_PASSWORD: x in YAML
  let value = v.text;
  // In code and prose the comma is not a part of the value: password: BinaryLike,
  const bare = v.quoted || whole ? value : value.replace(/[,;]$/, "");
  if (bare !== value && !wholeLine) {
    v.end--;
    value = bare;
  }
  const listed = !v.quoted && ((colon && s[i + 1] === "=" && !wholeLine) || bare !== v.text || (v.end < s.length && ",;)".includes(s[v.end])));
  let harmless = false;
  if (v.quoted) harmless = s[v.start - 1] === "`" && WHITE_SPACE.test(bare); // DB_PASSWORD=`cat /run/secrets/db`
  else if (colon) harmless = spaced ? !lineStart && NEXT_GO_FIELD.test(bare) : KEY_PATH.test(bare) || GO_NIL.test(bare);
  if (name === "PASS" && colon && !wholeLine) harmless = true; // --- PASS: TestToken2 (0.01s)
  // AWS: the ID of a request, so that it runs only once.
  if ((lower === "clienttoken" || lower === "clientrequesttoken") && UUID.test(bare)) harmless = true;
  if (harmless || !isSecretValue(bare, key, { quoted: v.quoted, setting, colon, wholeLine, lineStart, spaced, listed })) {
    if (v.end - i > MAX_BARE) seen.skipTo = v.end;
    return i + 1;
  }
  out.push({ start: v.start, end: v.end, kind: vendorKind(value) || key.kind, value });
  return v.end;
}

/** The first blank in s[from..end), also one that is written out as \n, or end. */
function blankInside(s: string, from: number, end: number, slashes: number): number {
  for (let i = from; i < end; i++) {
    if (s.charCodeAt(i) <= 32) return i;
    if (s[i] !== "\\") continue;
    const slash = i;
    while (s[i] === "\\") i++;
    // \\n is a backslash and an n, unless the JSON is inside JSON.
    if (slashes === 0 && (i - slash) % 2 === 0) i--;
    else if (s[i] === "n" || s[i] === "r" || s[i] === "t") return slash;
  }
  return end;
}

/** Skips a YAML anchor or type: "&db hunter2", "!!str hunter2". */
function skipYamlTag(s: string, i: number): number {
  const tag = /^(?:&[\w-]+|!!?[A-Za-z:]*)[ \t]+/.exec(s.slice(i, i + 80));
  const next = tag ? i + tag[0].length : i;
  return isLineEnd(s, next) || s[next] === "#" ? i : next;
}

/** The text behind a base64 value, or "" when there is none. */
function decodeBase64(v: string): string {
  if (!/^[A-Za-z0-9+/]+={0,2}$/.test(v) || v.length % 4 !== 0) return "";
  const text = Buffer.from(v, "base64").toString("utf-8");
  return text.includes("\uFFFD") ? "" : text;
}

/** Authorization: <scheme> <credentials>, or only credentials. */
function authorization(s: string, i: number, next: number, out: Span[]): number {
  while (s[i] === "\\" && !isLineEnd(s, i)) i++;
  if (isQuote(s[i])) i++;
  const word = /^(?:bearer|basic|token|apikey|api-key)$/i;
  let from = i;
  let end = runEnd(s, from, ALNUM_DASH);
  const scheme = word.test(s.slice(from, end)) && s[end] === " ";
  if (scheme) from = skipBlanks(s, end);
  end = credentialEnd(s, from);
  const value = s.slice(from, end);
  if (value.length < 6 || DATE.test(value)) return next;
  if (!scheme && s[end] === " " && isNextField(s, end + 1)) return next; // AWS4-HMAC-SHA256 Credential=...
  // "Authorization: Bearer authentication failed" is prose.
  if (scheme ? value.length < 16 && !/[0-9]|[a-z][A-Z]|=$/.test(value) : !/[0-9]/.test(value)) return next;
  if (end < s.length && !isSpace(s[end]) && !"\"'`\\,;)]}<".includes(s[end])) return next; // Digest realm="..."
  out.push({ start: from, end, kind: vendorKind(value) || "authorization", value });
  return end;
}

/** End of the characters that RFC 6750 allows in a bearer token. */
function credentialEnd(s: string, i: number): number {
  while (is(s, i, BASE64) || s[i] === "." || s[i] === "~") i++;
  return i;
}

// ---------------------------------------------------------------------------
// Words: Bearer, SQL, redis.conf, arguments of well-known programs
// ---------------------------------------------------------------------------

/** next: the argument after the flag. attached: written directly after it. */
interface Program {
  next: readonly string[];
  attached?: string;
  /** The flag counts only after this word. */
  after?: string;
  /** The value is user:password. */
  user?: boolean;
}
const MYSQL: Program = { next: [], attached: "-p" };
const MONGO: Program = { next: ["-p", "--password"] };
const REGISTRY: Program = { next: ["-p", "--password"], after: "login" };
const LDAP: Program = { next: ["-w"] };
const KUBE: Program = { next: ["--token", "--password"] };
const PROGRAMS: Readonly<Record<string, Program>> = {
  __proto__: null as never,
  mysql: MYSQL, mysqldump: MYSQL, mysqladmin: MYSQL, mariadb: MYSQL, "mariadb-dump": MYSQL, "mariadb-admin": MYSQL,
  "redis-cli": { next: ["-a", "--pass"] }, "valkey-cli": { next: ["-a", "--pass"] },
  sshpass: { next: ["-p"], attached: "-p" },
  curl: { next: ["-u", "--user", "--proxy-user"], attached: "-u", user: true },
  mongo: MONGO, mongosh: MONGO, mongodump: MONGO, mongorestore: MONGO,
  docker: REGISTRY, podman: REGISTRY, skopeo: REGISTRY, helm: { next: ["--password"] },
  ldapsearch: LDAP, ldapmodify: LDAP, ldapadd: LDAP, ldapwhoami: LDAP,
  kubectl: KUBE, oc: KUBE, argocd: { next: ["--auth-token", "--password"] },
};

/** Words that stand directly before a command. */
const BEFORE_COMMAND = new Set(
  (
    "sudo env time nohup then do else if while until xargs nice command eval watch timeout exec cmd entrypoint " +
    "run running ran execute executing executed use"
  ).split(" "),
);
const COMMAND_KEY = /(?:^|[ \t])(?:Exec\w+|cmd|command)=$/;
const PROMPT_END = /[:$#>%!]$|^[-+*]$|^[0-9:.]+$|^[A-Za-z_]\w*=/; // "$ mysql", "command: mysql", "timeout 5 mysql", "A=b mysql"
const FLAG_ALONE = /^-(?:[itdT]+|-(?:rm|interactive|tty|detach|privileged|init)|.*=.*)$/; // no value follows: docker exec -it db mysql
const SSH_FLAG_ALONE = /^-[tTqAnNfvCXY46]+$/;

/**
 * True when the program name at i is the command that runs. In "find /var/lib/mysql -print",
 * "journalctl -u mysql -p err" and "docker run --name mongo -p 1:2" it is an argument.
 */
function startsCommand(s: string, i: number): boolean {
  let to = i;
  if (s[to - 1] === "/") while ((is(s, to - 1, NAME) || s[to - 1] === "/") && !isEscapeLetter(s, to - 1)) to--;
  let from = to;
  for (const stop = to - 200; from > 0 && from > stop; from--) {
    const code = s.charCodeAt(from - 1);
    if (code < 128 && (FLAGS[code] & NAME) !== 0) continue; // most characters
    if (code < 32 || code === 124 || code === 59 || code === 38 || code === 40) break; // | ; & (
    if (code === 92 && from < to && isEscapeLetter(s, from)) {
      from++;
      break;
    }
    if (quoteBit(code) === 0) continue;
    if (code === 96) break;
    // Only a quote that opens a text: sh -c "mysql ...", "cmd":"mysql ..."
    let q = from - 1;
    while (s[q - 1] === "\\") q--;
    if (q === 0 || " \t\n=([,:{".includes(s[q - 1])) break;
  }
  // DB_TYPE=mysql, --name=mysql: a value, but ExecStart=/usr/bin/mysql is a command.
  if (to > from && s[to - 1] !== " " && s[to - 1] !== "\t") return COMMAND_KEY.test(s.slice(from, to));
  let words = s.slice(from, to).split(/[ \t]+/).filter((w) => w !== "");
  if (words[words.length - 1] === "--") return true;
  // docker exec -it db mysql, docker run mysql:8 mysql, ssh app@db-01 mysql: the command stands behind the container or host.
  const runner = words.findIndex((w) => w === "exec" || w === "run" || w === "ssh");
  if (runner >= 0 && words.length > 1) {
    const alone = words[runner] === "ssh" ? SSH_FLAG_ALONE : FLAG_ALONE;
    let k = runner + 1;
    while (k < words.length && words[k].startsWith("-")) k += alone.test(words[k]) ? 1 : 2;
    if (k >= words.length) return false;
    words = words.slice(k + 1);
  }
  const last = words[words.length - 1];
  if (last === undefined) return true;
  const before = words[words.length - 2] ?? "";
  if (PROMPT_END.test(last) || BEFORE_COMMAND.has(last.toLowerCase()) || before === "*") return true;
  if (last === "-c") return before.endsWith("sh");
  return before === "sudo" ? /^-[EHnSi]+$/.test(last) : before === "-u" && words.includes("sudo");
}

/** Reads the arguments after a program name. Returns where the command ends. */
function programArguments(s: string, i: number, program: Program, seen: Seen, out: Span[]): number {
  readQuotes(s, i, seen);
  const own = { ...seen, open: [...seen.open] }; // scan() goes over the arguments again
  let armed = !program.after;
  let expect = false;
  let previous = "";
  for (;;) {
    i = skipBlanks(s, i);
    if (s[i] === "\\" && s[i + 1] === "\n") {
      i += 2;
      continue;
    }
    if (isLineEnd(s, i) || "|;&)".includes(s[i])) return i;
    // The part that may be in quotes: the whole argument or what follows -p.
    let from = i;
    const flag = program.attached;
    const isAttached = flag !== undefined && !expect && s.startsWith(flag, i) && !is(s, i - 1, NAME);
    if (isAttached) from += flag.length;
    if (closesText(s, from, own) || (isAttached && isBetweenTexts(s, from))) return from;
    const v = readValue(s, from, TEXT) ?? { start: from, end: from, quoted: false, text: "" };
    // A quote inside an argument ends the command: "command": "mysql -px"
    let next = v.quoted ? v.end + 1 : v.end;
    if (next === i) next++;
    const attached = isAttached && v.end > v.start;
    const text = isAttached && !attached ? flag : s.slice(v.start, v.end);
    if (v.quoted && previous === "-c") return v.start; // sh -c "mysql ...": another command
    previous = text;
    if (expect || attached) {
      let start = v.start;
      if (program.user && !isPlaceholder(text)) {
        const colon = text.indexOf(":");
        start = colon < 0 ? v.end : v.start + colon + 1;
      }
      const value = s.slice(start, v.end);
      if (armed && value.length >= 3 && !value.startsWith("-") && !/^(?:[0-9]+(?:\.[0-9]+){3}:)?[0-9]+:[0-9]+/.test(value) && (v.quoted || !/^[0-9]{1,5}$/.test(value)) && !isPlaceholder(value)) {
        const plain = v.quoted ? value : unescape(value);
        out.push({ start, end: v.end, kind: vendorKind(plain) || "password", value: plain });
        if (program === PROGRAMS.sshpass) return next; // sshpass -p x ssh ...: another command
      }
      expect = false;
    } else {
      expect = program.next.includes(text);
      if (text === program.after) armed = true;
      const name = text.lastIndexOf("/") + 1;
      const other = PROGRAMS[text.slice(name)];
      if (other && other !== program && startsCommand(s, v.start + name)) {
        program = other;
        armed = !program.after;
        expect = false;
      }
    }
    if (!v.quoted && next < s.length && isQuote(s[next])) return next;
    i = next;
  }
}

/** First letter and length of the words that word() knows: rules out most others. */
const WORD_SHAPES = new Uint8Array(128 * 16);
for (const known of [...Object.keys(PROGRAMS), "bearer", "requirepass", "masterauth", "by", "password"]) {
  const [first] = known.split("-");
  WORD_SHAPES[first.charCodeAt(0) * 16 + first.length] = 1;
}

/** Looks at the word s[i..end). `argsEnd`: up to there arguments were read. */
function word(s: string, i: number, end: number, argsEnd: number, seen: Seen, out: Span[]): number {
  const after = s.charCodeAt(end);
  if (after !== 32 && after !== 45) return argsEnd;
  if (i >= argsEnd && s[i - 1] !== "-" && s[i - 1] !== ".") {
    let programEnd = end;
    while (s[programEnd] === "-" || is(s, programEnd, WORD)) programEnd++;
    if (s[programEnd] === " ") {
      const program = PROGRAMS[s.slice(i, programEnd)];
      if (program && startsCommand(s, i)) return programArguments(s, programEnd, program, seen, out);
    }
  }
  if (s[end] !== " ") return argsEnd;
  const lower = s.slice(i, end).toLowerCase();
  const next = skipBlanks(s, end);
  if (closesText(s, next, seen)) return argsEnd;
  if (lower === "bearer") {
    const to = credentialEnd(s, next);
    const value = s.slice(next, to);
    if (value.length >= 16 && /[0-9]/.test(value)) {
      out.push({ start: next, end: to, kind: vendorKind(value) || "authorization", value });
    }
  } else if (lower === "requirepass" || lower === "masterauth") {
    // redis.conf, CONFIG SET requirepass x
    const before = wordBefore(s, i);
    if (before !== "" && before !== "set") return argsEnd;
    readQuotes(s, next, seen);
    const v = readValue(s, next, seen.open.length > 0 ? TEXT : LINE);
    if (v && v.text.length >= 4 && !isPlaceholder(v.text)) {
      out.push({ start: v.start, end: v.end, kind: "password", value: v.text });
    }
  } else if (lower === "by" || lower === "password") {
    // SQL: IDENTIFIED BY 'x', WITH PASSWORD 'x'
    const before = wordBefore(s, i);
    // "the volume identified by 'vol-1'" is prose.
    const matches = lower === "by"
      ? before === "identified" && (s[i] === "B" || /\b(?:user|role|exists|to)[ \t]+[^ \t]+[ \t]+identified[ \t]+$/i.test(s.slice(Math.max(0, i - 200), i)))
      : before === "with" || before === "encrypted";
    const v = matches && isQuote(s[next]) ? readValue(s, next, TEXT) : undefined;
    if (v?.quoted && !isPlaceholder(v.text)) {
      out.push({ start: v.start, end: v.end, kind: "password", value: v.text });
    }
  }
  return argsEnd;
}

/** One pass over the text for everything that starts at a word or a separator. */
function scan(s: string, out: Span[]): void {
  const seen: Seen = { end: 0, quotes: 0, open: [], readTo: 0, skipTo: 0 };
  let argsEnd = 0;
  let i = 0;
  while (i < s.length) {
    const code = s.charCodeAt(i);
    if (code < 128 && (FLAGS[code] & WORD) !== 0) {
      let end = i + 1;
      let next = s.charCodeAt(end);
      const maybeToken = next < 128 && TOKEN_STARTS[code * 128 + next] !== 0;
      while (next < 128 && (FLAGS[next] & WORD) !== 0) next = s.charCodeAt(++end);
      // 58 is ":", which follows the number of a Telegram bot.
      if (maybeToken || (next === 58 && code >= 48 && code <= 57 && end - i >= 8)) {
        const token = tokenAt(s, i);
        if (token) {
          out.push({ start: i, end: token[0], kind: token[1], value: s.slice(i, token[0]) });
          i = token[0];
          continue;
        }
      }
      if (end - i <= 15 && WORD_SHAPES[(code | 32) * 16 + end - i] !== 0) argsEnd = word(s, i, end, argsEnd, seen, out);
      i = end;
    } else if (code === 58 || code === 61) {
      i = keyValue(s, i, seen, out);
    } else if (code === 92 && isEscapeLetter(s, i + 1)) {
      i += 2;
    } else if (code === 36) {
      i = cryptHash(s, i, out);
    } else if (code === 60) {
      i = xmlElement(s, i, out);
    } else {
      if (code === 10) seen.quotes = 0;
      else seen.quotes |= quoteBit(code);
      i++;
    }
  }
}

/** $6$salt$hash, as in /etc/shadow, and $2b$12$..., $argon2id$... */
function cryptHash(s: string, i: number, out: Span[]): number {
  const id = /^\$(?:1|2[abxy]|5|6|7|y|gy|argon2id|argon2i|argon2d)\$/.exec(s.slice(i, i + 11));
  if (!id) return i + 1;
  let end = i + id[0].length;
  while (is(s, end, BASE64) || s[end] === "." || s[end] === "$" || s[end] === ",") end++;
  if (end - i < 24) return i + 1;
  out.push({ start: i, end, kind: "password-hash", value: s.slice(i, end) });
  return end;
}

/** <password>x</password> */
function xmlElement(s: string, i: number, out: Span[]): number {
  let end = i + 1;
  while (end - i < 64 && is(s, end, NAME)) end++;
  if (s[end] !== ">") return i + 1;
  const key = keyType(s.slice(i + 1, end));
  if (!key) return i + 1;
  let to = end + 1;
  while (to - end < MAX_QUOTED && to < s.length && s[to] !== "<" && s[to] !== "\n") to++;
  if (!s.startsWith("</", to)) return end;
  const value = decodeEntities(s.slice(end + 1, to));
  if (!isSecretValue(value, key, FIELD)) return end;
  out.push({ start: end + 1, end: to, kind: vendorKind(value) || key.kind, value });
  return to;
}

function decodeEntities(v: string): string {
  if (!v.includes("&")) return v;
  const names: Record<string, string> = { lt: "<", gt: ">", quot: '"', apos: "'", "#39": "'", amp: "&" };
  return v.replace(/&(lt|gt|quot|apos|#39|amp);/g, (_, name: string) => names[name]);
}

// ---------------------------------------------------------------------------
// URLs
// ---------------------------------------------------------------------------

/** Position after ${DB_USER:-app}, or after the one character at i. */
function skipVariable(s: string, i: number): number {
  if (s[i] !== "$" || s[i + 1] !== "{") return i + 1;
  const end = /^[^{}\x00-\x20]*\}/.exec(s.slice(i + 2, i + 130));
  return end ? i + 2 + end[0].length : i + 1;
}

/** scheme://user:password@host. The password may hold / and @. */
function urlPasswords(s: string, out: Span[]): void {
  for (let p = s.indexOf("://"); p >= 0; p = s.indexOf("://", p + 3)) {
    let i = p + 3;
    while (i - p < 256 && i < s.length && s.charCodeAt(i) > 32 && !":/@?#\"'`<>\\[".includes(s[i])) i = skipVariable(s, i);
    if (s[i] !== ":") continue;
    const from = i + 1;
    const digits = /^[0-9]{1,5}(?:[/?#,;)\]} \t\n\r\f"'`\\<>]|$)/.test(s.slice(from, from + 6)); // host:8080/
    if (digits) continue;
    const at = passwordEnd(s, from);
    if (at <= from) continue;
    const value = unescape(s.slice(from, at));
    if (isPlaceholder(value) || (value.includes("_") && VARIABLE.test(value) && keyType(value))) continue;
    out.push({ start: from, end: at, kind: "url-password", value: decodePercent(value) });
  }
  // Go's MySQL driver: user:password@tcp(host:3306)/db
  let done = 0;
  for (let p = s.indexOf("@tcp("); p >= 0; p = s.indexOf("@tcp(", p + 5)) {
    let from = -1;
    const stop = Math.max(done, p - 256);
    done = p;
    for (let i = p - 1; i >= stop; i--) {
      if (s.charCodeAt(i) <= 32 || isQuote(s[i])) break;
      if (s[i] === "}") {
        const open = s.slice(stop, i).lastIndexOf("${"); // the ":" in ${DB_USER:-app} is not the one
        if (open >= 0) i = stop + open;
      }
      if (s[i] === ":" && s.startsWith("Value", i - 5)) break; // EnvVar{Name:DSN,Value:app:...@tcp(
      if (s[i] === ":") from = i + 1;
    }
    if (from < 0 || from === p || s.startsWith("[MASKED:", from - 8) || isPlaceholder(unescape(s.slice(from, p)))) continue;
    out.push({ start: from, end: p, kind: "url-password", value: unescape(s.slice(from, p)) });
  }
}

/** Position of the "@" that ends the password, or -1. */
function passwordEnd(s: string, from: number): number {
  let last = -1;
  for (let i = from; i < s.length && i - from < 512; i++) {
    const c = s[i];
    if (s.charCodeAt(i) <= 32 || (c === "<" && s[i + 1] === "/")) break;
    if (isQuote(c) && isQuoteEnd(s, i + 1)) break;
    if (c === "\\") {
      while (s[i + 1] === "\\") i++;
      if (/^(?:[nrt]|u00[01])/.test(s.slice(i + 1, i + 5)) || (isQuote(s[i + 1]) && isQuoteEnd(s, i + 2))) break;
      if (s[i + 1] !== "@") i++;
      continue;
    }
    if (c === ":" && s.startsWith("://", i)) break; // the next URL
    if (last >= 0 && (c === "?" || c === "#")) break;
    if (c !== "@" || s[i - 1] === "/") continue;
    // What follows must look like a host.
    let host = i + 1;
    while (is(s, host, NAME)) host++;
    const next = host < s.length ? s[host] : " ";
    if (host === i + 1) {
      if ("${[%".includes(next)) return i; // @${DB_HOST}, @[::1]
      continue;
    }
    if (!isSpace(next) && !":/?,;)]}\"'`\\".includes(next)) continue;
    const name = s.slice(i + 1, host);
    if (name.includes(".") || name === "localhost" || (next === ":" && /[0-9$]/.test(s[host + 1] ?? ""))) return i;
    last = i;
  }
  return last;
}

function decodePercent(v: string): string {
  try {
    return decodeURIComponent(v);
  } catch {
    return v;
  }
}

/** Webhook addresses of Slack and Discord: who knows the path can post. */
function webhooks(s: string, out: Span[]): void {
  for (const [anchor, kind] of [
    ["hooks.slack.com/", "slack-webhook"],
    ["/api/webhooks/", "discord-webhook"],
  ]) {
    for (let p = s.indexOf(anchor); p >= 0; p = s.indexOf(anchor, p + anchor.length)) {
      let from = p + anchor.length;
      if (kind === "slack-webhook") {
        while (is(s, from, WORD)) from++; // services, workflows, triggers
        if (s[from++] !== "/") continue;
      }
      let end = from;
      while (is(s, end, BASE64)) end++;
      if (end - from >= 20 && s.slice(from, end).includes("/")) {
        out.push({ start: from, end, kind, value: s.slice(from, end) });
      }
    }
  }
}

// ---------------------------------------------------------------------------
// Private keys
// ---------------------------------------------------------------------------

/** One line of base64, also inside JSON, where \n is written out. */
function base64LineEnd(s: string, i: number): number {
  const end = pemEnd(s, i);
  return end - i >= 16 && isLineEnd(s, end) ? end : -1;
}

function skipLineBreak(s: string, i: number): number {
  for (;;) {
    if (s[i] === "\n" || s[i] === "\r" || s[i] === " " || s[i] === "\t") i++;
    else if (s[i] === "\\" && isLineEnd(s, i)) i += 2;
    else return i;
  }
}

/** PEM and OpenPGP private keys; the BEGIN and END lines stay. */
function privateKeys(s: string, out: Span[]): void {
  const DASHES = "-----";
  let done = 0; // the text before this is dealt with
  for (let p = s.indexOf(DASHES); p >= 0; p = s.indexOf(DASHES, p + 5)) {
    const begin = s.startsWith("BEGIN ", p + 5);
    if (!begin && !s.startsWith("END ", p + 5)) continue;
    const close = s.indexOf(DASHES, p + 9);
    if (close < 0) return;
    if (close - p > 60 || !/PRIVATE KEY(?: BLOCK)?$/.test(s.slice(p, close))) continue;
    let from: number;
    let end: number;
    if (begin) {
      from = skipLineBreak(s, close + 5);
      const stop = s.indexOf(DASHES, from);
      if (stop >= 0 && stop - from < 20000 && s.startsWith("END ", stop + 5) && isKeyBody(keyBody(s, from, stop))) {
        end = stop;
      } else {
        // Cut off: only the lines that belong to the key.
        end = from;
        for (let line = base64LineEnd(s, from); line >= 0; line = base64LineEnd(s, skipLineBreak(s, line))) end = line;
        if (end === from) {
          const cut = pemEnd(s, from); // inside the first line
          if (s[cut] === "…" || s.startsWith("...", cut)) end = cut;
        }
      }
    } else {
      // An END without its BEGIN: the lines above it.
      end = p;
      from = p;
      while (from > done) {
        const lineEnd = trimEnd(s, done, from);
        let lineStart = lineEnd;
        while (lineStart > done && is(s, lineStart - 1, PEM)) lineStart--;
        if (lineEnd - lineStart < 16 || !isPemLineStart(s, lineStart)) break;
        from = lineStart;
      }
      p = close;
    }
    end = trimEnd(s, from, end);
    while (end > from + 1 && isEscapeLetter(s, end - 1)) end -= 2;
    const value = keyBody(s, from, end);
    if (!isKeyBody(value)) continue;
    out.push({ start: from, end, kind: "private-key", value });
    done = end;
  }
}

/** A line starts at i, perhaps after an indent, a quote or "file:" from grep. */
function isPemLineStart(s: string, i: number): boolean {
  return i === 0 || " \t\n\r\"':".includes(s[i - 1]) || isEscapeLetter(s, i - 1);
}

function pemEnd(s: string, i: number): number {
  while (is(s, i, PEM)) i++;
  return i;
}

/** The key without white space and line breaks: equal keys give equal codes. */
function keyBody(s: string, from: number, end: number): string {
  return s.slice(from, end).replace(/[ \t\r\n]|\\[nrt]/g, "");
}

/** False for other text between BEGIN and END, such as only file names from grep. */
function isKeyBody(value: string): boolean {
  if (value.length < 16 || value.includes("[MASKED:") || value.includes("[REDACTED")) return false;
  return /^[A-Za-z0-9+/=]+$|[A-Za-z0-9+/=]{40}|^(?:Proc-Type|Version|Comment|Hash):/.test(value);
}

// ---------------------------------------------------------------------------
// Kubernetes Secrets
// ---------------------------------------------------------------------------

/** The values under data and stringData of a manifest with kind: Secret. */
function kubernetesSecrets(s: string, out: Span[]): void {
  let done = 0;
  for (let p = s.indexOf("Secret"); p >= 0; p = s.indexOf("Secret", p + 6)) {
    if (p < done || is(s, p + 6, NAME)) continue;
    let i = p;
    while (i > 0 && (isQuote(s[i - 1]) || s[i - 1] === "\\")) i--;
    while (i > 0 && s[i - 1] === " ") i--;
    if (s[i - 1] !== ":") continue;
    let end = i - 1;
    let quotes = 0;
    while (end > 0 && (isQuote(s[end - 1]) || s[end - 1] === "\\")) {
      end--;
      quotes++;
    }
    if (s.slice(end - 4, end) !== "kind" || is(s, end - 5, NAME)) continue;
    done = quotes > 0 ? jsonSecret(s, end - 4, done, out) : yamlSecret(s, end - 4, done, out);
  }
}

function lineStartOf(s: string, i: number): number {
  return i <= 0 ? 0 : s.lastIndexOf("\n", i - 1) + 1; // lastIndexOf(x, -1) looks at 0
}

function lineEndOf(s: string, i: number): number {
  const end = s.indexOf("\n", i);
  return end < 0 ? s.length : end;
}

/** Column of the first key on a line, after "- "; -1 for an empty line. */
function column(s: string, from: number, end: number): number {
  let i = from;
  while (i < end && (s[i] === " " || (s[i] === "-" && s[i + 1] === " "))) i++;
  return i >= end || s[i] === "\r" ? -1 : i - from;
}

/** True when the first `width` characters of the line are blanks. */
function isIndent(s: string, line: number, width: number): boolean {
  return trimEnd(s, line, Math.min(line + width, s.length)) === line;
}

function yamlSecret(s: string, kindAt: number, done: number, out: Span[]): number {
  let from = lineStartOf(s, kindAt);
  const indent = kindAt - from;
  if (column(s, from, lineEndOf(s, from)) !== indent) return done;
  const belongs = (start: number): boolean => {
    const col = column(s, start, lineEndOf(s, start));
    return !s.startsWith("---", start) && (col < 0 || col >= indent);
  };
  // Up to the first line of this object: a list item starts with "- ".
  while (from > done && isIndent(s, from, indent)) {
    const previous = lineStartOf(s, from - 1);
    if (previous < done || !belongs(previous)) break;
    from = previous;
  }
  let inData = false;
  let childIndent = -1;
  let line = from;
  while (line < s.length) {
    const end = lineEndOf(s, line);
    if (line > kindAt && !isIndent(s, line, indent) && s.slice(line, line + indent).includes("-")) break; // next item
    if (line !== from && !belongs(line)) break;
    const col = column(s, line, end);
    const next = end + 1;
    if (col === indent) {
      const text = s.slice(line + col, trimEnd(s, line + col, end));
      inData = text === "data:" || text === "stringData:";
      childIndent = -1;
    } else if (inData && col > indent) {
      if (childIndent < 0) childIndent = col;
      let colon = isQuote(s[line + col]) ? line + col + 1 : line + col;
      while (is(s, colon, NAME) || isQuote(s[colon])) colon++;
      if (col === childIndent && s[colon] === ":") {
        const valueAt = skipBlanks(s, colon + 1);
        if (valueAt >= end || s[valueAt] === "\r" || s[valueAt] === "|" || s[valueAt] === ">") {
          // A block: the deeper lines below.
          let block = next;
          while (block < s.length) {
            const blockEnd = lineEndOf(s, block);
            const blockCol = column(s, block, blockEnd);
            if (blockCol >= 0 && blockCol <= childIndent) break;
            block = blockEnd + 1;
          }
          addKubernetesValue(s, skipLineBreak(s, Math.min(next, s.length)), Math.min(block, s.length), out);
          line = block;
          continue;
        }
        const valueEnd = trimEnd(s, valueAt, end);
        if (isQuote(s[valueAt]) && s[valueEnd - 1] === s[valueAt] && valueEnd - valueAt >= 2) {
          addKubernetesValue(s, valueAt + 1, valueEnd - 1, out, unquote(s.slice(valueAt + 1, valueEnd - 1), s[valueAt], 0));
        } else {
          addKubernetesValue(s, isQuote(s[valueAt]) ? valueAt + 1 : valueAt, valueEnd, out); // a quote that is cut off
        }
      }
    }
    line = next;
  }
  return Math.min(line, s.length);
}

function addKubernetesValue(s: string, start: number, end: number, out: Span[], plain?: string): void {
  end = trimEnd(s, start, end);
  if (end <= start) return;
  const text = plain ?? s.slice(start, end);
  if (isPlaceholder(text)) return;
  // The code of the decoded value: it equals the code of the same password elsewhere.
  out.push({ start, end, kind: "k8s-secret", value: decodeBase64(text) || text });
}

/** JSON, also compact and inside a string: {"data":{"a":"eA=="},"kind":"Secret"} */
function jsonSecret(s: string, kindAt: number, done: number, out: Span[]): number {
  let from = kindAt;
  for (let depth = 0; from > done; from--) {
    const c = s[from - 1];
    if (c === "}") depth++;
    else if (c === "{" && depth-- === 0) break;
  }
  let depth = 0;
  let i = from;
  for (; i < s.length; i++) {
    const c = s[i];
    if (c === "{") {
      depth++;
    } else if (c === "}") {
      if (depth-- === 0) break;
    } else if (depth === 0 && (c === "d" || c === "s") && isQuote(s[i - 1])) {
      const name = s.startsWith("data", i) ? "data" : s.startsWith("stringData", i) ? "stringData" : "";
      if (name === "") continue;
      let p = i + name.length;
      while (p < s.length && "\"'\\ :\t\r\n".includes(s[p])) p++;
      if (s[p] !== "{") continue;
      i = jsonStrings(s, p + 1, out);
    }
  }
  return i;
}

/**
 * The values of a flat JSON object. Returns the position of its "}", or where
 * the text no longer is such an object: a preview that was cut off, and then
 * other text.
 */
function jsonStrings(s: string, i: number, out: Span[]): number {
  let value = false;
  while (i < s.length && !"{}[]".includes(s[i])) {
    if (s[i] === ":") value = true;
    else if (s[i] === ",") value = false;
    let q = i;
    while (s[q] === "\\" && !isEscapeLetter(s, q + 1)) q++;
    if (s[q] !== '"') {
      i = q > i ? q : i + 1;
      continue;
    }
    const slashes = q - i;
    let end = q + 1;
    // Not closingQuote(): a certificate is longer than MAX_QUOTED.
    for (; end < s.length && s[end] !== "\n"; end++) {
      const isBreak = slashes > 0 && (s[end] === "n" || s[end] === "r");
      if (s[end] !== '"' && !isBreak) continue;
      let run = 0;
      while (s[end - 1 - run] === "\\") run++;
      if (isBreak && run === 0) continue;
      if (slashes === 0 ? run % 2 === 0 : run <= slashes) {
        end -= slashes === 0 ? 0 : run;
        break;
      }
    }
    if (value) addKubernetesValue(s, q + 1, end, out, unquote(s.slice(q + 1, end), '"', slashes));
    i = end;
    while (s[i] === "\\") i++;
    i++;
  }
  return i;
}

// ---------------------------------------------------------------------------
// All rules together
// ---------------------------------------------------------------------------

function findSecrets(s: string): Span[] {
  const found: Span[] = [];
  kubernetesSecrets(s, found);
  privateKeys(s, found);
  urlPasswords(s, found);
  webhooks(s, found);
  scan(s, found);
  if (found.every((span, i) => i === 0 || span.start >= found[i - 1].end)) return found;
  // Overlaps become one mark, so that no part of a secret is left over. The
  // rule that comes first above names it.
  const order = found.map((span, rank) => ({ span, rank }));
  order.sort((a, b) => a.span.start - b.span.start || a.rank - b.rank);
  const merged: Span[] = [];
  let rank = 0;
  for (const next of order) {
    const last = merged[merged.length - 1];
    if (!last || next.span.start >= last.end) {
      merged.push({ ...next.span });
      rank = next.rank;
      continue;
    }
    if (next.rank < rank) {
      last.kind = next.span.kind;
      last.value = next.span.value;
      rank = next.rank;
    }
    last.end = Math.max(last.end, next.span.end);
  }
  return merged;
}

/**
 * Replaces every known secret in `text`. `code` turns a value into the part
 * after "#"; without it the marks have no code. A mark is never masked again.
 */
export function maskSecrets(text: string, code?: (value: string) => string): string {
  const spans = findSecrets(text);
  if (spans.length === 0) return text;
  const codes = new Map<string, string>();
  let out = "";
  let from = 0;
  for (const { start, end, kind, value } of spans) {
    let suffix = codes.get(value);
    if (suffix === undefined) codes.set(value, (suffix = code ? "#" + code(value) : ""));
    out += `${text.slice(from, start)}[MASKED:${kind}${suffix}]`;
    from = end;
  }
  return out + text.slice(from);
}

// ---------------------------------------------------------------------------
// What the worker uses
// ---------------------------------------------------------------------------

/** Longer than every mark. */
const MAX_MARK = 64;

/**
 * The first `length` characters of a masked text, or a few less: a mark is
 * never cut. The next pass would take "password=[MASK" for a password and give
 * it a wrong code.
 */
export function cutMasked(text: string, length: number): string {
  if (text.length <= length) return text;
  const mark = text.lastIndexOf("[MASKED:", length - 1);
  if (mark < 0 || length - mark > MAX_MARK) return text.slice(0, length);
  const end = text.indexOf("]", mark);
  return text.slice(0, end < 0 || end >= length ? mark : length);
}

/** On by default. Operators turn it off with AKMATORI_MASK_SECRETS=0. */
export function maskingEnabled(value: string | undefined = process.env.AKMATORI_MASK_SECRETS): boolean {
  if (value === undefined) return true;
  return !["0", "false", "no", "off"].includes(value.trim().toLowerCase());
}

const PROCESS_KEY = randomBytes(32);

function codeOf(value: string): string {
  return createHmac("sha256", PROCESS_KEY).update(value, "utf-8").digest("hex").slice(0, 6);
}

/** Masks a text for the LLM or the run log. */
export function maskText(text: string): string {
  return maskingEnabled() ? maskSecrets(text, codeOf) : text;
}

/**
 * Masks the strings of a structured value, such as the arguments of a tool
 * call. The name of a field counts: { "password": "x" }. Returns the same
 * object when nothing was masked.
 */
export function maskValue<T>(value: T): T {
  return (maskingEnabled() ? maskNode(value) : value) as T;
}

function maskNode(value: unknown, name?: string): unknown {
  if (typeof value === "number") {
    // {"password": 12345678}; a "token" that is a number is a count.
    const key = name === undefined ? undefined : keyType(name);
    const text = String(value);
    return key && isSecretValue(text, key, NUMBER) ? `[MASKED:${key.kind}#${codeOf(text)}]` : value;
  }
  if (typeof value === "string") {
    const key = name === undefined ? undefined : keyType(name);
    if (key && isSecretValue(value, key, FIELD)) {
      return `[MASKED:${vendorKind(value) || key.kind}#${codeOf(value)}]`;
    }
    return maskSecrets(value, codeOf);
  }
  if (Array.isArray(value)) {
    const out = value.map((entry) => maskNode(entry));
    return out.some((entry, i) => entry !== value[i]) ? out : value;
  }
  if (value === null || typeof value !== "object") return value;
  const source = value as Record<string, unknown>;
  const isSecret = source.kind === "Secret";
  let changed = false;
  const out: Record<string, unknown> = {};
  for (const [field, entry] of Object.entries(source)) {
    let masked: unknown;
    if (isSecret && (field === "data" || field === "stringData") && entry !== null && typeof entry === "object") {
      masked = Object.fromEntries(
        Object.entries(entry).map(([k, v]) => [
          k,
          typeof v === "string" && !isPlaceholder(v) ? `[MASKED:k8s-secret#${codeOf(decodeBase64(v) || v)}]` : v,
        ]),
      );
    } else {
      // { "name": "DB_PASSWORD", "value": "x" }
      const pairName = field.toLowerCase() === "value" ? (source.name ?? source.Name ?? source.key) : undefined;
      masked = maskNode(entry, typeof pairName === "string" ? pairName : field);
    }
    if (masked !== entry) changed = true;
    out[field] = masked;
  }
  return changed ? out : value;
}
