package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
)

func (s *Server) serviceAction(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	nodeID, serviceID := r.PathValue("id"), r.PathValue("serviceID")
	if nodeID == "" || len(nodeID) > 128 || serviceID == "" || len(serviceID) > 256 {
		http.Error(w, "invalid observed service target", http.StatusBadRequest)
		return
	}
	var request struct {
		Action string `json:"action"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid service action request", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "invalid service action request", http.StatusBadRequest)
		return
	}
	if request.Action != "start" && request.Action != "stop" && request.Action != "restart" {
		http.Error(w, "unsupported service action", http.StatusBadRequest)
		return
	}

	discoveries, err := s.hub.Discoveries(nodeID)
	if err != nil {
		http.Error(w, "runtime discovery unavailable", http.StatusInternalServerError)
		return
	}
	if len(discoveries) == 0 {
		http.Error(w, "node has no runtime discovery", http.StatusNotFound)
		return
	}
	latest := discoveries[0]
	for _, item := range discoveries[1:] {
		if item.CollectedAt.After(latest.CollectedAt) {
			latest = item
		}
	}
	age := time.Now().UTC().Sub(latest.CollectedAt)
	if latest.CollectedAt.IsZero() || age > 3*time.Minute || age < -time.Minute {
		http.Error(w, "runtime discovery is stale", http.StatusConflict)
		return
	}
	var service discovery.Service
	found := false
	for _, candidate := range latest.Services {
		if candidate.ID != serviceID {
			continue
		}
		if found {
			http.Error(w, "observed service identity is ambiguous", http.StatusConflict)
			return
		}
		service, found = candidate, true
	}
	if !found {
		http.Error(w, "service was not observed", http.StatusNotFound)
		return
	}
	if latest.Collectors[service.Runtime] != "ok" {
		http.Error(w, "service runtime discovery is not healthy", http.StatusConflict)
		return
	}
	if !discovery.ServiceActionAllowed(service.Runtime, service.State, request.Action) {
		http.Error(w, "action is not valid for the observed service state", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	target := nodeID + "/" + serviceID + "/" + request.Action
	if err = s.hub.ServiceAction(ctx, nodeID, service.Runtime, serviceID, request.Action); err != nil {
		s.recordAudit("service.action", target, "failure")
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.recordAudit("service.action", target, "success")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		SchemaVersion int       `json:"schema_version"`
		NodeID        string    `json:"node_id"`
		ServiceID     string    `json:"service_id"`
		Action        string    `json:"action"`
		Status        string    `json:"status"`
		CompletedAt   time.Time `json:"completed_at"`
	}{1, nodeID, serviceID, request.Action, "completed", time.Now().UTC()})
}
