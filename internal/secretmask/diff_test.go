package secretmask

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
)

// TestSameAsWorker compares with the output of demo/ci/masking/diff.mjs.
func TestSameAsWorker(t *testing.T) {
	f, err := os.Open(os.Getenv("DIFF_FILE"))
	if err != nil {
		t.Skip("no DIFF_FILE")
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<24)
	n, masked, bad := 0, 0, 0
	for lines.Scan() {
		var pair [2]string
		if err := json.Unmarshal(lines.Bytes(), &pair); err != nil {
			t.Fatal(err)
		}
		n++
		got, marks := Mask(pair[0])
		if marks > 0 {
			masked++
		}
		if got != pair[1] {
			if bad++; bad <= 10 {
				// Also in hex: the runner hides parts of a log that look like a login.
				t.Errorf("Go and TypeScript differ\n  in %q\n  Go %q\n  TS %q\n  in %x", pair[0], got, pair[1], pair[0])
			}
		}
	}
	t.Logf("%d texts, %d with a mark, %d differ", n, masked, bad)
}

func BenchmarkMask(b *testing.B) {
	log := "2026-12-27T09:14:03.201Z INFO  upload-api req=8f14e45f path=/media/a.jpg status=201 took=12ms host=web-01:8085\n"
	text := megabyte(log)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		Mask(text)
	}
}
