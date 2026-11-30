package protocol

import "time"

const Version = 2
const MaxStreamsPerNode = 256

type Hello struct {
	Type     string `json:"type"`
	Version  int    `json:"version"`
	NodeName string `json:"node_name"`
}

type Welcome struct {
	Type     string    `json:"type"`
	NodeID   string    `json:"node_id"`
	Token    string    `json:"token,omitempty"`
	Version  int       `json:"version"`
	ServerAt time.Time `json:"server_at"`
}
