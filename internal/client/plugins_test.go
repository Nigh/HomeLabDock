package client

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

type testDiscoveryPlugin struct {
	name    string
	version int
	service string
	err     error
}

func (p testDiscoveryPlugin) Name() string    { return p.name }
func (p testDiscoveryPlugin) APIVersion() int { return p.version }
func (p testDiscoveryPlugin) Collect(context.Context) (discovery.Snapshot, error) {
	return discovery.Snapshot{Services: []discovery.Service{{ID: p.service}}}, p.err
}

func TestPluginRegistryValidatesAndCollectsPluginsInRegistrationOrder(t *testing.T) {
	registry := newPluginRegistry()
	first := testDiscoveryPlugin{name: "docker", version: PluginAPIVersion, service: "container"}
	second := testDiscoveryPlugin{name: "systemd", version: PluginAPIVersion, service: "unit", err: errors.New("collector failed")}
	for _, plugin := range []DiscoveryPlugin{first, second} {
		if err := registry.register(plugin); err != nil {
			t.Fatal(err)
		}
	}

	results := registry.collect(context.Background())
	if len(results) != 2 || results[0].runtime != "docker" || results[0].snapshot.Services[0].ID != "container" || results[0].err != nil || results[1].runtime != "systemd" || results[1].snapshot.Services[0].ID != "unit" || results[1].err == nil {
		t.Fatalf("plugin results = %+v", results)
	}
}

func TestPluginRegistryRejectsInvalidAndDuplicatePlugins(t *testing.T) {
	cases := []struct {
		name    string
		plugins []DiscoveryPlugin
	}{
		{name: "invalid name", plugins: []DiscoveryPlugin{testDiscoveryPlugin{name: "Docker", version: PluginAPIVersion}}},
		{name: "unsupported API", plugins: []DiscoveryPlugin{testDiscoveryPlugin{name: "custom", version: PluginAPIVersion + 1}}},
		{name: "duplicate name", plugins: []DiscoveryPlugin{
			testDiscoveryPlugin{name: "custom", version: PluginAPIVersion},
			testDiscoveryPlugin{name: "custom", version: PluginAPIVersion},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registry := newPluginRegistry()
			var err error
			for _, plugin := range tc.plugins {
				if err = registry.register(plugin); err != nil {
					break
				}
			}
			if err == nil {
				t.Fatal("invalid plugin registration succeeded")
			}
		})
	}
}

func TestNewRegistersOnlyEnabledBuiltInDiscoveryPlugins(t *testing.T) {
	c, err := New(Config{
		ServerURL:        "http://localhost",
		Name:             "plugin-registry",
		SSH:              "127.0.0.1:22",
		DataDir:          t.TempDir(),
		Token:            "test-token",
		DockerSocket:     "/tmp/docker.sock",
		SystemdDiscovery: true,
		PM2Homes:         []string{"/tmp/pm2"},
		ProcessNames:     []string{"worker"},
		FRPConfigs:       []string{"/tmp/frpc.ini"},
		Plugins:          []DiscoveryPlugin{testDiscoveryPlugin{name: "caddy", version: PluginAPIVersion}},
		NetworkDiscovery: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(c.plugins.plugins))
	for _, plugin := range c.plugins.plugins {
		got = append(got, plugin.Name())
	}
	want := []string{"docker", "pm2", "systemd", "process", "frp", "network", "caddy"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registered plugins = %v, want %v", got, want)
	}
}
func TestNewRegistersCaddyOnlyWhenAdminURLConfigured(t *testing.T) {
	for _, test := range []struct {
		name     string
		adminURL string
		want     []string
	}{
		{name: "disabled by default", want: []string{}},
		{name: "enabled by Unix socket URL", adminURL: "unix:///run/caddy-admin/caddy.sock", want: []string{"caddy"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, err := New(Config{
				ServerURL:     "http://localhost",
				Name:          "caddy-discovery",
				SSH:           "127.0.0.1:22",
				DataDir:       t.TempDir(),
				Token:         "test-token",
				CaddyAdminURL: test.adminURL,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(c.plugins.plugins))
			for _, plugin := range c.plugins.plugins {
				got = append(got, plugin.Name())
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("registered plugins = %v, want %v", got, test.want)
			}
		})
	}
}

func TestAdvertisedFeaturesRequireDirectActionRuntimes(t *testing.T) {
	client, err := New(Config{
		ServerURL:    "http://localhost",
		Name:         "advertised-features",
		SSH:          "127.0.0.1:22",
		DataDir:      t.TempDir(),
		Token:        "test-token",
		DockerSocket: "/var/run/docker.sock",
		PM2Homes:     []string{"/home/pm2"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		protocol.CapabilityRefresh,
		protocol.CapabilityServiceActionDockerStart,
		protocol.CapabilityServiceActionDockerStop,
		protocol.CapabilityServiceActionDockerRestart,
		protocol.CapabilityServiceActionPM2Start,
		protocol.CapabilityServiceActionPM2Stop,
		protocol.CapabilityServiceActionPM2Restart,
	}
	if got := client.advertisedFeatures(); !reflect.DeepEqual(got, want) {
		t.Fatalf("advertised features = %v, want %v", got, want)
	}
	snapshotClient, err := New(Config{
		ServerURL:   "http://localhost",
		Name:        "snapshot-features",
		SSH:         "127.0.0.1:22",
		DataDir:     t.TempDir(),
		Token:       "test-token",
		PM2Snapshot: "/tmp/pm2.json",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := snapshotClient.advertisedFeatures(), []string{protocol.CapabilityRefresh}; !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot-only capabilities = %v, want %v", got, want)
	}
}
