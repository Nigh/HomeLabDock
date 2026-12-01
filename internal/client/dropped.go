package client

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/Nigh/HomeLabDock/internal/logs"
)

func (c *Client) reportDroppedQueue(ctx context.Context, queue string, pending func() (int, error), acknowledge func(int) error) {
	count, err := pending()
	if err != nil {
		c.log.Warn("read pending offline queue loss count failed", "queue", queue, "error", err)
		return
	}
	if count < 1 {
		return
	}
	c.log.Warn("offline telemetry queue discarded records", "queue", queue, "dropped", count)
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		c.log.Warn("generate offline queue loss record ID failed", "queue", queue, "error", err)
		return
	}
	err = c.uploadLogs(ctx, []logs.Record{{
		ID:        fmt.Sprintf("queue-drop-%x", id[:]),
		Timestamp: time.Now().UTC(),
		Service:   "homelabdock-client",
		Source:    "offline-queue",
		Severity:  "WARN",
		Message:   fmt.Sprintf("%s queue dropped %d records at its storage limit or while skipping corrupt rows", queue, count),
	}})
	if err != nil {
		c.log.Warn("offline queue loss report was not accepted; count retained for retry", "queue", queue, "error", err)
		return
	}
	if err = acknowledge(count); err != nil {
		c.log.Error("acknowledged offline queue loss count could not be cleared", "queue", queue, "count", count, "error", err)
	}
}
