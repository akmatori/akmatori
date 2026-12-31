package ssh

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/akmatori/mcp-gateway/internal/database"
	"golang.org/x/crypto/ssh"
)

// SSHTool handles SSH operations
type SSHTool struct {
	logger   *log.Logger
	hostDocs hostDocumentTracker
	// hostDocRoot is a path prefix for the host document files. It is empty
	// outside tests.
	hostDocRoot string
}

// NewSSHTool creates a new SSH tool
func NewSSHTool(logger *log.Logger) *SSHTool {
	return &SSHTool{logger: logger}
}

// SSHKey holds an SSH private key with metadata
type SSHKey struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	PrivateKey string `json:"private_key"`
	IsDefault  bool   `json:"is_default"`
	CreatedAt  string `json:"created_at"`
}

// SSHHostConfig holds per-host SSH connection configuration
type SSHHostConfig struct {
	Hostname           string `json:"hostname"`                       // Display name (e.g., "web-prod-1")
	Address            string `json:"address"`                        // Real connection address (IP or FQDN)
	User               string `json:"user,omitempty"`                 // SSH username (default: "root")
	Port               int    `json:"port,omitempty"`                 // SSH port (default: 22)
	KeyID              string `json:"key_id,omitempty"`               // Override key for this host (uses default if empty)
	JumphostAddress    string `json:"jumphost_address,omitempty"`     // Bastion/jumphost address
	JumphostUser       string `json:"jumphost_user,omitempty"`        // Jumphost username
	JumphostPort       int    `json:"jumphost_port,omitempty"`        // Jumphost port (default: 22)
	AllowWriteCommands bool   `json:"allow_write_commands,omitempty"` // Allow write/destructive commands (default: false)
}

// SSHConfig holds SSH connection configuration
type SSHConfig struct {
	// InstanceID is the tool instance: host keys are stored per instance
	InstanceID uint

	// Per-host configurations
	Hosts []SSHHostConfig

	// SSH keys (new multi-key support)
	Keys         map[string]*SSHKey // key_id -> SSHKey
	DefaultKeyID string             // ID of the default key

	// Ad-hoc connection settings
	AllowAdhocConnections   bool
	AdhocDefaultUser        string // default: "root"
	AdhocDefaultPort        int    // default: 22
	AdhocAllowWriteCommands bool   // default: false

	// Operator command policy (ssh_allowed_commands / ssh_denied_commands),
	// applied to every host of the instance
	CommandPolicy *CommandPolicy

	// Global settings
	CommandTimeout    int
	ConnectionTimeout int
	KnownHostsPolicy  string // hostKeyPolicy...
	// AcceptedHostKeys: host (see hostKeyName) -> fingerprints an operator
	// accepted (ssh_accepted_host_keys)
	AcceptedHostKeys map[string][]string

	// ReadHostDocument makes the tool read /etc/agents on the first command
	// that an incident runs on a host (default: true).
	ReadHostDocument bool
}

// ServerResult represents the result of a command on a single server
type ServerResult struct {
	Server     string `json:"server"`
	Success    bool   `json:"success"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
	// HostDocument is set on the first command of an incident on this host,
	// when the host has an /etc/agents document.
	HostDocument *HostDocument `json:"host_document,omitempty"`
}

// ExecuteResult represents the overall execution result
type ExecuteResult struct {
	Results []ServerResult `json:"results"`
	Summary struct {
		Total     int `json:"total"`
		Succeeded int `json:"succeeded"`
		Failed    int `json:"failed"`
	} `json:"summary"`
	Error string `json:"error,omitempty"`
}

// ConnectivityResult represents connectivity test result
type ConnectivityResult struct {
	Results []struct {
		Server    string `json:"server"`
		Reachable bool   `json:"reachable"`
		Error     string `json:"error,omitempty"`
	} `json:"results"`
	Summary struct {
		Total       int `json:"total"`
		Reachable   int `json:"reachable"`
		Unreachable int `json:"unreachable"`
	} `json:"summary"`
	Error string `json:"error,omitempty"`
}

// getConfig fetches SSH configuration from database.
// If instanceID is provided, it resolves credentials for that specific tool instance.
func (t *SSHTool) getConfig(ctx context.Context, incidentID string, instanceID *uint, logicalName ...string) (*SSHConfig, error) {
	ln := ""
	if len(logicalName) > 0 {
		ln = logicalName[0]
	}
	creds, err := database.ResolveToolCredentials(ctx, incidentID, "ssh", instanceID, ln)
	if err != nil {
		return nil, fmt.Errorf("failed to get SSH credentials: %w", err)
	}

	config := &SSHConfig{
		InstanceID:        creds.InstanceID,
		CommandTimeout:    120,
		ConnectionTimeout: 30,
		KnownHostsPolicy:  hostKeyPolicyAutoAdd,
		Keys:              make(map[string]*SSHKey),
		ReadHostDocument:  true,
	}

	settings := creds.Settings

	// Helper functions
	getInt := func(key string, defaultVal int) int {
		if val, ok := settings[key].(float64); ok {
			return int(val)
		}
		return defaultVal
	}

	// Parse SSH keys (new format)
	if keysData, ok := settings["ssh_keys"].([]interface{}); ok && len(keysData) > 0 {
		for _, keyData := range keysData {
			keyMap, ok := keyData.(map[string]interface{})
			if !ok {
				continue
			}

			key := &SSHKey{}
			if id, ok := keyMap["id"].(string); ok {
				key.ID = id
			}
			if name, ok := keyMap["name"].(string); ok {
				key.Name = name
			}
			if privateKey, ok := keyMap["private_key"].(string); ok {
				// Handle base64 encoded keys
				if strings.HasPrefix(privateKey, "base64:") {
					decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(privateKey, "base64:"))
					if err == nil {
						key.PrivateKey = string(decoded)
					} else {
						key.PrivateKey = privateKey
					}
				} else {
					key.PrivateKey = privateKey
				}
			}
			if isDefault, ok := keyMap["is_default"].(bool); ok {
				key.IsDefault = isDefault
			}
			if createdAt, ok := keyMap["created_at"].(string); ok {
				key.CreatedAt = createdAt
			}

			if key.ID != "" && key.PrivateKey != "" {
				config.Keys[key.ID] = key
				if key.IsDefault {
					config.DefaultKeyID = key.ID
				}
			}
		}
	}

	// Get global timeouts
	config.CommandTimeout = getInt("ssh_command_timeout", 120)
	config.ConnectionTimeout = getInt("ssh_connection_timeout", 30)

	// Any other value is the default, auto_add
	if policy, _ := settings["ssh_known_hosts_policy"].(string); policy == hostKeyPolicyStrict || policy == hostKeyPolicyIgnore {
		config.KnownHostsPolicy = policy
	}
	config.AcceptedHostKeys = parseAcceptedHostKeys(settings["ssh_accepted_host_keys"], t.logger)

	if read, ok := settings["read_host_document"].(bool); ok {
		config.ReadHostDocument = read
	}

	// Parse ad-hoc connection settings
	if allow, ok := settings["allow_adhoc_connections"].(bool); ok {
		config.AllowAdhocConnections = allow
	}
	if user, ok := settings["adhoc_default_user"].(string); ok && user != "" {
		config.AdhocDefaultUser = user
	} else {
		config.AdhocDefaultUser = "root"
	}
	config.AdhocDefaultPort = getInt("adhoc_default_port", 22)
	if config.AdhocDefaultPort < 1 || config.AdhocDefaultPort > 65535 {
		config.AdhocDefaultPort = 22
	}
	if allow, ok := settings["adhoc_allow_write_commands"].(bool); ok {
		config.AdhocAllowWriteCommands = allow
	}
	config.CommandPolicy = NewCommandPolicy(
		ParseCommandPatterns(settings["ssh_allowed_commands"]),
		ParseCommandPatterns(settings["ssh_denied_commands"]),
	)

	// Parse ssh_hosts array
	hostsData, ok := settings["ssh_hosts"].([]interface{})
	if (!ok || len(hostsData) == 0) && !config.AllowAdhocConnections {
		return nil, fmt.Errorf("ssh_hosts must be configured with at least one host")
	}

	for _, hostData := range hostsData {
		hostMap, ok := hostData.(map[string]interface{})
		if !ok {
			continue
		}

		host := SSHHostConfig{
			AllowWriteCommands: false, // Default to read-only
		}

		// Required fields
		if hostname, ok := hostMap["hostname"].(string); ok {
			host.Hostname = hostname
		}
		if address, ok := hostMap["address"].(string); ok {
			host.Address = address
		}

		// Optional fields with defaults
		if user, ok := hostMap["user"].(string); ok && user != "" {
			host.User = user
		} else {
			host.User = "root"
		}

		if port, ok := hostMap["port"].(float64); ok && port > 0 {
			host.Port = int(port)
		} else {
			host.Port = 22
		}

		// Per-host key override
		if keyID, ok := hostMap["key_id"].(string); ok {
			host.KeyID = keyID
		}

		// Jumphost configuration
		if addr, ok := hostMap["jumphost_address"].(string); ok {
			host.JumphostAddress = addr
		}
		if user, ok := hostMap["jumphost_user"].(string); ok {
			host.JumphostUser = user
		}
		if port, ok := hostMap["jumphost_port"].(float64); ok && port > 0 {
			host.JumphostPort = int(port)
		} else if host.JumphostAddress != "" {
			host.JumphostPort = 22
		}

		// Security settings
		if allow, ok := hostMap["allow_write_commands"].(bool); ok {
			host.AllowWriteCommands = allow
		}

		// Skip placeholder rows with blank addresses
		if strings.TrimSpace(host.Address) == "" {
			continue
		}

		config.Hosts = append(config.Hosts, host)
	}

	return config, nil
}

// getKeyForHost returns the private key to use for a specific host
func (t *SSHTool) getKeyForHost(hostConfig *SSHHostConfig, config *SSHConfig) (string, error) {
	// If using new multi-key format
	if len(config.Keys) > 0 {
		// Check for per-host key override
		if hostConfig.KeyID != "" {
			if key, ok := config.Keys[hostConfig.KeyID]; ok {
				return key.PrivateKey, nil
			}
			return "", fmt.Errorf("SSH key with ID '%s' not found for host '%s'", hostConfig.KeyID, hostConfig.Hostname)
		}

		// Use default key
		if config.DefaultKeyID != "" {
			if key, ok := config.Keys[config.DefaultKeyID]; ok {
				return key.PrivateKey, nil
			}
		}

		// If no default set, use the first key
		for _, key := range config.Keys {
			return key.PrivateKey, nil
		}

		return "", fmt.Errorf("no SSH keys configured")
	}

	return "", fmt.Errorf("SSH private key not configured")
}

// connect establishes SSH connection (direct or via jumphost)
func (t *SSHTool) connect(ctx context.Context, hostConfig *SSHHostConfig, config *SSHConfig) (*ssh.Client, error) {
	if hostConfig.JumphostAddress != "" {
		return t.connectViaJumphost(ctx, hostConfig, config)
	}
	return t.connectDirect(ctx, hostConfig, config)
}

// connectDirect establishes a direct SSH connection
func (t *SSHTool) connectDirect(ctx context.Context, hostConfig *SSHHostConfig, config *SSHConfig) (*ssh.Client, error) {
	// Get the appropriate key for this host
	privateKey, err := t.getKeyForHost(hostConfig, config)
	if err != nil {
		return nil, err
	}

	signer, err := parsePrivateKey(privateKey)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}

	user := hostConfig.User
	if user == "" {
		user = "root"
	}

	port := hostConfig.Port
	if port == 0 {
		port = 22
	}

	clientConfig := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{
			ssh.PublicKeys(signer),
		},
		Timeout: time.Duration(config.ConnectionTimeout) * time.Second,
	}

	addr := net.JoinHostPort(stripBrackets(hostConfig.Address), fmt.Sprintf("%d", port))
	if err := t.checkHostKey(ctx, config, hostKeyName(addr, ""), clientConfig); err != nil {
		return nil, err
	}
	t.logger.Printf("Connecting directly to %s as %s", addr, user)

	return ssh.Dial("tcp", addr, clientConfig)
}

// connectViaJumphost establishes SSH connection through a bastion host
func (t *SSHTool) connectViaJumphost(ctx context.Context, hostConfig *SSHHostConfig, config *SSHConfig) (*ssh.Client, error) {
	// Get the appropriate key for this host
	privateKey, err := t.getKeyForHost(hostConfig, config)
	if err != nil {
		return nil, err
	}

	signer, err := parsePrivateKey(privateKey)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}

	// Jumphost connection config
	jumphostUser := hostConfig.JumphostUser
	if jumphostUser == "" {
		jumphostUser = hostConfig.User // Fallback to target user
	}
	if jumphostUser == "" {
		jumphostUser = "root"
	}

	jumphostPort := hostConfig.JumphostPort
	if jumphostPort == 0 {
		jumphostPort = 22
	}

	jumphostConfig := &ssh.ClientConfig{
		User: jumphostUser,
		Auth: []ssh.AuthMethod{
			ssh.PublicKeys(signer),
		},
		Timeout: time.Duration(config.ConnectionTimeout) * time.Second,
	}

	// Step 1: Connect to jumphost
	jumphostAddr := net.JoinHostPort(stripBrackets(hostConfig.JumphostAddress), fmt.Sprintf("%d", jumphostPort))
	if err := t.checkHostKey(ctx, config, hostKeyName(jumphostAddr, ""), jumphostConfig); err != nil {
		return nil, err
	}
	t.logger.Printf("Connecting to jumphost %s as %s", jumphostAddr, jumphostUser)

	jumphostConn, err := ssh.Dial("tcp", jumphostAddr, jumphostConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to jumphost: %w", err)
	}

	// Step 2: Dial through jumphost to target
	targetUser := hostConfig.User
	if targetUser == "" {
		targetUser = "root"
	}

	targetPort := hostConfig.Port
	if targetPort == 0 {
		targetPort = 22
	}

	targetAddr := net.JoinHostPort(stripBrackets(hostConfig.Address), fmt.Sprintf("%d", targetPort))
	t.logger.Printf("Dialing target %s through jumphost", targetAddr)

	targetNetConn, err := jumphostConn.Dial("tcp", targetAddr)
	if err != nil {
		jumphostConn.Close()
		return nil, fmt.Errorf("failed to dial target through jumphost: %w", err)
	}

	// Step 3: Establish SSH client connection over the tunnel
	targetConfig := &ssh.ClientConfig{
		User: targetUser,
		Auth: []ssh.AuthMethod{
			ssh.PublicKeys(signer),
		},
		Timeout: time.Duration(config.ConnectionTimeout) * time.Second,
	}

	if err := t.checkHostKey(ctx, config, hostKeyName(targetAddr, jumphostAddr), targetConfig); err != nil {
		targetNetConn.Close()
		jumphostConn.Close()
		return nil, err
	}

	ncc, chans, reqs, err := ssh.NewClientConn(targetNetConn, targetAddr, targetConfig)
	if err != nil {
		targetNetConn.Close()
		jumphostConn.Close()
		return nil, fmt.Errorf("failed to establish SSH connection through jumphost: %w", err)
	}

	return ssh.NewClient(ncc, chans, reqs), nil
}

// fixPEMKey reconstructs a PEM key that may have spaces instead of newlines
func fixPEMKey(key string) string {
	// If already has newlines, return as-is
	if strings.Contains(key, "\n") {
		return key
	}

	// Check for valid PEM markers
	if !strings.Contains(key, "-----BEGIN") || !strings.Contains(key, "-----END") {
		return key
	}

	// Split on whitespace and reconstruct
	parts := strings.Fields(key)
	if len(parts) < 4 {
		return key
	}

	var header, footer string
	var bodyParts []string

	for i := 0; i < len(parts); i++ {
		part := parts[i]

		if strings.HasPrefix(part, "-----BEGIN") {
			// Header spans from here to next "-----"
			headerParts := []string{part}
			for j := i + 1; j < len(parts); j++ {
				headerParts = append(headerParts, parts[j])
				if strings.HasSuffix(parts[j], "-----") {
					header = strings.Join(headerParts, " ")
					i = j
					break
				}
			}
		} else if strings.HasPrefix(part, "-----END") {
			// Footer spans from here to end marker
			footerParts := []string{part}
			for j := i + 1; j < len(parts); j++ {
				footerParts = append(footerParts, parts[j])
				if strings.HasSuffix(parts[j], "-----") {
					break
				}
			}
			footer = strings.Join(footerParts, " ")
			break
		} else if header != "" && !strings.HasSuffix(part, "-----") {
			bodyParts = append(bodyParts, part)
		}
	}

	if header == "" || footer == "" {
		return key
	}

	// Join body parts (base64 content has no spaces)
	body := strings.Join(bodyParts, "")

	return header + "\n" + body + "\n" + footer + "\n"
}

// parsePrivateKey parses a PEM-encoded private key
func parsePrivateKey(keyData string) (ssh.Signer, error) {
	// Fix PEM key if it has spaces instead of newlines
	keyData = fixPEMKey(keyData)

	signer, err := ssh.ParsePrivateKey([]byte(keyData))
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}
	return signer, nil
}

// executeOnServer executes a command on a single server using per-host config
func (t *SSHTool) executeOnServer(ctx context.Context, incidentID string, hostConfig *SSHHostConfig, command string, config *SSHConfig) ServerResult {
	startTime := time.Now()

	result := ServerResult{
		Server:   hostConfig.Hostname,
		ExitCode: -1,
	}

	// Validate command against the operator policy and read-only mode
	validator := NewCommandValidator()
	if err := validator.ValidateCommandWithPolicy(command, hostConfig.AllowWriteCommands, config.CommandPolicy); err != nil {
		result.Error = err.Error()
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result
	}

	// Connect to server (direct or via jumphost)
	conn, err := t.connect(ctx, hostConfig, config)
	if err != nil {
		result.Error = fmt.Sprintf("Connection failed: %v", err)
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result
	}
	defer conn.Close()

	// First command of this incident on this host: read the host document
	// (/etc/agents). A failure to read it never blocks the command.
	if config.ReadHostDocument {
		key := hostDocumentKey(incidentID, hostConfig)
		if !t.hostDocs.wasRead(key, startTime) {
			doc, docErr := t.loadHostDocument(ctx, conn, hostConfig.Hostname)
			if docErr != nil {
				t.logger.Printf("ssh: host document not read on %s: %v", hostConfig.Hostname, docErr)
			} else {
				t.hostDocs.markRead(key, startTime)
				result.HostDocument = doc
				// The agent must see the document before its first change on
				// the host. Hold a write command once; the retry runs.
				if doc != nil && doc.Content != "" && validator.ValidateCommand(command, false) != nil {
					result.Error = hostDocumentWriteHold
					result.DurationMs = time.Since(startTime).Milliseconds()
					return result
				}
			}
		}
	}

	// Create session
	session, err := conn.NewSession()
	if err != nil {
		result.Error = fmt.Sprintf("Session creation failed: %v", err)
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result
	}
	defer session.Close()

	// Execute command with timeout
	type commandResult struct {
		stdout   []byte
		stderr   []byte
		exitCode int
		err      error
	}

	resultChan := make(chan commandResult, 1)
	go func() {
		var stdout, stderr strings.Builder
		session.Stdout = &stdout
		session.Stderr = &stderr

		err := session.Run(command)

		exitCode := 0
		if err != nil {
			if exitErr, ok := err.(*ssh.ExitError); ok {
				exitCode = exitErr.ExitStatus()
				err = nil // Not a real error, just non-zero exit
			}
		}

		resultChan <- commandResult{
			stdout:   []byte(stdout.String()),
			stderr:   []byte(stderr.String()),
			exitCode: exitCode,
			err:      err,
		}
	}()

	// Wait for result or timeout
	select {
	case <-ctx.Done():
		result.Error = "Command timed out"
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result
	case <-time.After(time.Duration(config.CommandTimeout) * time.Second):
		result.Error = "Command timed out"
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result
	case cmdResult := <-resultChan:
		if cmdResult.err != nil {
			result.Error = fmt.Sprintf("Command execution failed: %v", cmdResult.err)
		} else {
			result.Success = cmdResult.exitCode == 0
			result.ExitCode = cmdResult.exitCode
		}
		result.Stdout = string(cmdResult.stdout)
		result.Stderr = string(cmdResult.stderr)
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result
	}
}

// stripBrackets removes surrounding brackets from IPv6 literals (e.g. "[::1]" -> "::1")
// so that net.JoinHostPort doesn't double-bracket them.
func stripBrackets(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

// resolveTargetHosts resolves server names to SSHHostConfig entries.
// Configured hosts take precedence. Unconfigured servers fall back to ad-hoc
// defaults when AllowAdhocConnections is enabled, or return an error otherwise.
// When servers is empty and hosts are configured, all configured hosts are returned.
// When servers is empty and no hosts are configured, an error is returned.
func (t *SSHTool) resolveTargetHosts(servers []string, config *SSHConfig) ([]SSHHostConfig, error) {
	if len(servers) == 0 {
		// Filter out blank-address placeholder rows
		var validHosts []SSHHostConfig
		for _, h := range config.Hosts {
			if strings.TrimSpace(h.Address) != "" {
				validHosts = append(validHosts, h)
			}
		}
		if len(validHosts) == 0 {
			return nil, fmt.Errorf("no servers specified and no hosts configured")
		}
		return validHosts, nil
	}

	// Build a map of configured hostnames for lookup.
	// Normalize IPv6 addresses by stripping brackets so that both
	// "[2001:db8::1]" and "2001:db8::1" resolve to the same host.
	hostMap := make(map[string]*SSHHostConfig)
	for i := range config.Hosts {
		hostMap[config.Hosts[i].Hostname] = &config.Hosts[i]
		hostMap[stripBrackets(config.Hosts[i].Address)] = &config.Hosts[i]
	}

	var targetHosts []SSHHostConfig
	for _, s := range servers {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if host, ok := hostMap[stripBrackets(s)]; ok {
			targetHosts = append(targetHosts, *host)
		} else if config.AllowAdhocConnections {
			targetHosts = append(targetHosts, SSHHostConfig{
				Hostname:           s,
				Address:            s,
				User:               config.AdhocDefaultUser,
				Port:               config.AdhocDefaultPort,
				AllowWriteCommands: config.AdhocAllowWriteCommands,
			})
		} else {
			return nil, fmt.Errorf("server not configured: %s", s)
		}
	}

	return targetHosts, nil
}

// ExecuteCommand executes a command on all or specified servers.
// If instanceID is provided, credentials are resolved for that specific tool instance.
func (t *SSHTool) ExecuteCommand(ctx context.Context, incidentID string, command string, servers []string, instanceID *uint, logicalName ...string) (string, error) {
	config, err := t.getConfig(ctx, incidentID, instanceID, logicalName...)
	if err != nil {
		return "", err
	}

	// Validate keys
	if len(config.Keys) == 0 {
		return t.jsonResult(ExecuteResult{Error: "SSH private key not configured"})
	}

	// Resolve target hosts (supports ad-hoc connections)
	targetHosts, err := t.resolveTargetHosts(servers, config)
	if err != nil {
		return t.jsonResult(ExecuteResult{Error: err.Error()})
	}

	// Execute in parallel
	var wg sync.WaitGroup
	results := make([]ServerResult, len(targetHosts))

	for i := range targetHosts {
		wg.Add(1)
		go func(idx int, host *SSHHostConfig) {
			defer wg.Done()
			results[idx] = t.executeOnServer(ctx, incidentID, host, command, config)
		}(i, &targetHosts[i])
	}

	wg.Wait()

	// Build result
	execResult := ExecuteResult{Results: results}
	for _, r := range results {
		execResult.Summary.Total++
		if r.Success {
			execResult.Summary.Succeeded++
		} else {
			execResult.Summary.Failed++
		}
	}

	return t.jsonResult(execResult)
}

// TestConnectivity tests SSH connectivity to specified or all configured servers.
// If instanceID is provided, credentials are resolved for that specific tool instance.
func (t *SSHTool) TestConnectivity(ctx context.Context, incidentID string, servers []string, instanceID *uint, logicalName ...string) (string, error) {
	config, err := t.getConfig(ctx, incidentID, instanceID, logicalName...)
	if err != nil {
		return "", err
	}

	if len(config.Keys) == 0 {
		return t.jsonResult(ConnectivityResult{Error: "SSH private key not configured"})
	}

	// Resolve target hosts (supports ad-hoc connections)
	targetHosts, err := t.resolveTargetHosts(servers, config)
	if err != nil {
		return t.jsonResult(ConnectivityResult{Error: err.Error()})
	}

	var result ConnectivityResult
	for i := range targetHosts {
		host := &targetHosts[i]

		// Try to establish connection (handles both direct and jumphost)
		sshConn, err := t.connect(ctx, host, config)
		if err != nil {
			result.Results = append(result.Results, struct {
				Server    string `json:"server"`
				Reachable bool   `json:"reachable"`
				Error     string `json:"error,omitempty"`
			}{
				Server:    host.Hostname,
				Reachable: false,
				Error:     err.Error(),
			})
			continue
		}
		sshConn.Close()

		result.Results = append(result.Results, struct {
			Server    string `json:"server"`
			Reachable bool   `json:"reachable"`
			Error     string `json:"error,omitempty"`
		}{
			Server:    host.Hostname,
			Reachable: true,
		})
	}

	// Calculate summary
	for _, r := range result.Results {
		result.Summary.Total++
		if r.Reachable {
			result.Summary.Reachable++
		} else {
			result.Summary.Unreachable++
		}
	}

	return t.jsonResult(result)
}

// GetServerInfo gets basic system info from specified servers (or all if none specified).
// If instanceID is provided, credentials are resolved for that specific tool instance.
func (t *SSHTool) GetServerInfo(ctx context.Context, incidentID string, servers []string, instanceID *uint, logicalName ...string) (string, error) {
	infoCommand := `echo "HOSTNAME=$(hostname)" && ` +
		`echo "OS=$(cat /etc/os-release 2>/dev/null | grep PRETTY_NAME | cut -d'"' -f2 || uname -s)" && ` +
		`echo "UPTIME=$(uptime -p 2>/dev/null || uptime | awk -F'up ' '{print $2}' | awk -F',' '{print $1}')"`

	return t.ExecuteCommand(ctx, incidentID, infoCommand, servers, instanceID, logicalName...)
}

// jsonResult converts a result to JSON string
func (t *SSHTool) jsonResult(v interface{}) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
