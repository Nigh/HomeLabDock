package discovery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	maxProcNetBytes = 1 << 20
	maxProcNetRows  = 4096
	maxNetRecords   = 512
	// shortcut: process attribution stops at these bounds; raise them only after measuring larger procfs hosts.
	maxSocketPIDs   = 4096
	maxSocketFDs    = 8192
	maxSocketOwners = 8
)

type NetworkConnection struct {
	ID            string   `json:"id"`
	Protocol      string   `json:"protocol"`
	LocalAddress  string   `json:"local_address"`
	LocalPort     int      `json:"local_port"`
	RemoteAddress string   `json:"remote_address,omitempty"`
	RemotePort    int      `json:"remote_port,omitempty"`
	State         string   `json:"state"`
	Count         int      `json:"count"`
	Processes     []string `json:"processes,omitempty"`
	inode         string
}

type Network struct{ procRoot string }

func NewNetwork(procRoot string) *Network { return &Network{procRoot: procRoot} }

func (n *Network) Collect(ctx context.Context) (Snapshot, error) {
	root := n.procRoot
	if root == "" {
		root = "/proc"
	}
	at := time.Now().UTC()
	all := make([]NetworkConnection, 0)
	available := 0
	for _, source := range []struct{ name, protocol string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		path := filepath.Join(root, "net", source.name)
		file, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Snapshot{}, fmt.Errorf("open proc network table %s: %w", source.name, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxProcNetBytes+1))
		closeErr := file.Close()
		if readErr != nil {
			return Snapshot{}, readErr
		}
		if closeErr != nil {
			return Snapshot{}, closeErr
		}
		if len(data) > maxProcNetBytes {
			return Snapshot{}, fmt.Errorf("proc network table %s exceeds 1 MiB", source.name)
		}
		available++
		rows, err := parseProcNet(data, source.protocol, strings.HasSuffix(source.name, "6"))
		if err != nil {
			return Snapshot{}, fmt.Errorf("parse proc network table %s: %w", source.name, err)
		}
		all = append(all, rows...)
	}
	if available == 0 {
		return Snapshot{}, errors.New("no proc network tables are available")
	}
	attributeSocketProcesses(ctx, root, all)
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	connections, truncated := aggregateNetwork(all)
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Connections: connections, NetworkTruncated: truncated}, nil
}

func parseProcNet(data []byte, protocol string, ipv6 bool) ([]NetworkConnection, error) {
	if protocol != "tcp" && protocol != "udp" {
		return nil, errors.New("unsupported proc network protocol")
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 4096), 8192)
	rows := make([]NetworkConnection, 0)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		if lineNumber == 1 {
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			return nil, fmt.Errorf("line %d has fewer than four fields", lineNumber)
		}
		localAddress, localPort, err := parseProcAddress(fields[1], ipv6)
		if err != nil {
			return nil, fmt.Errorf("line %d local endpoint: %w", lineNumber, err)
		}
		remoteAddress, remotePort, err := parseProcAddress(fields[2], ipv6)
		if err != nil {
			return nil, fmt.Errorf("line %d remote endpoint: %w", lineNumber, err)
		}
		state, err := parseProcState(protocol, fields[3], remoteAddress, remotePort)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNumber, err)
		}
		if state == "closed" {
			continue
		}
		connection := NetworkConnection{Protocol: protocol, LocalAddress: localAddress, LocalPort: localPort, State: state, Count: 1}
		if len(fields) > 9 {
			if _, err := strconv.ParseUint(fields[9], 10, 64); err == nil && fields[9] != "0" {
				connection.inode = fields[9]
			}
		}
		if state != "listen" && state != "bound" {
			connection.RemoteAddress, connection.RemotePort = remoteAddress, remotePort
		}
		rows = append(rows, connection)
		if len(rows) > maxProcNetRows {
			return nil, errors.New("proc network table exceeds 4096 active rows")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func parseProcAddress(value string, ipv6 bool) (string, int, error) {
	address, portText, ok := strings.Cut(value, ":")
	if !ok || strings.Contains(portText, ":") || len(address) != 8 && len(address) != 32 {
		return "", 0, errors.New("invalid endpoint encoding")
	}
	decoded, err := hex.DecodeString(address)
	if err != nil || ipv6 != (len(decoded) == net.IPv6len) || !ipv6 && len(decoded) != net.IPv4len {
		return "", 0, errors.New("invalid endpoint address")
	}
	if ipv6 {
		for i := 0; i < len(decoded); i += 4 {
			decoded[i], decoded[i+3] = decoded[i+3], decoded[i]
			decoded[i+1], decoded[i+2] = decoded[i+2], decoded[i+1]
		}
	} else {
		decoded[0], decoded[3] = decoded[3], decoded[0]
		decoded[1], decoded[2] = decoded[2], decoded[1]
	}
	port, err := strconv.ParseUint(portText, 16, 16)
	if err != nil {
		return "", 0, errors.New("invalid endpoint port")
	}
	return net.IP(decoded).String(), int(port), nil
}

func parseProcState(protocol, state, remoteAddress string, remotePort int) (string, error) {
	if protocol == "udp" {
		if remoteAddress == "0.0.0.0" || remoteAddress == "::" || remotePort == 0 {
			return "bound", nil
		}
		return "connected", nil
	}
	switch strings.ToUpper(state) {
	case "01":
		return "established", nil
	case "02":
		return "syn_sent", nil
	case "03":
		return "syn_received", nil
	case "04":
		return "fin_wait_1", nil
	case "05":
		return "fin_wait_2", nil
	case "06":
		return "time_wait", nil
	case "07":
		return "closed", nil
	case "08":
		return "close_wait", nil
	case "09":
		return "last_ack", nil
	case "0A":
		return "listen", nil
	case "0B":
		return "closing", nil
	default:
		return "", fmt.Errorf("unknown TCP state %q", state)
	}
}

func aggregateNetwork(rows []NetworkConnection) ([]NetworkConnection, bool) {
	counts := make(map[string]int, len(rows))
	processes := make(map[string]map[string]bool, len(rows))
	for _, row := range rows {
		key := strings.Join([]string{row.Protocol, row.LocalAddress, strconv.Itoa(row.LocalPort), row.RemoteAddress, strconv.Itoa(row.RemotePort), row.State}, "\x00")
		counts[key]++
		for _, process := range row.Processes {
			if process == "" || len(processes[key]) >= maxSocketOwners || processes[key][process] {
				continue
			}
			if processes[key] == nil {
				processes[key] = make(map[string]bool)
			}
			processes[key][process] = true
		}
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	truncated := len(keys) > maxNetRecords
	if truncated {
		keys = keys[:maxNetRecords]
	}
	connections := make([]NetworkConnection, 0, len(keys))
	for _, key := range keys {
		parts := strings.Split(key, "\x00")
		localPort, _ := strconv.Atoi(parts[2])
		remotePort, _ := strconv.Atoi(parts[4])
		owners := make([]string, 0, len(processes[key]))
		for process := range processes[key] {
			owners = append(owners, process)
		}
		sort.Strings(owners)
		connections = append(connections, NetworkConnection{ID: stableRuntimeID("net", key), Protocol: parts[0], LocalAddress: parts[1], LocalPort: localPort, RemoteAddress: parts[3], RemotePort: remotePort, State: parts[5], Count: counts[key], Processes: owners})
	}
	return connections, truncated
}

func attributeSocketProcesses(ctx context.Context, procRoot string, rows []NetworkConnection) {
	wanted := make(map[string][]int)
	for i := range rows {
		if rows[i].inode != "" {
			wanted[rows[i].inode] = append(wanted[rows[i].inode], i)
		}
	}
	if len(wanted) == 0 {
		return
	}
	proc, err := os.Open(procRoot)
	if err != nil {
		return
	}
	defer proc.Close()
	var scannedPIDs, scannedFDs int
	for ctx.Err() == nil && len(wanted) != 0 && scannedPIDs < maxSocketPIDs && scannedFDs < maxSocketFDs {
		pids, readErr := proc.ReadDir(min(256, maxSocketPIDs-scannedPIDs))
		for _, pid := range pids {
			if ctx.Err() != nil || len(wanted) == 0 || scannedPIDs >= maxSocketPIDs || scannedFDs >= maxSocketFDs {
				return
			}
			if _, err := strconv.ParseUint(pid.Name(), 10, 32); err != nil || !pid.IsDir() {
				continue
			}
			scannedPIDs++
			fdDir, err := os.Open(filepath.Join(procRoot, pid.Name(), "fd"))
			if err != nil {
				continue
			}
			for ctx.Err() == nil && scannedFDs < maxSocketFDs && len(wanted) != 0 {
				fds, fdReadErr := fdDir.ReadDir(min(256, maxSocketFDs-scannedFDs))
				for _, fd := range fds {
					scannedFDs++
					target, err := os.Readlink(filepath.Join(procRoot, pid.Name(), "fd", fd.Name()))
					if err != nil || !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
						continue
					}
					inode := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
					indices := wanted[inode]
					if len(indices) == 0 {
						continue
					}
					comm, err := os.ReadFile(filepath.Join(procRoot, pid.Name(), "comm"))
					if err == nil {
						name := strings.TrimSpace(string(comm))
						if name != "" && len(name) <= 15 && !strings.ContainsFunc(name, unicode.IsControl) {
							for _, index := range indices {
								if len(rows[index].Processes) < maxSocketOwners && !slices.Contains(rows[index].Processes, name) {
									rows[index].Processes = append(rows[index].Processes, name)
								}
							}
						}
					}
					delete(wanted, inode)
				}
				if fdReadErr != nil {
					break
				}
			}
			fdDir.Close()
		}
		if readErr != nil {
			return
		}
	}
}
