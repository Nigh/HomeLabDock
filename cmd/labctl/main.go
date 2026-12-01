package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Nigh/HomeLabDock/internal/secrets"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
	"github.com/gorilla/websocket"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "dial":
		dial(os.Args[2:])
	case "hosts":
		hosts(os.Args[2:])
	case "services":
		operatorServices(os.Args[2:])
	case "service":
		operatorService(os.Args[2:])
	case "refresh":
		refresh(os.Args[2:])
	case "status":
		operatorStatus(os.Args[2:], false)
	case "topology":
		operatorStatus(os.Args[2:], true)
	case "inventory":
		offlineInventory(os.Args[2:])
	case "logs":
		queryLogs(os.Args[2:])
	case "sync":
		gitSync(os.Args[2:])
	case "ssh-config":
		sshConfig(os.Args[2:])
	case "generate-token":
		generateToken()
	case "secrets":
		manageSecrets(os.Args[2:])
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1])
		usage()
		os.Exit(2)
	}
}
func usage() {
	fmt.Fprintln(os.Stderr, "labctl — HomeLabDock operator utility\n\nUsage:\n  labctl dial <node> <port>                    bridge stdin/stdout to SSH over HomeLabDock\n  labctl hosts [--json]                        list enrolled nodes\n  labctl hosts --offline --path DIR            list hosts from the latest saved snapshot\n  labctl status [--json]                       show current hosts, services, and health\n  labctl status --offline --path DIR           read the latest saved status snapshot\n  labctl services [--host HOST] [--json]       list declared and observed services\n  labctl services --offline --path DIR         list services from the latest snapshot\n  labctl service [--json] <id>                 inspect a declared service and its health\n  labctl service --offline --path DIR <id>      inspect a service from the latest snapshot\n  labctl topology [--json]                     show declared services and connections\n  labctl topology --offline --path DIR         show the latest saved topology snapshot\n  labctl inventory [--path DIR] [--json]       inspect declared inventory without the Server\n  labctl logs [options]                        search indexed log records\n  labctl sync status [--json] | run            inspect or trigger infrastructure Git sync\n  labctl ssh-config [--user USER]              print OpenSSH ProxyCommand aliases\n  labctl refresh [--json] <node>               request immediate host and service observations\n  labctl generate-token                        generate a strong administrator token\n  labctl secrets init|status [--data-dir DIR] [--workspace DIR] [--import FILE]\n  labctl secrets export --output FILE [--data-dir DIR] [--workspace DIR]\n                                               manage and back up the SOPS age identity")
	fmt.Fprintln(os.Stderr, "\nHOMELABDOCK_SERVER and HOMELABDOCK_ADMIN_TOKEN (or HOMELABDOCK_ADMIN_TOKEN_FILE) are required for online server commands.")
}

func manageSecrets(args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("secrets", flag.ExitOnError)
	dataDir := fs.String("data-dir", envOr("HOMELABDOCK_DATA_DIR", "/data"), "persistent HomeLabDock data directory")
	workspace := fs.String("workspace", "", "infrastructure Git workspace; defaults to DATA_DIR/workspace")
	importPath := fs.String("import", "", "existing age identity file to import")
	outputPath := fs.String("output", "", "new protected path outside the data directory and Git workspace")
	_ = fs.Parse(args[1:])
	if *workspace == "" {
		*workspace = *dataDir + "/workspace"
	}
	var status secrets.Status
	var err error
	switch args[0] {
	case "init":
		status, err = secrets.Init(*dataDir, *workspace, *importPath)
	case "status":
		status, err = secrets.Inspect(*dataDir, *workspace)
	case "export":
		err = secrets.Export(*dataDir, *workspace, *outputPath)
		if err == nil {
			fmt.Fprintf(os.Stdout, "Age identity exported with mode 0600 to %s. Store it in an independent protected backup.\n", *outputPath)
			return
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: labctl secrets init|status [options] | export --output FILE [options]")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if !status.Configured {
		fmt.Fprintln(os.Stdout, "SOPS age identity is not configured")
		return
	}
	fmt.Fprintf(os.Stdout, "SOPS age identity ready. Public recipient: %s\nIdentity path: %s\nBack up the identity separately from Git.\n", status.Recipient, status.IdentityPath)
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func serverURL() string {
	v := os.Getenv("HOMELABDOCK_SERVER")
	if v == "" {
		fmt.Fprintln(os.Stderr, "HOMELABDOCK_SERVER is required")
		os.Exit(2)
	}
	return v
}
func adminToken() string {
	v, err := resolveAdminToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	return v
}
func dial(args []string) {
	if len(args) != 2 {
		usage()
		os.Exit(2)
	}
	p, err := strconv.ParseUint(args[1], 10, 16)
	if err != nil || p == 0 {
		fmt.Fprintln(os.Stderr, "invalid port")
		os.Exit(2)
	}
	u, err := url.Parse(serverURL())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else if u.Scheme == "http" {
		u.Scheme = "ws"
	} else {
		fmt.Fprintln(os.Stderr, "server URL must use http or https")
		os.Exit(2)
	}
	q := u.Query()
	q.Set("node", args[0])
	q.Set("port", strconv.FormatUint(p, 10))
	u.Path = strings.TrimRight(u.Path, "/") + "/api/dial"
	u.RawQuery = q.Encode()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(h)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, u.String(), h)
	if err != nil {
		if resp != nil {
			fmt.Fprintf(os.Stderr, "dial failed: %s\n", resp.Status)
			_ = resp.Body.Close()
		} else {
			fmt.Fprintln(os.Stderr, "dial failed:", err)
		}
		os.Exit(1)
	}
	stream := tunnel.NewMessageConn(conn)
	type copyResult struct {
		input bool
		err   error
	}
	done := make(chan copyResult, 2)
	go func() {
		_, e := io.Copy(stream, os.Stdin)
		if closeErr := stream.CloseWrite(); e == nil {
			e = closeErr
		}
		done <- copyResult{input: true, err: e}
	}()
	go func() {
		_, e := io.Copy(os.Stdout, stream)
		done <- copyResult{err: e}
	}()
	for range 2 {
		result := <-done
		if !result.input {
			_ = os.Stdout.Close()
		}
		if result.err != nil {
			_ = stream.Close()
			_ = os.Stdout.Close()
			fmt.Fprintln(os.Stderr, "dial stream ended:", result.err)
			os.Exit(1)
		}
	}
	_ = stream.Close()
}
func hosts(args []string) {
	fs := flag.NewFlagSet("hosts", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	offline := fs.Bool("offline", false, "read the latest snapshot without the Server")
	path := fs.String("path", ".", "infrastructure repository path (with --offline)")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: labctl hosts [--json] [--offline --path DIR]")
		os.Exit(2)
	}
	if *offline {
		status, err := loadOperatorStatus(true, *path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		result := hostListFromStatus(status)
		if *asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(result)
			return
		}
		_, _ = io.WriteString(os.Stdout, formatHostList(result))
		return
	}
	if *path != "." {
		fmt.Fprintln(os.Stderr, "--path requires --offline")
		os.Exit(2)
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(serverURL(), "/")+"/api/nodes", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(req.Header)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "server returned", resp.Status)
		os.Exit(1)
	}
	var result hostListResponse
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return
	}
	_, _ = io.WriteString(os.Stdout, formatHostList(result))
}
func queryLogs(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	host := fs.String("host", "", "filter by host name")
	service := fs.String("service", "", "filter by service")
	query := fs.String("q", "", "search message or source")
	sinceText := fs.String("since", "1h", "time window such as 30m or 24h")
	limit := fs.Int("limit", 100, "maximum records (1-500)")
	offset := fs.Int("offset", 0, "pagination offset")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(args)
	duration, err := time.ParseDuration(*sinceText)
	if err != nil || duration <= 0 || duration > 30*24*time.Hour {
		fmt.Fprintln(os.Stderr, "--since must be a duration up to 30 days")
		os.Exit(2)
	}
	if *limit < 1 || *limit > 500 || *offset < 0 {
		fmt.Fprintln(os.Stderr, "--limit must be 1-500 and --offset must be non-negative")
		os.Exit(2)
	}
	endpoint, err := url.Parse(strings.TrimRight(serverURL(), "/") + "/api/logs")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	params := endpoint.Query()
	params.Set("since", time.Now().Add(-duration).UTC().Format(time.RFC3339))
	params.Set("limit", strconv.Itoa(*limit))
	params.Set("offset", strconv.Itoa(*offset))
	params.Set("host", *host)
	params.Set("service", *service)
	params.Set("q", *query)
	endpoint.RawQuery = params.Encode()
	req, _ := http.NewRequest(http.MethodGet, endpoint.String(), nil)
	req.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(req.Header)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "server returned", resp.Status)
		os.Exit(1)
	}
	var result struct {
		Schema int `json:"schema_version"`
		Logs   []struct {
			ID        string    `json:"id"`
			Timestamp time.Time `json:"timestamp"`
			Host      string    `json:"host"`
			Service   string    `json:"service"`
			Severity  string    `json:"severity"`
			Message   string    `json:"message"`
		} `json:"logs"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return
	}
	for _, entry := range result.Logs {
		fmt.Printf("%s %-18s %-20s %-8s %q\n", entry.Timestamp.Format(time.RFC3339), entry.Host, entry.Service, entry.Severity, entry.Message)
	}
}

func sshConfig(args []string) {
	fs := flag.NewFlagSet("ssh-config", flag.ExitOnError)
	user := fs.String("user", "ops", "SSH user")
	_ = fs.Parse(args)
	req, _ := http.NewRequest(http.MethodGet, strings.TrimRight(serverURL(), "/")+"/api/nodes", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(req.Header)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		fmt.Fprintln(os.Stderr, "server returned", resp.Status)
		os.Exit(1)
	}
	var d struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&d); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, n := range d.Nodes {
		fmt.Printf("Host %s\n    HostName %s\n    User %s\n    ProxyCommand labctl dial %%h %%p\n    HostKeyAlias %s\n    StrictHostKeyChecking yes\n\n", n.Name, n.Name, *user, n.Name)
	}
}

func accessHeaders(h http.Header) {
	if id := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_ID"); id != "" {
		h.Set("CF-Access-Client-Id", id)
	}
	if secret := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_SECRET"); secret != "" {
		h.Set("CF-Access-Client-Secret", secret)
	}
}

func generateToken() {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		fmt.Fprintln(os.Stderr, "generate token:", err)
		os.Exit(1)
	}
	fmt.Println(hex.EncodeToString(b))
}

func gitSync(args []string) {
	if len(args) < 1 || len(args) > 2 || args[0] != "status" && args[0] != "run" || len(args) == 2 && (args[0] != "status" || args[1] != "--json") {
		fmt.Fprintln(os.Stderr, "usage: labctl sync status|run")
		os.Exit(2)
	}
	method, path := http.MethodGet, "/api/git/status"
	if args[0] == "run" {
		method, path = http.MethodPost, "/api/git/sync"
	}
	req, err := http.NewRequest(method, strings.TrimRight(serverURL(), "/")+path, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(req.Header)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		fmt.Fprintln(os.Stderr, strings.TrimSpace(string(body)))
		os.Exit(1)
	}
	if args[0] == "run" {
		fmt.Fprintln(os.Stdout, "Git synchronization started")
		return
	}
	var status struct {
		Remote         string    `json:"remote"`
		Branch         string    `json:"branch"`
		Local          string    `json:"local_revision"`
		RemoteRevision string    `json:"remote_revision"`
		LastFetch      time.Time `json:"last_fetch"`
		LastPush       time.Time `json:"last_push"`
		Pending        bool      `json:"pending_changes"`
		Conflict       bool      `json:"conflict"`
		Syncing        bool      `json:"syncing"`
		Error          string    `json:"error"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&status); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(args) == 2 && args[1] == "--json" {
		_ = json.NewEncoder(os.Stdout).Encode(status)
		return
	}
	fmt.Printf("remote: %s\nbranch: %s\nlocal: %s\nremote revision: %s\npending: %t\nconflict: %t\nsyncing: %t\n", status.Remote, status.Branch, status.Local, status.RemoteRevision, status.Pending, status.Conflict, status.Syncing)
	if status.Error != "" {
		fmt.Fprintln(os.Stderr, "last error:", status.Error)
	}
}

func refresh(args []string) {
	fs := flag.NewFlagSet("refresh", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: labctl refresh [--json] <node>")
		os.Exit(2)
	}
	nodeName := fs.Arg(0)
	base := strings.TrimRight(serverURL(), "/")
	request, _ := http.NewRequest(http.MethodGet, base+"/api/nodes", nil)
	request.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(request.Header)
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var nodes struct {
		Nodes []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Connected bool   `json:"connected"`
		} `json:"nodes"`
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&nodes)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || err != nil {
		fmt.Fprintln(os.Stderr, "could not list nodes:", response.Status)
		os.Exit(1)
	}
	var nodeID string
	for _, node := range nodes.Nodes {
		if node.Name == nodeName {
			if !node.Connected {
				fmt.Fprintf(os.Stderr, "node %q is offline\n", nodeName)
				os.Exit(1)
			}
			nodeID = node.ID
			break
		}
	}
	if nodeID == "" {
		fmt.Fprintf(os.Stderr, "unknown node %q\n", nodeName)
		os.Exit(1)
	}
	endpoint := base + "/api/nodes/" + url.PathEscape(nodeID) + "/refresh"
	request, _ = http.NewRequest(http.MethodPost, endpoint, nil)
	request.Header.Set("Authorization", "Bearer "+adminToken())
	accessHeaders(request.Header)
	response, err = (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		fmt.Fprintf(os.Stderr, "refresh request failed: %s: %s\n", response.Status, strings.TrimSpace(string(message)))
		os.Exit(1)
	}
	var result struct {
		Schema int       `json:"schema_version"`
		NodeID string    `json:"node_id"`
		Status string    `json:"status"`
		At     time.Time `json:"requested_at"`
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&result); err != nil {
		fmt.Fprintln(os.Stderr, "invalid refresh response:", err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return
	}
	fmt.Fprintf(os.Stdout, "Observation refresh accepted for %s at %s; use labctl status to inspect updated data.\n", nodeName, result.At.Format(time.RFC3339))
}
