package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestScanMetrics(t *testing.T) {
	metrics := &scanMetrics{}
	scrape := func(want ...string) {
		t.Helper()
		response := httptest.NewRecorder()
		metrics.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for _, line := range want {
			if !strings.Contains(response.Body.String(), "\n"+line+"\n") {
				t.Errorf("scrape is missing %q", line)
			}
		}
	}
	const active = "did_indexer_scan_in_flight_since_timestamp_seconds"
	const commit = "did_indexer_checkpoint_last_commit_timestamp_seconds"
	const batch = "did_indexer_scan_batch_duration_seconds"

	scrape(active+" 0.000", commit+" 0.000")
	started := time.Unix(1700000000, 0)
	metrics.start(started)
	scrape(active+" 1700000000.000", commit+" 0.000", batch+"_count{outcome=\"committed\"} 0")
	metrics.finish(started.Add(900*time.Millisecond), true, nil)
	scrape(active+" 0.000", commit+" 1700000000.900",
		batch+"_bucket{outcome=\"committed\",le=\"0.5\"} 0",
		batch+"_bucket{outcome=\"committed\",le=\"1\"} 1",
		batch+"_bucket{outcome=\"committed\",le=\"+Inf\"} 1",
		batch+"_sum{outcome=\"committed\"} 0.9")
	metrics.start(started.Add(time.Second))
	metrics.finish(started.Add(2*time.Second), false, nil)
	metrics.start(started.Add(3 * time.Second))
	metrics.finish(started.Add(125*time.Second), false, errors.New("timeout"))
	scrape(active+" 0.000", commit+" 1700000000.900",
		batch+"_count{outcome=\"idle\"} 1",
		batch+"_bucket{outcome=\"error\",le=\"120\"} 0",
		batch+"_bucket{outcome=\"error\",le=\"+Inf\"} 1",
		batch+"_count{outcome=\"error\"} 1")
}
