package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func (c *Client) handleDockerAction(ctx context.Context, stream net.Conn) error {
	encoder := json.NewEncoder(stream)
	if err := encoder.Encode(protocol.ControlResponse{Type: "docker_ready"}); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(stream, protocol.MaxDockerActionBytes)).ReadBytes('\n')
	if err != nil {
		return err
	}
	action, valid := protocol.ReadDockerAction(bytes.NewReader(line))
	_ = stream.SetDeadline(time.Now().Add(protocol.DockerActionTimeout + 5*time.Second))
	if !valid || !c.applyDockerAction(ctx, action) {
		return encoder.Encode(protocol.ControlResponse{Type: "docker_rejected"})
	}
	// One pending refresh covers every change made before it starts.
	select {
	case c.dockerChanged <- struct{}{}:
	default:
	}
	return encoder.Encode(protocol.ControlResponse{Type: "docker_success"})
}

func (c *Client) applyDockerAction(ctx context.Context, action protocol.DockerAction) bool {
	ctx, cancel := context.WithTimeout(ctx, protocol.DockerActionTimeout)
	defer cancel()
	client, closeClient, version, err := discovery.NewDockerAPIClient(ctx, c.cfg.DockerSocket)
	if err != nil {
		return false
	}
	defer closeClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := "http://docker/" + version + "/containers/" + action.ContainerID
	// Engine paths also accept names. Reject a stale ID that resolves to a different container.
	inspect, err := dockerRequest(ctx, client, http.MethodGet, base+"/json")
	if err != nil {
		return false
	}
	var container struct {
		ID string `json:"Id"`
	}
	err = json.NewDecoder(io.LimitReader(inspect.Body, 4<<20)).Decode(&container)
	_ = inspect.Body.Close()
	if err != nil || inspect.StatusCode != http.StatusOK || container.ID != action.ContainerID {
		return false
	}
	// Docker's default stop grace period exceeds the discovery client's 8s timeout.
	client.Timeout = protocol.DockerActionTimeout
	response, err := dockerRequest(ctx, client, http.MethodPost, base+"/"+action.Action)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusNoContent || (response.StatusCode == http.StatusNotModified && action.Action != "restart")
}
