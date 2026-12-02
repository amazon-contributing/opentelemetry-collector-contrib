// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsxrayexporter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amazon-contributing/opentelemetry-collector-contrib/extension/awsmiddleware"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/xray"
	"github.com/aws/aws-sdk-go-v2/service/xray/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/exporter/exportertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/metadata"
	awsxray "github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray/telemetry"
)

type recordingHandler struct {
	mu        sync.Mutex
	requests  []string
	responses []string
}

var (
	_ awsmiddleware.RequestHandler  = (*recordingHandler)(nil)
	_ awsmiddleware.ResponseHandler = (*recordingHandler)(nil)
)

func (*recordingHandler) ID() string { return "recording" }

func (*recordingHandler) Position() awsmiddleware.HandlerPosition { return awsmiddleware.After }

func (h *recordingHandler) HandleRequest(_ context.Context, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, r.URL.Path)
}

func (h *recordingHandler) HandleResponse(_ context.Context, r *http.Response) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.responses = append(h.responses, r.Request.URL.Path)
}

func (h *recordingHandler) seen() (requests, responses []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.requests...), append([]string(nil), h.responses...)
}

// capturingRegistry records the client handed to the telemetry sender.
type capturingRegistry struct {
	telemetry.Registry
	client awsxray.XRayClient
}

func (r *capturingRegistry) Register(_ component.ID, _ telemetry.Config, client awsxray.XRayClient, _ ...telemetry.Option) telemetry.Sender {
	r.client = client
	return telemetry.NewNopSender()
}

func telemetryRecordsInput() *xray.PutTelemetryRecordsInput {
	return &xray.PutTelemetryRecordsInput{TelemetryRecords: []types.TelemetryRecord{{Timestamp: aws.Time(time.Now())}}}
}

func newXRayServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(ts.Close)
	return ts, &calls
}

func newMiddlewareHost(id component.ID, handler *recordingHandler) component.Host {
	middleware := new(awsmiddleware.MockMiddlewareExtension)
	middleware.On("Handlers").Return([]awsmiddleware.RequestHandler{handler}, []awsmiddleware.ResponseHandler{handler})
	host := new(awsmiddleware.MockExtensionsHost)
	host.On("GetExtensions").Return(map[component.ID]component.Component{id: middleware})
	return host
}

func TestMiddleware(t *testing.T) {
	ts, _ := newXRayServer(t)
	id := component.MustNewID("test")
	cfg := generateConfig(t)
	cfg.AWSSessionSettings.Endpoint = ts.URL
	cfg.MiddlewareID = &id
	cfg.TelemetryConfig.Enabled = true
	handler := &recordingHandler{}
	registry := &capturingRegistry{}

	traceExporter, err := newTracesExporter(t.Context(), cfg, exportertest.NewNopSettings(metadata.Type), registry)
	require.NoError(t, err)
	require.NoError(t, traceExporter.Start(t.Context(), newMiddlewareHost(id, handler)))
	defer func() { assert.NoError(t, traceExporter.Shutdown(t.Context())) }()

	require.NoError(t, traceExporter.ConsumeTraces(t.Context(), constructSpanData()))
	require.NotNil(t, registry.client)
	_, err = registry.client.PutTelemetryRecords(t.Context(), telemetryRecordsInput())
	require.NoError(t, err)

	requests, responses := handler.seen()
	assert.Equal(t, []string{"/TraceSegments", "/TelemetryRecords"}, requests)
	assert.Equal(t, []string{"/TraceSegments", "/TelemetryRecords"}, responses)
}

func TestClientCreatedEagerly(t *testing.T) {
	ts, calls := newXRayServer(t)
	cfg := generateConfig(t)
	cfg.AWSSessionSettings.Endpoint = ts.URL
	cfg.TelemetryConfig.Enabled = true
	registry := &capturingRegistry{}

	_, err := newTracesExporter(t.Context(), cfg, exportertest.NewNopSettings(metadata.Type), registry)
	require.NoError(t, err)
	require.NotNil(t, registry.client)
	_, err = registry.client.PutTelemetryRecords(t.Context(), telemetryRecordsInput())
	require.NoError(t, err)
	assert.EqualValues(t, 1, calls.Load())
}

func TestCreateFailsOnInvalidAWSConfig(t *testing.T) {
	cfg := generateConfig(t)
	t.Setenv("AWS_REGION", "")
	cfg.AWSSessionSettings.Region = ""

	_, err := newTracesExporter(t.Context(), cfg, exportertest.NewNopSettings(metadata.Type), &capturingRegistry{})
	assert.ErrorContains(t, err, "region is required when local_mode is enabled")
}

func TestMiddlewareExtensionMissing(t *testing.T) {
	ts, calls := newXRayServer(t)
	id := component.MustNewID("test")
	cfg := generateConfig(t)
	cfg.AWSSessionSettings.Endpoint = ts.URL
	cfg.MiddlewareID = &id
	host := new(awsmiddleware.MockExtensionsHost)
	host.On("GetExtensions").Return(map[component.ID]component.Component{})

	traceExporter, err := newTracesExporter(t.Context(), cfg, exportertest.NewNopSettings(metadata.Type), &capturingRegistry{})
	require.NoError(t, err)
	require.NoError(t, traceExporter.Start(t.Context(), host))
	defer func() { assert.NoError(t, traceExporter.Shutdown(t.Context())) }()

	require.NoError(t, traceExporter.ConsumeTraces(t.Context(), constructSpanData()))
	assert.EqualValues(t, 1, calls.Load())
	host.AssertCalled(t, "GetExtensions")
}

func TestMiddlewareNotConfigured(t *testing.T) {
	ts, calls := newXRayServer(t)
	cfg := generateConfig(t)
	cfg.AWSSessionSettings.Endpoint = ts.URL
	// GetExtensions has no expectation, so resolving the extension would panic.
	host := new(awsmiddleware.MockExtensionsHost)

	traceExporter, err := newTracesExporter(t.Context(), cfg, exportertest.NewNopSettings(metadata.Type), &capturingRegistry{})
	require.NoError(t, err)
	require.NoError(t, traceExporter.Start(t.Context(), host))
	defer func() { assert.NoError(t, traceExporter.Shutdown(t.Context())) }()

	require.NoError(t, traceExporter.ConsumeTraces(t.Context(), constructSpanData()))
	assert.EqualValues(t, 1, calls.Load())
}

type optFnsRecordingClient struct {
	traceSegmentsOptFns    []func(*xray.Options)
	telemetryRecordsOptFns []func(*xray.Options)
}

func (c *optFnsRecordingClient) PutTraceSegments(_ context.Context, _ *xray.PutTraceSegmentsInput, optFns ...func(*xray.Options)) (*xray.PutTraceSegmentsOutput, error) {
	c.traceSegmentsOptFns = optFns
	return &xray.PutTraceSegmentsOutput{}, nil
}

func (c *optFnsRecordingClient) PutTelemetryRecords(_ context.Context, _ *xray.PutTelemetryRecordsInput, optFns ...func(*xray.Options)) (*xray.PutTelemetryRecordsOutput, error) {
	c.telemetryRecordsOptFns = optFns
	return &xray.PutTelemetryRecordsOutput{}, nil
}

func TestMiddlewareXRayClientKeepsCallerOptions(t *testing.T) {
	id := component.MustNewID("test")
	inner := &optFnsRecordingClient{}
	client := &middlewareXRayClient{XRayClient: inner}
	client.configure(exportertest.NewNopSettings(metadata.Type).Logger, newMiddlewareHost(id, &recordingHandler{}), id)
	require.Len(t, client.optFns, 1)

	var callerCalled bool
	callerOpt := func(*xray.Options) { callerCalled = true }
	_, err := client.PutTraceSegments(t.Context(), &xray.PutTraceSegmentsInput{}, callerOpt)
	require.NoError(t, err)
	_, err = client.PutTelemetryRecords(t.Context(), &xray.PutTelemetryRecordsInput{}, callerOpt)
	require.NoError(t, err)
	require.Len(t, client.optFns, 1)

	for _, optFns := range [][]func(*xray.Options){inner.traceSegmentsOptFns, inner.telemetryRecordsOptFns} {
		require.Len(t, optFns, 2)
		var opts xray.Options
		for _, fn := range optFns {
			fn(&opts)
		}
		// One request and one response handler.
		assert.Len(t, opts.APIOptions, 2)
	}
	assert.True(t, callerCalled)
}

func TestMiddlewareXRayClientWrapsEveryMethod(t *testing.T) {
	wrapped := map[string]struct{}{
		"PutTraceSegments":    {},
		"PutTelemetryRecords": {},
	}
	iface := reflect.TypeFor[awsxray.XRayClient]()
	wrapper := reflect.TypeFor[*middlewareXRayClient]()
	for method := range iface.Methods() {
		name := method.Name
		_, ok := wrapper.MethodByName(name)
		require.True(t, ok, "middlewareXRayClient is missing method %q", name)
		_, ok = wrapped[name]
		assert.True(t, ok, "middlewareXRayClient must override %q to apply the middleware handlers; add it to the wrapper and to this test", name)
	}
	assert.Len(t, wrapped, iface.NumMethod())
}
