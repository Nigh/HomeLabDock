package logs

import "time"

type Record struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Service   string    `json:"service"`
	Source    string    `json:"source"`
	Stream    string    `json:"stream,omitempty"`
	Severity  string    `json:"severity,omitempty"`
	Message   string    `json:"message"`
}

type Entry struct {
	Record
	Host string `json:"host"`
}
