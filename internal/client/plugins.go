package client

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

const PluginAPIVersion = 1

// DiscoveryPlugin is the versioned extension point for Client-side discovery collectors.
type DiscoveryPlugin interface {
	Name() string
	APIVersion() int
	Collect(context.Context) (discovery.Snapshot, error)
}

// ServiceActionPlugin optionally exposes fixed, validated actions for observed services.
type ServiceActionPlugin interface {
	DiscoveryPlugin
	SupportedActions() []string
	PerformServiceAction(context.Context, discovery.Service, string) error
}

type pluginRegistry struct {
	plugins []DiscoveryPlugin
	names   map[string]struct{}
}

var pluginNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func newPluginRegistry() *pluginRegistry {
	return &pluginRegistry{names: make(map[string]struct{})}
}

func (r *pluginRegistry) register(plugin DiscoveryPlugin) error {
	if plugin == nil {
		return errors.New("discovery plugin is nil")
	}
	name := plugin.Name()
	if !pluginNamePattern.MatchString(name) {
		return fmt.Errorf("invalid discovery plugin name %q", name)
	}
	if version := plugin.APIVersion(); version != PluginAPIVersion {
		return fmt.Errorf("discovery plugin %q uses API version %d; supported version is %d", name, version, PluginAPIVersion)
	}
	if _, exists := r.names[name]; exists {
		return fmt.Errorf("discovery plugin %q is already registered", name)
	}
	if actionPlugin, ok := plugin.(ServiceActionPlugin); ok {
		seen := make(map[string]struct{})
		for _, action := range actionPlugin.SupportedActions() {
			if protocol.ServiceActionCapability(name, action) == "" {
				return fmt.Errorf("discovery plugin %q advertises unsupported action %q", name, action)
			}
			if _, exists := seen[action]; exists {
				return fmt.Errorf("discovery plugin %q advertises duplicate action %q", name, action)
			}
			seen[action] = struct{}{}
		}
		if len(seen) == 0 {
			return fmt.Errorf("discovery plugin %q has no supported service actions", name)
		}
	}
	r.names[name] = struct{}{}
	r.plugins = append(r.plugins, plugin)
	return nil
}

func (r *pluginRegistry) empty() bool {
	return r == nil || len(r.plugins) == 0
}

func (r *pluginRegistry) collect(ctx context.Context) []discoveryResult {
	if r == nil {
		return nil
	}
	results := make([]discoveryResult, 0, len(r.plugins))
	for _, plugin := range r.plugins {
		snapshot, err := plugin.Collect(ctx)
		results = append(results, discoveryResult{runtime: plugin.Name(), snapshot: snapshot, err: err})
	}
	return results
}

type collector interface {
	Collect(context.Context) (discovery.Snapshot, error)
}

type collectorPlugin struct {
	name      string
	collector collector
}

func (p collectorPlugin) Name() string { return p.name }

func (collectorPlugin) APIVersion() int { return PluginAPIVersion }

func (p collectorPlugin) Collect(ctx context.Context) (discovery.Snapshot, error) {
	return p.collector.Collect(ctx)
}

type serviceActioner interface {
	ServiceAction(context.Context, discovery.Service, string) error
}

type actionCollectorPlugin struct {
	collectorPlugin
	actioner serviceActioner
	actions  []string
}

func (p actionCollectorPlugin) SupportedActions() []string {
	return append([]string(nil), p.actions...)
}

func (p actionCollectorPlugin) PerformServiceAction(ctx context.Context, service discovery.Service, action string) error {
	return p.actioner.ServiceAction(ctx, service, action)
}

func newCollectorPlugin(name string, collector collector, actions []string) (DiscoveryPlugin, error) {
	base := collectorPlugin{name: name, collector: collector}
	if len(actions) == 0 {
		return base, nil
	}
	actioner, ok := collector.(serviceActioner)
	if !ok {
		return nil, fmt.Errorf("discovery plugin %q does not implement service actions", name)
	}
	return actionCollectorPlugin{collectorPlugin: base, actioner: actioner, actions: append([]string(nil), actions...)}, nil
}

func (r *pluginRegistry) performServiceAction(ctx context.Context, service discovery.Service, action string) error {
	if r == nil {
		return errors.New("service actions are unavailable")
	}
	for _, plugin := range r.plugins {
		if plugin.Name() != service.Runtime {
			continue
		}
		actionPlugin, ok := plugin.(ServiceActionPlugin)
		if !ok {
			return fmt.Errorf("runtime %q does not support service actions", service.Runtime)
		}
		for _, supported := range actionPlugin.SupportedActions() {
			if action == supported {
				return actionPlugin.PerformServiceAction(ctx, service, action)
			}
		}
		return fmt.Errorf("runtime %q does not support action %q", service.Runtime, action)
	}
	return fmt.Errorf("runtime %q is not enabled on this Client", service.Runtime)
}

func (c *Client) advertisedFeatures() []string {
	features := []string{protocol.CapabilityRefresh}
	for _, plugin := range c.plugins.plugins {
		actionPlugin, ok := plugin.(ServiceActionPlugin)
		if !ok {
			continue
		}
		for _, action := range actionPlugin.SupportedActions() {
			if feature := protocol.ServiceActionCapability(plugin.Name(), action); feature != "" {
				features = append(features, feature)
			}
		}
	}
	if c.cfg.SSHKnownHosts != "" {
		features = append(features, protocol.CapabilityTerminalPTY)
	}
	return features
}
func lifecycleActions(enabled bool) []string {
	if !enabled {
		return nil
	}
	return []string{"start", "stop", "restart"}
}
