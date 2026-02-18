package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	autosdk "go.opentelemetry.io/auto/sdk"
	"go.opentelemetry.io/contrib/bridges/otelzap"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

var logger *zap.Logger

// tracer uses the Auto SDK TracerProvider so manual spans are linked
// to the eBPF-instrumented spans (e.g. net/http spans from the agent).
var tracer = autosdk.TracerProvider().Tracer("my-service")

func initLogger(ctx context.Context) (func(), error) {
	os.Setenv("OTEL_SERVICE_NAME", "zaplog-service")
	exp, err := otlploghttp.New(ctx,
		otlploghttp.WithEndpoint("mw-service.mw-agent-ns:9320"),
		otlploghttp.WithInsecure(),
		otlploghttp.WithHeaders(map[string]string{
			"Authorization": "your-api-key",
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("init otlp exporter: %w", err)
	}

	provider := log.NewLoggerProvider(log.WithProcessor(log.NewBatchProcessor(exp)))
	logger = zap.New(otelzap.NewCore("my-service", otelzap.WithLoggerProvider(provider)))

	return func() {
		_ = logger.Sync()
		_ = provider.Shutdown(context.Background())
	}, nil
}

func spanLog(ctx context.Context) *zap.Logger {
	sc := trace.SpanFromContext(ctx).SpanContext()

	// log whether we got an existing span from eBPF or started a new one
	valid := sc.IsValid()
	remote := sc.IsRemote()
	logger.Info("span context check",
		zap.Bool("has_valid_span", valid),
		zap.Bool("is_remote", remote),
		zap.String("trace_id", sc.TraceID().String()),
		zap.String("span_id", sc.SpanID().String()),
	)

	return logger.With(
		zap.String("trace_id", sc.TraceID().String()),
		zap.String("span_id", sc.SpanID().String()),
	)
}

func main() {
	ctx := context.Background()

	shutdown, err := initLogger(ctx)
	if err != nil {
		panic(err)
	}
	defer shutdown()

	http.HandleFunc("/", handleRoot)
	http.HandleFunc("/process", handleProcess)
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	logger.Info("listening on :8080")
	if err := http.ListenAndServe(":8080", nil); err != nil {
		logger.Fatal("server error", zap.Error(err))
	}
}

func handleRoot(w http.ResponseWriter, r *http.Request) {
	ctx, span := tracer.Start(r.Context(), "handle-root")
	defer span.End()

	spanLog(ctx).Info("root called")

	_, dbSpan := tracer.Start(ctx, "db-lookup",
		trace.WithAttributes(attribute.String("db.table", "users")),
	)
	time.Sleep(5 * time.Millisecond)
	dbSpan.AddEvent("query done", trace.WithAttributes(attribute.Int("rows", 10)))
	dbSpan.End()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func handleProcess(w http.ResponseWriter, r *http.Request) {
	ctx, span := tracer.Start(r.Context(), "handle-process")
	defer span.End()

	spanLog(ctx).Info("process started")

	_, s1 := tracer.Start(ctx, "validate")
	time.Sleep(3 * time.Millisecond)
	s1.SetAttributes(attribute.Bool("valid", true))
	s1.End()

	_, s2 := tracer.Start(ctx, "transform")
	time.Sleep(8 * time.Millisecond)
	s2.AddEvent("done")
	s2.End()

	span.SetStatus(codes.Ok, "")
	spanLog(ctx).Info("process done")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "processed"})
}
