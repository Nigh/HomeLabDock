package protocol

import (
	"errors"
	"strings"
	"time"
)

const Version = 2
const MaxStreamsPerNode = 256
const MaxFeatures = 16
const MaxFeatureLength = 64

const CapabilityRefresh = "refresh_observations"
const CapabilityTerminalPTY = "terminal_pty_v1"

const (
	CapabilityServiceActionDockerStart   = "service_action_docker_start"
	CapabilityServiceActionDockerStop    = "service_action_docker_stop"
	CapabilityServiceActionDockerRestart = "service_action_docker_restart"
	CapabilityServiceActionPM2Start      = "service_action_pm2_start"
	CapabilityServiceActionPM2Stop       = "service_action_pm2_stop"
	CapabilityServiceActionPM2Restart    = "service_action_pm2_restart"
)

func ServiceActionCapability(runtime, action string) string {
	switch runtime + ":" + action {
	case "docker:start":
		return CapabilityServiceActionDockerStart
	case "docker:stop":
		return CapabilityServiceActionDockerStop
	case "docker:restart":
		return CapabilityServiceActionDockerRestart
	case "pm2:start":
		return CapabilityServiceActionPM2Start
	case "pm2:stop":
		return CapabilityServiceActionPM2Stop
	case "pm2:restart":
		return CapabilityServiceActionPM2Restart
	default:
		return ""
	}
}

func ValidateFeatures(features []string) error {
	if len(features) > MaxFeatures {
		return errors.New("too many protocol features")
	}
	seen := make(map[string]struct{}, len(features))
	for _, feature := range features {
		if feature == "" || len(feature) > MaxFeatureLength || strings.TrimSpace(feature) != feature || strings.ContainsAny(feature, " \t\r\n") {
			return errors.New("invalid protocol feature")
		}
		if _, duplicate := seen[feature]; duplicate {
			return errors.New("duplicate protocol feature")
		}
		seen[feature] = struct{}{}
	}
	return nil
}

func HasFeature(features []string, feature string) bool {
	for _, candidate := range features {
		if candidate == feature {
			return true
		}
	}
	return false
}

func NegotiateFeatures(offered []string) []string {
	negotiated := make([]string, 0, len(offered))
	for _, feature := range offered {
		if IsKnownFeature(feature) {
			negotiated = append(negotiated, feature)
		}
	}
	return negotiated
}

func IsKnownFeature(feature string) bool {
	switch feature {
	case CapabilityRefresh, CapabilityTerminalPTY,
		CapabilityServiceActionDockerStart, CapabilityServiceActionDockerStop, CapabilityServiceActionDockerRestart,
		CapabilityServiceActionPM2Start, CapabilityServiceActionPM2Stop, CapabilityServiceActionPM2Restart:
		return true
	default:
		return false
	}
}

type ControlResponse struct {
	Type  string `json:"type"`
	Error string `json:"error,omitempty"`
}

type ServiceActionRequest struct {
	Type      string `json:"type"`
	ServiceID string `json:"service_id"`
	Action    string `json:"action"`
}

type Hello struct {
	Type     string   `json:"type"`
	Version  int      `json:"version"`
	NodeName string   `json:"node_name"`
	Features []string `json:"features,omitempty"`
}

type Welcome struct {
	Type     string    `json:"type"`
	NodeID   string    `json:"node_id"`
	Token    string    `json:"token,omitempty"`
	Version  int       `json:"version"`
	ServerAt time.Time `json:"server_at"`
	Features []string  `json:"features,omitempty"`
}
