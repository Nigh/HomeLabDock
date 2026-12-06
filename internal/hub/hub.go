package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/healthcheck"
	"github.com/Nigh/HomeLabDock/internal/logs"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/protocol"
	"github.com/Nigh/HomeLabDock/internal/storage"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
)

const maxStreamsPerNode = protocol.MaxStreamsPerNode

type nodeSession struct {
	node            storage.Node
	mux             *yamux.Session
	streams         chan struct{}
	supportsRefresh bool
	features        []string
}
type Hub struct {
	store *storage.Store
	log   *slog.Logger
	mu    sync.RWMutex
	nodes map[string]*nodeSession
}

func New(store *storage.Store, log *slog.Logger) *Hub {
	return &Hub{store: store, log: log, nodes: map[string]*nodeSession{}}
}

var upgrader = websocket.Upgrader{
	ReadBufferSize: 32 * 1024, WriteBufferSize: 32 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		return origin == "" || strings.EqualFold(strings.TrimPrefix(origin, "https://"), r.Host) || strings.EqualFold(strings.TrimPrefix(origin, "http://"), r.Host)
	},
}

func (h *Hub) ServeNode(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	existing, authErr := h.store.Authenticate(token)
	if authErr != nil && !h.store.ValidEnrollment(token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(2 << 20)
	ws := tunnel.NewWebSocketConn(conn)
	mux, err := yamux.Server(ws, tunnel.YamuxConfig())
	if err != nil {
		conn.Close()
		return
	}
	defer mux.Close()
	stream, err := mux.AcceptStream()
	if err != nil {
		conn.Close()
		return
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(15 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(stream, 4096)).ReadString('\n')
	if err != nil {
		conn.Close()
		return
	}
	var hello protocol.Hello
	if err = json.Unmarshal([]byte(line), &hello); err != nil || hello.Type != "hello" || hello.Version != protocol.Version {
		conn.Close()
		return
	}
	if err = protocol.ValidateFeatures(hello.Features); err != nil {
		conn.Close()
		return
	}
	var node storage.Node
	var issued string
	if authErr == nil {
		if existing.Name != hello.NodeName {
			conn.Close()
			return
		}
		node = existing
	} else {
		node, issued, err = h.store.EnrollWithToken(token, hello.NodeName)
		if err != nil {
			h.log.Warn("node enrollment rejected", "name", hello.NodeName)
			conn.Close()
			return
		}
	}
	features := protocol.NegotiateFeatures(hello.Features)
	supportsRefresh := protocol.HasFeature(features, protocol.CapabilityRefresh)
	if err = h.store.Touch(node.ID); err != nil {
		conn.Close()
		return
	}
	node.Connected = true
	_ = stream.SetDeadline(time.Time{})
	welcome, _ := json.Marshal(protocol.Welcome{Type: "welcome", NodeID: node.ID, Token: issued, Version: protocol.Version, ServerAt: time.Now().UTC(), Features: features})
	if _, err = stream.Write(append(welcome, '\n')); err != nil {
		conn.Close()
		return
	}
	h.mu.Lock()
	if old := h.nodes[node.ID]; old != nil {
		_ = old.mux.Close()
	}
	h.nodes[node.ID] = &nodeSession{node: node, mux: mux, streams: make(chan struct{}, maxStreamsPerNode), supportsRefresh: supportsRefresh, features: features}
	h.mu.Unlock()
	h.log.Info("node connected", "node", node.Name, "id", node.ID)
	if err := h.store.RecordAudit("node:"+node.Name, "node.connected", node.Name, "success"); err != nil {
		h.log.Warn("audit event could not be stored", "error", err)
	}
	<-mux.CloseChan()
	h.mu.Lock()
	if h.nodes[node.ID] != nil && h.nodes[node.ID].mux == mux {
		delete(h.nodes, node.ID)
	}
	h.mu.Unlock()
	h.log.Info("node disconnected", "node", node.Name)
	if err := h.store.RecordAudit("node:"+node.Name, "node.disconnected", node.Name, "closed"); err != nil {
		h.log.Warn("audit event could not be stored", "error", err)
	}
}

func (h *Hub) Observe(token string, sample metrics.Snapshot) error {
	return h.ObserveBatch(token, metrics.SnapshotBatch{Metrics: []metrics.Snapshot{sample}})
}

func (h *Hub) ObserveBatch(token string, batch metrics.SnapshotBatch) error {
	node, err := h.store.Authenticate(token)
	if err != nil {
		return err
	}
	if err = h.store.RecordMetricBatch(node.ID, batch); err != nil {
		return err
	}
	return h.store.Touch(node.ID)
}

func (h *Hub) RecordDiscovery(token string, snapshot discovery.Snapshot) error {
	node, err := h.store.Authenticate(token)
	if err != nil {
		return err
	}
	return h.store.RecordDiscovery(node.ID, snapshot)
}

func (h *Hub) RecordServiceMetrics(token string, batch discovery.ServiceMetricBatch) error {
	node, err := h.store.Authenticate(token)
	if err != nil {
		return err
	}
	return h.store.RecordServiceMetrics(node.ID, batch)
}

func (h *Hub) RecordHealthCheck(token string, result healthcheck.Result) error {
	node, err := h.store.Authenticate(token)
	if err != nil {
		return err
	}
	return h.store.RecordHealthCheck(node.ID, result)
}

func (h *Hub) AuthenticatedNode(token string) (storage.Node, error) {
	return h.store.Authenticate(token)
}

func (h *Hub) RequestCredentialRotation(id string) error {
	return h.store.RequestCredentialRotation(id)
}
func (h *Hub) CredentialRotationRequested(token string) (bool, error) {
	return h.store.CredentialRotationRequested(token)
}
func (h *Hub) CredentialRotationNode(token string) (storage.Node, bool, error) {
	return h.store.CredentialRotationNode(token)
}
func (h *Hub) RotateCredential(token, next string) error {
	return h.store.RotateCredential(token, next)
}

func (h *Hub) HealthChecks(serviceID string) ([]storage.ObservedHealth, error) {
	return h.store.HealthChecks(serviceID)
}

func (h *Hub) Discoveries(nodeID string) ([]storage.ObservedDiscovery, error) {
	return h.store.Discoveries(nodeID)
}

func (h *Hub) DiscoveryServiceHistory(nodeID string, limit int) ([]storage.DiscoveryServiceObservation, error) {
	return h.store.DiscoveryServiceHistory(nodeID, limit)
}

func (h *Hub) ServiceMetricHistory(nodeID, serviceID string, since, until time.Time, maxPoints int) ([]discovery.ServiceMetric, error) {
	return h.store.ServiceMetricHistory(nodeID, serviceID, since, until, maxPoints)
}

func (h *Hub) Metrics(nodeID string, limit int) ([]metrics.Snapshot, error) {
	return h.store.Metrics(nodeID, limit)
}
func (h *Hub) LatestMetrics() (map[string]metrics.Snapshot, error) {
	return h.store.LatestMetrics()
}

func (h *Hub) MetricHistory(nodeID string, since, until time.Time, maxPoints int) ([]metrics.Snapshot, error) {
	return h.store.MetricHistory(nodeID, since, until, maxPoints)
}

func (h *Hub) IngestLogs(token string, records []logs.Record) error {
	node, err := h.store.Authenticate(token)
	if err != nil {
		return err
	}
	if err = h.store.AddLogs(node, records); err != nil {
		return err
	}
	return h.store.Touch(node.ID)
}

func (h *Hub) QueryLogs(nodeName, service, query string, since time.Time, limit, offset int) ([]logs.Entry, error) {
	return h.store.QueryLogs(nodeName, service, query, since, limit, offset)
}

func (h *Hub) QueryLogsBetween(nodeName, service, query string, since, until time.Time, limit, offset int) ([]logs.Entry, error) {
	return h.store.QueryLogsBetween(nodeName, service, query, since, until, limit, offset)
}

func (h *Hub) LatestLogCursor() (int64, error) { return h.store.LatestLogCursor() }

func (h *Hub) TailLogs(after int64, host, service, query string) ([]storage.TailLog, int64, int, error) {
	return h.store.TailLogs(after, host, service, query)
}

func (h *Hub) StreamLogs(nodeName, service, query string, since, until time.Time, write func(logs.Entry) error) error {
	return h.store.StreamLogs(nodeName, service, query, since, until, write)
}

func (h *Hub) MaintainLogs() error { return h.store.MaintainLogs() }

func (h *Hub) CreateEnrollment(name string) (string, error) { return h.store.CreateEnrollment(name) }

func (h *Hub) RecordAudit(actor, action, target, outcome string) error {
	return h.store.RecordAudit(actor, action, target, outcome)
}

func (h *Hub) AuditEvents(limit int) ([]storage.AuditEvent, error) {
	return h.store.AuditEvents(limit)
}

func (h *Hub) RevokeNode(id string) error {
	h.mu.Lock()
	if n := h.nodes[id]; n != nil {
		delete(h.nodes, id)
		_ = n.mux.Close()
	}
	h.mu.Unlock()
	return h.store.RevokeNode(id)
}

func (h *Hub) Close() error {
	h.mu.Lock()
	connections := make([]*yamux.Session, 0, len(h.nodes))
	for id, n := range h.nodes {
		connections = append(connections, n.mux)
		delete(h.nodes, id)
	}
	h.mu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
	return h.store.Close()
}

func (h *Hub) Nodes() ([]storage.Node, error) {
	h.mu.RLock()
	online := make(map[string]bool, len(h.nodes))
	features := make(map[string][]string, len(h.nodes))
	for id, session := range h.nodes {
		online[id] = true
		features[id] = append([]string(nil), session.features...)
	}
	h.mu.RUnlock()
	nodes, err := h.store.Nodes(online)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		nodes[i].Features = features[nodes[i].ID]
	}
	return nodes, nil
}

func (h *Hub) Dial(ctx context.Context, nodeName string, port uint16, local net.Conn) error {
	h.mu.RLock()
	var n *nodeSession
	for _, candidate := range h.nodes {
		if candidate.node.Name == nodeName {
			n = candidate
			break
		}
	}
	h.mu.RUnlock()
	if n == nil {
		return fmt.Errorf("node %q is offline", nodeName)
	}
	select {
	case n.streams <- struct{}{}:
		defer func() { <-n.streams }()
	case <-ctx.Done():
		return ctx.Err()
	}
	stream, err := n.mux.OpenStream()
	if err != nil {
		return fmt.Errorf("open node stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err = fmt.Fprintf(stream, "%d\n", port); err != nil {
		return err
	}
	_ = stream.SetDeadline(time.Time{})
	target := fmt.Sprintf("%s:%d", nodeName, port)
	if err = h.store.RecordAudit("admin", "ssh.tunnel.opened", target, "success"); err != nil {
		h.log.Warn("audit event could not be stored", "error", err)
	}
	defer func() {
		if err := h.store.RecordAudit("admin", "ssh.tunnel.closed", target, "closed"); err != nil {
			h.log.Warn("audit event could not be stored", "error", err)
		}
	}()
	return bridge(ctx, local, tunnel.NewFramedConn(stream))
}

func (h *Hub) Refresh(ctx context.Context, nodeID string) error {
	h.mu.RLock()
	node := h.nodes[nodeID]
	h.mu.RUnlock()
	if node == nil {
		return fmt.Errorf("node %q is offline", nodeID)
	}
	if !node.supportsRefresh {
		return errors.New("Client does not support observation refresh; upgrade the Client")
	}
	select {
	case node.streams <- struct{}{}:
		defer func() { <-node.streams }()
	case <-ctx.Done():
		return ctx.Err()
	}
	stream, err := node.mux.OpenStream()
	if err != nil {
		return fmt.Errorf("open refresh stream: %w", err)
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = io.WriteString(stream, protocol.CapabilityRefresh+"\n"); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(stream, 4096)).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read refresh acknowledgement: %w", err)
	}
	var response protocol.ControlResponse
	if err = json.Unmarshal([]byte(line), &response); err != nil || response.Type == "" {
		return errors.New("invalid refresh acknowledgement")
	}
	if response.Type != "refresh_accepted" {
		if response.Error != "" {
			return errors.New(response.Error)
		}
		return errors.New("Client rejected the refresh request")
	}
	return nil
}

func (h *Hub) ServiceAction(ctx context.Context, nodeID, runtime, serviceID, action string) error {
	capability := protocol.ServiceActionCapability(runtime, action)
	if capability == "" {
		return errors.New("unsupported service action")
	}
	if serviceID == "" || len(serviceID) > 256 {
		return errors.New("invalid observed service identifier")
	}
	h.mu.RLock()
	node := h.nodes[nodeID]
	h.mu.RUnlock()
	if node == nil {
		return fmt.Errorf("node %q is offline", nodeID)
	}
	if !protocol.HasFeature(node.features, capability) {
		return fmt.Errorf("Client did not negotiate %s", capability)
	}
	select {
	case node.streams <- struct{}{}:
		defer func() { <-node.streams }()
	case <-ctx.Done():
		return ctx.Err()
	}
	stream, err := node.mux.OpenStream()
	if err != nil {
		return fmt.Errorf("open service action stream: %w", err)
	}
	watchDone := make(chan struct{})
	defer func() {
		close(watchDone)
		_ = stream.Close()
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = stream.Close()
		case <-watchDone:
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	_ = stream.SetDeadline(deadline)
	request := protocol.ServiceActionRequest{Type: "service_action", ServiceID: serviceID, Action: action}
	if err = json.NewEncoder(stream).Encode(request); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(stream, 4096)).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read service action response: %w", err)
	}
	var response protocol.ControlResponse
	if err = json.Unmarshal([]byte(line), &response); err != nil || response.Type == "" {
		return errors.New("invalid service action response")
	}
	if response.Type != "service_action_succeeded" {
		if response.Error != "" {
			return errors.New(response.Error)
		}
		return errors.New("Client rejected the service action")
	}
	return nil
}

func bridge(ctx context.Context, a, b net.Conn) error {
	done := make(chan error, 2)
	copyHalf := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if c, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
		done <- err
	}
	go copyHalf(a, b)
	go copyHalf(b, a)
	completed := 0
	for completed < 2 {
		select {
		case <-ctx.Done():
			_ = a.Close()
			_ = b.Close()
			return ctx.Err()
		case err := <-done:
			completed++
			if err != nil {
				_ = a.Close()
				_ = b.Close()
				return err
			}
		}
	}
	return nil
}

func ParseBearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}
func ParsePort(s string) (uint16, error) {
	p, err := strconv.ParseUint(s, 10, 16)
	if err != nil || p == 0 {
		return 0, errors.New("invalid port")
	}
	return uint16(p), nil
}
