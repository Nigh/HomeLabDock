package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
	"github.com/gorilla/websocket"
)

func TestOpenSSHAndSCPThroughLabctlDial(t *testing.T) {
	for _, binary := range []string{"docker", "ssh", "scp", "ssh-keygen", "ssh-keyscan", "go"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s is not installed", binary)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		t.Skipf("Docker daemon is unavailable: %s", strings.TrimSpace(string(output)))
	}
	work := t.TempDir()
	privateKey := filepath.Join(work, "id_ed25519")
	if output, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", privateKey).CombinedOutput(); err != nil {
		t.Fatalf("generate test SSH key: %v: %s", err, output)
	}
	publicKey, err := os.ReadFile(privateKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(work, "authorized_keys"), publicKey, 0600); err != nil {
		t.Fatal(err)
	}
	dockerfile := `FROM alpine:3.22
RUN apk add --no-cache openssh-server openssh-client rsync \
 && adduser -D -s /bin/sh ops \
 && echo 'ops:integration-test-only' | chpasswd \
 && mkdir -p /run/sshd /home/ops/.ssh /home/ops/upload \
 && ssh-keygen -A \
 && printf '\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPubkeyAuthentication yes\nAllowUsers ops\nLogLevel DEBUG1\n' >> /etc/ssh/sshd_config
COPY authorized_keys /home/ops/.ssh/authorized_keys
RUN chmod 700 /home/ops/.ssh \
 && chmod 600 /home/ops/.ssh/authorized_keys \
 && chown -R ops:ops /home/ops
CMD ["/usr/sbin/sshd", "-D", "-e"]
`
	if err = os.WriteFile(filepath.Join(work, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		t.Fatal(err)
	}
	image := fmt.Sprintf("homelabdock-sshd-test:%d", time.Now().UnixNano())
	if output, buildErr := exec.CommandContext(ctx, "docker", "build", "-t", image, work).CombinedOutput(); buildErr != nil {
		t.Fatalf("build SSH endpoint: %v: %s", buildErr, output)
	}
	defer exec.Command("docker", "image", "rm", "-f", image).Run()
	container := fmt.Sprintf("homelabdock-sshd-test-%d", time.Now().UnixNano())
	if output, err := exec.CommandContext(ctx, "docker", "run", "-d", "--rm", "--name", container, "-p", "127.0.0.1::22", image).CombinedOutput(); err != nil {
		t.Fatalf("start SSH endpoint: %v: %s", err, output)
	}
	defer exec.Command("docker", "rm", "-f", container).Run()
	portText := ""
	waitFor(t, 20*time.Second, func() bool {
		output, portErr := exec.CommandContext(ctx, "docker", "port", container, "22/tcp").Output()
		if portErr != nil {
			return false
		}
		_, portText, portErr = net.SplitHostPort(strings.TrimSpace(string(output)))
		return portErr == nil && portText != ""
	})
	knownHosts := filepath.Join(work, "known_hosts")
	clientKnownHosts := filepath.Join(work, "client_known_hosts")
	var sshHostKey string
	waitFor(t, 20*time.Second, func() bool {
		output, scanErr := exec.CommandContext(ctx, "ssh-keyscan", "-T", "1", "-t", "ed25519", "-p", portText, "127.0.0.1").CombinedOutput()
		if scanErr != nil {
			return false
		}
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && !strings.HasPrefix(fields[0], "#") {
				sshHostKey = strings.Join(fields[1:], " ")
				if writeErr := os.WriteFile(knownHosts, []byte("ssh-node "+sshHostKey+"\nssh-node-2 "+sshHostKey+"\n"), 0600); writeErr != nil {
					t.Fatal(writeErr)
				}
				return true
			}
		}
		return false
	})
	if err = os.WriteFile(clientKnownHosts, []byte("[127.0.0.1]:"+portText+" "+sshHostKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	adminToken := strings.Repeat("s", 40)
	app, err := New(filepath.Join(work, "server-data"), adminToken, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	port := net.JoinHostPort("127.0.0.1", portText)
	nodeNames := []string{"ssh-node", "ssh-node-2"}
	stops := make([]context.CancelFunc, 0, len(nodeNames))
	dones := make([]chan error, 0, len(nodeNames))
	for i, name := range nodeNames {
		enrollment, enrollErr := app.hub.CreateEnrollment(name)
		if enrollErr != nil {
			t.Fatal(enrollErr)
		}
		agent, clientErr := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: name, SSH: port, SSHKnownHosts: clientKnownHosts, SSHIdentity: privateKey, DataDir: filepath.Join(work, fmt.Sprintf("client-data-%d", i)), Token: enrollment}, nilLogger())
		if clientErr != nil {
			t.Fatal(clientErr)
		}
		clientCtx, stopClient := context.WithCancel(ctx)
		done := make(chan error, 1)
		stops = append(stops, stopClient)
		dones = append(dones, done)
		go func() { done <- agent.Run(clientCtx) }()
	}
	defer func() {
		for _, stopClient := range stops {
			stopClient()
		}
		for _, done := range dones {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("Client did not stop after cancellation")
			}
		}
	}()
	waitFor(t, 15*time.Second, func() bool {
		nodes, nodesErr := app.hub.Nodes()
		if nodesErr != nil || len(nodes) != len(nodeNames) {
			return false
		}
		for _, node := range nodes {
			if !node.Connected {
				return false
			}
		}
		return true
	})
	nodeIDs := make(map[string]string, len(nodeNames))
	nodes, nodesErr := app.hub.Nodes()
	if nodesErr != nil {
		t.Fatal(nodesErr)
	}
	for _, node := range nodes {
		nodeIDs[node.Name] = node.ID
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	labctl := filepath.Join(work, "labctl")
	build := exec.CommandContext(ctx, "go", "build", "-o", labctl, "./cmd/labctl")
	build.Dir = repoRoot
	if output, buildErr := build.CombinedOutput(); buildErr != nil {
		t.Fatalf("build labctl: %v: %s", buildErr, output)
	}
	sshOptions := func(node string) []string {
		return []string{"-F", "/dev/null", "-p", portText, "-i", privateKey, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + knownHosts, "-o", "HostKeyAlias=" + node, "-o", "ProxyCommand=" + labctl + " dial " + node + " %p"}
	}
	sshEnv := append(os.Environ(), "HOMELABDOCK_SERVER="+origin.URL, "HOMELABDOCK_ADMIN_TOKEN="+adminToken)
	for _, name := range nodeNames {
		ssh := exec.CommandContext(ctx, "ssh", append(sshOptions(name), "ops@"+name, "printf 'tunnel-ssh-ok'")...)
		ssh.Dir = repoRoot
		ssh.Env = sshEnv
		output, sshErr := ssh.CombinedOutput()
		if sshErr != nil || string(output) != "tunnel-ssh-ok" {
			serverLog, _ := exec.Command("docker", "logs", container).CombinedOutput()
			t.Fatalf("SSH through %s ProxyCommand: %v: %s\nsshd: %s", name, sshErr, output, serverLog)
		}
	}
	terminalURL := wsURL(t, origin.URL+"/api/nodes/"+nodeIDs["ssh-node"]+"/terminal?user=ops")
	terminalConn, _, err := websocket.DefaultDialer.Dial(terminalURL, authHeader(adminToken))
	if err != nil {
		t.Fatalf("open authenticated browser terminal: %v", err)
	}
	defer terminalConn.Close()
	terminalConn.SetReadDeadline(time.Now().Add(20 * time.Second))
	if err = terminalConn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":100,"rows":30}`)); err != nil {
		t.Fatal(err)
	}
	if err = terminalConn.WriteMessage(websocket.BinaryMessage, []byte("printf '\\nBROWSER_TERMINAL_OK\\n'\r")); err != nil {
		t.Fatal(err)
	}
	var terminalOutput bytes.Buffer
	for !bytes.Contains(terminalOutput.Bytes(), []byte("BROWSER_TERMINAL_OK")) {
		messageType, message, readErr := terminalConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read browser terminal output: %v; received %q", readErr, terminalOutput.String())
		}
		if messageType == websocket.BinaryMessage {
			_, _ = terminalOutput.Write(message)
		} else {
			t.Fatalf("browser terminal reported: %s", message)
		}
	}
	_ = terminalConn.Close()
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/audit?limit=20", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		response, requestErr := http.DefaultClient.Do(req)
		if requestErr != nil {
			return false
		}
		defer response.Body.Close()
		var audit struct {
			Events []struct {
				Action string `json:"action"`
			} `json:"events"`
		}
		if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&audit) != nil {
			return false
		}
		opened, closed := false, false
		for _, event := range audit.Events {
			opened = opened || event.Action == "ssh.terminal.opened"
			closed = closed || event.Action == "ssh.terminal.closed"
		}
		return opened && closed
	})
	if err = os.WriteFile(clientKnownHosts, []byte("ssh-node-2 "+sshHostKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	terminalURL = wsURL(t, origin.URL+"/api/nodes/"+nodeIDs["ssh-node"]+"/terminal?user=ops")
	terminalConn, _, err = websocket.DefaultDialer.Dial(terminalURL, authHeader(adminToken))
	if err != nil {
		t.Fatalf("open terminal for unknown-host-key check: %v", err)
	}
	terminalConn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var rejectedOutput bytes.Buffer
	for !bytes.Contains(rejectedOutput.Bytes(), []byte("Host key verification failed")) {
		messageType, message, readErr := terminalConn.ReadMessage()
		if readErr != nil {
			break
		}
		if messageType == websocket.BinaryMessage {
			_, _ = rejectedOutput.Write(message)
		}
	}
	_ = terminalConn.Close()
	if !bytes.Contains(rejectedOutput.Bytes(), []byte("Host key verification failed")) {
		t.Fatalf("SSH accepted or failed to report an unverified host key: %q", rejectedOutput.String())
	}

	localFile := filepath.Join(work, "transfer.txt")
	want := []byte("SCP transfer through the HomeLabDock tunnel\n")
	if err = os.WriteFile(localFile, want, 0600); err != nil {
		t.Fatal(err)
	}
	scpArgs := []string{"-F", "/dev/null", "-P", portText, "-i", privateKey, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + knownHosts, "-o", "HostKeyAlias=ssh-node", "-o", "ProxyCommand=" + labctl + " dial ssh-node %p", localFile, "ops@ssh-node:/home/ops/upload/transfer.txt"}
	scp := exec.CommandContext(ctx, "scp", scpArgs...)
	scp.Dir = repoRoot
	scp.Env = sshEnv
	output, err := scp.CombinedOutput()
	if err != nil {
		t.Fatalf("SCP upload through ProxyCommand: %v: %s", err, output)
	}
	remoteCopy := filepath.Join(work, "downloaded.txt")
	downloadArgs := []string{"-F", "/dev/null", "-P", portText, "-i", privateKey, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + knownHosts, "-o", "HostKeyAlias=ssh-node", "-o", "ProxyCommand=" + labctl + " dial ssh-node %p", "ops@ssh-node:/home/ops/upload/transfer.txt", remoteCopy}
	download := exec.CommandContext(ctx, "scp", downloadArgs...)
	download.Dir = repoRoot
	download.Env = sshEnv
	if output, err = download.CombinedOutput(); err != nil {
		t.Fatalf("SCP download through ProxyCommand: %v: %s", err, output)
	}
	got, err := os.ReadFile(remoteCopy)
	if err != nil || string(got) != string(want) {
		t.Fatalf("SCP round trip mismatch: got %q err=%v", got, err)
	}
	if rsync, lookupErr := exec.LookPath("rsync"); lookupErr == nil {
		rsh := fmt.Sprintf("ssh -F /dev/null -p %s -i %s -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%s -o HostKeyAlias=ssh-node -o 'ProxyCommand=%s dial ssh-node %%p'", portText, privateKey, knownHosts, labctl)
		rsyncPath := "/home/ops/upload/rsync-transfer.txt"
		rsyncUpload := exec.CommandContext(ctx, rsync, "-a", "-e", rsh, localFile, "ops@ssh-node:"+rsyncPath)
		rsyncUpload.Env = sshEnv
		if output, err = rsyncUpload.CombinedOutput(); err != nil {
			t.Fatalf("rsync upload through ProxyCommand: %v: %s", err, output)
		}
		rsyncCopy := filepath.Join(work, "rsync-downloaded.txt")
		rsyncDownload := exec.CommandContext(ctx, rsync, "-a", "-e", rsh, "ops@ssh-node:"+rsyncPath, rsyncCopy)
		rsyncDownload.Env = sshEnv
		if output, err = rsyncDownload.CombinedOutput(); err != nil {
			t.Fatalf("rsync download through ProxyCommand: %v: %s", err, output)
		}
		got, err = os.ReadFile(rsyncCopy)
		if err != nil || string(got) != string(want) {
			t.Fatalf("rsync round trip mismatch: got %q err=%v", got, err)
		}
	} else {
		t.Log("rsync integration skipped: rsync is not installed")
	}
}
