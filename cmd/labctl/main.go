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
	case "ssh-config":
		sshConfig(os.Args[2:])
	case "generate-token":
		generateToken()
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1])
		usage()
		os.Exit(2)
	}
}
func usage() {
	fmt.Fprintln(os.Stderr, "labctl — HomeLabDock operator utility\n\nUsage:\n  labctl dial <node> <port>       bridge stdin/stdout to SSH over HomeLabDock\n  labctl hosts [--json]           list enrolled nodes\n  labctl ssh-config [--user USER] print OpenSSH ProxyCommand aliases\n  labctl generate-token           generate a strong administrator token\n\nSet HOMELABDOCK_SERVER and HOMELABDOCK_ADMIN_TOKEN for server commands.")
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
	v := os.Getenv("HOMELABDOCK_ADMIN_TOKEN")
	if v == "" {
		fmt.Fprintln(os.Stderr, "HOMELABDOCK_ADMIN_TOKEN is required")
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
	done := make(chan error, 2)
	go func() {
		_, e := io.Copy(stream, os.Stdin)
		_ = stream.CloseWrite()
		done <- e
	}()
	go func() { _, e := io.Copy(os.Stdout, stream); done <- e }()
	<-done
	_ = stream.Close()
	<-done
}
func hosts(args []string) {
	fs := flag.NewFlagSet("hosts", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(args)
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
	var result struct {
		Schema int `json:"schema_version"`
		Nodes  []struct {
			Name      string    `json:"name"`
			Connected bool      `json:"connected"`
			LastSeen  time.Time `json:"last_seen"`
		} `json:"nodes"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return
	}
	for _, n := range result.Nodes {
		state := "offline"
		if n.Connected {
			state = "online"
		}
		fmt.Printf("%-24s %-8s last seen %s\n", n.Name, state, n.LastSeen.Format(time.RFC3339))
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
