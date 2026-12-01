package client

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/Nigh/HomeLabDock/internal/logs"
)

func (c *Client) reportDroppedQueue(ctx context.Context, queue string, count int, restore func(int) error) {
	if count < 1 {
		return
	}
	c.log.Warn("offline telemetry queue discarded records", "queue", queue, "dropped", count)
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		c.restoreDroppedCount(queue, count, restore, err)
		return
	}
	err := c.uploadLogs(ctx, []logs.Record{{
		ID:        fmt.Sprintf("queue-drop-%x", id[:]),
		Timestamp: time.Now().UTC(),
		Service:   "homelabdock-client",
		Source:    "offline-queue",
		Severity:  "WARN",
		Message:   fmt.Sprintf("%s queue dropped %d records at its storage limit or while skipping corrupt rows", queue, count),
	}})
	if err != nil {
		c.restoreDroppedCount(queue, count, restore, err)
	}
}

func (c *Client) restoreDroppedCount(queue string, count int, restore func(int) error, cause error) {
	if err := restore(count); err != nil {
		c.log.Error("restore unreported offline queue loss count failed", "queue", queue, "error", err)
	}
	c.log.Warn("offline queue loss report was not accepted; count retained for retry", "queue", queue, "error", cause)
}
