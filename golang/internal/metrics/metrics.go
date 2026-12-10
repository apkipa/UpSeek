// Package metrics exposes Prometheus instrumentation for the Go control plane
// on a dedicated registry (HTTP RED metrics, Go runtime, MySQL sql.DB pool
// stats, Elasticsearch operation latency/errors, task orchestration outcomes,
// Online GC sweeps, and Redis Pub/Sub reconnections).
package metrics

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	registry = prometheus.NewRegistry()

	dbRegisterOnce sync.Once

	httpRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "upseek_http_requests_total",
			Help: "Total HTTP requests served by the Go control plane.",
		},
		[]string{"method", "route", "status"},
	)

	httpRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "upseek_http_request_duration_seconds",
			Help:    "HTTP request latency distribution by method and Gin route template.",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"method", "route"},
	)

	esOpsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "upseek_es_operations_total",
			Help: "Total Elasticsearch operations executed by the Go control plane.",
		},
		[]string{"op", "status"},
	)

	esOpDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "upseek_es_operation_duration_seconds",
			Help:    "Elasticsearch operation latency distribution.",
			Buckets: []float64{0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		},
		[]string{"op"},
	)

	taskClosedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "upseek_task_closed_total",
			Help: "Total pipeline task settlements processed by the orchestrator.",
		},
		[]string{"task_type", "outcome"},
	)

	objGcSweptTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "upseek_objgc_swept_total",
			Help: "Total object GC sweep outcomes.",
		},
		[]string{"outcome"},
	)

	pubSubReconnectsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "upseek_pubsub_reconnects_total",
			Help: "Total Redis Pub/Sub subscriber reconnections triggering local self-heal.",
		},
		[]string{"channel"},
	)

	sseActiveConnections = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "upseek_sse_active_connections",
			Help: "Current number of open SSE client connections.",
		},
	)
)

func init() {
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		httpRequestsTotal,
		httpRequestDuration,
		esOpsTotal,
		esOpDuration,
		taskClosedTotal,
		objGcSweptTotal,
		pubSubReconnectsTotal,
		sseActiveConnections,
	)
}

// RegisterDB attaches Go's standard sql.DB connection pool stats collector
// (go_sql_open_connections, go_sql_in_use_connections, go_sql_wait_count_total, etc.).
func RegisterDB(sqlDB *sql.DB) {
	if sqlDB == nil {
		return
	}
	dbRegisterOnce.Do(func() {
		registry.MustRegister(collectors.NewDBStatsCollector(sqlDB, "upseek"))
	})
}

// Handler returns the Prometheus HTTP scrape handler for GET /metrics.
func Handler() http.Handler {
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
}

// NormalizeRoute converts an empty Gin FullPath (404 / unmatched URL) into a
// bounded label value so arbitrary client paths never explode metric cardinality.
func NormalizeRoute(fullPath string) string {
	if fullPath == "" {
		return "unmatched"
	}
	return fullPath
}

// IsSSERoute reports whether a Gin route template serves a long-lived SSE stream
// (whose duration should not pollute request latency histograms).
func IsSSERoute(fullPath string) bool {
	return strings.HasSuffix(fullPath, "/events")
}

// IncSSEActive / DecSSEActive track currently open SSE client streams.
func IncSSEActive() { sseActiveConnections.Inc() }
func DecSSEActive() { sseActiveConnections.Dec() }

// ObserveHTTP records one completed HTTP request. Long-lived SSE streams are
// counted in upseek_http_requests_total but excluded from the duration histogram.
func ObserveHTTP(method, fullPath string, status int, dur time.Duration) {
	route := NormalizeRoute(fullPath)
	httpRequestsTotal.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
	if !IsSSERoute(route) {
		httpRequestDuration.WithLabelValues(method, route).Observe(dur.Seconds())
	}
}

// ObserveES records one Elasticsearch operation outcome and duration.
func ObserveES(op string, err error, dur time.Duration) {
	status := "ok"
	if err != nil {
		status = "error"
	}
	esOpsTotal.WithLabelValues(op, status).Inc()
	esOpDuration.WithLabelValues(op).Observe(dur.Seconds())
}

// IncTaskClosed increments the task settlement counter.
func IncTaskClosed(taskType, outcome string) {
	taskClosedTotal.WithLabelValues(taskType, outcome).Inc()
}

// AddObjGcSwept increments the Online GC sweep outcome counter by n.
func AddObjGcSwept(outcome string, n int) {
	if n > 0 {
		objGcSweptTotal.WithLabelValues(outcome).Add(float64(n))
	}
}

// IncPubSubReconnect increments the Pub/Sub reconnection self-heal counter.
func IncPubSubReconnect(channel string) {
	pubSubReconnectsTotal.WithLabelValues(channel).Inc()
}
