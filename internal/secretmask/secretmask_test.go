package secretmask

import (
	"encoding/json"
	"math/rand/v2"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const fixtures = "../../tests/fixtures/"

var secretMark = regexp.MustCompile(`⟦([^|⟧]*)\|([^⟧]*)⟧`)

func input(line string) string {
	return secretMark.ReplaceAllString(strings.ReplaceAll(line, "{+}", ""), "$2")
}

func output(line string) string {
	return secretMark.ReplaceAllString(strings.ReplaceAll(line, "{+}", ""), "[MASKED:$1]")
}

// TestMask_SharedCases runs the cases that the API, the gateway and the agent
// worker share.
func TestMask_SharedCases(t *testing.T) {
	b, err := os.ReadFile(fixtures + "secret_mask_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Harmless, Open, Secrets []string
		OneCode                 [][]string `json:"one_code"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Harmless) < 40 || len(cases.Secrets) < 30 {
		t.Fatalf("only %d harmless lines and %d secrets", len(cases.Harmless), len(cases.Secrets))
	}
	check := func(in, want string, marks int) {
		t.Helper()
		got, n := Mask(in)
		if got != want {
			t.Errorf("Mask(%q)\n got %q\nwant %q", in, got, want)
		}
		if n != marks {
			t.Errorf("Mask(%q) counted %d marks, want %d", in, n, marks)
		}
		if again, n := Mask(got); again != got || n != 0 {
			t.Errorf("masked twice: %q became %q", got, again)
		}
	}
	for _, line := range append(cases.Harmless, cases.Open...) {
		check(input(line), input(line), 0)
	}
	for _, line := range cases.Harmless {
		log := "the \"first\" line\n" + input(line) + "\nERROR connect to \"db-01\" refused"
		inJSON, _ := json.Marshal(map[string]string{"log": log, "host": "db-01"}) // writes > as \u003e
		check(string(inJSON), string(inJSON), 0)
	}
	for _, group := range append(cases.OneCode, cases.Secrets) {
		for _, line := range group {
			check(input(line), output(line), strings.Count(line, "⟦"))
		}
	}
}

// TestMask_HarmlessLogs runs lines as real programs write them, also in JSON.
func TestMask_HarmlessLogs(t *testing.T) {
	b, err := os.ReadFile(fixtures + "secret_mask_logs.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) < 600 {
		t.Fatalf("only %d lines", len(lines))
	}
	for _, line := range lines {
		text := line
		for range 3 { // the line, in JSON, and in JSON inside JSON
			if got, n := Mask(text); got != text || n != 0 {
				t.Errorf("Mask(%q)\n got %q", text, got)
			}
			inJSON, _ := json.Marshal(map[string]any{"m": text, "n": 1})
			text = string(inJSON)
		}
	}
}

// Random passwords with special characters must not leave a part readable.
func TestMask_SpecialCharacters(t *testing.T) {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#$%^&*"
	random := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		b := make([]byte, 16)
		for i := range b {
			b[i] = letters[random.IntN(len(letters))]
		}
		password := string(b)
		inJSON, _ := json.Marshal(password) // writes & as \u0026
		for format, text := range map[string]string{
			"A=1\nDB_PASSWORD=%s\nB=2":                    password,
			"db:\n  password: %s\n  port: 5432":           password,
			"[client]\npassword = %s\nport = 1":           password,
			"login user=app password=%s failed":           password,
			"Server=db-01;Uid=sa;Pwd=%s;Encrypt=true":     password,
			`{"user":"app","password":%s,"port":5432}`:    string(inJSON),
			"dsn=postgres://app:%s@db-01:5432/shop?x=1&y": url.QueryEscape(password),
		} {
			got, n := Mask(strings.Replace(format, "%s", text, 1))
			want := regexp.QuoteMeta(format)
			want = strings.Replace(want, "%s", `"?\[MASKED:(url-)?password\]"?`, 1)
			if n != 1 || !regexp.MustCompile("^"+want+"$").MatchString(got) {
				t.Errorf("%q in %q became %q", password, format, got)
			}
		}
	}
}

// The agent worker writes marks with a code; they stay as they are.
func TestMask_KeepsMarks(t *testing.T) {
	in := "DB_PASSWORD=[MASKED:password#1f3a9c]\npostgres://app:[MASKED:url-password#1f3a9c]@db/x\ntoken: [MASKED:jwt]"
	if got, n := Mask(in); got != in || n != 0 {
		t.Errorf("got %q, %d marks", got, n)
	}
}

// The gateway is a module of its own and has a copy of this package.
func TestCopyInGateway(t *testing.T) {
	ours, err := os.ReadFile("secretmask.go")
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile("../../mcp-gateway/internal/secretmask/secretmask.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(ours) != string(copied) {
		t.Error("mcp-gateway/internal/secretmask/secretmask.go differs: copy internal/secretmask/secretmask.go there")
	}
}

func TestEnabled(t *testing.T) {
	for value, want := range map[string]bool{"": true, "1": true, "0": false, "false": false, " OFF ": false} {
		t.Setenv("AKMATORI_MASK_SECRETS", value)
		if Enabled() != want {
			t.Errorf("AKMATORI_MASK_SECRETS=%q: enabled = %v", value, !want)
		}
	}
}

func best(text string) time.Duration {
	ms := time.Hour
	for range 5 {
		start := time.Now()
		Mask(text)
		ms = min(ms, time.Since(start))
	}
	return ms
}

func megabyte(unit string) string {
	const size = 1 << 20
	return strings.Repeat(unit, size/len(unit)+1)[:size]
}

func TestMask_Time(t *testing.T) {
	log := "2026-12-27T09:14:03.201Z INFO  upload-api req=8f14e45f path=/media/a.jpg status=201 took=12ms host=web-01:8085\n"
	d := best(megabyte(strings.Repeat(log, 20) + "db login user=app password=hunter2 failed\n"))
	t.Logf("1 MB of log with a secret in every 21st line: %v", d)
	if d > 100*time.Millisecond {
		t.Errorf("1 MB of log took %v", d)
	}
	// Text that makes a careless scanner start again and again: the time must
	// grow with the length, not with its square.
	for _, unit := range []string{
		"a", "password=", "password='", "password=)", "a://a:", "mysql -p", `echo "mysql -p";`, `"DB_PASSWORD='x`, "password=${a}", "${DB_PASSWORD:-", "-----BEGIN RSA PRIVATE" + " KEY-----\n",
		"kind: Secret\n", `{"kind":"Secret"`, `\`,
	} {
		if d := best(megabyte(unit)); d > time.Second {
			t.Errorf("1 MB of %q took %v", unit, d)
		}
	}
}
