// Package secretmask masks known secret formats in text that goes into the run
// log, into a memory or to the LLM.
//
// Only the value is replaced, by a mark such as [MASKED:password]. The rules
// prefer evidence over secrecy: a line that only talks about a password
// ("password: authentication failed") stays as it is, and a rare format is
// missed rather than a normal log line damaged.
//
// The scanner walks the text by hand; regular expressions only look at short
// values. The same rules exist in the agent worker
// (agent-worker/src/secret-mask.ts), function by function in the same order.
// There a mark also has a code, so that equal values look equal; here it has
// none, because every process has its own key.
//
// The API and the MCP gateway are separate modules, so this file exists twice:
// internal/secretmask and mcp-gateway/internal/secretmask must be identical.
// Both and the worker run tests/fixtures/secret_mask_cases.json.
package secretmask

import (
	"encoding/base64"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Enabled is true unless the operator set AKMATORI_MASK_SECRETS=0. It covers
// what goes to the LLM and into the run log; memories are always masked.
func Enabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AKMATORI_MASK_SECRETS"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// Mask replaces every known secret in text and returns the number of marks it
// wrote. A mark, with or without a code, is never masked again.
func Mask(text string) (string, int) {
	spans := findSecrets(text)
	if len(spans) == 0 {
		return text, 0
	}
	var b strings.Builder
	b.Grow(len(text))
	from := 0
	for _, sp := range spans {
		b.WriteString(text[from:sp.start])
		b.WriteString("[MASKED:" + sp.kind + "]")
		from = sp.end
	}
	b.WriteString(text[from:])
	return b.String(), len(spans)
}

// span is one secret in a text.
type span struct {
	start, end int
	kind       string
}

// ---------------------------------------------------------------------------
// Characters
// ---------------------------------------------------------------------------

const (
	setWord   = 1 << iota // A-Z a-z 0-9 _
	setName               // setWord and - .
	setBase64             // A-Z a-z 0-9 + / = - _
	setPEM                // A-Z a-z 0-9 + / =
)

var flags = func() (t [256]uint8) {
	for c := 0; c < 128; c++ {
		switch b := byte(c); {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9':
			t[c] = setWord | setName | setBase64 | setPEM
		case b == '_':
			t[c] = setWord | setName | setBase64
		case b == '-':
			t[c] = setName | setBase64
		case b == '.':
			t[c] = setName
		case b == '+', b == '/', b == '=':
			t[c] = setBase64 | setPEM
		}
	}
	return t
}()

// at returns the byte at i, 0 outside the text.
func at(s string, i int) byte {
	if i < 0 || i >= len(s) {
		return 0
	}
	return s[i]
}

// is is true when the byte at i is in the set; false outside the text.
func is(s string, i int, set uint8) bool {
	return i >= 0 && i < len(s) && flags[s[i]]&set != 0
}

func hasPrefixAt(s string, i int, prefix string) bool {
	return i >= 0 && i <= len(s) && strings.HasPrefix(s[i:], prefix)
}

func indexFrom(s, sub string, i int) int {
	if i >= len(s) {
		return -1
	}
	if p := strings.Index(s[i:], sub); p >= 0 {
		return i + p
	}
	return -1
}

func isQuote(c byte) bool { return c == '"' || c == '\'' || c == '`' }

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// trimEnd returns the position after the last byte before end that is no white
// space, from at least.
func trimEnd(s string, from, end int) int {
	for end > from && isSpace(s[end-1]) {
		end--
	}
	return end
}

func skipBlanks(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// isLineEnd is true at a real line end, at the end of the text and at a line
// break inside JSON (\n).
func isLineEnd(s string, i int) bool {
	if i >= len(s) || s[i] == '\n' || s[i] == '\r' {
		return true
	}
	return s[i] == '\\' && (at(s, i+1) == 'n' || at(s, i+1) == 'r')
}

// skipSlashes returns the first position from i on without a backslash.
func skipSlashes(s string, i int) int {
	for at(s, i) == '\\' {
		i++
	}
	return i
}

// isEscapeLetter is true at the n, r or t of an escaped line break or tab: a
// word may start after it.
func isEscapeLetter(s string, i int) bool {
	return at(s, i-1) == '\\' && (at(s, i) == 'n' || at(s, i) == 'r' || at(s, i) == 't')
}

// ---------------------------------------------------------------------------
// Names of settings that hold a secret
// ---------------------------------------------------------------------------

const (
	typePassword = iota + 1
	// A name that is only used for secrets: client_secret, api_key, auth_token.
	typeSecret
	// The bare words "token", "secret" and "pass": common in normal text too.
	typeWeak
	// Any other SOMETHING_KEY: only as a setting, and only a long random value.
	typeEnvKey
)

// keyType says what the name of a setting tells about its value. typ 0: nothing.
type keyType struct {
	typ  int
	kind string
}

var keyNames = []string{
	"apikey", "secretkey", "accesskey", "privatekey", "encryptionkey", "signingkey", "masterkey",
	"accountkey", "sharedkey", "authkey", "appkey", "licensekey", "secretkeybase",
}

// CACHE_KEY, PUBLIC_KEY: names of things, not secrets.
var harmlessKeys = []string{
	"cache_key", "partition_key", "sort_key", "primary_key", "foreign_key", "public_key", "object_key", "bucket_key", "routing_key",
	"idempotency_key", "group_key", "lookup_key", "row_key", "shard_key", "hash_key", "host_key", "s3_key",
}

// "next_token", "eos_token": positions and markers, not secrets.
var harmlessTokens = []string{
	"next", "page", "continuation", "continue", "sync", "cursor", "resume", "fencing", "lock",
	"pad", "eos", "bos", "unk", "sep", "cls", "mask", "stop", "start", "end", "per", "max", "unexpected",
}

func hasAnySuffix(s string, suffixes []string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

// lastLetters are the last letters of all names that the rules know.
var lastLetters = func() (t [256]bool) {
	for _, c := range []byte("dehnstyDEHNSTY") {
		t[c] = true
	}
	return t
}()

func typeOf(name string) keyType {
	if name == "" || !lastLetters[name[len(name)-1]] {
		return keyType{}
	}
	lower := strings.ToLower(name)
	ends := func(x string) bool { return strings.HasSuffix(lower, x) }
	switch {
	case ends("validate-password"), ends("validate_password"): // MySQL: a plugin
		return keyType{}
	case ends("password"), ends("passwd"), ends("passphrase"):
		return keyType{typePassword, "password"}
	case ends("pwd"):
		return shortPassword(name, lower, 3)
	case ends("pass"):
		return shortPassword(name, lower, 4)
	case ends("secret"):
		if strings.Contains(lower, "hash") {
			return keyType{}
		}
		if lower == "secret" {
			return keyType{typeWeak, "secret"}
		}
		return keyType{typeSecret, "secret"}
	case ends("token"):
		if lower == "token" {
			return keyType{typeWeak, "token"}
		}
		if strings.Contains(lower, "hash") || hasAnySuffix(strings.TrimRight(lower[:len(lower)-5], "-_."), harmlessTokens) {
			return keyType{}
		}
		return keyType{typeSecret, "token"}
	case ends("s3access.key"): // Elastic: the object in an access log of S3
		return keyType{}
	case ends("key"), ends("base"):
		if hasAnySuffix(strings.NewReplacer("-", "", "_", "", ".", "").Replace(lower), keyNames) {
			return keyType{typeSecret, "key"}
		}
		if strings.HasSuffix(name, "_KEY") && !hasAnySuffix(lower, harmlessKeys) {
			return keyType{typeEnvKey, "key"}
		}
	}
	return keyType{}
}

var nginxPass = regexp.MustCompile(`(?:proxy|fastcgi|uwsgi|scgi|grpc|memcached)_pass$`)

var otherPass = regexp.MustCompile(`(?:fast|multi|one|first|second|last|single)[-_]?pass$`)

// shortPassword: "pwd" and "pass" count only as a word of their own: db_pass,
// dbPwd, not "bypass".
func shortPassword(name, lower string, length int) keyType {
	p := len(lower) - length
	if p == 0 {
		if length == 3 {
			return keyType{typePassword, "password"}
		}
		return keyType{typeWeak, "password"}
	}
	// nginx: proxy_pass, fastcgi_pass, ...: an address, not a password.
	// Okta FastPass, first_pass=12ms.
	if nginxPass.MatchString(lower) || otherPass.MatchString(lower) {
		return keyType{}
	}
	before := name[p-1]
	camelCase := before >= 'a' && before <= 'z' && name[p] == 'P'
	if before == '_' || before == '-' || before == '.' || camelCase {
		return keyType{typePassword, "password"}
	}
	return keyType{}
}

// ---------------------------------------------------------------------------
// Values that are not secrets
// ---------------------------------------------------------------------------

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

// harmlessWords stand in a value's place: states, types, defaults, examples.
var harmlessWords = wordSet(`
	yes no true false on off none null nil undefined unset empty unknown n/a na set ok valid invalid incorrect wrong
	missing required optional expired revoked rejected denied failed failure error mismatch mismatched accepted
	enabled disabled default changeme change-me hidden redacted masked removed omitted sensitive example
	password passwd pass pwd secret token string str text bytes byte number int integer bool boolean object any
	prompt plain plaintext basic bearer unauthorized forbidden unauthenticated authentication authorization
	generated auto always never ifnotpresent unexpected not was is has must should cannot
	protected present provided filtered censored value not_set not-set notset
	value_specified_in_no_log_parameter hidden_due_to_security_reasons
	success successful succeeded passed verified confirmed unchanged changed updated rotated reset`)

// standIn is what the docs of a program write for a key. Left in a config, it
// is the fault: your-api-key, change_me, sk-...
var standIn = regexp.MustCompile(`(?i)^(?:(?:your|change|replace|insert|enter)(?:[-_](?:[a-z]+|base64))+|(?:[a-z]+[-_])+\.{3}\w{0,6})$`)

// variableMark finds __DB_PASSWORD__ and @DB_PASSWORD@.
var variableMark = regexp.MustCompile(`^(?:__|@@?|%%)[A-Z][A-Z0-9_]*(?:__|@@?|%%)$`)

var exception = regexp.MustCompile(`^[A-Za-z_$][\w$.]*(?:Exception|Error|Failure)$`)

// keyPath is a key in Redis: token:42:session
var keyPath = regexp.MustCompile(`^(?:[a-z]+|[0-9]+|v[0-9]+)(?::[\w.-]+)+$`)

// goNil finds {Token:nil,Secret:nil,ConfigMap:...}.
var goNil = regexp.MustCompile(`^(?:nil|\*?(?:true|false|[0-9]+))?,[A-Za-z]\w*:`)

// nextGoField finds {Password: Host:db-01}: the password is empty.
var nextGoField = regexp.MustCompile(`^[A-Za-z_]\w*:[^:/]`)

// goValue finds &v1.SecretKeySelector{ and []byte(x).
var goValue = regexp.MustCompile(`^(?:&\*?[A-Za-z_][\w.]*\{|\[\][a-z]\w*[({])`)

// numberedName finds password2.
var numberedName = regexp.MustCompile(`^([A-Za-z][A-Za-z_-]*?)[-_]?[0-9]$`)

// A quoted sentence with one of sentenceWords is a message, not a password.
var sentenceWords = wordSet(`
	is are was were be been must should may can cannot can't not no does did has have required invalid incorrect wrong
	failed expired missing least characters character field authentication authenticate for from
	too please enter contain contains match matches blank empty already`)

var (
	hexNumber    = regexp.MustCompile(`(?i)^0x[0-9a-f]*$`)
	codeOperator = regexp.MustCompile(`\?[.?]|\|\||&&|[=!]==|=>`)          // a ?? b
	codeName     = regexp.MustCompile(`^[.A-Za-z_$][A-Za-z_.$]*$`)         // await, BinaryLike
	dottedWords  = regexp.MustCompile(`^[A-Za-z]{2,}\.[A-Za-z]{2,}[.@/]`)  // com.apple.xpc.activity/4505
	variable     = regexp.MustCompile(`^[A-Za-z_]\w*(?:_|[a-z][A-Z])\w*$`) // db_password, dbPassword
	objectName   = regexp.MustCompile(`^[a-z0-9]+(?:[-.][a-z0-9]+)+$`)     // a Kubernetes object: db-credentials
	uuid         = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	date         = regexp.MustCompile(`^\d{4}-\d\d-\d\d`)
	algorithm    = regexp.MustCompile(`(?i)^(?:scram-|hmac-)?(?:sha|md|aes|rsa|utf|x86|base)[-_]?\d[\w-]*$`)
	resourcePath = regexp.MustCompile(`^[a-z]{3,}(?:/[\w.-]+){2,}$`) // projects/shop/secrets/db
	reference    = regexp.MustCompile(`(?i)^(?:arn:aws|os\.environ/|urn:|ENC\(|hmac-sha[0-9]+:|(?:vault|env|file|ref|secret|secrets|op|ssm|awssm|gcpsm):[\w.-]*/)`)
	quotedCall   = regexp.MustCompile("^[A-Za-z_$][\\w$.:]*[(\\[](?:\\w+=)?\\\\*[\"'`](?:\\*+|[\\w./:-]*)(?:\\\\*[\"'`]|$)")
	errorCode    = regexp.MustCompile(`^[A-Z]+(?:_[A-Z]+)+(?:_?[0-9]+)?$`)
	namespaced   = regexp.MustCompile(`^[a-z0-9]+(?:[-.][a-z0-9]+)*/[a-z0-9]+(?:[-.][a-z0-9]+)*$`)
	nextField    = regexp.MustCompile(`^[a-z][a-z_]*=[^=]`)
	scheme       = regexp.MustCompile(`(?i)^(?:vault|env|file|arn|ref|secret|secrets|op|ssm|awssm|gcpsm):`)
	dollarOpen   = regexp.MustCompile(`^\$\$?(?:[eE]nv:|\{[A-Za-z0-9_!#@*?{]|\((?:[a-z<"'(]|[A-Z][A-Z0-9_]*\))|[0-9](?:\*\*|[<"'/]|$))`)
	angleWord    = regexp.MustCompile(`^<(?:/|<\\*"\*|[A-Za-z]*(?:$|[A-Za-z_:-]*>))`)
	braceOpen    = regexp.MustCompile(`^\{(?:$|\}[,;]?$|\{(?:[ .(-]|\w+(?:\}\}|[ .(]|$)|resolve:)|["'\\ ]|[A-Za-z_][\w.]*(?:[:=}]|\([\w., ]*\)\}))`)
	roundWord    = regexp.MustCompile(`^\([A-Za-z_ ,]*\)?$`)
	pipeWord     = regexp.MustCompile(`^\|(?:[-+0-9]*|[A-Za-z]*)$`)
	percentName  = regexp.MustCompile(`^%(?:env\(.*\)%$|[({]\w+[)}]|[a-z]$|[\w.]+%(?:$|&)|[A-Z][A-Z0-9_]*-[0-9]-\w+:?$)`)
	template     = regexp.MustCompile(`\{\{(?:$|[ .(-]|\w+(?:\}\}|[ .(]|$)|resolve:)|%\(\w+\)s|[$#]\{[A-Za-z_]\w*[}:(]|[a-z]{2}://`)
	yamlAnchor   = regexp.MustCompile(`^&[a-z][a-z0-9_-]*$`)
	yamlAlias    = regexp.MustCompile(`^\*[A-Za-z_][\w-]*$`)
	colonName    = regexp.MustCompile(`^:[A-Za-z_]\w*$`)
	yamlTag      = regexp.MustCompile(`^!!?[A-Za-z:]+$`) // !vault
	drivePath    = regexp.MustCompile(`^[A-Za-z]:\\`)
	slashPath    = regexp.MustCompile(`^(?:~|\.{1,2})?/[\w./~@+:%=,-]*$`)
)

// isFiller is true when all characters are the same filler: "****", "xxxxx".
func isFiller(v string) bool {
	first, size := utf8.DecodeRuneInString(v)
	if size == 0 || !strings.ContainsRune("*xX.-_•#?", first) {
		return false
	}
	for _, r := range v {
		if r != first {
			return false
		}
	}
	return true
}

// isMixed is true for small and capital letters and digits: passwords look like
// that, names and words do not.
func isMixed(v string) bool { return hasLower(v) && hasUpper(v) && hasDigit(v) }

// referenceCall finds os.getenv("X"), Optional[str], Token{a64f992.
var referenceCall = regexp.MustCompile(`^\(*\\?[A-Za-z_$][\w$.]*(?:\\\w+)*(?:::\w+)*[(\[{]`)

// referencePath finds settings.DB_PASSWORD, .Values.auth.password and
// data.aws_secretsmanager_secret_version.db.secret_string. A part of a random
// token is long too, but has no words.
var referencePath = regexp.MustCompile(`^[.!]?(?:[A-Za-z_$][\w$]{0,23}|[a-z]+(?:_[a-z0-9]+)+|[a-z]+(?:[A-Z][a-z]+)+|[A-Z]+(?:_[A-Z0-9]+)+)(?:(?:\.|::)(?:[A-Za-z_$][\w$]{0,23}|[a-z]+(?:_[a-z0-9]+)+|[a-z]+(?:[A-Z][a-z]+)+|[A-Z]+(?:_[A-Z0-9]+)+))+\.?$`)

// callChain finds crypto.randomBytes(16).toString.
var callChain = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:\.[A-Za-z_]\w*)+\([^()]*\)\.[A-Za-z]`)

// shellVariables finds $VAR, $$VAR in Compose, $A.$B and "$VAR{{ end".
var shellVariables = regexp.MustCompile(`^(?:\$\$?(?:[A-Za-z_]\w*|\{[^{}]*\})(?:\.[A-Za-z_]\w*)*[^\w$]{0,2})+(?:\{\{-?)?$`)

// dollarKey finds names in Argo CD: $slack-token, $db-secret:password.
var dollarKey = regexp.MustCompile(`^\$[a-z][a-z0-9]*(?:[-.][a-z0-9]+)*(?::[\w.-]+)?$`)

// phpValue finds $_POST['password'] and $this->password.
var phpValue = regexp.MustCompile(`^\$\$?[A-Za-z_]\w*(?:->|\[\\*["'$]|[)\]]+(?:->|[;,)]|$))`)

// validation finds "password": "required|min:8".
var validation = regexp.MustCompile(`^(?:required|nullable|sometimes|string|confirmed|min|max|min_length|max_length)[|:,=]`)

// quotedShell finds PASSWORD="$(cat "$FILE")".
var quotedShell = regexp.MustCompile(`^\\*["']\$\$?[({]`)

// framedWord finds $REDACTED$.
var framedWord = regexp.MustCompile(`^[$#@*_-]+([A-Za-z]+)[$#@*_-]+$`)

// patternStart finds what starts no value: (?<=x), [^&]+, \K.*, ("|')?
var patternStart = regexp.MustCompile(`^(?:\(\?(?:[:=!<P]|[a-z]+\))|\[\^|\(+(?:\\*["']|\\*\*|\\+[.$SsWwDd])|\(*\[[^\]]*\w-\w[^\]]*\]\\*[*+?{]|\\+K)`)

// searchPattern finds what a search or a format has after the name:
// password=.*, password=[^ ]+, password=%s\n, password=\1***
var searchPattern = regexp.MustCompile(`^(?:(?:\\*\()*(?:\.+|\\+[SwWdDs]|\[+[^\]]+\]+)\\*[*+?{]|(?:\\+\*)+$|\\+[SwWdDs](?:[)/]|$)|\\+[1-9](?:\W|$)|%[a-z]\\+[nrt])`)

// cutEscape finds the end of a preview that was cut inside \u003e.
var cutEscape = regexp.MustCompile(`^\\+(?:u[0-9a-f]{0,4})?…?$`)

// jsonList finds {"password":["min:12"]} and password=[the password].
var jsonList = regexp.MustCompile("^\\[(?:\\\\*[\"']|[A-Za-z]+$)")

// joinedText finds source code that joins texts: '" + password + "'
var joinedText = regexp.MustCompile("^\\\\*[\"'`][ \t]*(?:\\+|\\.|\\|\\|)[ \t]*[\\w$.()[\\]]+[ \t]*(?:\\+|\\.|\\|\\|)[ \t]*\\\\*[\"'`]$")

// isPlaceholder is true for a value that points to a secret or stands in for one.
func isPlaceholder(v string) bool {
	if v == "" || isFiller(v) || strings.HasPrefix(v, "***") || strings.HasPrefix(v, "…") { // …: a preview ends here
		return true
	}
	if strings.Contains(v, "[MASKED:") || strings.Contains(v, "[REDACTED") {
		return true
	}
	head, _, _ := strings.Cut(v, "/")
	if searchPattern.MatchString(v) && !isMixed(head) || joinedText.MatchString(v) || cutEscape.MatchString(v) ||
		patternStart.MatchString(v) || quotedShell.MatchString(v) || strings.Trim(v, "\\\"'`") == "" {
		return true
	}
	if length(v) <= 40 {
		if m := framedWord.FindStringSubmatch(v); m != nil && harmlessWords[strings.ToLower(m[1])] {
			return true
		}
	}
	switch v[0] {
	case '$': // ${VAR}, $(cat file), $VAR; a hash starts with $6$
		return length(v) < 3 || dollarOpen.MatchString(v) || dollarKey.MatchString(v) ||
			shellVariables.MatchString(v) && !(length(v) >= 8 && isMixed(v)) ||
			phpValue.MatchString(v) && !isMixed(v[:strings.IndexAny(v, "-[])")])
	case '<': // <no value>, <set to the key ...
		return strings.HasSuffix(v, ">") || angleWord.MatchString(v)
	case '{': // {{ .Values.x }}, {"a": 1}, {user: x}
		return braceOpen.MatchString(v)
	case '(': // (hidden), (value) =>
		return roundWord.MatchString(v)
	case '|': // YAML block, or a pipe
		return pipeWord.MatchString(v)
	case '%':
		return percentName.MatchString(v)
	case '[':
		return jsonList.MatchString(v) || strings.HasSuffix(v, "]") && (strings.ContainsAny(v, `"', `) || !isMixed(v))
	case '&':
		return yamlAnchor.MatchString(v)
	case '*': // YAML alias; a MySQL hash is longer
		return len(v) < 41 && yamlAlias.MatchString(v) && !isMixed(v)
	case ':': // a parameter in SQL, a symbol in Ruby: :password
		return colonName.MatchString(v) && !isMixed(v)
	case '!':
		return yamlTag.MatchString(v)
	}
	if standIn.MatchString(v) || variableMark.MatchString(v) || template.MatchString(v) || validation.MatchString(v) {
		return true
	}
	if length(v) > 40 { // longer than every word
		return false
	}
	// def login(user, password=None):
	if core := strings.TrimRight(v, ")]}\"'`:;,"); core != v && isPlaceholder(core) {
		return true
	}
	end := len(v)
	for end > 1 && strings.IndexByte(".!?:", v[end-1]) >= 0 {
		end--
	}
	return harmlessWords[strings.ToLower(v[:end])]
}

func hasLower(v string) bool {
	return strings.IndexFunc(v, func(r rune) bool { return r >= 'a' && r <= 'z' }) >= 0
}
func hasUpper(v string) bool {
	return strings.IndexFunc(v, func(r rune) bool { return r >= 'A' && r <= 'Z' }) >= 0
}
func hasDigit(v string) bool {
	return strings.IndexFunc(v, func(r rune) bool { return r >= '0' && r <= '9' }) >= 0
}

// length counts characters, as the worker does, not bytes.
func length(v string) int { return utf8.RuneCountInString(v) }

// isPath is true for /run/secrets/db, ./key.pem, ~/.pgpass, C:\keys. A
// password or an AWS key may start with a slash too.
func isPath(v string) bool {
	v = strings.TrimPrefix(v, "@") // vault kv put x password=@/tmp/pw
	if drivePath.MatchString(v) {
		return true
	}
	if !slashPath.MatchString(v) || isMixed(v) && strings.Count(v, "/") == 1 {
		return false
	}
	return !(length(v) >= 40 && !strings.Contains(v, ".") && hasUpper(v) && hasDigit(v))
}

// isCode is true for source code instead of a value. In a password the same
// characters stand by chance.
func isCode(v string, key keyType) bool {
	mixed := key.typ == typePassword && (isMixed(v) || strings.ContainsAny(v, "!@#%^*+~"))
	if quotedCall.MatchString(v) || callChain.MatchString(v) || goValue.MatchString(v) { // env('DB2_PASSWORD')
		return true
	}
	if referenceCall.MatchString(v) {
		return !mixed || strings.IndexByte("()[]{}", v[len(v)-1]) >= 0
	}
	if referencePath.MatchString(v) {
		for _, part := range strings.Split(v, ".") {
			if mixed && isMixed(part) {
				return false
			}
		}
		return true
	}
	return !mixed && codeOperator.MatchString(v)
}

// looksRandom is true for a value that looks made by a machine, not like a word.
func looksRandom(v string) bool {
	if length(v) < 8 || algorithm.MatchString(v) || date.MatchString(v) || nextField.MatchString(v) || errorCode.MatchString(v) || strings.HasPrefix(v, "0x") {
		return false
	}
	lower, upper := hasLower(v), hasUpper(v)
	if hasDigit(v) {
		return lower || upper
	}
	return lower && upper && length(v) >= 20 && !strings.ContainsAny(v, "-_.")
}

func hasSpace(v string) bool { return strings.ContainsAny(v, " \t\n\r\f") }

// isObjectName is true for db-credentials, registry-01.example.com, shop/db-credentials.
func isObjectName(v string) bool {
	return objectName.MatchString(v) && !uuid.MatchString(v) || namespaced.MatchString(v)
}

func isSentence(v string) bool {
	if !hasSpace(v) {
		return false
	}
	for _, w := range strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return strings.ContainsRune(" \t\n\r\f.,:;!", r) }) {
		if sentenceWords[w] {
			return true
		}
	}
	return false
}

// place says where a value was found.
type place struct {
	quoted bool
	// NAME=value at the start of a line, or a name/value pair: surely a setting.
	setting bool
	// Written with ":", as in YAML, but also in prose.
	colon bool
	// Nothing but the value follows on the line.
	wholeLine bool
	// Blanks around the separator, as in "password = x".
	spaced bool
	// A comma, semicolon or bracket follows: password: BinaryLike,
	listed bool
	// The name starts the line.
	lineStart bool
}

// field is where a value surely belongs to its name: a field, an XML element.
var field = place{quoted: true, setting: true, wholeLine: true, lineStart: true}

// isSecretValue decides whether the value of a setting with this name is a secret.
func isSecretValue(v string, key keyType, in place) bool {
	if isPlaceholder(v) {
		return false
	}
	if vendorKind(v) != "" {
		return true
	}
	if isPath(v) || resourcePath.MatchString(v) || reference.MatchString(v) || exception.MatchString(v) {
		return false
	}
	if !in.quoted {
		if in.colon && !in.lineStart && !in.setting && strings.HasSuffix(v, ":") { // "error: password: token: ..."
			return false
		}
		if scheme.MatchString(v) {
			return false
		}
		if !(in.setting && !in.colon) && isCode(v, key) { // NAME=value is no code
			return false
		}
		if in.spaced && in.listed && referenceCall.MatchString(v) { // password = sha256Of(input, salt)
			return false
		}
		// Source code: "password = await read()", "password: BinaryLike,".
		if in.spaced && (in.colon && in.listed || !in.colon && !in.wholeLine) && codeName.MatchString(v) {
			return false
		}
	}
	// password=db_password, token: accessToken: the name of a variable.
	if length(v) <= 100 && !in.setting && typeOf(v).typ != 0 && variable.MatchString(v) {
		return false
	}
	digitsOnly := strings.Trim(v, "0123456789") == ""

	if key.typ == typePassword {
		if digitsOnly {
			return len(v) >= 6 || len(v) >= 4 && (in.quoted || in.setting)
		}
		if length(v) < 4 || hexNumber.MatchString(v) || date.MatchString(v) || algorithm.MatchString(v) && !isMixed(v) {
			return false
		}
		if in.quoted {
			return !isSentence(v)
		}
		if in.setting || !in.colon {
			return true
		}
		// "password: x" may be prose: "FATAL: password: authentication failed".
		if in.wholeLine {
			return in.lineStart || strings.Trim(v, "abcdefghijklmnopqrstuvwxyz") != "" && !isObjectName(v) && !nextField.MatchString(v)
		}
		return length(v) >= 6 && hasDigit(v) && (hasLower(v) || hasUpper(v)) && !isObjectName(v) && !nextField.MatchString(v)
	}

	if digitsOnly || hasSpace(v) || dottedWords.MatchString(v) {
		return false
	}
	// secret: regcred-production, secretKey: db-password-2: names of objects.
	if key.kind != "token" && isObjectName(v) {
		return false
	}
	if length(v) <= 64 { // secretKey: password2
		if m := numberedName.FindStringSubmatch(v); m != nil && typeOf(m[1]).typ != 0 {
			return false
		}
	}
	if key.typ == typeEnvKey && !(in.setting && length(v) >= 20) {
		return false
	}
	if in.setting && key.typ == typeSecret {
		return length(v) >= 6
	}
	return looksRandom(v)
}

// ---------------------------------------------------------------------------
// Tokens that show what they are
// ---------------------------------------------------------------------------

const (
	alnum = iota
	alnumUnderscore
	alnumDash
	alnumDashDot
)

// vendorTokens: prefix, characters after it, how many at least, kind. Longer
// prefixes first.
var vendorTokens = []struct {
	prefix string
	set    int
	min    int
	kind   string
}{
	{"AIza", alnumDash, 35, "google-key"},
	{"ATATT3", alnumDash, 40, "atlassian-token"},
	{"GOCSPX-", alnumDash, 20, "google-key"},
	{"NRAK-", alnum, 20, "newrelic-key"},
	{"SG.", alnumDashDot, 40, "sendgrid-key"},
	{"akm_", alnumUnderscore, 20, "akmatori-key"},
	{"dckr_pat_", alnumDash, 20, "docker-token"},
	{"dop_v1_", alnum, 40, "digitalocean-token"},
	{"ghp_", alnumUnderscore, 30, "github-token"},
	{"gho_", alnumUnderscore, 30, "github-token"},
	{"ghu_", alnumUnderscore, 30, "github-token"},
	{"ghs_", alnumUnderscore, 30, "github-token"},
	{"ghr_", alnumUnderscore, 30, "github-token"},
	{"github_pat_", alnumUnderscore, 30, "github-token"},
	{"glpat-", alnumDashDot, 16, "gitlab-token"},
	{"gldt-", alnumDashDot, 16, "gitlab-token"},
	{"glrt-", alnumDashDot, 16, "gitlab-token"},
	{"glcbt-", alnumDashDot, 16, "gitlab-token"},
	{"glptt-", alnumDashDot, 16, "gitlab-token"},
	{"glsa_", alnumUnderscore, 30, "grafana-token"},
	{"gsk_", alnum, 40, "groq-key"},
	{"hf_", alnum, 30, "huggingface-token"},
	{"hvb.", alnumDash, 20, "vault-token"},
	{"hvs.", alnumDash, 20, "vault-token"},
	{"npm_", alnum, 30, "npm-token"},
	{"nvapi-", alnumDash, 40, "nvidia-key"},
	{"pypi-", alnumDash, 50, "pypi-token"},
	{"rk_live_", alnum, 16, "stripe-key"},
	{"rk_test_", alnum, 16, "stripe-key"},
	{"shpat_", alnum, 30, "shopify-token"},
	{"sk-admin-", alnumDash, 16, "api-key"},
	{"sk-ant-", alnumDash, 16, "api-key"},
	{"sk-lf-", alnumDash, 16, "api-key"},
	{"sk-or-", alnumDash, 16, "api-key"},
	{"sk-proj-", alnumDash, 16, "api-key"},
	{"sk-svcacct-", alnumDash, 16, "api-key"},
	{"sk-", alnum, 20, "api-key"},
	{"sk_live_", alnum, 16, "stripe-key"},
	{"sk_test_", alnum, 16, "stripe-key"},
	{"whsec_", alnum, 16, "stripe-key"},
	{"xai-", alnum, 40, "api-key"},
	{"xapp-", alnumDash, 20, "slack-token"},
	{"xoxa-", alnumDash, 10, "slack-token"},
	{"xoxb-", alnumDash, 10, "slack-token"},
	{"xoxe-", alnumDash, 10, "slack-token"},
	{"xoxe.", alnumDashDot, 10, "slack-token"},
	{"xoxp-", alnumDash, 10, "slack-token"},
	{"xoxr-", alnumDash, 10, "slack-token"},
	{"xoxs-", alnumDash, 10, "slack-token"},
	{"ya29.", alnumDash, 20, "google-token"},
}

// tokenStarts holds the first two characters of all tokens: it rules out
// almost every word at once.
var tokenStarts = func() (t [128 * 128]bool) {
	add := func(p string) { t[int(p[0])*128+int(p[1])] = true }
	for _, v := range vendorTokens {
		add(v.prefix)
	}
	for _, p := range []string{"AKIA", "ASIA", "eyJ", "LS0t"} {
		add(p)
	}
	return t
}()

// runEnd returns the end of the run of characters of one of the sets above.
func runEnd(s string, i, set int) int {
	for ; ; i++ {
		switch {
		case is(s, i, setWord) && (set != alnum || s[i] != '_'):
		case set >= alnumDash && at(s, i) == '-':
		case set == alnumDashDot && at(s, i) == '.' && is(s, i+1, setWord):
		default:
			return i
		}
	}
}

// tokenAt returns the end and the kind of a token at word start i; kind "": none.
func tokenAt(s string, i int) (int, string) {
	first, second := at(s, i), at(s, i+1)
	if isDigit(first) {
		return telegramToken(s, i)
	}
	if first >= 128 || second >= 128 || !tokenStarts[int(first)*128+int(second)] {
		return 0, ""
	}
	for _, v := range vendorTokens {
		if !hasPrefixAt(s, i, v.prefix) {
			continue
		}
		from := i + len(v.prefix)
		end := runEnd(s, from, v.set)
		if end-from >= v.min && !isFiller(s[from:end]) {
			return end, v.kind
		}
	}
	switch {
	case hasPrefixAt(s, i, "AKIA"), hasPrefixAt(s, i, "ASIA"):
		end := runEnd(s, i, alnumUnderscore)
		if end-i == 20 && !hasLower(s[i:end]) && !strings.Contains(s[i:end], "_") {
			return end, "aws-key-id"
		}
	case hasPrefixAt(s, i, "LS0tLS1CRUdJTi"):
		// A whole PEM file in base64, as in a kubeconfig. Certificates stay.
		end := pemEnd(s, i)
		head := s[i:min(i+80, end)]
		text, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(head[:len(head)/4*4], "="))
		if strings.Contains(string(text), "PRIVATE KEY") {
			return end, "private-key"
		}
	case hasPrefixAt(s, i, "eyJ"):
		head := runEnd(s, i, alnumDash)
		if head-i >= 13 && at(s, head) == '.' {
			body := runEnd(s, head+1, alnumDash)
			if body-head > 10 {
				if at(s, body) == '.' {
					body = runEnd(s, body+1, alnumDash)
				}
				return body, "jwt"
			}
		}
	}
	return 0, ""
}

// telegramToken finds the token of a Telegram bot: 123456789:AA...
func telegramToken(s string, i int) (int, string) {
	colon := i
	for colon-i <= 10 && isDigit(at(s, colon)) {
		colon++
	}
	if colon-i < 8 || colon-i > 10 || !hasPrefixAt(s, colon, ":AA") {
		return 0, ""
	}
	if end := runEnd(s, colon+1, alnumDash); end-colon >= 35 {
		return end, "telegram-token"
	}
	return 0, ""
}

// vendorKind returns the kind of a value that is exactly one vendor token, else "".
func vendorKind(v string) string {
	if end, kind := tokenAt(v, 0); kind != "" && end == len(v) {
		return kind
	}
	return ""
}

// kindOf names a masked value: a token by its form, else by the setting.
func kindOf(value, fallback string) string {
	if kind := vendorKind(value); kind != "" {
		return kind
	}
	return fallback
}

// ---------------------------------------------------------------------------
// name=value, name: value
// ---------------------------------------------------------------------------

// maxQuoted is the longest quoted value that is looked at.
const maxQuoted = 4096

// maxBare: in a longer value that is no secret, no further name=value is
// looked at.
const maxBare = 1024

// maxDefault is the longest x that is looked at in ${DB_PASSWORD:-x}.
const maxDefault = 256

// closingQuote returns the position of the quote that closes a text opened
// with this number of backslashes and quote (JSON inside JSON has \" or \\\"),
// or -1 on this line.
func closingQuote(s string, from int, quote byte, slashes int) int {
	stop := min(len(s), from+maxQuoted)
	for i := from; i < stop; i++ {
		switch s[i] {
		case '\n':
			return -1
		case '\\':
			run := i
			for at(s, run) == '\\' {
				run++
			}
			if c := at(s, run); c != quote {
				if run-i <= slashes && (c == 'n' || c == 'r') {
					return -1 // the line ends in the text around the quotes
				}
				i = run - 1
				continue
			}
			if slashes == 0 && (run-i)%2 == 0 {
				return run
			}
			if slashes > 0 && run-i <= slashes {
				return i
			}
			i = run
		case quote:
			if quote != '\'' || slashes > 0 || at(s, i+1) != '\'' {
				return i
			}
			i++ // '' in YAML and SQL is one quote
		}
	}
	return -1
}

// isTail is true when only closing marks stand between i and the next blank.
func isTail(s string, i int) bool {
	stop := i + 8
	for i < stop && i < len(s) && strings.IndexByte(",;)]}>\"'`\\&.", s[i]) >= 0 {
		i++
	}
	return i >= len(s) || s[i] <= 32
}

// isNextField is true when name=, name: or "name": starts at i, perhaps after
// a bracket.
func isNextField(s string, i int) bool {
	quoted := false
	for stop := i + 8; i < stop && i < len(s) && strings.IndexByte("{[(\\\"'", s[i]) >= 0; i++ {
		quoted = isQuote(s[i])
	}
	if at(s, i-1) == '\\' { // a written line break
		return false
	}
	end := i
	for end-i < 64 && is(s, end, setName) {
		end++
	}
	if end == i {
		return false
	}
	if quoted {
		for at(s, end) == '\\' {
			end++
		}
		if !isQuote(at(s, end)) {
			return false
		}
		end++
	}
	return at(s, end) == '=' || at(s, end) == ':' && (quoted || at(s, end+1) == ' ' || isQuote(at(s, end+1)))
}

// isQuoteEnd is true when the quote before i ends a text: "msg": "password=x"
func isQuoteEnd(s string, i int) bool {
	return i >= len(s) || strings.IndexByte(",:;)]}>", s[i]) >= 0 || isTail(s, i)
}

const (
	// Mode of a whole line of a file: .env or YAML. Only white space ends a value.
	modeLine = -1
	// Mode of any other text: a comma, a quote and others may end a value or
	// belong to it. The bits say which quotes stand before the value on its
	// line: only those can close there. All of them:
	modeText = 7
)

// quoteBit returns the bit of a quote in a mode.
func quoteBit(c byte) int {
	switch c {
	case '"':
		return 1
	case '\'':
		return 2
	case '`':
		return 4
	}
	return 0
}

func quoteCloses(s string, i, mode int) bool {
	if mode&quoteBit(at(s, i)) != 0 {
		return isQuoteEnd(s, i+1)
	}
	return isTail(s, i+1)
}

var (
	writtenBlank = regexp.MustCompile(`^u00(?:[01]|20)`)
	// What follows a "<" that ends a value: </td>, <br>, or nothing.
	closingTag = regexp.MustCompile(`^(?:$|/[A-Za-z]|br[ />])`)
)

func slice(s string, from, end int) string { return s[min(from, len(s)):min(end, len(s))] }

// bareEnd returns the end of a value without quotes. A password may hold every
// character that could end it.
func bareEnd(s string, i, mode int) int {
	for ; i < len(s); i++ {
		c := s[i]
		if c <= 32 || c == 127 || c == 0xEF && hasPrefixAt(s, i, "\uFFFD") { // U+FFFD: a NUL byte, replaced
			return i
		}
		if c == '\\' {
			run := i
			for at(s, run) == '\\' {
				run++
			}
			next := at(s, run)
			if (next == 'n' || next == 'r' || next == 't') && (mode != modeLine || isNextField(s, run+1)) {
				return i
			}
			if mode != modeLine && writtenBlank.MatchString(slice(s, run, run+5)) {
				return i
			}
			if mode != modeLine && next == 'u' { // & and < in JSON from Go
				if hasPrefixAt(s, run, "u0026") && isNextField(s, run+5) ||
					hasPrefixAt(s, run, "u003c") && closingTag.MatchString(slice(s, run+5, run+8)) {
					return i
				}
			}
			if mode != modeLine && isQuote(next) {
				if quoteCloses(s, run, mode) {
					return i
				}
				run++
			}
			i = run - 1
			continue
		}
		if mode == modeLine {
			continue
		}
		switch {
		case c == ',' || c == ';':
			if isTail(s, i+1) || isLineEnd(s, i+1) || isNextField(s, i+1) {
				return i
			}
		case c == '&' || c == '|':
			if isNextField(s, i+1) {
				return i
			}
		case c == '<':
			if closingTag.MatchString(slice(s, i+1, i+4)) {
				return i
			}
		case isQuote(c) && quoteCloses(s, i, mode):
			return i
		}
	}
	return i
}

// trimBrackets drops closing brackets that were opened before the value:
// (using password: YES)
func trimBrackets(s string, from, end int) int {
	last := end
	for last > from && (s[last-1] == ')' || s[last-1] == ']' || s[last-1] == '}') {
		last--
	}
	if last == end || !strings.ContainsAny(s[from:last], "([{") {
		return last
	}
	// Conf(password=(none)): one bracket belongs to the value.
	for stop := last + 1; stop < end && stop-from <= 40; stop++ {
		if isPlaceholder(s[from:stop]) {
			return stop
		}
	}
	return end
}

type value struct {
	start, end int
	quoted     bool
	// text is the value itself, without the escapes of JSON and YAML.
	text string
}

var htmlEscape = regexp.MustCompile(`\\u00(?:26|3[ce])`)

var jsonEscape = regexp.MustCompile(`(?s)\\(?:u[0-9a-fA-F]{4}|.)`)

// unescape takes one level of JSON escapes away: \u0026 is &, \" is ".
func unescape(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	v = jsonEscape.ReplaceAllStringFunc(v, func(all string) string {
		if len(all) == 6 && all[1] == 'u' {
			n, _ := strconv.ParseUint(all[2:], 16, 16)
			return string(rune(n))
		}
		switch all[1:] {
		case "n":
			return "\n"
		case "r":
			return "\r"
		case "t":
			return "\t"
		}
		if is(all, 1, setWord) {
			return all
		}
		return all[1:]
	})
	if htmlEscape.MatchString(v) { // JSON inside JSON from Go
		return unescape(v)
	}
	return v
}

var writtenQuote = strings.NewReplacer("''", "'", `\'`, "'")

// unquote returns the value between two quotes that have this number of
// backslashes before them.
func unquote(v string, quote byte, slashes int) string {
	if quote == '"' {
		v = unescape(v)
	}
	for rest := slashes; rest > 0; rest >>= 1 {
		v = unescape(v)
	}
	if htmlEscape.MatchString(v) {
		v = unescape(v)
	}
	if quote == '\'' {
		v = writtenQuote.Replace(v)
	}
	return v
}

// readValue reads the value that starts at i.
func readValue(s string, i, mode int) (value, bool) {
	q := i
	switch at(s, q) { // Python: b'...'
	case 'u', 'b', 'r', 'f', 'U', 'B', 'R', 'F':
		if isQuote(at(s, skipSlashes(s, q+1))) {
			q++
		}
	}
	slashesFrom := q
	for at(s, q) == '\\' {
		q++
	}
	if isQuote(at(s, q)) {
		slashes := q - slashesFrom
		end := closingQuote(s, q+1, s[q], slashes)
		if end >= 0 && (mode != modeLine || isTail(s, skipSlashes(s, end)+1)) {
			return value{q + 1, end, true, unquote(s[q+1:end], s[q], slashes)}, true
		}
		if mode != modeLine {
			i = q + 1 // cut off
		}
	} else if isLineEnd(s, i) {
		return value{}, false
	}
	end := bareEnd(s, i, mode)
	if mode != modeLine {
		end = trimBrackets(s, i, end)
	}
	if end <= i {
		return value{}, false
	}
	text := s[i:end]
	if mode != modeLine {
		text = unescape(text)
	}
	return value{i, end, false, text}, true
}

// lineStartAt returns 2 at the start of a line, 1 after a line break inside
// JSON (\n), else 0. Blanks, "export" and "- " may stand before.
func lineStartAt(s string, i int) int {
	p := i - 1
	for word := 0; word < 2; word++ {
		for p >= 0 && (s[p] == ' ' || s[p] == '\t' || s[p] == '-') {
			p--
		}
		if p < 0 || s[p] < 32 { // also NUL: /proc/<pid>/environ
			return 2
		}
		if isEscapeLetter(s, p) {
			return 1
		}
		if word > 0 || p < 5 || s[p-5:p+1] != "export" {
			return 0
		}
		p -= 6
	}
	return 0
}

// wordBefore returns the word before i on the same line, lower case.
func wordBefore(s string, i int) string {
	end := i
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	from := end
	for from > 0 && end-from < 16 && is(s, from-1, setWord) {
		from--
	}
	return strings.ToLower(s[from:end])
}

// "unexpected token: x", "invalid token: x": the parser names a piece of text.
var parserWords = wordSet("unexpected invalid near illegal unknown bad parse syntax of at")

// pairState is the last `name: DB_PASSWORD`, which says what the next `value:` is.
type pairState struct {
	key keyType
	end int
}

// quoteLevel is a quote and the backslashes before it as one number. After \\
// it is a quote without any.
func quoteLevel(quote byte, slashes int) int {
	if slashes%2 == 0 {
		slashes = 0
	}
	return int(quote) + slashes*128
}

// quoteState holds the quotes that are open at readTo, outer ones first.
type quoteState struct {
	open   []int
	readTo int
}

// closesText is true when the quote at i, perhaps after backslashes, ends a
// text that began earlier on the line: grep 'password=' app.env; echo 'done'.
// The name before it has no value then.
func (state *quoteState) closesText(s string, i int) bool {
	q := skipSlashes(s, i)
	if !isQuote(at(s, q)) || is(s, q+1, setWord) {
		return false
	}
	state.readQuotes(s, i)
	return slices.Contains(state.open, quoteLevel(s[q], q-i))
}

// isBetweenTexts is true for a quote with a blank behind it: the text before it
// began in a part that was cut off.
func isBetweenTexts(s string, i int) bool {
	q := skipSlashes(s, i)
	if !isQuote(at(s, q)) {
		return false
	}
	stop := q + 8
	for q++; q < stop && q < len(s) && strings.IndexByte(",;:)]}>.", s[q]) >= 0; {
		q++
	}
	return at(s, q) == ' ' || at(s, q) == '\t'
}

// readQuotes notes in state.open which quotes are open at i.
func (state *quoteState) readQuotes(s string, i int) {
	p := state.readTo
	for ; p < i; p++ {
		if c := s[p]; c == '\\' || isQuote(c) {
			p = state.readQuote(s, p)
		} else if c == '\n' {
			state.open = state.open[:0]
		}
	}
	state.readTo = p
}

// readQuote reads a quote or a run of backslashes. It returns the position of
// its last character.
func (state *quoteState) readQuote(s string, from int) int {
	p := skipSlashes(s, from)
	slashes := p - from
	c := at(s, p)
	if slashes > 0 && (c == 'n' || c == 'r') {
		// A line break written out as \n ends the line inside the text around it.
		keep := len(state.open)
		for keep > 0 && (state.open[keep-1]%128 != '"' || state.open[keep-1]>>7 >= slashes) {
			keep--
		}
		if keep > 0 {
			state.open = state.open[:keep]
		}
	}
	if !isQuote(c) {
		return p - 1
	}
	afterWord := is(s, from-1, setWord) && !isEscapeLetter(s, from-1)
	if afterWord && strings.IndexByte("ubrfUBRF", s[from-1]) >= 0 && !is(s, from-2, setWord) {
		afterWord = false // Python: b'...'
	}
	if c == '\'' && afterWord && is(s, p+1, setWord) { // can't
		return p
	}
	level := quoteLevel(c, slashes)
	if k := slices.Index(state.open, level); k >= 0 {
		state.open = state.open[:k]
	} else if !afterWord {
		state.open = append(state.open, level)
	}
	return p
}

// isGap is true when only blanks, quotes, commas and line breaks are between
// two fields.
func isGap(s string, from, to int) bool {
	if to < from || to-from > 200 {
		return false
	}
	for i := from; i < to; i++ {
		if strings.IndexByte(" \t\r\n\"',\\-", s[i]) < 0 && !isEscapeLetter(s, i) {
			return false
		}
	}
	return true
}

// isUpperName is true for DB_PASSWORD.
func isUpperName(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z') && (i == 0 || c != '_' && !isDigit(c)) {
			return false
		}
	}
	return name != ""
}

// expansion looks at ${DB_PASSWORD:-x} and ${DB_PASSWORD=x} in a shell or
// Compose, and ${DB_PASSWORD:x} in Spring: only x can be a secret.
func (f *finder) expansion(i int, name string) int {
	s := f.s
	key := typeOf(name)
	if key.typ == 0 {
		return i + 1
	}
	start := i + 1
	shell := s[i] == '='
	op := at(s, start)
	if !shell && (start >= len(s) || op == '?' || op == '+') { // a message, or what stands in for the value
		return start
	}
	if !shell && (op == '-' || op == '=') {
		shell = true
		start++
	}
	end := start
	depth := 0
	for stop := min(len(s), start+maxDefault); end < stop && s[end] != '\n'; end++ {
		if (s[end] == '$' || s[end] == '#') && at(s, end+1) == '{' {
			depth++
		} else if s[end] == '}' {
			if depth == 0 {
				break
			}
			depth--
		}
	}
	if at(s, end) != '}' {
		if end-start >= maxDefault {
			return i + 1
		}
		v, ok := readValue(s, start, modeText) // cut off
		if !ok {
			return i + 1
		}
		start, end = v.start, v.end
	}
	if q := skipSlashes(s, start); isQuote(at(s, q)) && end-1 > q && s[end-1] == s[q] {
		start = q + 1
		end--
		for end > start && s[end-1] == '\\' {
			end--
		}
	}
	text := unescape(s[start:end])
	if !shell && substringOf.MatchString(text) { // ${TOKEN:0:8}
		return i + 1
	}
	if !isSecretValue(text, key, field) {
		return i + 1
	}
	f.add(start, end, kindOf(text, key.kind))
	return end
}

var substringOf = regexp.MustCompile(`^ ?-?[0-9]+(?::-?[0-9]+)?$`)

// endsPattern is true when a pattern that began before the name ends at i, so
// there is no value: awk '/^DB_PASSWORD=/{print}', sed -E 's/(PASSWORD=).+/x/',
// (user=app, password=).
func endsPattern(s string, from, i int) bool {
	c := at(s, skipSlashes(s, i))
	if c == ')' {
		open := 0
		for p := from - 1; p >= 0 && p >= from-64 && s[p] != '\n'; p-- {
			if s[p] == ')' {
				open--
			} else if s[p] == '(' {
				open++
				if open > 0 {
					return true
				}
			}
		}
		return false
	}
	return (c == '/' || c == '|' || c == '#') && at(s, beforePattern(s, from)) == c
}

// beforePattern returns the position before the ^, \b and ( that may stand
// before a name in a pattern.
func beforePattern(s string, from int) int {
	for from > 0 && strings.IndexByte("^(\\", s[from-1]) >= 0 {
		from--
	}
	return from - 1
}

var sedFlags = regexp.MustCompile(`^[gimpeI]{0,3}$`)

// endReplacement cuts the value at the last slash: in
// sed 's/PASSWORD=.+/PASSWORD=x/g' it is x.
func endReplacement(s string, from int, v value) value {
	mark := at(s, beforePattern(s, from))
	if mark != '/' && mark != '|' && mark != '#' {
		return v
	}
	end := v.start + strings.LastIndexByte(s[v.start:v.end], mark)
	if end < v.start || !sedFlags.MatchString(s[end+1:v.end]) || !strings.Contains(s[max(0, from-256):from], "s"+string(mark)) {
		return v
	}
	v.text = v.text[:max(0, strings.LastIndexByte(v.text, mark))]
	v.end = end
	return v
}

// keyValue looks at the separator (":" or "=") at i. It returns where to go on.
func (f *finder) keyValue(i int) int {
	s := f.s
	colon := s[i] == ':'
	if colon && (at(s, i+1) == '/' || at(s, i+1) == ':' || at(s, i-1) == ':') {
		return i + 1
	}

	// The name: "password", 'password', ['password'], \"password\", --password.
	if is(s, i-1, setWord) && !lastLetters[s[i-1]] { // most separators
		return i + 1
	}
	end := i
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	blankBefore := end < i
	closers := 0
	for ; end > 0 && closers < 8; end, closers = end-1, closers+1 {
		if c := s[end-1]; !isQuote(c) && c != '\\' && c != ']' {
			break
		}
	}
	if end == 0 || !lastLetters[s[end-1]] {
		return i + 1
	}
	from := end
	for from > 0 && end-from < 64 && is(s, from-1, setName) {
		from--
	}
	if from < end && isEscapeLetter(s, from) {
		from++
	}
	for from < end && (s[from] == '-' || s[from] == '.') {
		from++
	}
	if from == end || hasPrefixAt(s, from-8, "[MASKED:") {
		return i + 1
	}
	name := s[from:end]
	lower := ""
	if len(name) <= 19 {
		lower = strings.ToLower(name)
	}

	if closers == 0 && !blankBefore && at(s, from-1) == '{' && at(s, from-2) == '$' {
		return f.expansion(i, name)
	}
	next := i + 1
	if colon && at(s, next) == '=' { // :=
		next++
	}
	// == and => are operators only with a blank or a quote; a password may start with > too.
	compared := false
	escaped := skipSlashes(s, next)
	if !colon && escaped > next && hasPrefixAt(s, escaped, "u003e") && (closers > 0 || isQuote(at(s, skipSlashes(s, escaped+5)))) {
		next = escaped + 5 // => in JSON from Go
	} else if !colon && (at(s, next) == '=' || at(s, next) == '>') &&
		(blankBefore || closers > 0 || isQuote(at(s, skipSlashes(s, next+1))) || at(s, next+1) == ' ') {
		compared = s[next] == '='
		next++
	}
	valueAt := skipBlanks(s, next)
	spaced := blankBefore || valueAt > next
	// "GET /ws?token= HTTP/1.1", "password= host=db-01": the value is empty, which may be the fault.
	if !colon && !blankBefore && next == i+1 && valueAt > next {
		return i + 1
	}
	// Source code: if token == self.token2
	if compared && !isQuote(at(s, skipSlashes(s, valueAt))) {
		return i + 1
	}
	// arn:aws:secretsmanager:eu-central-1:123456789012:secret:db-AbCdEf, the image shop/token:2026.12
	if colon && closers == 0 && valueAt == i+1 && (at(s, from-1) == ':' || at(s, from-1) == '/') {
		return i + 1
	}

	if i < f.skipTo {
		return i + 1
	}
	empty := f.closesText(s, valueAt) || closers == 0 && isBetweenTexts(s, valueAt)
	if lower == "name" || lower == "key" {
		f.pair = pairState{end: i}
		if v, ok := readValue(s, valueAt, modeText); ok && !empty {
			f.pair = pairState{typeOf(v.text), v.end}
			if v.end-i > maxBare {
				f.skipTo = v.end
			}
		}
		return i + 1
	}
	if empty {
		return i + 1
	}
	switch lower {
	case "authorization", "proxy-authorization":
		return f.authorization(valueAt, i+1)
	case "auth":
		if closers > 0 {
			// .dockerconfigjson: "auth": base64 of user:password
			v, ok := readValue(s, valueAt, modeText)
			if ok && v.quoted && v.end-v.start >= 8 {
				text, err := base64.StdEncoding.DecodeString(v.text)
				if err == nil && utf8.Valid(text) && strings.Contains(string(text), ":") {
					f.add(v.start, v.end, "registry-auth")
				}
			}
			return i + 1
		}
	}

	key := typeOf(name)
	setting := false
	if lower == "value" && f.pair.key.typ != 0 && isGap(s, f.pair.end, from) {
		key = f.pair.key
		setting = true
	}
	if key.typ == 0 {
		return i + 1
	}
	if hasPrefixAt(s, from-9, "checksum/") { // Helm: an annotation that restarts the pods
		return i + 1
	}
	if key.typ == typeWeak && colon && closers == 0 && parserWords[wordBefore(s, from)] {
		return i + 1
	}

	if closers == 0 && endsPattern(s, from, valueAt) {
		return i + 1
	}

	start := lineStartAt(s, from)
	lineStart := start > 0
	upper := lineStart && isUpperName(name)
	// The grammar of the file is known: .env, or YAML "name: value".
	wholeValue := start == 2 && closers == 0 && (colon && valueAt > next || !colon && upper && !spaced)
	if wholeValue && colon && yamlReference.MatchString(slice(s, valueAt, valueAt+40)) {
		return i + 1
	}
	var v value
	found := false
	whole := false
	if !colon && !spaced && closers == 0 && from > 0 && isQuote(s[from-1]) && isUpperName(name) {
		// "DB_PASSWORD=x": the quotes are around both. 'PASSWORD=|TOKEN=' is a search.
		if at(s, valueAt) == '|' && isNextField(s, valueAt+1) {
			return i + 1
		}
		slashes := 0
		for at(s, from-2-slashes) == '\\' {
			slashes++
		}
		closing := closingQuote(s, valueAt, s[from-1], slashes)
		end := blankInside(s, valueAt, closing, slashes)
		if q := skipSlashes(s, valueAt); isQuote(at(s, q)) { // sh -c "PGPASSWORD='x' psql"
			inner := closingQuote(s, q+1, s[q], q-valueAt)
			behind := skipSlashes(s, inner) + 1
			if inner >= 0 && inner < closing && (isTail(s, behind) || isQuote(at(s, skipSlashes(s, behind)))) {
				v, found = value{q + 1, inner, true, unquote(s[q+1:inner], s[q], q-valueAt)}, true
			}
		}
		if !found && end > valueAt {
			v, found = value{valueAt, end, false, unquote(s[valueAt:end], s[from-1], slashes)}, true
		}
		whole = end == closing
		setting = true
	}
	if !found {
		if upper && !colon && !spaced {
			setting = true
		}
		mode := f.quotes
		if wholeValue {
			mode = modeLine
			if colon {
				valueAt = skipYAMLTag(s, valueAt)
			}
		}
		if v, found = readValue(s, valueAt, mode); !found {
			return i + 1
		}
		if lineStart && closers == 0 && !v.quoted && !wholeValue {
			// name=value on a line of its own: closing marks at the end belong to the value.
			end := v.end
			for end < len(s) && strings.IndexByte(",;)]}", s[end]) >= 0 {
				end++
			}
			if end > v.end && (isLineEnd(s, end) || start == 1 && isQuote(s[end]) && isQuoteEnd(s, end+1)) {
				v.text += s[v.end:end]
				v.end = end
			}
		}
	}
	if !v.quoted {
		v = endReplacement(s, from, v)
	}
	rest := v.end
	for rest < len(s) && (strings.IndexByte(" \t,;)}]\"'", s[rest]) >= 0 || s[rest] == '\\' && !isLineEnd(s, rest)) {
		rest++
	}
	wholeLine := isLineEnd(s, rest) || at(s, rest) == '#'
	if upper && colon && wholeLine && strings.Contains(name, "_") {
		setting = true // DB_PASSWORD: x in YAML
	}
	text := v.text
	// In code and prose the comma is not a part of the value: password: BinaryLike,
	bare := text
	if n := len(text) - 1; n >= 0 && !v.quoted && !whole && (text[n] == ',' || text[n] == ';') {
		bare = text[:n]
	}
	if bare != text && !wholeLine {
		v.end--
		text = bare
	}
	listed := !v.quoted && (colon && s[i+1] == '=' && !wholeLine || bare != v.text || v.end < len(s) && strings.IndexByte(",;)", s[v.end]) >= 0)
	harmless := false
	if v.quoted {
		harmless = s[v.start-1] == '`' && hasSpace(bare) // DB_PASSWORD=`cat /run/secrets/db`
	} else if colon && spaced {
		harmless = !lineStart && nextGoField.MatchString(bare)
	} else if colon {
		harmless = keyPath.MatchString(bare) || goNil.MatchString(bare)
	}
	if name == "PASS" && colon && !wholeLine { // --- PASS: TestToken2 (0.01s)
		harmless = true
	}
	if (lower == "clienttoken" || lower == "clientrequesttoken") && uuid.MatchString(bare) {
		harmless = true // AWS: the ID of a request, so that it runs only once
	}
	if harmless || !isSecretValue(bare, key, place{v.quoted, setting, colon, wholeLine, spaced, listed, lineStart}) {
		if v.end-i > maxBare {
			f.skipTo = v.end
		}
		return i + 1
	}
	f.add(v.start, v.end, kindOf(text, key.kind))
	return v.end
}

// blankInside returns the first blank in s[from:end], also one that is written
// out as \n, or end.
func blankInside(s string, from, end, slashes int) int {
	for i := from; i < end; i++ {
		if s[i] <= 32 {
			return i
		}
		if s[i] != '\\' {
			continue
		}
		slash := i
		for at(s, i) == '\\' {
			i++
		}
		// \\n is a backslash and an n, unless the JSON is inside JSON.
		if slashes == 0 && (i-slash)%2 == 0 {
			i--
		} else if c := at(s, i); c == 'n' || c == 'r' || c == 't' {
			return slash
		}
	}
	return end
}

// yamlReference finds !Ref DbPassword and !vault |.
var yamlReference = regexp.MustCompile(`^![A-Za-z:]+[ \t]`)

var yamlPrefix = regexp.MustCompile(`^(?:&[\w-]+|!!?[A-Za-z:]*)[ \t]+`)

// skipYAMLTag skips a YAML anchor or type: "&db hunter2", "!!str hunter2".
func skipYAMLTag(s string, i int) int {
	next := i + len(yamlPrefix.FindString(slice(s, i, i+80)))
	if isLineEnd(s, next) || s[next] == '#' {
		return i
	}
	return next
}

var (
	authScheme = regexp.MustCompile(`(?i)^(?:bearer|basic|token|apikey|api-key)$`)
	credential = regexp.MustCompile(`[0-9]|[a-z][A-Z]|=$`)
)

// authorization reads "Authorization: <scheme> <credentials>" or only credentials.
func (f *finder) authorization(i, next int) int {
	s := f.s
	for at(s, i) == '\\' && !isLineEnd(s, i) {
		i++
	}
	if isQuote(at(s, i)) {
		i++
	}
	from := i
	end := runEnd(s, from, alnumDash)
	hasScheme := at(s, end) == ' ' && authScheme.MatchString(s[from:end])
	if hasScheme {
		from = skipBlanks(s, end)
	}
	end = credentialEnd(s, from)
	text := s[from:end]
	if len(text) < 6 || date.MatchString(text) {
		return next
	}
	if !hasScheme && at(s, end) == ' ' && isNextField(s, end+1) { // AWS4-HMAC-SHA256 Credential=...
		return next
	}
	// "Authorization: Bearer authentication failed" is prose.
	if hasScheme && len(text) < 16 && !credential.MatchString(text) || !hasScheme && !hasDigit(text) {
		return next
	}
	if end < len(s) && !isSpace(s[end]) && strings.IndexByte("\"'`\\,;)]}<", s[end]) < 0 { // Digest realm="..."
		return next
	}
	f.add(from, end, kindOf(text, "authorization"))
	return end
}

// credentialEnd is the end of the characters that RFC 6750 allows in a bearer token.
func credentialEnd(s string, i int) int {
	for is(s, i, setBase64) || at(s, i) == '.' || at(s, i) == '~' {
		i++
	}
	return i
}

// ---------------------------------------------------------------------------
// Words: Bearer, SQL, redis.conf, arguments of well-known programs
// ---------------------------------------------------------------------------

type program struct {
	// next: the argument after the flag. attached: written directly after it.
	next     []string
	attached string
	// The flag counts only after this word.
	after string
	// The value is user:password.
	user bool
}

var programs = func() map[string]*program {
	mysql := &program{attached: "-p"}
	mongo := &program{next: []string{"-p", "--password"}}
	registry := &program{next: []string{"-p", "--password"}, after: "login"}
	ldap := &program{next: []string{"-w"}}
	kube := &program{next: []string{"--token", "--password"}}
	redis := &program{next: []string{"-a", "--pass"}}
	return map[string]*program{
		"mysql": mysql, "mysqldump": mysql, "mysqladmin": mysql, "mariadb": mysql, "mariadb-dump": mysql, "mariadb-admin": mysql,
		"redis-cli": redis, "valkey-cli": redis,
		"sshpass": {next: []string{"-p"}, attached: "-p"},
		"curl":    {next: []string{"-u", "--user", "--proxy-user"}, attached: "-u", user: true},
		"mongo":   mongo, "mongosh": mongo, "mongodump": mongo, "mongorestore": mongo,
		"docker": registry, "podman": registry, "skopeo": registry,
		"helm":       {next: []string{"--password"}},
		"ldapsearch": ldap, "ldapmodify": ldap, "ldapadd": ldap, "ldapwhoami": ldap,
		"kubectl": kube, "oc": kube,
		"argocd": {next: []string{"--auth-token", "--password"}},
	}
}()

var portPair = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+){3}:)?[0-9]+:[0-9]+`) // docker run -p 80:80

var shortNumber = regexp.MustCompile(`^[0-9]{1,5}$`)

// beforeCommand holds words that stand directly before a command.
var beforeCommand = wordSet(`
	sudo env time nohup then do else if while until xargs nice command eval watch timeout exec cmd entrypoint
	run running ran execute executing executed use`)

var (
	commandKey = regexp.MustCompile(`(?:^|[ \t])(?:Exec\w+|cmd|command)=$`)
	// "$ mysql", "command: mysql", "timeout 5 mysql", "A=b mysql"
	promptEnd = regexp.MustCompile(`[:$#>%!]$|^[-+*]$|^[0-9:.]+$|^[A-Za-z_]\w*=`)
	// No value follows: docker exec -it db mysql
	flagAlone    = regexp.MustCompile(`^-(?:[itdT]+|-(?:rm|interactive|tty|detach|privileged|init)|.*=.*)$`)
	sshFlagAlone = regexp.MustCompile(`^-[tTqAnNfvCXY46]+$`)
	sudoFlag     = regexp.MustCompile(`^-[EHnSi]+$`)
)

// startsCommand is true when the program name at i is the command that runs. In
// "find /var/lib/mysql -print", "journalctl -u mysql -p err" and
// "docker run --name mongo -p 1:2" it is an argument.
func startsCommand(s string, i int) bool {
	to := i
	if at(s, to-1) == '/' {
		for (is(s, to-1, setName) || at(s, to-1) == '/') && !isEscapeLetter(s, to-1) {
			to--
		}
	}
	from := to
	for stop := to - 200; from > 0 && from > stop; from-- {
		c := s[from-1]
		if is(s, from-1, setName) { // most characters
			continue
		}
		if c < 32 || strings.IndexByte("|;&(`", c) >= 0 {
			break
		}
		if c == '\\' && from < to && isEscapeLetter(s, from) {
			from++
			break
		}
		if !isQuote(c) {
			continue
		}
		// Only a quote that opens a text: sh -c "mysql ...", "cmd":"mysql ..."
		q := from - 1
		for at(s, q-1) == '\\' {
			q--
		}
		if q == 0 || strings.IndexByte(" \t\n=([,:{", s[q-1]) >= 0 {
			break
		}
	}
	// DB_TYPE=mysql, --name=mysql: a value, but ExecStart=/usr/bin/mysql is a command.
	if to > from && s[to-1] != ' ' && s[to-1] != '\t' {
		return commandKey.MatchString(s[from:to])
	}
	words := strings.FieldsFunc(s[from:to], func(r rune) bool { return r == ' ' || r == '\t' })
	if len(words) > 0 && words[len(words)-1] == "--" {
		return true
	}
	// docker exec -it db mysql, docker run mysql:8 mysql, ssh app@db-01 mysql: the command stands behind the container or host.
	runner := slices.IndexFunc(words, func(w string) bool { return w == "exec" || w == "run" || w == "ssh" })
	if runner >= 0 && len(words) > 1 {
		alone := flagAlone
		if words[runner] == "ssh" {
			alone = sshFlagAlone
		}
		k := runner + 1
		for k < len(words) && words[k][0] == '-' {
			if alone.MatchString(words[k]) {
				k++
			} else {
				k += 2
			}
		}
		if k >= len(words) {
			return false
		}
		words = words[k+1:]
	}
	n := len(words)
	if n == 0 {
		return true
	}
	last, before := words[n-1], ""
	if n > 1 {
		before = words[n-2]
	}
	if promptEnd.MatchString(last) || beforeCommand[strings.ToLower(last)] || before == "*" {
		return true
	}
	if last == "-c" {
		return strings.HasSuffix(before, "sh")
	}
	if before == "sudo" {
		return sudoFlag.MatchString(last)
	}
	return before == "-u" && slices.Contains(words, "sudo")
}

// programArguments reads the arguments after a program name. It returns where
// the command ends.
func (f *finder) programArguments(i int, p *program) int {
	s := f.s
	armed := p.after == ""
	expect := false
	previous := ""
	f.readQuotes(s, i)
	quotes := quoteState{slices.Clone(f.open), f.readTo} // scan goes over the arguments again
	for {
		i = skipBlanks(s, i)
		if at(s, i) == '\\' && at(s, i+1) == '\n' {
			i += 2
			continue
		}
		if isLineEnd(s, i) || strings.IndexByte("|;&)", s[i]) >= 0 {
			return i
		}
		// The part that may be in quotes: the whole argument or what follows -p.
		from := i
		isAttached := p.attached != "" && !expect && hasPrefixAt(s, i, p.attached) && !is(s, i-1, setName)
		if isAttached {
			from += len(p.attached)
		}
		if quotes.closesText(s, from) || isAttached && isBetweenTexts(s, from) {
			return from
		}
		v, ok := readValue(s, from, modeText)
		if !ok {
			v = value{start: from, end: from}
		}
		// A quote inside an argument ends the command: "command": "mysql -px"
		next := v.end
		if v.quoted {
			next++
		}
		if next == i {
			next++
		}
		attached := isAttached && v.end > v.start
		text := s[v.start:v.end]
		if isAttached && !attached {
			text = p.attached
		}
		if v.quoted && previous == "-c" { // sh -c "mysql ...": another command
			return v.start
		}
		previous = text
		if expect || attached {
			start := v.start
			if p.user && !isPlaceholder(text) {
				if colon := strings.IndexByte(text, ':'); colon >= 0 {
					start += colon + 1
				} else {
					start = v.end
				}
			}
			secret := s[start:v.end]
			if armed && length(secret) >= 3 && secret[0] != '-' && !portPair.MatchString(secret) && (v.quoted || !shortNumber.MatchString(secret)) && !isPlaceholder(secret) {
				plain := secret
				if !v.quoted {
					plain = unescape(secret)
				}
				f.add(start, v.end, kindOf(plain, "password"))
				if p == programs["sshpass"] { // sshpass -p x ssh ...: another command
					return next
				}
			}
			expect = false
		} else {
			expect = false
			for _, flag := range p.next {
				expect = expect || flag == text
			}
			if p.after != "" && text == p.after {
				armed = true
			}
			name := strings.LastIndexByte(text, '/') + 1
			if other := programs[text[name:]]; other != nil && other != p && startsCommand(s, v.start+name) {
				p = other
				armed = p.after == ""
				expect = false
			}
		}
		if !v.quoted && next < len(s) && isQuote(s[next]) {
			return next
		}
		i = next
	}
}

// wordShapes holds first letter and length of the words that word knows: it
// rules out most others.
var wordShapes = func() (t [128 * 16]bool) {
	add := func(w string) {
		w, _, _ = strings.Cut(w, "-")
		t[int(w[0])*16+len(w)] = true
	}
	for name := range programs {
		add(name)
	}
	for _, w := range []string{"bearer", "requirepass", "masterauth", "by", "password"} {
		add(w)
	}
	return t
}()

var identifiedUser = regexp.MustCompile(`(?i)\b(?:user|role|exists|to)[ \t]+[^ \t]+[ \t]+identified[ \t]+$`)

// word looks at the word s[i:end].
func (f *finder) word(i, end int) {
	s := f.s
	if c := at(s, end); c != ' ' && c != '-' {
		return
	}
	if i >= f.argsEnd && at(s, i-1) != '-' && at(s, i-1) != '.' {
		programEnd := end
		for at(s, programEnd) == '-' || is(s, programEnd, setWord) {
			programEnd++
		}
		if at(s, programEnd) == ' ' {
			if p := programs[s[i:programEnd]]; p != nil && startsCommand(s, i) {
				f.argsEnd = f.programArguments(programEnd, p)
				return
			}
		}
	}
	if at(s, end) != ' ' {
		return
	}
	next := skipBlanks(s, end)
	if f.closesText(s, next) {
		return
	}
	switch lower := strings.ToLower(s[i:end]); lower {
	case "bearer":
		to := credentialEnd(s, next)
		if text := s[next:to]; len(text) >= 16 && hasDigit(text) {
			f.add(next, to, kindOf(text, "authorization"))
		}
	case "requirepass", "masterauth": // redis.conf, CONFIG SET requirepass x
		if before := wordBefore(s, i); before != "" && before != "set" {
			return
		}
		f.readQuotes(s, next)
		mode := modeLine
		if len(f.open) > 0 {
			mode = modeText
		}
		if v, ok := readValue(s, next, mode); ok && length(v.text) >= 4 && !isPlaceholder(v.text) {
			f.add(v.start, v.end, "password")
		}
	case "by", "password": // SQL: IDENTIFIED BY 'x', WITH PASSWORD 'x'
		before := wordBefore(s, i)
		// "the volume identified by 'vol-1'" is prose.
		matches := before == "identified" && (s[i] == 'B' || identifiedUser.MatchString(s[max(0, i-200):i]))
		if lower == "password" {
			matches = before == "with" || before == "encrypted"
		}
		if !matches || !isQuote(at(s, next)) {
			return
		}
		if v, ok := readValue(s, next, modeText); ok && v.quoted && !isPlaceholder(v.text) {
			f.add(v.start, v.end, "password")
		}
	}
}

// finder collects the secrets of one text.
type finder struct {
	s     string
	spans []span
	pair  pairState
	// quotes on this line so far, as the bits of a mode.
	quotes int
	quoteState
	// End of a long text without blanks that is no secret:
	// password=${a}password=${a}... It is read once.
	skipTo int
	// Up to argsEnd the arguments of a program were read.
	argsEnd int
}

func (f *finder) add(start, end int, kind string) {
	f.spans = append(f.spans, span{start, end, kind})
}

// scan passes once over the text for everything that starts at a word or a
// separator.
func (f *finder) scan() {
	s := f.s
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case flags[c]&setWord != 0:
			end := i + 1
			for end < len(s) && flags[s[end]]&setWord != 0 {
				end++
			}
			second := at(s, i+1)
			maybeToken := second < 128 && tokenStarts[int(c)*128+int(second)]
			// ":" follows the number of a Telegram bot.
			if maybeToken || isDigit(c) && end-i >= 8 && at(s, end) == ':' {
				if to, kind := tokenAt(s, i); kind != "" {
					f.add(i, to, kind)
					i = to
					continue
				}
			}
			if end-i <= 15 && wordShapes[int(c|32)*16+end-i] {
				f.word(i, end)
			}
			i = end
		case c == ':' || c == '=':
			i = f.keyValue(i)
		case c == '\\' && isEscapeLetter(s, i+1):
			i += 2
		case c == '$':
			i = f.cryptHash(i)
		case c == '<':
			i = f.xmlElement(i)
		default:
			if c == '\n' {
				f.quotes = 0
			} else {
				f.quotes |= quoteBit(c)
			}
			i++
		}
	}
}

var cryptID = regexp.MustCompile(`^\$(?:1|2[abxy]|5|6|7|y|gy|argon2id|argon2i|argon2d)\$`)

// cryptHash finds $6$salt$hash, as in /etc/shadow, and $2b$12$..., $argon2id$...
func (f *finder) cryptHash(i int) int {
	s := f.s
	id := cryptID.FindString(s[i:min(i+11, len(s))])
	if id == "" {
		return i + 1
	}
	end := i + len(id)
	for is(s, end, setBase64) || at(s, end) == '.' || at(s, end) == '$' || at(s, end) == ',' {
		end++
	}
	if end-i < 24 {
		return i + 1
	}
	f.add(i, end, "password-hash")
	return end
}

var entities = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&#39;", "'", "&amp;", "&")

// xmlElement finds <password>x</password>.
func (f *finder) xmlElement(i int) int {
	s := f.s
	end := i + 1
	for end-i < 64 && is(s, end, setName) {
		end++
	}
	if at(s, end) != '>' {
		return i + 1
	}
	key := typeOf(s[i+1 : end])
	if key.typ == 0 {
		return i + 1
	}
	to := end + 1
	for to-end < maxQuoted && to < len(s) && s[to] != '<' && s[to] != '\n' {
		to++
	}
	if !hasPrefixAt(s, to, "</") {
		return end
	}
	text := entities.Replace(s[end+1 : to])
	if !isSecretValue(text, key, field) {
		return end
	}
	f.add(end+1, to, kindOf(text, key.kind))
	return to
}

// ---------------------------------------------------------------------------
// URLs
// ---------------------------------------------------------------------------

var hostPort = regexp.MustCompile("^[0-9]{1,5}(?:[/?#,;)\\]} \\t\\n\\r\\f\"'`\\\\<>]|$)") // host:8080/

var restOfVariable = regexp.MustCompile(`^[^{}\x00-\x20]*\}`)

// skipVariable returns the position after ${DB_USER:-app}, or after the one
// character at i.
func skipVariable(s string, i int) int {
	if s[i] != '$' || at(s, i+1) != '{' {
		return i + 1
	}
	if rest := restOfVariable.FindString(slice(s, i+2, i+130)); rest != "" {
		return i + 2 + len(rest)
	}
	return i + 1
}

// urlPasswords finds scheme://user:password@host. The password may hold / and @.
func (f *finder) urlPasswords() {
	s := f.s
	for p := indexFrom(s, "://", 0); p >= 0; p = indexFrom(s, "://", p+3) {
		i := p + 3
		for i-p < 256 && i < len(s) && s[i] > 32 && strings.IndexByte(":/@?#\"'`<>\\[", s[i]) < 0 {
			i = skipVariable(s, i)
		}
		if at(s, i) != ':' {
			continue
		}
		from := i + 1
		if hostPort.MatchString(s[from:min(from+6, len(s))]) {
			continue
		}
		end := passwordEnd(s, from)
		if end <= from {
			continue
		}
		text := unescape(s[from:end])
		if isPlaceholder(text) || strings.Contains(text, "_") && variable.MatchString(text) && typeOf(text).typ != 0 {
			continue
		}
		f.add(from, end, "url-password")
	}
	// Go's MySQL driver: user:password@tcp(host:3306)/db
	done := 0
	for p := indexFrom(s, "@tcp(", 0); p >= 0; p = indexFrom(s, "@tcp(", p+5) {
		from := -1
		stop := max(done, p-256)
		done = p
		for i := p - 1; i >= stop; i-- {
			if s[i] <= 32 || isQuote(s[i]) {
				break
			}
			if s[i] == '}' { // the ":" in ${DB_USER:-app} is not the one
				if open := strings.LastIndex(s[stop:i], "${"); open >= 0 {
					i = stop + open
				}
			}
			if s[i] == ':' && hasPrefixAt(s, i-5, "Value") { // EnvVar{Name:DSN,Value:app:...@tcp(
				break
			}
			if s[i] == ':' {
				from = i + 1
			}
		}
		if from < 0 || from == p || hasPrefixAt(s, from-8, "[MASKED:") || isPlaceholder(unescape(s[from:p])) {
			continue
		}
		f.add(from, p, "url-password")
	}
}

var urlEscape = regexp.MustCompile(`^(?:[nrt]|u00[01])`)

// passwordEnd returns the position of the "@" that ends the password, or -1.
func passwordEnd(s string, from int) int {
	last := -1
	for i := from; i < len(s) && i-from < 512; i++ {
		c := s[i]
		if c <= 32 || c == '<' && at(s, i+1) == '/' || isQuote(c) && isQuoteEnd(s, i+1) {
			break
		}
		if c == '\\' {
			for at(s, i+1) == '\\' {
				i++
			}
			if urlEscape.MatchString(slice(s, i+1, i+5)) || isQuote(at(s, i+1)) && isQuoteEnd(s, i+2) {
				break
			}
			if at(s, i+1) != '@' {
				i++
			}
			continue
		}
		if c == ':' && hasPrefixAt(s, i, "://") { // the next URL
			break
		}
		if last >= 0 && (c == '?' || c == '#') {
			break
		}
		if c != '@' || s[i-1] == '/' {
			continue
		}
		// What follows must look like a host.
		host := i + 1
		for is(s, host, setName) {
			host++
		}
		next := byte(' ')
		if host < len(s) {
			next = s[host]
		}
		if host == i+1 {
			if strings.IndexByte("${[%", next) >= 0 { // @${DB_HOST}, @[::1]
				return i
			}
			continue
		}
		if !isSpace(next) && strings.IndexByte(":/?,;)]}\"'`\\", next) < 0 {
			continue
		}
		name := s[i+1 : host]
		port := next == ':' && (isDigit(at(s, host+1)) || at(s, host+1) == '$')
		if strings.Contains(name, ".") || name == "localhost" || port {
			return i
		}
		last = i
	}
	return last
}

// webhooks finds the addresses of Slack and Discord: who knows the path can post.
func (f *finder) webhooks() {
	s := f.s
	for _, hook := range []struct{ anchor, kind string }{
		{"hooks.slack.com/", "slack-webhook"},
		{"/api/webhooks/", "discord-webhook"},
	} {
		for p := indexFrom(s, hook.anchor, 0); p >= 0; p = indexFrom(s, hook.anchor, p+len(hook.anchor)) {
			from := p + len(hook.anchor)
			if hook.kind == "slack-webhook" {
				for is(s, from, setWord) { // services, workflows, triggers
					from++
				}
				if at(s, from) != '/' {
					continue
				}
				from++
			}
			end := from
			for is(s, end, setBase64) {
				end++
			}
			if end-from >= 20 && strings.Contains(s[from:end], "/") {
				f.add(from, end, hook.kind)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Private keys
// ---------------------------------------------------------------------------

// base64LineEnd returns the end of a line of base64, also inside JSON, where
// \n is written out, or -1.
func base64LineEnd(s string, i int) int {
	end := pemEnd(s, i)
	if end-i >= 16 && isLineEnd(s, end) {
		return end
	}
	return -1
}

func skipLineBreak(s string, i int) int {
	for {
		switch {
		case at(s, i) == '\n' || at(s, i) == '\r' || at(s, i) == ' ' || at(s, i) == '\t':
			i++
		case at(s, i) == '\\' && isLineEnd(s, i):
			i += 2
		default:
			return i
		}
	}
}

var privateLabel = regexp.MustCompile(`PRIVATE KEY(?: BLOCK)?$`)

// privateKeys finds PEM and OpenPGP private keys; the BEGIN and END lines stay.
func (f *finder) privateKeys() {
	const dashes = "-----"
	s := f.s
	done := 0 // the text before this is dealt with
	for p := indexFrom(s, dashes, 0); p >= 0; p = indexFrom(s, dashes, p+5) {
		begin := hasPrefixAt(s, p+5, "BEGIN ")
		if !begin && !hasPrefixAt(s, p+5, "END ") {
			continue
		}
		closing := indexFrom(s, dashes, p+9)
		if closing < 0 {
			return
		}
		if closing-p > 60 || !privateLabel.MatchString(s[p:closing]) {
			continue
		}
		var from, end int
		if begin {
			from = skipLineBreak(s, closing+5)
			stop := indexFrom(s, dashes, from)
			if stop >= 0 && stop-from < 20000 && hasPrefixAt(s, stop+5, "END ") && isKeyBody(keyBody(s, from, stop)) {
				end = stop
			} else {
				// Cut off: only the lines that belong to the key.
				end = from
				for line := base64LineEnd(s, from); line >= 0; line = base64LineEnd(s, skipLineBreak(s, line)) {
					end = line
				}
				if end == from {
					cut := pemEnd(s, from) // inside the first line
					if hasPrefixAt(s, cut, "…") || hasPrefixAt(s, cut, "...") {
						end = cut
					}
				}
			}
		} else {
			// An END without its BEGIN: the lines above it.
			end, from = p, p
			for from > done {
				lineEnd := trimEnd(s, done, from)
				lineStart := lineEnd
				for lineStart > done && is(s, lineStart-1, setPEM) {
					lineStart--
				}
				if lineEnd-lineStart < 16 || !isPEMLineStart(s, lineStart) {
					break
				}
				from = lineStart
			}
			p = closing
		}
		end = trimEnd(s, from, end)
		for end > from+1 && isEscapeLetter(s, end-1) {
			end -= 2
		}
		if end <= from || !isKeyBody(keyBody(s, from, end)) {
			continue
		}
		f.add(from, end, "private-key")
		done = end
	}
}

// isPEMLineStart is true when a line starts at i, perhaps after an indent, a
// quote or "file:" from grep.
func isPEMLineStart(s string, i int) bool {
	return i == 0 || strings.IndexByte(" \t\n\r\"':", s[i-1]) >= 0 || isEscapeLetter(s, i-1)
}

func pemEnd(s string, i int) int {
	for is(s, i, setPEM) {
		i++
	}
	return i
}

var keySpace = strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "", `\n`, "", `\r`, "", `\t`, "")

// keyBody returns the key without white space and line breaks.
func keyBody(s string, from, end int) string {
	return keySpace.Replace(s[from:end])
}

var pemText = regexp.MustCompile(`^[A-Za-z0-9+/=]+$|[A-Za-z0-9+/=]{40}|^(?:Proc-Type|Version|Comment|Hash):`)

// isKeyBody is false for other text between BEGIN and END, such as only file
// names from grep.
func isKeyBody(text string) bool {
	if len(text) < 16 || strings.Contains(text, "[MASKED:") || strings.Contains(text, "[REDACTED") {
		return false
	}
	return pemText.MatchString(text)
}

// ---------------------------------------------------------------------------
// Kubernetes Secrets
// ---------------------------------------------------------------------------

// kubernetesSecrets finds the values under data and stringData of a manifest
// with kind: Secret.
func (f *finder) kubernetesSecrets() {
	s := f.s
	done := 0
	for p := indexFrom(s, "Secret", 0); p >= 0; p = indexFrom(s, "Secret", p+6) {
		if p < done || is(s, p+6, setName) {
			continue
		}
		i := p
		for i > 0 && (isQuote(s[i-1]) || s[i-1] == '\\') {
			i--
		}
		for i > 0 && s[i-1] == ' ' {
			i--
		}
		if at(s, i-1) != ':' {
			continue
		}
		end := i - 1
		quotes := 0
		for end > 0 && (isQuote(s[end-1]) || s[end-1] == '\\') {
			end--
			quotes++
		}
		if !hasPrefixAt(s, end-4, "kind") || is(s, end-5, setName) {
			continue
		}
		if quotes > 0 {
			done = f.jsonSecret(end-4, done)
		} else {
			done = f.yamlSecret(end-4, done)
		}
	}
}

func lineStartOf(s string, i int) int {
	if i <= 0 {
		return 0
	}
	return strings.LastIndexByte(s[:i], '\n') + 1
}

func lineEndOf(s string, i int) int {
	if end := indexFrom(s, "\n", i); end >= 0 {
		return end
	}
	return len(s)
}

// column returns the column of the first key on a line, after "- "; -1 for an
// empty line.
func column(s string, from, end int) int {
	i := from
	for i < end && (s[i] == ' ' || s[i] == '-' && at(s, i+1) == ' ') {
		i++
	}
	if i >= end || s[i] == '\r' {
		return -1
	}
	return i - from
}

// isIndent is true when the first width characters of the line are blanks.
func isIndent(s string, line, width int) bool {
	return trimEnd(s, line, min(line+width, len(s))) == line
}

func (f *finder) yamlSecret(kindAt, done int) int {
	s := f.s
	from := lineStartOf(s, kindAt)
	indent := kindAt - from
	if column(s, from, lineEndOf(s, from)) != indent {
		return done
	}
	belongs := func(start int) bool {
		col := column(s, start, lineEndOf(s, start))
		return !hasPrefixAt(s, start, "---") && (col < 0 || col >= indent)
	}
	// Up to the first line of this object: a list item starts with "- ".
	for from > done && isIndent(s, from, indent) {
		previous := lineStartOf(s, from-1)
		if previous < done || !belongs(previous) {
			break
		}
		from = previous
	}
	inData := false
	childIndent := -1
	line := from
	for line < len(s) {
		end := lineEndOf(s, line)
		if line > kindAt && !isIndent(s, line, indent) && strings.Contains(s[line:min(line+indent, len(s))], "-") { // next item
			break
		}
		if line != from && !belongs(line) {
			break
		}
		col := column(s, line, end)
		next := end + 1
		if col == indent {
			text := s[line+col : trimEnd(s, line+col, end)]
			inData = text == "data:" || text == "stringData:"
			childIndent = -1
		} else if inData && col > indent {
			if childIndent < 0 {
				childIndent = col
			}
			colon := line + col
			for is(s, colon, setName) || isQuote(at(s, colon)) {
				colon++
			}
			if col == childIndent && at(s, colon) == ':' {
				valueAt := skipBlanks(s, colon+1)
				if valueAt >= end || s[valueAt] == '\r' || s[valueAt] == '|' || s[valueAt] == '>' {
					// A block: the deeper lines below.
					block := next
					for block < len(s) {
						blockEnd := lineEndOf(s, block)
						if blockCol := column(s, block, blockEnd); blockCol >= 0 && blockCol <= childIndent {
							break
						}
						block = blockEnd + 1
					}
					f.addKubernetesValue(skipLineBreak(s, min(next, len(s))), min(block, len(s)), "")
					line = block
					continue
				}
				valueEnd := trimEnd(s, valueAt, end)
				if quote := s[valueAt]; isQuote(quote) && valueEnd-valueAt >= 2 && s[valueEnd-1] == quote {
					f.addKubernetesValue(valueAt+1, valueEnd-1, unquote(s[valueAt+1:valueEnd-1], quote, 0))
				} else {
					if isQuote(quote) { // a quote that is cut off
						valueAt++
					}
					f.addKubernetesValue(valueAt, valueEnd, "")
				}
			}
		}
		line = next
	}
	return min(line, len(s))
}

// addKubernetesValue: plain is the value without quotes and escapes, if it had them.
func (f *finder) addKubernetesValue(start, end int, plain string) {
	if end = trimEnd(f.s, start, end); end <= start {
		return
	}
	if plain == "" {
		plain = f.s[start:end]
	}
	if !isPlaceholder(plain) {
		f.add(start, end, "k8s-secret")
	}
}

// jsonSecret reads JSON, also compact and inside a string:
// {"data":{"a":"eA=="},"kind":"Secret"}
func (f *finder) jsonSecret(kindAt, done int) int {
	s := f.s
	from := kindAt
	for depth := 0; from > done; from-- {
		if s[from-1] == '}' {
			depth++
		} else if s[from-1] == '{' {
			if depth == 0 {
				break
			}
			depth--
		}
	}
	depth := 0
	i := from
	for ; i < len(s); i++ {
		c := s[i]
		if c == '{' {
			depth++
		} else if c == '}' {
			if depth == 0 {
				break
			}
			depth--
		} else if depth == 0 && (c == 'd' || c == 's') && isQuote(at(s, i-1)) {
			p := i
			switch {
			case hasPrefixAt(s, i, "data"):
				p += len("data")
			case hasPrefixAt(s, i, "stringData"):
				p += len("stringData")
			default:
				continue
			}
			for p < len(s) && strings.IndexByte("\"'\\ :\t\r\n", s[p]) >= 0 {
				p++
			}
			if at(s, p) != '{' {
				continue
			}
			i = f.jsonStrings(p + 1)
		}
	}
	return i
}

// jsonStrings reads the values of a flat JSON object. It returns the position
// of its "}", or where the text no longer is such an object: a preview that was
// cut off, and then other text.
func (f *finder) jsonStrings(i int) int {
	s := f.s
	isValue := false
	for i < len(s) && !strings.ContainsRune("{}[]", rune(s[i])) {
		if s[i] == ':' {
			isValue = true
		} else if s[i] == ',' {
			isValue = false
		}
		q := i
		for at(s, q) == '\\' && !isEscapeLetter(s, q+1) {
			q++
		}
		if at(s, q) != '"' {
			i = max(q, i+1)
			continue
		}
		slashes := q - i
		end := q + 1
		// Not closingQuote: a certificate is longer than maxQuoted.
		for ; end < len(s) && s[end] != '\n'; end++ {
			isBreak := slashes > 0 && (s[end] == 'n' || s[end] == 'r')
			if s[end] != '"' && !isBreak {
				continue
			}
			run := 0
			for s[end-1-run] == '\\' {
				run++
			}
			if isBreak && run == 0 {
				continue
			}
			if slashes == 0 && run%2 == 0 {
				break
			}
			if slashes > 0 && run <= slashes {
				end -= run
				break
			}
		}
		if isValue {
			f.addKubernetesValue(q+1, end, unquote(s[q+1:end], '"', slashes))
		}
		i = end
		for at(s, i) == '\\' {
			i++
		}
		i++
	}
	return i
}

// ---------------------------------------------------------------------------
// All rules together
// ---------------------------------------------------------------------------

func findSecrets(s string) []span {
	f := &finder{s: s}
	f.kubernetesSecrets()
	f.privateKeys()
	f.urlPasswords()
	f.webhooks()
	f.scan()
	found := f.spans
	overlap := false
	for i := 1; i < len(found); i++ {
		overlap = overlap || found[i].start < found[i-1].end
	}
	if !overlap {
		return found
	}
	// Overlaps become one mark, so that no part of a secret is left over. The
	// rule that comes first above names it.
	order := make([]int, len(found))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		x, y := order[a], order[b]
		if found[x].start != found[y].start {
			return found[x].start < found[y].start
		}
		return x < y
	})
	merged := make([]span, 0, len(found))
	rank := 0
	for _, n := range order {
		next := found[n]
		if len(merged) == 0 || next.start >= merged[len(merged)-1].end {
			merged = append(merged, next)
			rank = n
			continue
		}
		last := &merged[len(merged)-1]
		if n < rank {
			last.kind = next.kind
			rank = n
		}
		last.end = max(last.end, next.end)
	}
	return merged
}
