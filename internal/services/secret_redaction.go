package services

import "github.com/akmatori/akmatori/internal/secretmask"

// RedactSecrets replaces the secrets it recognises in s with marks such as
// [MASKED:password] and returns the number of marks it wrote. It runs on
// everything the post-incident memory pass reads and writes, on memory.write in
// the gateway and on proposal approval, so a token that an agent saw during a
// run never becomes a memory. AKMATORI_MASK_SECRETS=0 does not turn it off.
func RedactSecrets(s string) (string, int) {
	return secretmask.Mask(s)
}
