package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	hdclient "github.com/Nigh/HomeLabDock/internal/client"
	"github.com/Nigh/HomeLabDock/internal/logs"
)

func TestConcurrentLogBatchesAreDurableAndQueryable(t *testing.T) {
	const (
		batchCount = 8
		batchSize  = 128
		records    = batchCount * batchSize
	)
	admin := "load-test-administrator-token-0123456789"
	app, err := New(t.TempDir(), admin, false, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	origin := httptest.NewServer(app.Handler())
	defer origin.Close()
	client := &http.Client{Timeout: 30 * time.Second}
	enrollment, err := app.hub.CreateEnrollment("log-load-node")
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent, err := hdclient.New(hdclient.Config{ServerURL: origin.URL, Name: "log-load-node", SSH: "127.0.0.1:22", DataDir: dataDir, Token: enrollment}, nilLogger())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("log load Client did not stop")
		}
	}()
	waitFor(t, 5*time.Second, func() bool {
		_, statErr := os.Stat(filepath.Join(dataDir, "identity.json"))
		return statErr == nil
	})
	identity, err := os.ReadFile(filepath.Join(dataDir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var nodeIdentity struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(identity, &nodeIdentity); err != nil || nodeIdentity.Token == "" {
		t.Fatalf("read Client credential: %v", err)
	}

	start := time.Now().UTC().Add(-time.Duration(records) * time.Millisecond)
	errs := make(chan error, batchCount)
	var workers sync.WaitGroup
	for batch := 0; batch < batchCount; batch++ {
		batch := batch
		workers.Add(1)
		go func() {
			defer workers.Done()
			items := make([]logs.Record, batchSize)
			for i := range items {
				sequence := batch*batchSize + i
				items[i] = logs.Record{ID: fmt.Sprintf("load-%04d", sequence), Timestamp: start.Add(time.Duration(sequence) * time.Millisecond), Service: "load-test", Source: "generated", Severity: "INFO", Message: fmt.Sprintf("load-record-%04d", sequence)}
			}
			body, marshalErr := json.Marshal(map[string]any{"records": items})
			if marshalErr != nil {
				errs <- marshalErr
				return
			}
			request, requestErr := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", bytes.NewReader(body))
			if requestErr != nil {
				errs <- requestErr
				return
			}
			request.Header.Set("Authorization", "Bearer "+nodeIdentity.Token)
			response, requestErr := client.Do(request)
			if requestErr != nil {
				errs <- requestErr
				return
			}
			responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
			response.Body.Close()
			if readErr != nil {
				errs <- readErr
				return
			}
			if response.StatusCode != http.StatusAccepted {
				errs <- fmt.Errorf("batch %d returned %s: %s", batch, response.Status, responseBody)
			}
		}()
	}
	workers.Wait()
	close(errs)
	for err = range errs {
		t.Error(err)
	}

	seen := make(map[string]bool, records)
	for offset := 0; offset < records; offset += 500 {
		query := url.Values{"limit": {"500"}, "offset": {strconv.Itoa(offset)}}
		request, requestErr := http.NewRequest(http.MethodGet, origin.URL+"/api/logs?"+query.Encode(), nil)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		request.Header.Set("Authorization", "Bearer "+admin)
		response, requestErr := client.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		var page struct {
			Logs []logs.Entry `json:"logs"`
		}
		decodeErr := json.NewDecoder(response.Body).Decode(&page)
		response.Body.Close()
		if decodeErr != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("query page at offset %d: status=%d err=%v", offset, response.StatusCode, decodeErr)
		}
		for _, entry := range page.Logs {
			if entry.Host != "log-load-node" || seen[entry.ID] {
				t.Fatalf("invalid or duplicate persisted log entry: %+v", entry)
			}
			seen[entry.ID] = true
		}
	}
	if len(seen) != records {
		t.Fatalf("query returned %d unique records, want %d", len(seen), records)
	}

	duplicate := logs.Record{ID: "load-0000", Timestamp: start, Service: "load-test", Source: "generated", Severity: "INFO", Message: "load-record-0000"}
	body, _ := json.Marshal(map[string]any{"records": []logs.Record{duplicate}})
	retry, _ := http.NewRequest(http.MethodPost, origin.URL+"/api/logs", bytes.NewReader(body))
	retry.Header.Set("Authorization", "Bearer "+nodeIdentity.Token)
	retryResponse, err := client.Do(retry)
	if err != nil {
		t.Fatal(err)
	}
	retryResponse.Body.Close()
	if retryResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("duplicate retry status = %d", retryResponse.StatusCode)
	}
	query := url.Values{"limit": {"500"}, "offset": {"1000"}}
	verify, _ := http.NewRequest(http.MethodGet, origin.URL+"/api/logs?"+query.Encode(), nil)
	verify.Header.Set("Authorization", "Bearer "+admin)
	verifyResponse, err := client.Do(verify)
	if err != nil {
		t.Fatal(err)
	}
	var lastPage struct {
		Logs []logs.Entry `json:"logs"`
	}
	decodeErr := json.NewDecoder(verifyResponse.Body).Decode(&lastPage)
	verifyResponse.Body.Close()
	if decodeErr != nil || verifyResponse.StatusCode != http.StatusOK || len(lastPage.Logs) != records-1000 {
		t.Fatalf("post-retry indexed query page: status=%d len=%d err=%v", verifyResponse.StatusCode, len(lastPage.Logs), decodeErr)
	}
}
