package client

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func (c *Client) performServiceAction(ctx context.Context, request protocol.ServiceActionRequest) error {
	if request.Type != "service_action" || request.ServiceID == "" || len(request.ServiceID) > 256 {
		return errors.New("invalid service action request")
	}
	if request.Action != "start" && request.Action != "stop" && request.Action != "restart" {
		return fmt.Errorf("unsupported service action %q", request.Action)
	}
	if !c.serviceActionMu.TryLock() {
		return errors.New("another service action is in progress")
	}
	defer c.serviceActionMu.Unlock()

	c.discoveryMu.Lock()
	snapshot := c.latestDiscovery
	now := time.Now().UTC()
	age := now.Sub(snapshot.CollectedAt)
	if snapshot.CollectedAt.IsZero() || age > 3*time.Minute || age < -time.Minute {
		c.discoveryMu.Unlock()
		return errors.New("service discovery is stale or unavailable")
	}
	if !c.actionObservationAfter.IsZero() && !snapshot.CollectedAt.After(c.actionObservationAfter) {
		c.discoveryMu.Unlock()
		return errors.New("a newer runtime observation is required after the previous service action")
	}
	var service discovery.Service
	found := false
	for _, candidate := range snapshot.Services {
		if candidate.ID != request.ServiceID {
			continue
		}
		if found {
			c.discoveryMu.Unlock()
			return errors.New("service identity is ambiguous")
		}
		service, found = candidate, true
	}
	collectorStatus := snapshot.Collectors[service.Runtime]
	c.discoveryMu.Unlock()
	if !found {
		return errors.New("service was not observed by this Client")
	}
	if collectorStatus != "ok" {
		return fmt.Errorf("%s discovery is not healthy", service.Runtime)
	}
	capability := protocol.ServiceActionCapability(service.Runtime, request.Action)
	if capability == "" || !protocol.HasFeature(c.negotiatedFeatures, capability) {
		return errors.New("service action capability was not negotiated")
	}
	if !discovery.ServiceActionAllowed(service.Runtime, service.State, request.Action) {
		return fmt.Errorf("action %q is not valid for %s service in state %q", request.Action, service.Runtime, service.State)
	}
	if err := c.plugins.performServiceAction(ctx, service, request.Action); err != nil {
		return err
	}
	c.actionObservationAfter = time.Now().UTC()
	return nil
}

func (c *Client) scheduleObservationRefresh(ctx context.Context) bool {
	if !c.refreshMu.TryLock() {
		return false
	}
	c.refreshWG.Add(1)
	go func() {
		defer c.refreshWG.Done()
		defer c.refreshMu.Unlock()
		refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := c.refreshObservations(refreshCtx); err != nil && ctx.Err() == nil {
			c.log.Warn("requested observation refresh failed", "error", err)
		}
	}()
	return true
}
