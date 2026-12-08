package main

import (
	"fmt"
	"net/http"
	"sync"
	"time"
)

var scanDurationBuckets = [...]float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}

var scanOutcomes = [...]string{"idle", "committed", "error"}

const (
	scanIdle = iota
	scanCommitted
	scanError
)

type scanDurationHistogram struct {
	buckets [len(scanDurationBuckets)]uint64
	count   uint64
	sum     float64
}

type scanMetrics struct {
	mu         sync.Mutex
	started    time.Time
	lastCommit time.Time
	durations  [len(scanOutcomes)]scanDurationHistogram
}

func (m *scanMetrics) start(at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.started = at
}

func (m *scanMetrics) finish(at time.Time, progressed bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	outcome := scanIdle
	switch {
	case err != nil:
		outcome = scanError
	case progressed:
		outcome = scanCommitted
		m.lastCommit = at
	}
	elapsed := at.Sub(m.started).Seconds()
	m.started = time.Time{}
	histogram := &m.durations[outcome]
	histogram.count++
	histogram.sum += elapsed
	for i, upperBound := range scanDurationBuckets {
		if elapsed <= upperBound {
			histogram.buckets[i]++
		}
	}
}

func (m *scanMetrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	started, lastCommit, durations := m.started, m.lastCommit, m.durations
	m.mu.Unlock()

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	const duration = "did_indexer_scan_batch_duration_seconds"
	fmt.Fprintf(w, "# HELP %s Wall-clock duration of a scan attempt, including RPC and checkpoint commit.\n# TYPE %s histogram\n", duration, duration)
	for i, outcome := range scanOutcomes {
		histogram := durations[i]
		for j, upperBound := range scanDurationBuckets {
			fmt.Fprintf(w, "%s_bucket{outcome=%q,le=%q} %d\n", duration, outcome, fmt.Sprint(upperBound), histogram.buckets[j])
		}
		fmt.Fprintf(w, "%s_bucket{outcome=%q,le=\"+Inf\"} %d\n", duration, outcome, histogram.count)
		fmt.Fprintf(w, "%s_sum{outcome=%q} %g\n", duration, outcome, histogram.sum)
		fmt.Fprintf(w, "%s_count{outcome=%q} %d\n", duration, outcome, histogram.count)
	}
	writeScanTimestamp(w, "did_indexer_scan_in_flight_since_timestamp_seconds", "Unix time when the active scan attempt started, or zero between attempts.", started)
	writeScanTimestamp(w, "did_indexer_checkpoint_last_commit_timestamp_seconds", "Unix time when the last checkpoint commit completed, or zero before the first commit in this process.", lastCommit)
}

func writeScanTimestamp(w http.ResponseWriter, name, help string, at time.Time) {
	var seconds float64
	if !at.IsZero() {
		seconds = float64(at.UnixMilli()) / 1000
	}
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %.3f\n", name, help, name, name, seconds)
}
