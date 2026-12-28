package knowledge

import "github.com/akmatori/mcp-gateway/internal/secretmask"

// redactSecrets replaces the secrets it recognises in s with marks such as
// [MASKED:password] and returns the number of marks it wrote. memory.write runs
// it on the description, body and evidence note, so a request run or Dreaming
// cannot store a token.
func redactSecrets(s string) (string, int) {
	return secretmask.Mask(s)
}

// redactMemoryInput redacts the three text fields of a write and returns
// the total number of replacements.
func redactMemoryInput(description, body, note string) (string, string, string, int) {
	var n1, n2, n3 int
	description, n1 = redactSecrets(description)
	body, n2 = redactSecrets(body)
	note, n3 = redactSecrets(note)
	return description, body, note, n1 + n2 + n3
}
