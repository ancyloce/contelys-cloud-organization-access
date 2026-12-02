package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"strings"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const tracesPath = "/v1/traces"

func collector(ctx context.Context, address string, authority *x509.CertPool) (sdktrace.SpanExporter, error) {
	return otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(strings.TrimSuffix(address, "/")+tracesPath),
		otlptracehttp.WithTLSClientConfig(&tls.Config{RootCAs: authority, MinVersion: tls.VersionTLS13}))
}
