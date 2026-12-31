package ssh

import (
	"context"
	"fmt"
	"log"
	"net"
	"slices"
	"strings"

	"github.com/akmatori/mcp-gateway/internal/database"
	"golang.org/x/crypto/ssh"
)

// Host key check.
//
// The gateway stores the key of each server per tool instance (table
// ssh_host_keys) and compares it on every connection. The check runs inside
// the key exchange, before the client sends a user name, a login or a command.

// Values of the setting ssh_known_hosts_policy.
const (
	hostKeyPolicyStrict  = "strict"   // refuse unknown and changed keys
	hostKeyPolicyAutoAdd = "auto_add" // store an unknown key, refuse a changed one
	hostKeyPolicyIgnore  = "ignore"   // no check
)

// parseAcceptedHostKeys reads the setting ssh_accepted_host_keys: one
// "<host> <SHA256 fingerprint>" per line, where <host> is the name that the
// error messages show (see hostKeyName). It returns host -> fingerprints.
func parseAcceptedHostKeys(setting interface{}, logger *log.Logger) map[string][]string {
	accepted := make(map[string][]string)
	for _, line := range ParseCommandPatterns(setting) {
		i := strings.LastIndex(line, " ")
		if i < 0 || !strings.HasPrefix(line[i+1:], "SHA256:") {
			logger.Printf("ssh: ssh_accepted_host_keys: line ignored, want \"<address>:<port> SHA256:<fingerprint>\": %q", line)
			continue
		}
		host := strings.ToLower(line[:i])
		accepted[host] = append(accepted[host], line[i+1:])
	}
	return accepted
}

// hostKeyName is the name under which a server's key is stored. The same
// private address can be another server behind another jumphost, so the
// jumphost is part of the name.
func hostKeyName(addr, jumphostAddr string) string {
	if jumphostAddr != "" {
		addr += " via " + jumphostAddr
	}
	return strings.ToLower(addr)
}

// checkHostKey sets up clientConfig so that the connection to host (see
// hostKeyName) stops when the server's key is not acceptable.
func (t *SSHTool) checkHostKey(ctx context.Context, config *SSHConfig, host string, clientConfig *ssh.ClientConfig) error {
	if config.KnownHostsPolicy == hostKeyPolicyIgnore {
		clientConfig.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
			t.logger.Printf("ssh: WARNING: host key of %s not checked (ssh_known_hosts_policy is ignore): %s", host, ssh.FingerprintSHA256(key))
			return nil
		}
		return nil
	}

	known, err := database.GetSSHHostKey(ctx, config.InstanceID, host)
	if err != nil {
		return fmt.Errorf("not connected: cannot read the stored host key of %s: %w", host, err)
	}
	if known != nil {
		clientConfig.HostKeyAlgorithms = hostKeyAlgorithms(known.KeyType)
	}
	clientConfig.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		return t.verifyHostKey(ctx, config, host, known, key)
	}
	return nil
}

// verifyHostKey decides about the key that a server showed. known is the
// stored key, or nil.
func (t *SSHTool) verifyHostKey(ctx context.Context, config *SSHConfig, host string, known *database.SSHHostKey, key ssh.PublicKey) error {
	// A host certificate is renewed from time to time; the key in it stays.
	if cert, ok := key.(*ssh.Certificate); ok {
		key = cert.Key
	}
	shown := database.SSHHostKey{
		ToolInstanceID: config.InstanceID,
		Host:           host,
		KeyType:        key.Type(),
		Fingerprint:    ssh.FingerprintSHA256(key),
	}

	if slices.Contains(config.AcceptedHostKeys[host], shown.Fingerprint) {
		if known == nil || known.Fingerprint != shown.Fingerprint {
			if err := database.ReplaceSSHHostKey(ctx, shown); err != nil {
				return fmt.Errorf("cannot store the host key of %s: %w", host, err)
			}
			t.logger.Printf("ssh: stored the accepted host key of %s: %s %s", host, shown.KeyType, shown.Fingerprint)
		}
		return nil
	}

	if known == nil && config.KnownHostsPolicy == hostKeyPolicyAutoAdd {
		// When two connections reach a new host at the same moment, the first
		// one stores its key and both compare with that.
		var err error
		if known, err = database.AddSSHHostKey(ctx, shown); err != nil {
			return fmt.Errorf("cannot store the host key of %s: %w", host, err)
		}
		t.logger.Printf("ssh: first contact with %s, host key: %s %s", host, known.KeyType, known.Fingerprint)
	}

	if known == nil {
		return fmt.Errorf("host key of %s is not known and ssh_known_hosts_policy is strict: the server shows %s %s. %s",
			host, shown.KeyType, shown.Fingerprint, hostKeyAdvice(shown))
	}
	if known.Fingerprint != shown.Fingerprint {
		return fmt.Errorf("host key of %s has CHANGED: known is %s %s, the server shows %s %s. "+
			"The server was rebuilt, or this is another server that answers in its place. %s",
			host, known.KeyType, known.Fingerprint, shown.KeyType, shown.Fingerprint, hostKeyAdvice(shown))
	}
	return nil
}

func hostKeyAdvice(shown database.SSHHostKey) string {
	return fmt.Sprintf("The connection was stopped before login. An operator must decide: "+
		"run \"ssh-keygen -lf\" on the /etc/ssh/ssh_host_*_key.pub files of the server itself; only if this fingerprint is listed, "+
		"add this line to \"Accepted host keys\" (ssh_accepted_host_keys) in the advanced settings of the SSH connector: %s %s",
		shown.Host, shown.Fingerprint)
}

// hostKeyAlgorithms asks the server for a key of the known type first. A
// server has several keys: without this a new key type on the server, or
// another default order in the SSH library, would look like a changed key.
func hostKeyAlgorithms(keyType string) []string {
	first := []string{keyType}
	if keyType == ssh.KeyAlgoRSA {
		first = []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSA}
	}
	algorithms := slices.Clone(first)
	for _, algo := range slices.Concat(ssh.SupportedAlgorithms().HostKeys, ssh.InsecureAlgorithms().HostKeys) {
		if !slices.Contains(first, algo) {
			algorithms = append(algorithms, algo)
		}
	}
	return algorithms
}
