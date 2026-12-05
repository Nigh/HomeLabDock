package client

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

type serviceActionTestPlugin struct {
	called chan string
}

func (*serviceActionTestPlugin) Name() string    { return "docker" }
func (*serviceActionTestPlugin) APIVersion() int { return PluginAPIVersion }
func (*serviceActionTestPlugin) Collect(context.Context) (discovery.Snapshot, error) {
	return discovery.Snapshot{}, nil
}
func (*serviceActionTestPlugin) SupportedActions() []string {
	return []string{"start", "stop", "restart"}
}
func (p *serviceActionTestPlugin) PerformServiceAction(_ context.Context, _ discovery.Service, action string) error {
	p.called <- action
	return nil
}

func TestHandleStreamRequiresNegotiatedFreshServiceAction(t *testing.T) {
	for _, test := range []struct {
		name        string
		features    []string
		collectedAt time.Time
		wantType    string
		wantAction  bool
	}{
		{name: "negotiated", features: []string{protocol.CapabilityServiceActionDockerStart}, collectedAt: time.Now().UTC(), wantType: "service_action_succeeded", wantAction: true},
		{name: "not negotiated", collectedAt: time.Now().UTC(), wantType: "service_action_failed"},
		{name: "stale discovery", features: []string{protocol.CapabilityServiceActionDockerStart}, collectedAt: time.Now().Add(-4 * time.Minute), wantType: "service_action_failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			plugin := &serviceActionTestPlugin{called: make(chan string, 1)}
			registry := newPluginRegistry()
			if err := registry.register(plugin); err != nil {
				t.Fatal(err)
			}
			client := &Client{
				plugins:            registry,
				negotiatedFeatures: test.features,
				latestDiscovery: discovery.Snapshot{
					CollectedAt: test.collectedAt,
					Collectors:  map[string]string{"docker": "ok"},
					Services:    []discovery.Service{{ID: "service-1", Runtime: "docker", RuntimeID: "0123456789ab", State: "exited"}},
				},
			}
			client.refreshMu.Lock()
			defer client.refreshMu.Unlock()
			stream, peer := net.Pipe()
			defer peer.Close()
			finished := make(chan error, 1)
			go func() { finished <- client.handleStream(context.Background(), stream) }()
			request := protocol.ServiceActionRequest{Type: "service_action", ServiceID: "service-1", Action: "start"}
			if err := json.NewEncoder(peer).Encode(request); err != nil {
				t.Fatal(err)
			}
			var response protocol.ControlResponse
			if err := json.NewDecoder(peer).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.Type != test.wantType {
				t.Fatalf("response type = %q, want %q (error %q)", response.Type, test.wantType, response.Error)
			}
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			select {
			case action := <-plugin.called:
				if !test.wantAction || action != "start" {
					t.Fatalf("performed action %q unexpectedly", action)
				}
			default:
				if test.wantAction {
					t.Fatal("negotiated action was not performed")
				}
			}
		})
	}
}
