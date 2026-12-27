package protocol

import (
	"encoding/json"
	"io"
	"regexp"
	"time"
)

const Version = 2
const MaxStreamsPerNode = 256
const CapabilityRefresh = "refresh_observations"
const CapabilityDockerControl = "docker_control"
const DockerActionTimeout = 30 * time.Second
const MaxDockerActionBytes = 1024

type DockerAction struct {
	ContainerID string `json:"container_id"`
	Action      string `json:"action"`
}

var engineID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func ReadDockerAction(r io.Reader) (DockerAction, bool) {
	var action DockerAction
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&action) != nil || decoder.Decode(new(any)) != io.EOF || !engineID.MatchString(action.ContainerID) {
		return DockerAction{}, false
	}
	switch action.Action {
	case "start", "stop", "restart":
		return action, true
	}
	return DockerAction{}, false
}

type ControlResponse struct {
	Type  string `json:"type"`
	Error string `json:"error,omitempty"`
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
