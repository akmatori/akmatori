package ssh

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/akmatori/mcp-gateway/internal/database"
	"golang.org/x/crypto/ssh"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// openHostKeyDB opens the database file at path as the gateway's database.
func openHostKeyDB(t *testing.T, path string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&database.ToolType{}, &database.ToolInstance{}, &database.SSHHostKey{}); err != nil {
		t.Fatal(err)
	}
	previous := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = previous
		sqlDB.Close()
	})
}

func newHostKeyDB(t *testing.T) {
	t.Helper()
	openHostKeyDB(t, filepath.Join(t.TempDir(), "gateway.db"))
}

func newClientKey(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(block))
}

// addSSHInstance stores an SSH tool instance and returns its ID.
func addSSHInstance(t *testing.T, name string, settings database.JSONB) uint {
	t.Helper()
	toolType := database.ToolType{Name: "ssh"}
	if err := database.DB.Where("name = ?", "ssh").FirstOrCreate(&toolType).Error; err != nil {
		t.Fatal(err)
	}
	settings["ssh_keys"] = []interface{}{map[string]interface{}{"id": "k", "name": "k", "private_key": newClientKey(t), "is_default": true}}
	settings["read_host_document"] = false
	settings["ssh_connection_timeout"] = 10
	instance := database.ToolInstance{ToolTypeID: toolType.ID, Name: name, LogicalName: name, Settings: settings, Enabled: true}
	if err := database.DB.Create(&instance).Error; err != nil {
		t.Fatal(err)
	}
	return instance.ID
}

// changeSetting stores one setting, as a save in the UI does.
func changeSetting(t *testing.T, id uint, key string, value interface{}) {
	t.Helper()
	var instance database.ToolInstance
	if err := database.DB.First(&instance, id).Error; err != nil {
		t.Fatal(err)
	}
	instance.Settings[key] = value
	if err := database.DB.Model(&database.ToolInstance{}).Where("id = ?", id).Update("settings", instance.Settings).Error; err != nil {
		t.Fatal(err)
	}
}

func storedHostKeys(t *testing.T, id uint) map[string]string {
	t.Helper()
	var rows []database.SSHHostKey
	if err := database.DB.Where("tool_instance_id = ?", id).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	keys := make(map[string]string)
	for _, row := range rows {
		keys[row.Host] = row.Fingerprint
	}
	return keys
}

// hostKeyServer is a local SSH server that counts what reaches it and can
// also be a jumphost. It runs no commands.
type hostKeyServer struct {
	host string
	port int

	mu       sync.Mutex
	signers  []ssh.Signer
	conns    int
	logins   int // login attempts of any kind
	commands int
}

func ed25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func ecdsaSigner(t *testing.T) ssh.Signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func startHostKeyServer(t *testing.T, signers ...ssh.Signer) *hostKeyServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	s := &hostKeyServer{host: "127.0.0.1", port: listener.Addr().(*net.TCPAddr).Port, signers: signers}
	go func() {
		for {
			nc, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(nc)
		}
	}()
	return s
}

func (s *hostKeyServer) addr() string { return net.JoinHostPort(s.host, strconv.Itoa(s.port)) }

// setKeys gives the server other host keys, as a rebuild does.
func (s *hostKeyServer) setKeys(signers ...ssh.Signer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signers = signers
}

func (s *hostKeyServer) counts() (conns, logins, commands int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns, s.logins, s.commands
}

func (s *hostKeyServer) count(n *int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*n++
}

func (s *hostKeyServer) serve(nc net.Conn) {
	defer nc.Close()
	s.count(&s.conns)
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil },
		AuthLogCallback:   func(ssh.ConnMetadata, string, error) { s.count(&s.logins) },
	}
	s.mu.Lock()
	for _, signer := range s.signers {
		config.AddHostKey(signer)
	}
	s.mu.Unlock()

	_, chans, reqs, err := ssh.NewServerConn(nc, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChan := range chans {
		switch newChan.ChannelType() {
		case "session":
			ch, chReqs, err := newChan.Accept()
			if err != nil {
				continue
			}
			go func() {
				defer ch.Close()
				for req := range chReqs {
					if req.Type != "exec" {
						req.Reply(false, nil)
						continue
					}
					s.count(&s.commands)
					req.Reply(true, nil)
					io.WriteString(ch, "ok\n")
					ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				}
			}()
		case "direct-tcpip":
			var target struct {
				Host       string
				Port       uint32
				OriginHost string
				OriginPort uint32
			}
			ssh.Unmarshal(newChan.ExtraData(), &target)
			out, err := net.Dial("tcp", net.JoinHostPort(target.Host, strconv.Itoa(int(target.Port))))
			if err != nil {
				newChan.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, chReqs, err := newChan.Accept()
			if err != nil {
				out.Close()
				continue
			}
			go ssh.DiscardRequests(chReqs)
			go func() {
				io.Copy(ch, out)
				ch.Close()
			}()
			go func() {
				io.Copy(out, ch)
				out.Close()
			}()
		default:
			newChan.Reject(ssh.UnknownChannelType, "not supported")
		}
	}
}

func hostEntry(name string, s, jumphost *hostKeyServer) map[string]interface{} {
	entry := map[string]interface{}{"hostname": name, "address": s.host, "port": s.port}
	if jumphost != nil {
		entry["jumphost_address"] = jumphost.host
		entry["jumphost_port"] = jumphost.port
	}
	return entry
}

func newHostKeyTool() *SSHTool { return NewSSHTool(log.New(io.Discard, "", 0)) }

// run executes a command on every host of the instance. It returns the error
// text per server; "" means that the command ran.
func run(t *testing.T, tool *SSHTool, id uint) map[string]string {
	t.Helper()
	out, err := tool.ExecuteCommand(context.Background(), "inc-1", "uptime", nil, &id)
	if err != nil {
		t.Fatal(err)
	}
	var result ExecuteResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	errs := make(map[string]string)
	for _, r := range result.Results {
		errs[r.Server] = r.Error
		if r.Error == "" && !r.Success {
			t.Errorf("%s: no error, but no success: %+v", r.Server, r)
		}
	}
	return errs
}

// connectivityErrors runs the connection test, with the same kind of result.
func connectivityErrors(t *testing.T, tool *SSHTool, id uint) map[string]string {
	t.Helper()
	out, err := tool.TestConnectivity(context.Background(), "inc-1", nil, &id)
	if err != nil {
		t.Fatal(err)
	}
	var result ConnectivityResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	errs := make(map[string]string)
	for _, r := range result.Results {
		errs[r.Server] = r.Error
		if r.Reachable != (r.Error == "") {
			t.Errorf("%s: reachable=%v, error=%q", r.Server, r.Reachable, r.Error)
		}
	}
	return errs
}

func fingerprint(signer ssh.Signer) string { return ssh.FingerprintSHA256(signer.PublicKey()) }

func wantOK(t *testing.T, step string, errs map[string]string, servers ...string) {
	t.Helper()
	for _, server := range servers {
		if msg, ok := errs[server]; !ok || msg != "" {
			t.Fatalf("%s: %s: want success, got %q (present: %v)", step, server, msg, ok)
		}
	}
}

func wantError(t *testing.T, step, got string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Fatalf("%s: error does not contain %q: %q", step, part, got)
		}
	}
}

func TestHostKey_FirstContactSameKeyChangedKeyAccepted(t *testing.T) {
	newHostKeyDB(t)
	oldKey, newKey := ed25519Signer(t), ed25519Signer(t)
	server := startHostKeyServer(t, oldKey)
	// No ssh_known_hosts_policy: the default applies.
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{hostEntry("web-1", server, nil)}})
	tool := newHostKeyTool()

	wantOK(t, "first contact", run(t, tool, id), "web-1")
	if got := storedHostKeys(t, id); len(got) != 1 || got[server.addr()] != fingerprint(oldKey) {
		t.Fatalf("stored keys = %v", got)
	}
	wantOK(t, "same key", run(t, tool, id), "web-1")
	wantOK(t, "same key, connection test", connectivityErrors(t, tool, id), "web-1")

	server.setKeys(newKey)
	connsBefore, loginsBefore, commandsBefore := server.counts()
	line := server.addr() + " " + fingerprint(newKey)
	for step, got := range map[string]string{
		"changed key":                  run(t, tool, id)["web-1"],
		"changed key, connection test": connectivityErrors(t, tool, id)["web-1"],
	} {
		wantError(t, step, got, "host key of "+server.addr()+" has CHANGED", fingerprint(oldKey), fingerprint(newKey), "ssh_accepted_host_keys", line)
	}
	conns, logins, commands := server.counts()
	if conns != connsBefore+2 || logins != loginsBefore || commands != commandsBefore {
		t.Errorf("after a changed key: connections %d->%d (want +2), login attempts %d->%d, commands %d->%d (want no more)",
			connsBefore, conns, loginsBefore, logins, commandsBefore, commands)
	}
	if got := storedHostKeys(t, id)[server.addr()]; got != fingerprint(oldKey) {
		t.Errorf("a refused key was stored: %s", got)
	}

	// The operator accepts the new key with the line from the error.
	changeSetting(t, id, "ssh_accepted_host_keys", "# rebuilt today\n"+line+"\n")
	wantOK(t, "accepted key", run(t, tool, id), "web-1")
	// The new key replaced the old one: the line is not needed any more, and
	// the old key is refused now.
	changeSetting(t, id, "ssh_accepted_host_keys", "")
	wantOK(t, "line removed", run(t, tool, id), "web-1")
	server.setKeys(oldKey)
	wantError(t, "old key after the change", run(t, tool, id)["web-1"], "has CHANGED")
}

func TestHostKey_Strict(t *testing.T) {
	newHostKeyDB(t)
	key := ed25519Signer(t)
	server := startHostKeyServer(t, key)
	id := addSSHInstance(t, "prod", database.JSONB{
		"ssh_hosts":              []interface{}{hostEntry("web-1", server, nil)},
		"ssh_known_hosts_policy": "strict",
	})
	tool := newHostKeyTool()

	line := server.addr() + " " + fingerprint(key)
	wantError(t, "unknown key", run(t, tool, id)["web-1"], "host key of "+server.addr()+" is not known", "strict", line)
	wantError(t, "unknown key, connection test", connectivityErrors(t, tool, id)["web-1"], "is not known")
	if conns, logins, commands := server.counts(); conns != 2 || logins != 0 || commands != 0 {
		t.Errorf("connections %d, login attempts %d, commands %d; want 2, 0, 0", conns, logins, commands)
	}
	if got := storedHostKeys(t, id); len(got) != 0 {
		t.Errorf("a refused key was stored: %v", got)
	}

	// A line for another host does not help.
	changeSetting(t, id, "ssh_accepted_host_keys", "10.0.0.1:22 "+fingerprint(key))
	wantError(t, "accepted for another host", run(t, tool, id)["web-1"], "is not known")

	changeSetting(t, id, "ssh_accepted_host_keys", line)
	wantOK(t, "accepted key", run(t, tool, id), "web-1")
	changeSetting(t, id, "ssh_accepted_host_keys", "")
	wantOK(t, "known key", run(t, tool, id), "web-1")
	server.setKeys(ed25519Signer(t))
	wantError(t, "changed key", run(t, tool, id)["web-1"], "has CHANGED")
}

func TestHostKey_TwoHostsBehindOneJumphost(t *testing.T) {
	newHostKeyDB(t)
	jumpKey, key1, key2 := ed25519Signer(t), ed25519Signer(t), ed25519Signer(t)
	jump, server1, server2 := startHostKeyServer(t, jumpKey), startHostKeyServer(t, key1), startHostKeyServer(t, key2)
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{
		hostEntry("app-1", server1, jump),
		hostEntry("app-2", server2, jump),
	}})
	tool := newHostKeyTool()

	wantOK(t, "first contact", run(t, tool, id), "app-1", "app-2")
	name1, name2 := server1.addr()+" via "+jump.addr(), server2.addr()+" via "+jump.addr()
	got := storedHostKeys(t, id)
	if len(got) != 3 || got[jump.addr()] != fingerprint(jumpKey) || got[name1] != fingerprint(key1) || got[name2] != fingerprint(key2) {
		t.Fatalf("stored keys = %v", got)
	}
	wantOK(t, "same keys", run(t, tool, id), "app-1", "app-2")

	// One target changes: the other one still works.
	newKey2 := ed25519Signer(t)
	server2.setKeys(newKey2)
	_, loginsBefore, commandsBefore := server2.counts()
	errs := run(t, tool, id)
	wantOK(t, "target 2 changed", errs, "app-1")
	line := name2 + " " + fingerprint(newKey2)
	wantError(t, "target 2 changed", errs["app-2"], "host key of "+name2+" has CHANGED", fingerprint(key2), line)
	wantError(t, "target 2 changed, connection test", connectivityErrors(t, tool, id)["app-2"], "has CHANGED")
	if _, logins, commands := server2.counts(); logins != loginsBefore || commands != commandsBefore {
		t.Errorf("target 2 got login attempts %d->%d, commands %d->%d", loginsBefore, logins, commandsBefore, commands)
	}
	changeSetting(t, id, "ssh_accepted_host_keys", line)
	wantOK(t, "target 2 accepted", run(t, tool, id), "app-1", "app-2")

	// The jumphost changes: no login there, and nothing reaches the targets.
	jump.setKeys(ed25519Signer(t))
	_, loginsBefore, _ = jump.counts()
	conns1, _, _ := server1.counts()
	errs = run(t, tool, id)
	wantError(t, "jumphost changed", errs["app-1"], "failed to connect to jumphost", "host key of "+jump.addr()+" has CHANGED")
	wantError(t, "jumphost changed", errs["app-2"], "host key of "+jump.addr()+" has CHANGED")
	if _, logins, _ := jump.counts(); logins != loginsBefore {
		t.Errorf("jumphost got login attempts: %d->%d", loginsBefore, logins)
	}
	if conns, _, _ := server1.counts(); conns != conns1 {
		t.Errorf("target 1 got a connection: %d->%d", conns1, conns)
	}
}

func TestHostKey_StrictBehindJumphost(t *testing.T) {
	newHostKeyDB(t)
	jumpKey, key := ed25519Signer(t), ed25519Signer(t)
	jump, server := startHostKeyServer(t, jumpKey), startHostKeyServer(t, key)
	id := addSSHInstance(t, "prod", database.JSONB{
		"ssh_hosts":              []interface{}{hostEntry("app-1", server, jump)},
		"ssh_known_hosts_policy": "strict",
	})
	tool := newHostKeyTool()

	wantError(t, "unknown jumphost", run(t, tool, id)["app-1"], "host key of "+jump.addr()+" is not known")
	jumpLine := jump.addr() + " " + fingerprint(jumpKey)
	changeSetting(t, id, "ssh_accepted_host_keys", jumpLine)
	name := server.addr() + " via " + jump.addr()
	wantError(t, "unknown target", run(t, tool, id)["app-1"], "host key of "+name+" is not known")
	changeSetting(t, id, "ssh_accepted_host_keys", jumpLine+"\n"+name+" "+fingerprint(key))
	wantOK(t, "both accepted", run(t, tool, id), "app-1")
}

func TestHostKey_SurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	openHostKeyDB(t, path)
	server := startHostKeyServer(t, ed25519Signer(t))
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{hostEntry("web-1", server, nil)}})
	wantOK(t, "first contact", run(t, newHostKeyTool(), id), "web-1")

	// A new gateway process: a new database connection and a new tool.
	sqlDB, err := database.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	openHostKeyDB(t, path)
	tool := newHostKeyTool()

	wantOK(t, "same key after the restart", run(t, tool, id), "web-1")
	server.setKeys(ed25519Signer(t))
	wantError(t, "changed key after the restart", run(t, tool, id)["web-1"], "has CHANGED")
}

// A connector that is deleted and created again starts without keys, also
// when the server has a new key (the API deletes the rows, see its tests).
func TestHostKey_PerInstance(t *testing.T) {
	newHostKeyDB(t)
	server := startHostKeyServer(t, ed25519Signer(t))
	hosts := []interface{}{hostEntry("web-1", server, nil)}
	first := addSSHInstance(t, "first", database.JSONB{"ssh_hosts": hosts})
	second := addSSHInstance(t, "second", database.JSONB{"ssh_hosts": hosts})
	tool := newHostKeyTool()

	wantOK(t, "first instance", run(t, tool, first), "web-1")
	server.setKeys(ed25519Signer(t))
	wantOK(t, "second instance, new key", run(t, tool, second), "web-1")
	wantError(t, "first instance, new key", run(t, tool, first)["web-1"], "has CHANGED")
}

func TestHostKey_Ignore(t *testing.T) {
	newHostKeyDB(t)
	server := startHostKeyServer(t, ed25519Signer(t))
	id := addSSHInstance(t, "prod", database.JSONB{
		"ssh_hosts":              []interface{}{hostEntry("web-1", server, nil)},
		"ssh_known_hosts_policy": "ignore",
	})
	var logged strings.Builder
	tool := NewSSHTool(log.New(&logged, "", 0))
	wantOK(t, "first contact", run(t, tool, id), "web-1")
	server.setKeys(ed25519Signer(t))
	wantOK(t, "changed key", run(t, tool, id), "web-1")
	if got := storedHostKeys(t, id); len(got) != 0 {
		t.Errorf("stored keys = %v", got)
	}
	if n := strings.Count(logged.String(), "host key of "+server.addr()+" not checked"); n != 2 {
		t.Errorf("want 2 warnings in the log, got %d: %s", n, logged.String())
	}
}

func TestHostKey_ConcurrentFirstContact(t *testing.T) {
	newHostKeyDB(t)
	key := ed25519Signer(t)
	server := startHostKeyServer(t, key)
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{hostEntry("web-1", server, nil)}})
	tool := newHostKeyTool()

	outs := make([]string, 8)
	var wg sync.WaitGroup
	for i := range outs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := tool.ExecuteCommand(context.Background(), "inc-"+strconv.Itoa(i), "uptime", nil, &id)
			if err != nil {
				out = err.Error()
			}
			outs[i] = out
		}()
	}
	wg.Wait()
	for i, out := range outs {
		if !strings.Contains(out, `"succeeded":1`) {
			t.Errorf("run %d failed: %s", i, out)
		}
	}
	if got := storedHostKeys(t, id); len(got) != 1 || got[server.addr()] != fingerprint(key) {
		t.Errorf("stored keys = %v", got)
	}

	// Two connections saw no key and then two different ones: the first key
	// that was stored wins and the other connection is refused.
	config := &SSHConfig{InstanceID: id, KnownHostsPolicy: hostKeyPolicyAutoAdd}
	other := ed25519Signer(t)
	if err := tool.verifyHostKey(context.Background(), config, "new-host:22", nil, key.PublicKey()); err != nil {
		t.Fatal(err)
	}
	err := tool.verifyHostKey(context.Background(), config, "new-host:22", nil, other.PublicKey())
	if err == nil || !strings.Contains(err.Error(), "has CHANGED") {
		t.Errorf("the second key must be refused, got %v", err)
	}
}

// The gateway asks for the known key type first, so a server that gets an
// additional host key does not look like a changed server.
func TestHostKey_AdditionalKeyType(t *testing.T) {
	newHostKeyDB(t)
	known := ed25519Signer(t)
	server := startHostKeyServer(t, known)
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{hostEntry("web-1", server, nil)}})
	tool := newHostKeyTool()
	wantOK(t, "first contact", run(t, tool, id), "web-1")
	server.setKeys(ecdsaSigner(t), known)
	wantOK(t, "additional key", run(t, tool, id), "web-1")
	// Only another key type is left: this is a change, with the full error.
	server.setKeys(ecdsaSigner(t))
	wantError(t, "other key type", run(t, tool, id)["web-1"], "has CHANGED", fingerprint(known), "ecdsa-sha2-nistp256")
}

func TestHostKey_RenewedCertificate(t *testing.T) {
	newHostKeyDB(t)
	ca, hostKey := ed25519Signer(t), ed25519Signer(t)
	certify := func(key ssh.Signer) ssh.Signer {
		cert := &ssh.Certificate{Key: key.PublicKey(), CertType: ssh.HostCert, ValidBefore: ssh.CertTimeInfinity}
		if err := cert.SignCert(rand.Reader, ca); err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewCertSigner(cert, key)
		if err != nil {
			t.Fatal(err)
		}
		return signer
	}
	server := startHostKeyServer(t, certify(hostKey))
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{hostEntry("web-1", server, nil)}})
	tool := newHostKeyTool()

	wantOK(t, "first contact", run(t, tool, id), "web-1")
	if got := storedHostKeys(t, id)[server.addr()]; got != fingerprint(hostKey) {
		t.Fatalf("stored %s, want the key in the certificate %s", got, fingerprint(hostKey))
	}
	server.setKeys(certify(hostKey))
	wantOK(t, "renewed certificate", run(t, tool, id), "web-1")
	server.setKeys(certify(ed25519Signer(t)))
	wantError(t, "certificate for another key", run(t, tool, id)["web-1"], "has CHANGED")
}

// Without the table (gateway newer than the API) nothing is sent anywhere.
func TestHostKey_DatabaseErrorRefuses(t *testing.T) {
	newHostKeyDB(t)
	server := startHostKeyServer(t, ed25519Signer(t))
	id := addSSHInstance(t, "prod", database.JSONB{"ssh_hosts": []interface{}{hostEntry("web-1", server, nil)}})
	if err := database.DB.Migrator().DropTable(&database.SSHHostKey{}); err != nil {
		t.Fatal(err)
	}
	wantError(t, "no table", run(t, newHostKeyTool(), id)["web-1"], "cannot read the stored host key of "+server.addr())
	if conns, _, _ := server.counts(); conns != 0 {
		t.Errorf("server got %d connections", conns)
	}
}

func TestParseAcceptedHostKeys(t *testing.T) {
	got := parseAcceptedHostKeys("# comment\n\nDB.example:22  SHA256:a \n db.example:22 SHA256:b\n10.0.0.5:22 via Bastion:22 SHA256:c\nSHA256:d\nweb:22 MD5:e\n", log.New(io.Discard, "", 0))
	if len(got) != 2 || strings.Join(got["db.example:22"], ",") != "SHA256:a,SHA256:b" || strings.Join(got["10.0.0.5:22 via bastion:22"], ",") != "SHA256:c" {
		t.Errorf("got %v", got)
	}
	if name := hostKeyName("10.0.0.5:22", "Bastion:22"); name != "10.0.0.5:22 via bastion:22" {
		t.Errorf("hostKeyName = %q", name)
	}
}
