package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

var rdb *redis.Client
var ctx = context.Background()

// 1. Declare Prometheus Metrics
var (
	httpRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total number of HTTP requests handled by the gateway",
		},
		[]string{"path", "method", "status"},
	)
	httpRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "Histogram of HTTP request durations in seconds",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"path", "method"},
	)
)

func init() {
	// Register metrics with Prometheus default registry
	prometheus.MustRegister(httpRequestsTotal)
	prometheus.MustRegister(httpRequestDuration)
}

func initRedis() {
	redisHost := os.Getenv("REDIS_HOST")
	if redisHost == "" {
		redisHost = "localhost:6379"
	}

	rdb = redis.NewClient(&redis.Options{
		Addr: redisHost,
	})

	_, err := rdb.Ping(ctx).Result()
	if err != nil {
		log.Fatalf("Failed to connect to Redis: %v", err)
	}
	fmt.Println("Gateway connected to Redis!")
}

// responseWriterDelegator captures the exact HTTP status code for Prometheus
type responseWriterDelegator struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
}

func (w *responseWriterDelegator) WriteHeader(code int) {
	if !w.wroteHeader {
		w.statusCode = code
		w.wroteHeader = true
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *responseWriterDelegator) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// prometheusMiddleware wraps handlers to record RPS and Latency
func prometheusMiddleware(path string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Default to 200 OK 
		wrapped := &responseWriterDelegator{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		next.ServeHTTP(wrapped, r)

		duration := time.Since(start).Seconds()
		status := strconv.Itoa(wrapped.statusCode)

		httpRequestsTotal.WithLabelValues(path, r.Method, status).Inc()
		httpRequestDuration.WithLabelValues(path, r.Method).Observe(duration)
	})
}

// rateLimiter limits requests per IP + Path combination in Redis
func rateLimiter(next http.Handler, maxReqs int64, windowDuration time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract IP safely
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}

		key := fmt.Sprintf("rate:%s:%s", ip, r.URL.Path)

		pipe := rdb.TxPipeline()
		incr := pipe.Incr(r.Context(), key)
		// ExpireNX ensures TTL is set only on key creation
		pipe.ExpireNX(r.Context(), key, windowDuration)

		_, err = pipe.Exec(r.Context())
		if err != nil {
			log.Printf("Redis error: %v", err)
			next.ServeHTTP(w, r)
			return
		}

		value := incr.Val()

		if value > maxReqs {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error": "Rate limit exceeded. Try again in a minute."}`))
			return
		}

		next.ServeHTTP(w, r)
	})
}

func main() {
	initRedis()

	otelEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if otelEndpoint == "" {
		otelEndpoint = "jaeger:4317"
	}

	tp, err := InitTracer("gateway", otelEndpoint)
	if err != nil {
		log.Printf("Failed to init tracer: %v", err)
	} else {
		defer func() {
			if err := tp.Shutdown(context.Background()); err != nil {
				log.Printf("Error shutting down tracer provider: %v", err)
			}
		}()
	}

	authURLStr := os.Getenv("AUTH_SERVICE_URL")
	taskURLStr := os.Getenv("TASK_SERVICE_URL")

	if authURLStr == "" {
		authURLStr = "http://localhost:8080"
	}
	if taskURLStr == "" {
		taskURLStr = "http://localhost:8081"
	}

	authURL, err := url.Parse(authURLStr)
	if err != nil {
		log.Fatalf("Invalid Auth Service URL: %v", err)
	}

	taskURL, err := url.Parse(taskURLStr)
	if err != nil {
		log.Fatalf("Invalid Task Service URL: %v", err)
	}

	otelTransport := otelhttp.NewTransport(http.DefaultTransport)

	authProxy := httputil.NewSingleHostReverseProxy(authURL)
	authProxy.Transport = otelTransport

	taskProxy := httputil.NewSingleHostReverseProxy(taskURL)
	taskProxy.Transport = otelTransport

	// 1. Expose Prometheus Metrics Endpoint
	http.Handle("/metrics", promhttp.Handler())

	proxyHandler := func(proxy *httputil.ReverseProxy, target *url.URL) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Host = target.Host
			proxy.ServeHTTP(w, r)
		})
	}

	routes := map[string]struct {
		handler http.Handler
		limit   int64
	}{
		"/login":    {handler: proxyHandler(authProxy, authURL), limit: 10},
		"/register": {handler: proxyHandler(authProxy, authURL), limit: 10},
		"/logout":   {handler: proxyHandler(authProxy, authURL), limit: 10},
		"/refresh":  {handler: proxyHandler(authProxy, authURL), limit: 10},
		"/tasks":    {handler: proxyHandler(taskProxy, taskURL), limit: 20},
	}

	for path, route := range routes {
		var finalHandler http.Handler = route.handler

		// Rate Limiter (Executes before Auth so unauthenticated spam is limited)
		limitedHandler := rateLimiter(finalHandler, route.limit, time.Minute)
		// OpenTelemetry Tracing
		tracedHandler := otelhttp.NewHandler(limitedHandler, "Gateway "+path)
		//  Outermost: Prometheus Metrics (Records ALL status codes: 200, 401, 429)
		metricsHandler := prometheusMiddleware(path, tracedHandler)
		http.Handle(path, metricsHandler)
	}

	fmt.Println("Gateway listening on port 8000...")
	log.Fatal(http.ListenAndServe(":8000", nil))
}