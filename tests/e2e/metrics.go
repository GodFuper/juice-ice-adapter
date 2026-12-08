package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// MetricEvent is a timestamped JSONL record emitted during compatibility,
// impairment, and real-game runs for downstream charting and analysis.
type MetricEvent struct {
	TimeMs    int64   `json:"t_ms"`
	Scenario  string  `json:"scenario"`
	Kind      string  `json:"kind"` // status | gpgnet | ice_state | connected | udp_metrics | summary
	PlayerUID int64   `json:"uid,omitempty"`
	Adapter   string  `json:"adapter,omitempty"`
	Detail    any     `json:"detail,omitempty"`
	Value     float64 `json:"value,omitempty"`
}

// MetricsRecorder writes JSONL events to <JUICE_METRICS_DIR>/<scenario>.jsonl when enabled.
type MetricsRecorder struct {
	scenario string
	started  time.Time
	mu       sync.Mutex
	file     *os.File
}

func NewMetricsRecorder(scenario string) *MetricsRecorder {
	dir := os.Getenv("JUICE_METRICS_DIR")
	if dir == "" {
		return &MetricsRecorder{scenario: scenario, started: time.Now()}
	}
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.Create(filepath.Join(dir, scenario+".jsonl"))
	if err != nil {
		return &MetricsRecorder{scenario: scenario, started: time.Now()}
	}
	return &MetricsRecorder{
		scenario: scenario,
		started:  time.Now(),
		file:     f,
	}
}

func (m *MetricsRecorder) Record(kind string, uid int64, adapter string, detail any, value float64) {
	if m == nil || m.file == nil {
		return
	}
	ev := MetricEvent{
		TimeMs:    time.Since(m.started).Milliseconds(),
		Scenario:  m.scenario,
		Kind:      kind,
		PlayerUID: uid,
		Adapter:   adapter,
		Detail:    detail,
		Value:     value,
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	m.mu.Lock()
	_, _ = m.file.Write(append(b, '\n'))
	m.mu.Unlock()
}

func (m *MetricsRecorder) Close() {
	if m == nil || m.file == nil {
		return
	}
	m.mu.Lock()
	_ = m.file.Close()
	m.file = nil
	m.mu.Unlock()
}
