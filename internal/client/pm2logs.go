package client

import (
	"context"
	"sort"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/logs"
)

type pm2LogCollector struct {
	pm2   *discovery.PM2
	files *fileCollector
}

func newPM2LogCollector(pm2 *discovery.PM2, dataDir string) *pm2LogCollector {
	files := newFileCollectorWithCursor(nil, dataDir, "pm2-log-cursors.json")
	files.noFollow = true
	return &pm2LogCollector{pm2: pm2, files: files}
}

func (c *pm2LogCollector) Collect(ctx context.Context) ([]logs.Record, error) {
	sources, err := c.pm2.LogFiles(ctx)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(sources))
	for path := range sources {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return c.files.CollectPaths(paths, sources)
}

func (c *pm2LogCollector) Commit() error { return c.files.Commit() }
