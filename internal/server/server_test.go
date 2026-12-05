package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/storage"
	"github.com/Nigh/HomeLabDock/internal/tunnel"
)

func TestRetentionDaysDefaultsAndRejectsOutOfRangeValues(t *testing.T) {
	for _, name := range []string{"HOMELABDOCK_LOG_RETENTION_DAYS", "HOMELABDOCK_METRIC_RETENTION_DAYS"} {
		t.Setenv(name, "")
		got, err := retentionDays(name, 30)
		if err != nil || got != 30*24*time.Hour {
			t.Fatalf("default retention %s = %s err=%v", name, got, err)
		}
		t.Setenv(name, "3651")
		if _, err = retentionDays(name, 30); err == nil {
			t.Fatalf("out-of-range retention for %s was accepted", name)
		}
		t.Setenv(name, "7")
		got, err = retentionDays(name, 30)
		if err != nil || got != 7*24*time.Hour {
			t.Fatalf("configured retention %s = %s err=%v", name, got, err)
		}
	}
}

func TestLogMaintenanceIntervalConfiguration(t *testing.T) {
	const name = "HOMELABDOCK_LOG_MAINTENANCE_INTERVAL"
	t.Setenv(name, "")
	got, err := durationSetting(name, time.Hour, time.Minute, 24*time.Hour)
	if err != nil || got != time.Hour {
		t.Fatalf("default maintenance interval = %s err=%v", got, err)
	}
	t.Setenv(name, "15m")
	got, err = durationSetting(name, time.Hour, time.Minute, 24*time.Hour)
	if err != nil || got != 15*time.Minute {
		t.Fatalf("configured maintenance interval = %s err=%v", got, err)
	}
	for _, invalid := range []string{"bad", "30s", "25h"} {
		t.Setenv(name, invalid)
		if _, err = durationSetting(name, time.Hour, time.Minute, 24*time.Hour); err == nil {
			t.Fatalf("invalid maintenance interval %q was accepted", invalid)
		}
	}
}

func TestLogTailBoundsConcurrentStreams(t *testing.T) {
	admin := strings.Repeat("t", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()

	bodies := make([]io.ReadCloser, 0, cap(app.logTailSlots))
	defer func() {
		for _, body := range bodies {
			_ = body.Close()
		}
	}()
	for i := 0; i < cap(app.logTailSlots); i++ {
		request, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/logs/tail", nil)
		request.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := http.DefaultClient.Do(request)
		if requestErr != nil {
			t.Fatalf("open live tail %d: %v", i, requestErr)
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			t.Fatalf("open live tail %d returned %d", i, response.StatusCode)
		}
		line, readErr := bufio.NewReader(response.Body).ReadString('\n')
		if readErr != nil || line != ": connected\n" {
			response.Body.Close()
			t.Fatalf("live tail %d did not flush its connection frame: %q err=%v", i, line, readErr)
		}
		bodies = append(bodies, response.Body)
	}

	request, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/logs/tail", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusTooManyRequests || response.Header.Get("Retry-After") != "5" {
		t.Fatalf("excess live tail returned status=%d retry-after=%q", response.StatusCode, response.Header.Get("Retry-After"))
	}
}

type tailDeadlineWriter struct {
	headers   http.Header
	deadlines []time.Time
	flushed   bool
	writeErr  error
}

func (w *tailDeadlineWriter) Header() http.Header { return w.headers }
func (w *tailDeadlineWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}
func (w *tailDeadlineWriter) WriteHeader(int) {}
func (w *tailDeadlineWriter) Flush()          { w.flushed = true }
func (w *tailDeadlineWriter) SetWriteDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}

func TestWriteTailFrameBoundsSlowWriters(t *testing.T) {
	for _, tc := range []struct {
		name     string
		writeErr error
	}{
		{name: "flushes and clears deadline"},
		{name: "returns write failure", writeErr: io.ErrClosedPipe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &tailDeadlineWriter{headers: make(http.Header), writeErr: tc.writeErr}
			err := writeTailFrame(w, "frame")
			if len(w.deadlines) != 2 || w.deadlines[0].Before(time.Now().Add(29*time.Second)) || !w.deadlines[1].IsZero() {
				t.Fatalf("write deadlines = %v", w.deadlines)
			}
			if tc.writeErr != nil {
				if err != tc.writeErr {
					t.Fatalf("write error = %v, want %v", err, tc.writeErr)
				}
			} else if err != nil || !w.flushed {
				t.Fatalf("frame flush failed: err=%v flushed=%v", err, w.flushed)
			}
		})
	}
}

type stalledTailWriter struct{ net.Conn }

func (w *stalledTailWriter) Header() http.Header { return make(http.Header) }
func (w *stalledTailWriter) WriteHeader(int)     {}
func (w *stalledTailWriter) Flush()              {}
func (w *stalledTailWriter) SetWriteDeadline(deadline time.Time) error {
	if deadline.IsZero() {
		return w.Conn.SetWriteDeadline(time.Time{})
	}
	return w.Conn.SetWriteDeadline(time.Now().Add(30 * time.Millisecond))
}

func TestWriteTailFrameExitsWhenReaderStalls(t *testing.T) {
	writerConn, readerConn := net.Pipe()
	defer writerConn.Close()
	defer readerConn.Close()
	result := make(chan error, 1)
	go func() { result <- writeTailFrame(&stalledTailWriter{Conn: writerConn}, "blocked frame") }()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("tail write succeeded while the reader was stalled")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tail write remained blocked past its deadline")
	}
}

func TestEnrollmentAuthenticatedInventoryAndRestrictedTCPRelay(t *testing.T) {
	admin := strings.Repeat("a", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()

	jar, _ := cookiejar.New(nil)
	adminClient := &http.Client{Jar: jar}
	loginResponse, err := adminClient.Post(origin.URL+"/api/login", "application/json", strings.NewReader(`{"token":"`+admin+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	loginResponse.Body.Close()
	if loginResponse.StatusCode != http.StatusNoContent {
		t.Fatalf("admin login returned %d", loginResponse.StatusCode)
	}
	tailResponse, err := adminClient.Get(origin.URL + "/api/logs/tail")
	if err != nil {
		t.Fatal(err)
	}
	if tailResponse.StatusCode != http.StatusOK || tailResponse.Header.Get("Content-Type") != "text/event-stream" {
		tailResponse.Body.Close()
		t.Fatalf("log tail response: status=%d content-type=%q", tailResponse.StatusCode, tailResponse.Header.Get("Content-Type"))
	}
	tailReader := bufio.NewReader(tailResponse.Body)
	defer tailResponse.Body.Close()
	connected, err := tailReader.ReadString('\n')
	if err != nil || connected != ": connected\n" {
		t.Fatalf("log tail stream did not open: %q err=%v", connected, err)
	}

	resp, err := http.Get(origin.URL + "/api/nodes")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated inventory status = %d", resp.StatusCode)
	}

	message := []byte("ssh-stream-roundtrip")
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, acceptErr := echo.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer c.Close()
				got := make([]byte, len(message))
				if _, readErr := io.ReadFull(c, got); readErr == nil {
					_, _ = c.Write(got)
				}
			}()
		}
	}()
	_, portText, _ := net.SplitHostPort(echo.Addr().String())

	issue, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/enrollment-tokens", strings.NewReader(`{"node_name":"test-node"}`))
	issue.Header.Set("Authorization", "Bearer "+admin)
	issue.Header.Set("Content-Type", "application/json")
	issued, err := http.DefaultClient.Do(issue)
	if err != nil {
		t.Fatal(err)
	}
	var enrollmentResponse struct {
		Token string `json:"token"`
	}
	if err = json.NewDecoder(issued.Body).Decode(&enrollmentResponse); err != nil {
		t.Fatal(err)
	}
	issued.Body.Close()
	if issued.StatusCode != http.StatusOK || enrollmentResponse.Token == "" {
		t.Fatalf("enrollment token response: %d", issued.StatusCode)
	}
	enrollment := enrollmentResponse.Token

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clientData := t.TempDir()
	agent, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "test-node", SSH: echo.Addr().String(), DataDir: clientData, Token: enrollment, MetricsInterval: 50 * time.Millisecond, NetworkDiscovery: true}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	var nodeID string
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/nodes", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		r, e := http.DefaultClient.Do(req)
		if e != nil {
			return false
		}
		defer r.Body.Close()
		var payload struct {
			Nodes []struct {
				ID           string            `json:"id"`
				Name         string            `json:"name"`
				Connected    bool              `json:"connected"`
				LatestMetric *metrics.Snapshot `json:"latest_metric"`
			} `json:"nodes"`
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil {
			return false
		}
		if len(payload.Nodes) == 1 {
			nodeID = payload.Nodes[0].ID
		}
		return len(payload.Nodes) == 1 && payload.Nodes[0].Name == "test-node" && payload.Nodes[0].Connected && payload.Nodes[0].LatestMetric != nil
	})

	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries?node_id="+url.QueryEscape(nodeID), nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := http.DefaultClient.Do(req)
		if requestErr != nil {
			return false
		}
		defer response.Body.Close()
		var payload struct {
			Discoveries []storage.ObservedDiscovery `json:"discoveries"`
		}
		if json.NewDecoder(response.Body).Decode(&payload) != nil || len(payload.Discoveries) != 1 {
			return false
		}
		for _, socket := range payload.Discoveries[0].Connections {
			if socket.Protocol == "tcp" && socket.State == "established" {
				return true
			}
		}
		return false
	})
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/metrics?node_id="+url.QueryEscape(nodeID)+"&limit=1", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		r, e := http.DefaultClient.Do(req)
		if e != nil {
			return false
		}
		defer r.Body.Close()
		var p struct {
			Points []json.RawMessage `json:"points"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			return false
		}
		return len(p.Points) > 0
	})
	historyURL := origin.URL + "/api/metrics?node_id=" + url.QueryEscape(nodeID) + "&from=" + url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)) + "&max_points=120"
	historyRequest, _ := http.NewRequest(http.MethodGet, historyURL, nil)
	historyRequest.Header.Set("Authorization", "Bearer "+admin)
	historyResponse, err := http.DefaultClient.Do(historyRequest)
	if err != nil {
		t.Fatal(err)
	}
	var history struct {
		Points []json.RawMessage `json:"points"`
		Latest json.RawMessage   `json:"latest"`
	}
	metricDecodeErr := json.NewDecoder(historyResponse.Body).Decode(&history)
	historyResponse.Body.Close()
	if metricDecodeErr != nil || historyResponse.StatusCode != http.StatusOK || len(history.Points) == 0 || len(history.Latest) == 0 {
		t.Fatalf("metric history response: status=%d points=%d latest=%s err=%v", historyResponse.StatusCode, len(history.Points), history.Latest, metricDecodeErr)
	}
	invalidHistory, _ := http.NewRequest(http.MethodGet, strings.Replace(historyURL, "max_points=120", "max_points=1001", 1), nil)
	invalidHistory.Header.Set("Authorization", "Bearer "+admin)
	if response, requestErr := http.DefaultClient.Do(invalidHistory); requestErr != nil {
		t.Fatal(requestErr)
	} else {
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid metric history range returned %d", response.StatusCode)
		}
	}
	identityBytes, err := os.ReadFile(filepath.Join(clientData, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identity struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(identityBytes, &identity); err != nil {
		t.Fatal(err)
	}
	hostMetricAt := time.Now().UTC().Add(-10 * time.Minute)
	hostMetricPayload, _ := json.Marshal(metrics.SnapshotBatch{Metrics: []metrics.Snapshot{
		{CollectedAt: hostMetricAt, MemoryTotalBytes: 100, MemoryAvailableBytes: 25, MemoryUsedPercent: 75},
		{CollectedAt: hostMetricAt.Add(time.Minute), MemoryTotalBytes: 200, MemoryAvailableBytes: 50, MemoryUsedPercent: 75},
	}})
	unauthenticatedHostMetrics, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/metrics", bytes.NewReader(hostMetricPayload))
	unauthenticatedHostResponse, err := http.DefaultClient.Do(unauthenticatedHostMetrics)
	if err != nil {
		t.Fatal(err)
	}
	unauthenticatedHostResponse.Body.Close()
	if unauthenticatedHostResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated host metrics returned %d", unauthenticatedHostResponse.StatusCode)
	}
	authenticatedHostMetrics, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/metrics", bytes.NewReader(hostMetricPayload))
	authenticatedHostMetrics.Header.Set("Authorization", "Bearer "+identity.Token)
	authenticatedHostMetrics.Header.Set("Content-Type", "application/json")
	authenticatedHostResponse, err := http.DefaultClient.Do(authenticatedHostMetrics)
	if err != nil {
		t.Fatal(err)
	}
	authenticatedHostResponse.Body.Close()
	if authenticatedHostResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("offline host metric replay returned %d", authenticatedHostResponse.StatusCode)
	}
	hostHistoryURL := origin.URL + "/api/metrics?node_id=" + url.QueryEscape(nodeID) + "&from=" + url.QueryEscape(hostMetricAt.Add(-time.Minute).Format(time.RFC3339Nano)) + "&until=" + url.QueryEscape(hostMetricAt.Add(2*time.Minute).Format(time.RFC3339Nano)) + "&max_points=10"
	hostHistoryRequest, _ := http.NewRequest(http.MethodGet, hostHistoryURL, nil)
	hostHistoryRequest.Header.Set("Authorization", "Bearer "+admin)
	hostHistoryResponse, err := http.DefaultClient.Do(hostHistoryRequest)
	if err != nil {
		t.Fatal(err)
	}
	var hostHistory struct {
		Points []metrics.Snapshot `json:"points"`
	}
	hostHistoryDecodeErr := json.NewDecoder(hostHistoryResponse.Body).Decode(&hostHistory)
	hostHistoryResponse.Body.Close()
	if hostHistoryDecodeErr != nil || hostHistoryResponse.StatusCode != http.StatusOK || len(hostHistory.Points) < 2 || hostHistory.Points[0].MemoryTotalBytes != 100 || hostHistory.Points[1].MemoryTotalBytes != 200 {
		t.Fatalf("offline host metrics not queryable: status=%d points=%+v err=%v", hostHistoryResponse.StatusCode, hostHistory.Points, hostHistoryDecodeErr)
	}
	serviceMetricAt := time.Now().UTC().Add(-2 * time.Hour)
	serviceCPU := 37.5
	serviceMetricPayload, _ := json.Marshal(discovery.ServiceMetricBatch{Metrics: []discovery.ServiceMetric{{ServiceID: "docker-replayed", CollectedAt: serviceMetricAt, CPUPercent: &serviceCPU, MemoryUsedBytes: 4096}}})
	unauthenticatedMetricUpload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/service-metrics", bytes.NewReader(serviceMetricPayload))
	unauthenticatedMetricResponse, err := http.DefaultClient.Do(unauthenticatedMetricUpload)
	if err != nil {
		t.Fatal(err)
	}
	unauthenticatedMetricResponse.Body.Close()
	if unauthenticatedMetricResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated service metrics returned %d", unauthenticatedMetricResponse.StatusCode)
	}
	serviceMetricUpload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/service-metrics", bytes.NewReader(serviceMetricPayload))
	serviceMetricUpload.Header.Set("Authorization", "Bearer "+identity.Token)
	serviceMetricUpload.Header.Set("Content-Type", "application/json")
	replayUploadResponse, err := http.DefaultClient.Do(serviceMetricUpload)
	if err != nil {
		t.Fatal(err)
	}
	replayUploadResponse.Body.Close()
	if replayUploadResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("authenticated historical service metric upload returned %d", replayUploadResponse.StatusCode)
	}
	serviceMetricQuery := url.Values{"node_id": {nodeID}, "service_id": {"docker-replayed"}, "from": {serviceMetricAt.Add(-time.Minute).Format(time.RFC3339Nano)}, "until": {serviceMetricAt.Add(time.Minute).Format(time.RFC3339Nano)}}
	serviceMetricHistoryRequest, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/service-metrics?"+serviceMetricQuery.Encode(), nil)
	serviceMetricHistoryRequest.Header.Set("Authorization", "Bearer "+admin)
	replayHistoryResponse, err := http.DefaultClient.Do(serviceMetricHistoryRequest)
	if err != nil {
		t.Fatal(err)
	}
	var replayedServiceMetrics struct {
		Points []discovery.ServiceMetric `json:"points"`
	}
	replayDecodeErr := json.NewDecoder(replayHistoryResponse.Body).Decode(&replayedServiceMetrics)
	replayHistoryResponse.Body.Close()
	if replayDecodeErr != nil || replayHistoryResponse.StatusCode != http.StatusOK || len(replayedServiceMetrics.Points) != 1 || replayedServiceMetrics.Points[0].CPUPercent == nil || *replayedServiceMetrics.Points[0].CPUPercent != serviceCPU {
		t.Fatalf("replayed service metrics were not queryable: status=%d points=%+v err=%v", replayHistoryResponse.StatusCode, replayedServiceMetrics.Points, replayDecodeErr)
	}
	logAt := time.Now().UTC()
	logBatch, _ := json.Marshal(map[string]any{"records": []map[string]any{{"id": "integration-log", "timestamp": logAt, "service": "relay", "source": "test.log", "severity": "INFO", "message": "streamed export works"}}})
	logUpload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", strings.NewReader(string(logBatch)))
	logUpload.Header.Set("Authorization", "Bearer "+identity.Token)
	logUpload.Header.Set("Content-Type", "application/json")
	logUploadResponse, err := http.DefaultClient.Do(logUpload)
	if err != nil {
		t.Fatal(err)
	}
	logUploadResponse.Body.Close()
	if logUploadResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("log upload returned %d", logUploadResponse.StatusCode)
	}
	tailed := make(chan bool, 1)
	go func() {
		for {
			line, readErr := tailReader.ReadString('\n')
			if readErr != nil {
				tailed <- false
				return
			}
			if strings.HasPrefix(line, "data: ") {
				var entry struct {
					ID string `json:"id"`
				}
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &entry) == nil && entry.ID == "integration-log" {
					tailed <- true
					return
				}
			}
		}
	}()
	select {
	case ok := <-tailed:
		if !ok {
			t.Fatal("log tail closed before delivering the new record")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live log stream did not deliver the uploaded record")
	}
	logExport, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/logs/export?host=test-node&service=relay&since="+url.QueryEscape(logAt.Add(-time.Minute).Format(time.RFC3339))+"&until="+url.QueryEscape(logAt.Add(time.Minute).Format(time.RFC3339)), nil)
	logExport.Header.Set("Authorization", "Bearer "+admin)
	logExportResponse, err := http.DefaultClient.Do(logExport)
	if err != nil {
		t.Fatal(err)
	}
	var exportedLog struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	if logExportResponse.StatusCode != http.StatusOK || !strings.Contains(logExportResponse.Header.Get("Content-Type"), "application/x-ndjson") || json.NewDecoder(logExportResponse.Body).Decode(&exportedLog) != nil || exportedLog.ID != "integration-log" || exportedLog.Message != "streamed export works" {
		logExportResponse.Body.Close()
		t.Fatalf("unexpected streaming log export: status=%d log=%+v", logExportResponse.StatusCode, exportedLog)
	}
	logExportResponse.Body.Close()
	filteredTailRequest, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/logs/tail?q=needle", nil)
	filteredTailCtx, cancelFilteredTail := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancelFilteredTail()
	filteredTailRequest = filteredTailRequest.WithContext(filteredTailCtx)
	filteredTailResponse, err := adminClient.Do(filteredTailRequest)
	if err != nil || filteredTailResponse.StatusCode != http.StatusOK {
		if filteredTailResponse != nil {
			filteredTailResponse.Body.Close()
		}
		t.Fatalf("filtered live tail did not open: response=%v err=%v", filteredTailResponse, err)
	}
	filteredTailReader := bufio.NewReader(filteredTailResponse.Body)
	if line, readErr := filteredTailReader.ReadString('\n'); readErr != nil || line != ": connected\n" {
		filteredTailResponse.Body.Close()
		t.Fatalf("filtered live tail did not connect: %q err=%v", line, readErr)
	}
	for batch := 0; batch < 5; batch++ {
		records := make([]map[string]any, 128)
		for i := range records {
			index := batch*128 + i
			records[i] = map[string]any{"id": fmt.Sprintf("irrelevant-%04d", index), "timestamp": time.Now().UTC(), "service": "relay", "source": "test.log", "severity": "INFO", "message": "filtered background event"}
		}
		body, marshalErr := json.Marshal(map[string]any{"records": records})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		upload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", strings.NewReader(string(body)))
		upload.Header.Set("Authorization", "Bearer "+identity.Token)
		upload.Header.Set("Content-Type", "application/json")
		uploadResponse, uploadErr := http.DefaultClient.Do(upload)
		if uploadErr != nil || uploadResponse.StatusCode != http.StatusAccepted {
			if uploadResponse != nil {
				uploadResponse.Body.Close()
			}
			t.Fatalf("irrelevant log batch %d upload failed: response=%v err=%v", batch, uploadResponse, uploadErr)
		}
		uploadResponse.Body.Close()
	}
	var checkpoint int64
	for {
		line, readErr := filteredTailReader.ReadString('\n')
		if readErr != nil {
			filteredTailResponse.Body.Close()
			t.Fatalf("filtered live tail closed before cursor checkpoint: %v", readErr)
		}
		if strings.HasPrefix(line, "id: ") {
			checkpoint, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id: ")), 10, 64)
		}
		if line == "event: log\n" {
			filteredTailResponse.Body.Close()
			t.Fatal("filtered live tail delivered a record that did not match its query")
		}
		if line == "event: cursor\n" && checkpoint >= 640 {
			break
		}
	}
	filteredTailResponse.Body.Close()
	if checkpoint < 640 {
		t.Fatalf("filtered live tail checkpoint %d did not advance past the uploaded burst", checkpoint)
	}
	resumeRequest, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/logs/tail?q=needle", nil)
	resumeRequest = resumeRequest.WithContext(filteredTailCtx)
	resumeRequest.Header.Set("Last-Event-ID", strconv.FormatInt(checkpoint, 10))
	resumeResponse, err := adminClient.Do(resumeRequest)
	if err != nil || resumeResponse.StatusCode != http.StatusOK {
		if resumeResponse != nil {
			resumeResponse.Body.Close()
		}
		t.Fatalf("filtered live tail did not resume: response=%v err=%v", resumeResponse, err)
	}
	resumeReader := bufio.NewReader(resumeResponse.Body)
	if line, readErr := resumeReader.ReadString('\n'); readErr != nil || line != ": connected\n" {
		resumeResponse.Body.Close()
		t.Fatalf("resumed live tail did not connect: %q err=%v", line, readErr)
	}
	matchingRecord, _ := json.Marshal(map[string]any{"records": []map[string]any{{"id": "needle-after-reconnect", "timestamp": time.Now().UTC(), "service": "relay", "source": "test.log", "severity": "INFO", "message": "needle after reconnect"}}})
	matchingUpload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", strings.NewReader(string(matchingRecord)))
	matchingUpload.Header.Set("Authorization", "Bearer "+identity.Token)
	matchingUpload.Header.Set("Content-Type", "application/json")
	matchingResponse, err := http.DefaultClient.Do(matchingUpload)
	if err != nil || matchingResponse.StatusCode != http.StatusAccepted {
		if matchingResponse != nil {
			matchingResponse.Body.Close()
		}
		resumeResponse.Body.Close()
		t.Fatalf("matching log upload after reconnect failed: response=%v err=%v", matchingResponse, err)
	}
	matchingResponse.Body.Close()
	resumed := false
	for !resumed {
		line, readErr := resumeReader.ReadString('\n')
		if readErr != nil {
			resumeResponse.Body.Close()
			t.Fatalf("resumed tail closed before matching log: %v", readErr)
		}
		if strings.HasPrefix(line, "data: ") {
			var entry struct {
				ID string `json:"id"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &entry) == nil {
				if entry.ID != "needle-after-reconnect" {
					resumeResponse.Body.Close()
					t.Fatalf("resumed tail replayed unexpected filtered record %q", entry.ID)
				}
				resumed = true
			}
		}
	}
	resumeResponse.Body.Close()
	observedAt := time.Now().UTC()
	cpuValue := 25.0
	snapshot, _ := json.Marshal(map[string]any{"collected_at": observedAt, "services": []any{
		map[string]any{"id": "docker-test", "name": "test", "runtime": "docker", "runtime_id": "container-1", "state": "running", "observed_at": observedAt, "ports": []int{8080}},
		map[string]any{"id": "frp-test", "name": "nas-web", "runtime": "frp", "runtime_id": "nas-web", "state": "configured", "observed_at": observedAt, "ports": []int{8080}, "frp": map[string]any{"role": "client", "proxy_type": "tcp", "server_address": "relay.example.net", "server_port": 7000, "local_address": "127.0.0.1", "local_port": 8080, "remote_port": 18080}},
	}, "service_metrics": []any{map[string]any{"service_id": "docker-test", "collected_at": observedAt, "cpu_percent": cpuValue, "memory_used_bytes": 3145728, "memory_limit_bytes": 10485760}}, "connections": []any{map[string]any{"id": "net-test", "protocol": "tcp", "local_address": "127.0.0.1", "local_port": 22, "remote_address": "192.0.2.8", "remote_port": 50432, "state": "established", "count": 1}}})
	upload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/discoveries", strings.NewReader(string(snapshot)))
	upload.Header.Set("Authorization", "Bearer "+identity.Token)
	upload.Header.Set("Content-Type", "application/json")
	uploadResponse, err := http.DefaultClient.Do(upload)
	if err != nil {
		t.Fatal(err)
	}
	uploadResponse.Body.Close()
	if uploadResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("discovery upload returned %d", uploadResponse.StatusCode)
	}
	query, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries?node_id="+url.QueryEscape(nodeID), nil)
	query.Header.Set("Authorization", "Bearer "+admin)
	queryResponse, err := http.DefaultClient.Do(query)
	if err != nil {
		t.Fatal(err)
	}
	var discovered struct {
		Discoveries []struct {
			Host     string `json:"host"`
			Services []struct {
				Name  string `json:"name"`
				State string `json:"state"`
				FRP   struct {
					Role       string `json:"role"`
					ServerPort int    `json:"server_port"`
					LocalPort  int    `json:"local_port"`
					RemotePort int    `json:"remote_port"`
				} `json:"frp"`
			} `json:"services"`
			ServiceMetrics []discovery.ServiceMetric `json:"service_metrics"`
			Connections    []struct {
				Protocol      string `json:"protocol"`
				LocalPort     int    `json:"local_port"`
				RemoteAddress string `json:"remote_address"`
				RemotePort    int    `json:"remote_port"`
			} `json:"connections"`
		} `json:"discoveries"`
	}
	decodeErr := json.NewDecoder(queryResponse.Body).Decode(&discovered)
	queryResponse.Body.Close()
	if decodeErr != nil || queryResponse.StatusCode != http.StatusOK || len(discovered.Discoveries) != 1 || discovered.Discoveries[0].Host != "test-node" || len(discovered.Discoveries[0].Services) != 2 || discovered.Discoveries[0].Services[0].Name != "test" || discovered.Discoveries[0].Services[1].Name != "nas-web" || discovered.Discoveries[0].Services[1].State != "configured" || discovered.Discoveries[0].Services[1].FRP.Role != "client" || discovered.Discoveries[0].Services[1].FRP.ServerPort != 7000 || discovered.Discoveries[0].Services[1].FRP.LocalPort != 8080 || discovered.Discoveries[0].Services[1].FRP.RemotePort != 18080 || len(discovered.Discoveries[0].Connections) != 1 || discovered.Discoveries[0].Connections[0].Protocol != "tcp" || discovered.Discoveries[0].Connections[0].RemoteAddress != "192.0.2.8" || len(discovered.Discoveries[0].ServiceMetrics) != 1 || discovered.Discoveries[0].ServiceMetrics[0].CPUPercent == nil || *discovered.Discoveries[0].ServiceMetrics[0].CPUPercent != 25 {
		t.Fatalf("discovery query: %+v err=%v status=%d", discovered, decodeErr, queryResponse.StatusCode)
	}
	serviceMetricURL := origin.URL + "/api/service-metrics?node_id=" + url.QueryEscape(nodeID) + "&service_id=docker-test&from=" + url.QueryEscape(observedAt.Add(-time.Hour).Format(time.RFC3339Nano)) + "&max_points=120"
	serviceMetricRequest, _ := http.NewRequest(http.MethodGet, serviceMetricURL, nil)
	serviceMetricRequest.Header.Set("Authorization", "Bearer "+admin)
	serviceMetricResponse, err := http.DefaultClient.Do(serviceMetricRequest)
	if err != nil {
		t.Fatal(err)
	}
	var serviceMetricResult struct {
		Points []discovery.ServiceMetric `json:"points"`
	}
	serviceMetricDecodeErr := json.NewDecoder(serviceMetricResponse.Body).Decode(&serviceMetricResult)
	serviceMetricResponse.Body.Close()
	if serviceMetricDecodeErr != nil || serviceMetricResponse.StatusCode != http.StatusOK || len(serviceMetricResult.Points) != 1 || serviceMetricResult.Points[0].MemoryUsedBytes != 3145728 {
		t.Fatalf("service metric history: status=%d points=%+v err=%v", serviceMetricResponse.StatusCode, serviceMetricResult.Points, serviceMetricDecodeErr)
	}
	serviceHistoryRequest, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries/history?node_id="+url.QueryEscape(nodeID)+"&limit=10", nil)
	serviceHistoryRequest.Header.Set("Authorization", "Bearer "+admin)
	serviceHistoryResponse, err := http.DefaultClient.Do(serviceHistoryRequest)
	if err != nil {
		t.Fatal(err)
	}
	var serviceHistory struct {
		Schema       int `json:"schema_version"`
		Observations []struct {
			Service discovery.Service `json:"service"`
		} `json:"observations"`
	}
	historyErr := json.NewDecoder(serviceHistoryResponse.Body).Decode(&serviceHistory)
	serviceHistoryResponse.Body.Close()
	if historyErr != nil || serviceHistoryResponse.StatusCode != http.StatusOK || serviceHistory.Schema != 1 || len(serviceHistory.Observations) != 2 {
		t.Fatalf("discovery service history: status=%d body=%+v err=%v", serviceHistoryResponse.StatusCode, serviceHistory, historyErr)
	}
	failedSnapshot, _ := json.Marshal(map[string]any{"collected_at": time.Now().UTC(), "collector_status": "error", "collector_error": "Docker socket unavailable", "services": []any{}})
	failedUpload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/discoveries", strings.NewReader(string(failedSnapshot)))
	failedUpload.Header.Set("Authorization", "Bearer "+identity.Token)
	failedUploadResponse, err := http.DefaultClient.Do(failedUpload)
	if err != nil {
		t.Fatal(err)
	}
	failedUploadResponse.Body.Close()
	if failedUploadResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("collector error update returned %d", failedUploadResponse.StatusCode)
	}
	query, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries?node_id="+url.QueryEscape(nodeID), nil)
	query.Header.Set("Authorization", "Bearer "+admin)
	queryResponse, err = http.DefaultClient.Do(query)
	if err != nil {
		t.Fatal(err)
	}
	var afterFailure struct {
		Discoveries []struct {
			CollectorStatus string `json:"collector_status"`
			Connections     []struct {
				ID string `json:"id"`
			} `json:"connections"`
			Services []struct {
				Name    string `json:"name"`
				Runtime string `json:"runtime"`
			} `json:"services"`
		} `json:"discoveries"`
	}
	decodeErr = json.NewDecoder(queryResponse.Body).Decode(&afterFailure)
	queryResponse.Body.Close()
	if decodeErr != nil || queryResponse.StatusCode != http.StatusOK || len(afterFailure.Discoveries) != 1 || afterFailure.Discoveries[0].CollectorStatus != "error" || len(afterFailure.Discoveries[0].Services) != 2 || afterFailure.Discoveries[0].Services[1].Runtime != "frp" || len(afterFailure.Discoveries[0].Connections) != 1 || afterFailure.Discoveries[0].Connections[0].ID != "net-test" {
		t.Fatalf("collector error removed last observations: %+v err=%v", afterFailure, decodeErr)
	}
	partialAt := time.Now().UTC()
	partialSnapshot, _ := json.Marshal(map[string]any{"collected_at": partialAt, "collector_status": "error", "collector_error": "PM2 daemon unavailable", "services": []any{
		map[string]any{"id": "systemd-ssh", "name": "ssh.service", "runtime": "systemd", "runtime_id": "ssh.service", "state": "running", "observed_at": partialAt},
	}})
	partialUpload, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/discoveries", strings.NewReader(string(partialSnapshot)))
	partialUpload.Header.Set("Authorization", "Bearer "+identity.Token)
	partialUpload.Header.Set("Content-Type", "application/json")
	partialResponse, err := http.DefaultClient.Do(partialUpload)
	if err != nil {
		t.Fatal(err)
	}
	partialResponse.Body.Close()
	if partialResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("partial discovery upload returned %d", partialResponse.StatusCode)
	}
	query, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries?node_id="+url.QueryEscape(nodeID), nil)
	query.Header.Set("Authorization", "Bearer "+admin)
	queryResponse, err = http.DefaultClient.Do(query)
	if err != nil {
		t.Fatal(err)
	}
	var partialResult struct {
		Discoveries []struct {
			CollectorStatus string `json:"collector_status"`
			CollectorError  string `json:"collector_error"`
			Services        []struct {
				Runtime string `json:"runtime"`
				Name    string `json:"name"`
			} `json:"services"`
		} `json:"discoveries"`
	}
	decodeErr = json.NewDecoder(queryResponse.Body).Decode(&partialResult)
	queryResponse.Body.Close()
	if decodeErr != nil || queryResponse.StatusCode != http.StatusOK || len(partialResult.Discoveries) != 1 || partialResult.Discoveries[0].CollectorStatus != "error" || partialResult.Discoveries[0].CollectorError != "PM2 daemon unavailable" || len(partialResult.Discoveries[0].Services) != 1 || partialResult.Discoveries[0].Services[0].Runtime != "systemd" {
		t.Fatalf("partial discovery observations were not retained: %+v err=%v", partialResult, decodeErr)
	}

	if _, resp, err := websocket.DefaultDialer.Dial(wsURL(t, origin.URL+"/api/node/connect"), authHeader(enrollment)); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("consumed enrollment credential was accepted again")
	}

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(t, origin.URL+"/api/dial?node=test-node&port="+portText), authHeader(admin))
	if err != nil {
		t.Fatal(err)
	}
	stream := tunnel.NewMessageConn(conn)
	if _, err = stream.Write(message); err != nil {
		t.Fatal(err)
	}
	_ = stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(message))
	if _, err = io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(message) {
		t.Fatalf("round trip = %q", got)
	}
	_ = stream.SetReadDeadline(time.Time{})
	if err = stream.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err = stream.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("half-close read error = %v, want EOF", err)
	}
	_ = stream.Close()

	bad, _, err := websocket.DefaultDialer.Dial(wsURL(t, origin.URL+"/api/dial?node=test-node&port="+strconv.Itoa(mustPort(t, portText)+1)), authHeader(admin))
	if err != nil {
		t.Fatal(err)
	}
	badStream := tunnel.NewMessageConn(bad)
	_ = badStream.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err = badStream.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("non-configured port read error = %v, want EOF", err)
	}
	_ = badStream.Close()

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("client did not stop")
	}
	waitFor(t, 3*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/nodes", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		r, e := http.DefaultClient.Do(req)
		if e != nil {
			return false
		}
		defer r.Body.Close()
		var p struct {
			Nodes []struct {
				Connected bool `json:"connected"`
			} `json:"nodes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		return len(p.Nodes) == 1 && !p.Nodes[0].Connected
	})
}

func TestConfiguredLogBatchUsesNodeCredentialAndIsQueryable(t *testing.T) {
	admin := strings.Repeat("b", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	enrollment, err := app.hub.CreateEnrollment("log-node")
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "log-node", SSH: "127.0.0.1:22", DataDir: dataDir, Token: enrollment}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(dataDir + "/identity.json")
		return err == nil
	})
	identity, err := os.ReadFile(dataDir + "/identity.json")
	if err != nil {
		t.Fatal(err)
	}
	var clientIdentity struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(identity, &clientIdentity); err != nil || clientIdentity.Token == "" {
		t.Fatalf("missing persistent node credential: %v", err)
	}
	body := `{"records":[{"id":"log-1","timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","service":"api","source":"/var/log/api.log","stream":"file","severity":"ERROR","message":"upstream timeout"}]}`
	request, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+clientIdentity.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("log ingestion status: %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/logs?q=timeout", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Logs []struct {
			Host    string `json:"host"`
			Message string `json:"message"`
		} `json:"logs"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || len(result.Logs) != 1 || result.Logs[0].Host != "log-node" {
		t.Fatalf("log query: status=%d results=%+v err=%v", response.StatusCode, result.Logs, err)
	}
	cancel()
	<-done
}

func TestDeclaredInventoryAPIIsAuthenticatedAndValidatesBeforeWrite(t *testing.T) {
	admin := strings.Repeat("c", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	response, err := http.Get(origin.URL + "/api/inventory")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("public inventory status = %d", response.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodPut, origin.URL+"/api/inventory/hosts.yaml", strings.NewReader("schema_version: 1\nhosts:\n  - id: nas-home\n    name: home-nas\n"))
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("valid inventory update status = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/inventory", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Inventory struct {
			Hosts []struct {
				Name string `json:"name"`
			} `json:"hosts"`
		} `json:"inventory"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || len(result.Inventory.Hosts) != 1 || result.Inventory.Hosts[0].Name != "home-nas" {
		response.Body.Close()
		t.Fatalf("inventory read after update: status=%d result=%+v err=%v", response.StatusCode, result, err)
	}
	response.Body.Close()
	request, _ = http.NewRequest(http.MethodPut, origin.URL+"/api/inventory/hosts.yaml", strings.NewReader("schema_version: 1\nhosts:\n  - id: bad\\nname: alias\n"))
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid inventory update status = %d", response.StatusCode)
	}
}

func TestLoginSetsHttpOnlySessionAndLogoutRevokesIt(t *testing.T) {
	app, err := New(t.TempDir(), strings.Repeat("a", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(app.Handler())
	defer s.Close()
	resp, err := http.Post(s.URL+"/api/login", "application/json", strings.NewReader(fmt.Sprintf(`{"token":%q}`, strings.Repeat("a", 40))))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("login status = %d", resp.StatusCode)
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "homelabdock_session" {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly {
		t.Fatal("login did not set an HTTP-only session cookie")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, s.URL+"/api/me", nil)
	req.AddCookie(cookie)
	check, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	check.Body.Close()
	if check.StatusCode != http.StatusOK {
		t.Fatalf("session status = %d", check.StatusCode)
	}
	logout, _ := http.NewRequest(http.MethodPost, s.URL+"/api/logout", nil)
	logout.AddCookie(cookie)
	done, err := client.Do(logout)
	if err != nil {
		t.Fatal(err)
	}
	done.Body.Close()
	req, _ = http.NewRequest(http.MethodGet, s.URL+"/api/me", nil)
	req.AddCookie(cookie)
	check, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	check.Body.Close()
	if check.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d", check.StatusCode)
	}
}

func TestSettingsEndpointRequiresAuthenticationAndOmitsCredentials(t *testing.T) {
	t.Setenv("HOMELABDOCK_LOG_QUOTA_BYTES", "2147483648")
	t.Setenv("HOMELABDOCK_LOG_RETENTION_DAYS", "17")
	t.Setenv("HOMELABDOCK_METRIC_RETENTION_DAYS", "90")
	t.Setenv("HOMELABDOCK_LOG_MAINTENANCE_INTERVAL", "30m")
	admin := strings.Repeat("s", 40)
	dataDir := t.TempDir()
	app, err := New(dataDir, admin, true, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	unauthorized, err := http.Get(server.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated settings status = %d", unauthorized.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/api/settings", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		SchemaVersion          int             `json:"schema_version"`
		SecureCookie           bool            `json:"secure_cookie"`
		SessionLifetimeSeconds int             `json:"session_lifetime_seconds"`
		GitRemoteConfigured    bool            `json:"git_remote_configured"`
		LogRetentionDays       int             `json:"log_retention_days"`
		MetricRetentionDays    int             `json:"metric_retention_days"`
		LogQuotaBytes          int64           `json:"log_quota_bytes"`
		LogMaintenanceSeconds  int             `json:"log_maintenance_interval_seconds"`
		SecretsConfigured      bool            `json:"secrets_configured"`
		AdminToken             string          `json:"admin_token"`
		PendingRestart         bool            `json:"pending_restart"`
		PendingSettings        runtimeSettings `json:"pending_settings"`
		SettingsSource         string          `json:"settings_source"`
	}
	if err = json.Unmarshal(payload, &settings); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"admin_token", "age_identity", "sops_identity", "git_ssh_key", "ssh_private_key"} {
		if _, exists := fields[key]; exists {
			t.Fatalf("settings response exposed credential field %q", key)
		}
	}
	if response.StatusCode != http.StatusOK || settings.SchemaVersion != 1 || !settings.SecureCookie || settings.SessionLifetimeSeconds != 86400 || settings.GitRemoteConfigured || settings.LogRetentionDays != 17 || settings.MetricRetentionDays != 90 || settings.LogQuotaBytes != 2<<30 || settings.LogMaintenanceSeconds != 1800 || settings.SecretsConfigured || settings.AdminToken != "" || settings.PendingRestart || settings.PendingSettings.LogRetentionDays != 17 {
		t.Fatalf("unexpected or unsafe settings response: status=%d settings=%+v", response.StatusCode, settings)
	}

	update := func(body string) int {
		t.Helper()
		request, _ := http.NewRequest(http.MethodPut, server.URL+"/api/settings", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+admin)
		request.Header.Set("Content-Type", "application/json")
		result, requestErr := http.DefaultClient.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		defer result.Body.Close()
		return result.StatusCode
	}
	shorter := `{"schema_version":1,"log_retention_days":5,"metric_retention_days":30,"log_quota_bytes":3221225472,"log_maintenance_interval_seconds":600}`
	unauthorizedUpdate, _ := http.NewRequest(http.MethodPut, server.URL+"/api/settings", strings.NewReader(shorter))
	unauthorizedResponse, err := http.DefaultClient.Do(unauthorizedUpdate)
	if err != nil {
		t.Fatal(err)
	}
	unauthorizedResponse.Body.Close()
	if unauthorizedResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated settings update status = %d", unauthorizedResponse.StatusCode)
	}
	if status := update(shorter); status != http.StatusConflict {
		t.Fatalf("unconfirmed retention decrease status = %d", status)
	}
	shorter = strings.TrimSuffix(shorter, "}") + `,"confirm_retention_decrease":true}`
	if status := update(shorter); status != http.StatusNoContent {
		t.Fatalf("confirmed settings update status = %d", status)
	}
	if err = app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	server.Close()
	app, err = New(dataDir, admin, true, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	server = httptest.NewServer(app.Handler())
	defer server.Close()
	request, _ = http.NewRequest(http.MethodGet, server.URL+"/api/settings", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if err = json.NewDecoder(response.Body).Decode(&settings); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || settings.LogRetentionDays != 5 || settings.MetricRetentionDays != 30 || settings.LogQuotaBytes != 3<<30 || settings.LogMaintenanceSeconds != 600 || settings.PendingRestart || settings.PendingSettings.LogRetentionDays != 5 || settings.SettingsSource != "saved configuration" {
		t.Fatalf("saved settings were not applied after restart: status=%d settings=%+v", response.StatusCode, settings)
	}
	reset, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/settings?confirm_retention_decrease=true", nil)
	reset.Header.Set("Authorization", "Bearer "+admin)
	resetResponse, err := http.DefaultClient.Do(reset)
	if err != nil {
		t.Fatal(err)
	}
	resetResponse.Body.Close()
	if resetResponse.StatusCode != http.StatusNoContent {
		t.Fatalf("settings reset status = %d", resetResponse.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, server.URL+"/api/settings", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if err = json.NewDecoder(response.Body).Decode(&settings); err != nil {
		t.Fatal(err)
	}
	if !settings.PendingRestart || settings.PendingSettings.LogRetentionDays != 17 || settings.PendingSettings.MetricRetentionDays != 90 || settings.SettingsSource != "environment on next start" {
		t.Fatalf("environment settings were not staged after reset: %+v", settings)
	}
}

func TestAuditEndpointRequiresSessionAndReportsSuccessfulLogin(t *testing.T) {
	admin := strings.Repeat("u", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(app.Handler())
	defer s.Close()
	unauthorized, err := http.Get(s.URL + "/api/audit")
	if err != nil {
		t.Fatal(err)
	}
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated audit status = %d", unauthorized.StatusCode)
	}
	invalid, err := http.Post(s.URL+"/api/login", "application/json", strings.NewReader(`{"token":"wrong"}`))
	if err != nil {
		t.Fatal(err)
	}
	invalid.Body.Close()
	if invalid.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid login status = %d", invalid.StatusCode)
	}
	login, err := http.Post(s.URL+"/api/login", "application/json", strings.NewReader(fmt.Sprintf(`{"token":%q}`, admin)))
	if err != nil {
		t.Fatal(err)
	}
	defer login.Body.Close()
	if login.StatusCode != http.StatusNoContent {
		t.Fatalf("login status = %d", login.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, s.URL+"/api/audit?limit=10", nil)
	request.AddCookie(login.Cookies()[0])
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body struct {
		Events []struct {
			Actor   string `json:"actor"`
			Action  string `json:"action"`
			Target  string `json:"target"`
			Outcome string `json:"outcome"`
		} `json:"events"`
	}
	if err = json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusOK || len(body.Events) != 2 || body.Events[0].Action != "auth.login" || body.Events[0].Actor != "admin" || body.Events[0].Outcome != "success" || body.Events[1].Action != "auth.login" || body.Events[1].Actor != "anonymous" || body.Events[1].Target != "admin" || body.Events[1].Outcome != "rejected" {
		t.Fatalf("audit response status=%d events=%+v err=%v", response.StatusCode, body.Events, err)
	}
}

func nilLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
func authHeader(token string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	return h
}
func wsURL(t *testing.T, v string) string {
	t.Helper()
	u, err := url.Parse(v)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme == "http" {
		u.Scheme = "ws"
	}
	return u.String()
}
func mustPort(t *testing.T, v string) int {
	t.Helper()
	p, err := strconv.Atoi(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func waitFor(t *testing.T, d time.Duration, fn func() bool) {
	t.Helper()
	until := time.Now().Add(d)
	for time.Now().Before(until) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached before deadline")
}

func TestGitSyncAPIRequiresAuthenticationAndReportsLocalWorkspace(t *testing.T) {
	admin := strings.Repeat("g", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	response, err := http.Get(origin.URL + "/api/git/status")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated Git status = %d", response.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/git/sync", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("Origin", "https://attacker.invalid")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin Git mutation = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodPost, origin.URL+"/api/git/sync", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("sync trigger = %d", response.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	for app.gitRunning.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if app.gitRunning.Load() {
		t.Fatal("local Git sync did not finish")
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/git/status", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Local   string `json:"local_revision"`
		Remote  string `json:"remote"`
		Syncing bool   `json:"syncing"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || result.Local == "" || result.Remote != "" || result.Syncing {
		t.Fatalf("local Git status: %+v err=%v status=%d", result, err, response.StatusCode)
	}
}

func TestWorkspaceRuntimeStatusAndDailySnapshotExport(t *testing.T) {
	dataDir := t.TempDir()
	app, err := New(dataDir, strings.Repeat("s", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err = app.publishStatus(true); err != nil {
		t.Fatal(err)
	}
	if err = app.hub.RecordAudit("test", "test.event", "target", "success"); err != nil {
		t.Fatal(err)
	}
	if err = app.publishStatus(false); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(dataDir, "workspace")
	for _, name := range []string{"hosts.json", "services.json", "connections.json"} {
		path := filepath.Join(workspace, "runtime", "status", name)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		var header struct {
			Schema int       `json:"schema_version"`
			AsOf   time.Time `json:"as_of"`
		}
		if json.Unmarshal(data, &header) != nil || header.Schema != 1 || header.AsOf.IsZero() {
			t.Fatalf("invalid runtime status %s: %s", name, data)
		}
		info, statErr := os.Stat(path)
		if statErr != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("unsafe status file mode for %s: %v %v", name, info, statErr)
		}
	}
	auditPath := filepath.Join(workspace, "runtime", "audit", "events.json")
	auditData, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Schema int                  `json:"schema_version"`
		Events []storage.AuditEvent `json:"events"`
	}
	if json.Unmarshal(auditData, &audit) != nil || audit.Schema != 1 || len(audit.Events) != 1 || audit.Events[0].Action != "test.event" {
		t.Fatalf("invalid runtime audit export: %s", auditData)
	}
	snapshot := filepath.Join(workspace, "snapshots", "state-"+time.Now().UTC().Format("2006-01-02")+".json")
	if _, err = os.Stat(snapshot); err != nil {
		t.Fatalf("daily snapshot missing: %v", err)
	}
	if err = app.publishStatus(false); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkSocketsStayOutOfDailySnapshots(t *testing.T) {
	observedAt := time.Now().UTC()
	item := storage.ObservedDiscovery{NodeID: "node-1", Host: "host-1", CollectedAt: observedAt, Connections: []discovery.NetworkConnection{{ID: "net-1", Protocol: "tcp", LocalAddress: "127.0.0.1", LocalPort: 22, RemoteAddress: "192.0.2.1", RemotePort: 50000, State: "established", Count: 1}}, NetworkTruncated: true}
	bundle := statusBundle{ObservedServices: []storage.ObservedDiscovery{item}}
	runtimeView := observedNetworkSnapshots(bundle.ObservedServices)
	if len(runtimeView) != 1 || runtimeView[0].Host != "host-1" || len(runtimeView[0].Connections) != 1 || !runtimeView[0].NetworkTruncated {
		t.Fatalf("runtime network view lost live observations: %+v", runtimeView)
	}
	dailyView := compactDailyStatus(bundle)
	if len(dailyView.ObservedServices) != 1 || len(dailyView.ObservedServices[0].Connections) != 0 || dailyView.ObservedServices[0].NetworkTruncated || len(bundle.ObservedServices[0].Connections) != 1 {
		t.Fatalf("daily snapshot should omit ephemeral sockets without mutating live status: %+v", dailyView)
	}
}

func TestStatusExportRejectsWorkspaceSymlink(t *testing.T) {
	dataDir := t.TempDir()
	app, err := New(dataDir, strings.Repeat("t", 40), false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	workspace := filepath.Join(dataDir, "workspace")
	outside := t.TempDir()
	if err = os.RemoveAll(filepath.Join(workspace, "runtime")); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(workspace, "runtime")); err != nil {
		t.Fatal(err)
	}
	if err = app.publishStatus(false); err == nil {
		t.Fatal("status export followed a workspace symlink")
	}
	if _, err = os.Stat(filepath.Join(outside, "status", "hosts.json")); !os.IsNotExist(err) {
		t.Fatalf("wrote outside workspace: %v", err)
	}
}

func TestCurrentStatusAPIIsAuthenticatedAndIncludesDeclaredTopology(t *testing.T) {
	admin := strings.Repeat("v", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err = app.workspace.Update("hosts.yaml", []byte("schema_version: 1\nhosts:\n  - id: nas\n    name: home-nas\n    maintenance: true\n")); err != nil {
		t.Fatal(err)
	}
	if err = app.workspace.Update("services.yaml", []byte("schema_version: 1\nservices:\n  - id: photos\n    name: Photos\n    host_id: nas\n    type: web\n")); err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	unauthenticated, err := http.Get(origin.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status response = %d", unauthenticated.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/status", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result statusBundle
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || result.SchemaVersion != 1 || len(result.DeclaredServices) != 1 || result.DeclaredServices[0].ID != "photos" {
		t.Fatalf("status bundle=%+v status=%d err=%v", result, response.StatusCode, err)
	}
	if len(result.Hosts) != 1 || result.Hosts[0].Declared == nil || result.Hosts[0].Declared.ID != "nas" || !result.Hosts[0].Declared.Maintenance || result.Hosts[0].Connected || !result.Hosts[0].LastSeen.IsZero() {
		t.Fatalf("declared-only host was omitted or given invented runtime status: %+v", result.Hosts)
	}
}

func TestDiscoveryServiceHistoryQueryIsAuthenticatedAndBounded(t *testing.T) {
	admin := strings.Repeat("h", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	response, err := http.Get(origin.URL + "/api/discoveries/history?node_id=node-1")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated discovery history status = %d", response.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries/history?node_id=node-1&limit=501", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unbounded discovery history status = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, origin.URL+"/api/discoveries/history?node_id=missing&limit=20", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body struct {
		Schema       int                                   `json:"schema_version"`
		Observations []storage.DiscoveryServiceObservation `json:"observations"`
	}
	if err = json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusOK || body.Schema != 1 || len(body.Observations) != 0 {
		t.Fatalf("empty discovery history response: status=%d body=%+v err=%v", response.StatusCode, body, err)
	}
}

func TestServiceMetricHistoryQueryIsAuthenticatedAndBounded(t *testing.T) {
	admin := strings.Repeat("m", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	from := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	base := origin.URL + "/api/service-metrics?node_id=node-1&service_id=docker-web&from=" + url.QueryEscape(from)
	response, err := http.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated service metric status = %d", response.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, base+"&max_points=1001", nil)
	request.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unbounded service metric query status = %d", response.StatusCode)
	}
}

func TestNodeHealthCheckRoundTrip(t *testing.T) {
	admin := strings.Repeat("h", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer probe.Close()
	for _, item := range []struct{ name, body string }{
		{"hosts.yaml", "schema_version: 1\nhosts:\n  - id: service-host\n    name: service-host\n  - id: health-node\n    name: health-node\n  - id: health-node-2\n    name: health-node-2\n"},
		{"services.yaml", fmt.Sprintf("schema_version: 1\nservices:\n  - id: web\n    name: Web\n    host_id: service-host\n    type: web\n    health_check:\n      type: http\n      target: %s\n      probe_host_ids: [health-node, health-node-2]\n", probe.URL)},
		{"connections.yaml", fmt.Sprintf("schema_version: 1\nconnections:\n  - id: web-path\n    source: web\n    destination: service-host\n    direction: outbound\n    type: generic_tcp\n    health_check:\n      type: http\n      target: %s\n      probe_host_id: health-node\n", probe.URL)},
	} {
		name, body := item.name, item.body
		req, _ := http.NewRequest(http.MethodPut, origin.URL+"/api/inventory/"+name, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := http.DefaultClient.Do(req)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		responseBody, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("save %s returned %d: %s", name, response.StatusCode, responseBody)
		}
	}
	issue, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/enrollment-tokens", strings.NewReader(`{"node_name":"health-node"}`))
	issue.Header.Set("Authorization", "Bearer "+admin)
	issue.Header.Set("Content-Type", "application/json")
	issued, err := http.DefaultClient.Do(issue)
	if err != nil {
		t.Fatal(err)
	}
	var enrollment struct {
		Token string `json:"token"`
	}
	decodeErr := json.NewDecoder(issued.Body).Decode(&enrollment)
	issued.Body.Close()
	if decodeErr != nil || issued.StatusCode != http.StatusOK || enrollment.Token == "" {
		t.Fatalf("enrollment response status=%d err=%v", issued.StatusCode, decodeErr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{}, 2)
	started := 0
	defer func() {
		cancel()
		for range started {
			<-runDone
		}
	}()
	clientData := t.TempDir()
	agent, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "health-node", SSH: "127.0.0.1:22", DataDir: clientData, Token: enrollment.Token}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	started++
	go func() { _ = agent.Run(ctx); runDone <- struct{}{} }()
	issue2, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/enrollment-tokens", strings.NewReader(`{"node_name":"health-node-2"}`))
	issue2.Header.Set("Authorization", "Bearer "+admin)
	issue2.Header.Set("Content-Type", "application/json")
	issued2, err := http.DefaultClient.Do(issue2)
	if err != nil {
		t.Fatal(err)
	}
	var enrollment2 struct {
		Token string `json:"token"`
	}
	decodeErr = json.NewDecoder(issued2.Body).Decode(&enrollment2)
	issued2.Body.Close()
	if decodeErr != nil || issued2.StatusCode != http.StatusOK || enrollment2.Token == "" {
		t.Fatalf("second enrollment response status=%d err=%v", issued2.StatusCode, decodeErr)
	}
	clientData2 := t.TempDir()
	agent2, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "health-node-2", SSH: "127.0.0.1:22", DataDir: clientData2, Token: enrollment2.Token}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	started++
	go func() { _ = agent2.Run(ctx); runDone <- struct{}{} }()
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(clientData2, "identity.json"))
		return err == nil
	})
	var observed struct {
		Checks []struct {
			Host      string `json:"host"`
			ServiceID string `json:"service_id"`
			ProbeNode string `json:"probe_node"`
			State     string `json:"state"`
		} `json:"checks"`
	}
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/healthchecks?service_id=web", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := http.DefaultClient.Do(req)
		if requestErr != nil {
			return false
		}
		defer response.Body.Close()
		observed = struct {
			Checks []struct {
				Host      string `json:"host"`
				ServiceID string `json:"service_id"`
				ProbeNode string `json:"probe_node"`
				State     string `json:"state"`
			} `json:"checks"`
		}{}
		if json.NewDecoder(response.Body).Decode(&observed) != nil || response.StatusCode != http.StatusOK || len(observed.Checks) != 2 {
			return false
		}
		probes := map[string]bool{}
		for _, check := range observed.Checks {
			probes[check.Host] = check.ServiceID == "web" && check.State == "healthy" && check.ProbeNode == check.Host
		}
		return probes["health-node"] && probes["health-node-2"]
	})
	waitFor(t, 5*time.Second, func() bool {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/healthchecks?service_id=web-path", nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := http.DefaultClient.Do(req)
		if requestErr != nil {
			return false
		}
		defer response.Body.Close()
		var observed struct {
			Checks []struct {
				Host      string `json:"host"`
				ServiceID string `json:"service_id"`
				ProbeNode string `json:"probe_node"`
				State     string `json:"state"`
			} `json:"checks"`
		}
		if json.NewDecoder(response.Body).Decode(&observed) != nil || response.StatusCode != http.StatusOK || len(observed.Checks) != 1 {
			return false
		}
		check := observed.Checks[0]
		return check.Host == "health-node" && check.ServiceID == "web-path" && check.ProbeNode == "health-node" && check.State == "healthy"
	})
	identityBytes, err := os.ReadFile(filepath.Join(clientData, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identity struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(identityBytes, &identity); err != nil {
		t.Fatal(err)
	}
	forged, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/healthchecks/results", strings.NewReader(`{"results":[{"service_id":"other-host-service","probe_node":"health-node","state":"healthy","checked_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","duration_ms":1}]}`))
	forged.Header.Set("Authorization", "Bearer "+identity.Token)
	forged.Header.Set("Content-Type", "application/json")
	forgedResponse, err := http.DefaultClient.Do(forged)
	if err != nil {
		t.Fatal(err)
	}
	forgedResponse.Body.Close()
	if forgedResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-host health result status=%d", forgedResponse.StatusCode)
	}
	identityBytes, err = os.ReadFile(filepath.Join(clientData2, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(identityBytes, &identity); err != nil {
		t.Fatal(err)
	}
	wrongConnectionProbe, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/healthchecks/results", strings.NewReader(`{"results":[{"service_id":"web-path","probe_node":"health-node-2","state":"healthy","checked_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","duration_ms":1}]}`))
	wrongConnectionProbe.Header.Set("Authorization", "Bearer "+identity.Token)
	wrongConnectionProbe.Header.Set("Content-Type", "application/json")
	wrongProbeResponse, err := http.DefaultClient.Do(wrongConnectionProbe)
	if err != nil {
		t.Fatal(err)
	}
	wrongProbeResponse.Body.Close()
	if wrongProbeResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("connection health result from an unassigned probe host status=%d", wrongProbeResponse.StatusCode)
	}
	unknown, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/node/healthchecks/results", strings.NewReader(`{"results":[{"service_id":"web","probe_node":"health-node-2","state":"unknown","checked_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","duration_ms":0,"detail":"process scan unavailable"}]}`))
	unknown.Header.Set("Authorization", "Bearer "+identity.Token)
	unknown.Header.Set("Content-Type", "application/json")
	unknownResponse, err := http.DefaultClient.Do(unknown)
	if err != nil {
		t.Fatal(err)
	}
	unknownResponse.Body.Close()
	if unknownResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("unknown health result status=%d", unknownResponse.StatusCode)
	}
}

func TestOperationsFilesRequireAdminAndStayInAllowedDirectories(t *testing.T) {
	admin := strings.Repeat("o", 40)
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	if response, requestErr := http.Get(origin.URL + "/api/operations"); requestErr != nil {
		t.Fatal(requestErr)
	} else {
		response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated operations list status=%d", response.StatusCode)
		}
	}
	path := origin.URL + "/api/operations/active/relay.md"
	put, _ := http.NewRequest(http.MethodPut, path, strings.NewReader("# Current relay issue\n\nAffected: nas-home, photos-web\n"))
	put.Header.Set("Authorization", "Bearer "+admin)
	response, err := http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("write operation status=%d", response.StatusCode)
	}
	get, _ := http.NewRequest(http.MethodGet, path, nil)
	get.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(get)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	decodeErr := json.NewDecoder(response.Body).Decode(&document)
	response.Body.Close()
	if decodeErr != nil || response.StatusCode != http.StatusOK || document.Path != "active/relay.md" || document.Content != "# Current relay issue\n\nAffected: nas-home, photos-web\n" {
		t.Fatalf("operation read %+v err=%v status=%d", document, decodeErr, response.StatusCode)
	}
	list, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/operations", nil)
	list.Header.Set("Authorization", "Bearer "+admin)
	listResponse, err := http.DefaultClient.Do(list)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Files []struct {
			Path     string   `json:"path"`
			Affected []string `json:"affected"`
		} `json:"files"`
	}
	listErr := json.NewDecoder(listResponse.Body).Decode(&listed)
	listResponse.Body.Close()
	if listErr != nil || listResponse.StatusCode != http.StatusOK || len(listed.Files) != 1 || listed.Files[0].Path != "active/relay.md" || strings.Join(listed.Files[0].Affected, ",") != "nas-home,photos-web" {
		t.Fatalf("operation metadata list=%+v err=%v status=%d", listed, listErr, listResponse.StatusCode)
	}
	bad, _ := http.NewRequest(http.MethodPut, origin.URL+"/api/operations/active/../AGENTS.md", strings.NewReader("owned"))
	bad.Header.Set("Authorization", "Bearer "+admin)
	badResponse, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	badResponse.Body.Close()
	if badResponse.StatusCode == http.StatusNoContent {
		t.Fatal("operations API wrote outside its allowlisted directories")
	}
	remove, _ := http.NewRequest(http.MethodDelete, path, nil)
	remove.Header.Set("Authorization", "Bearer "+admin)
	response, err = http.DefaultClient.Do(remove)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("delete operation status=%d", response.StatusCode)
	}
}
