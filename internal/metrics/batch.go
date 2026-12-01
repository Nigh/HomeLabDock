package metrics

import "errors"

const MaxBatchSize = 128

type SnapshotBatch struct {
	Metrics []Snapshot `json:"metrics"`
}

func (b SnapshotBatch) Validate() error {
	if len(b.Metrics) < 1 || len(b.Metrics) > MaxBatchSize {
		return errors.New("host metric batch must contain 1 to 128 samples")
	}
	return nil
}
