// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsxrayexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter"

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/amazon-contributing/opentelemetry-collector-contrib/extension/awsmiddleware"
	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/xray"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/translator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/awsutil"
	awsxray "github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray/telemetry"
)

const (
	maxSegmentsPerPut               = int(50) // limit imposed by PutTraceSegments API
	otlpFormatPrefix                = "T1S"   // X-Ray PutTraceSegment API uses this prefix to detect the format
	otlpFormatKeyIndexAllAttributes = "aws.xray.exporter.config.index_all_attributes"
	otlpFormatKeyIndexAttributes    = "aws.xray.exporter.config.indexed_attributes"
)

// newTracesExporter creates an exporter.Traces that converts to an X-Ray PutTraceSegments
// request and then posts the request to the configured region's X-Ray endpoint.
func newTracesExporter(ctx context.Context, cfg *Config, set exporter.Settings, registry telemetry.Registry) (exporter.Traces, error) {
	awsConfig, err := awsutil.GetAWSConfig(ctx, set.Logger, &cfg.AWSSessionSettings)
	if err != nil {
		return nil, err
	}

	client := awsxray.NewXRayClient(set.Logger, awsConfig, set.BuildInfo)
	return newTracesExporterWithClient(ctx, cfg, set, registry, awsConfig, client)
}

func newTracesExporterWithClient(ctx context.Context, cfg *Config, set exporter.Settings, registry telemetry.Registry, awsConfig aws.Config, xrayClient awsxray.XRayClient) (exporter.Traces, error) {
	typeLog := zap.String("type", set.ID.Type().String())
	nameLog := zap.String("name", set.ID.String())
	logger := set.Logger

	// Fork: wrap the client so the awsmiddleware handlers resolved at Start apply to every call.
	client := &middlewareXRayClient{XRayClient: xrayClient}
	sender := telemetry.NewNopSender()
	if cfg.TelemetryConfig.Enabled {
		opts := telemetry.ToOptions(ctx, cfg.TelemetryConfig, awsConfig, &cfg.AWSSessionSettings)
		opts = append(opts, telemetry.WithLogger(set.Logger))
		sender = registry.Register(set.ID, cfg.TelemetryConfig, client, opts...)
	}
	return exporterhelper.NewTraces(context.Background(), set, cfg,
		func(ctx context.Context, td ptrace.Traces) error {
			var err error
			logger.Debug("TracesExporter", typeLog, nameLog, zap.Int("#spans", td.SpanCount()))

			var documents []string
			if cfg.TransitSpansInOtlpFormat {
				documents, err = encodeOtlpAsBase64(td, cfg)
				if err != nil {
					return err
				}
			} else { // by default use xray format
				documents = extractResourceSpans(cfg, logger, td)
			}

			for offset := 0; offset < len(documents); offset += maxSegmentsPerPut {
				nextOffset := min(offset+maxSegmentsPerPut, len(documents))
				input := &xray.PutTraceSegmentsInput{TraceSegmentDocuments: documents[offset:nextOffset]}
				logger.Debug("request: " + fmt.Sprintf("%+v", input))
				output, localErr := client.PutTraceSegments(ctx, input)
				if localErr != nil {
					logger.Debug("response error", zap.Error(localErr))
					err = wrapErrorIfBadRequest(localErr) // record error
					sender.RecordConnectionError(localErr)
				} else {
					sender.RecordSegmentsSent(len(input.TraceSegmentDocuments))
				}
				if output != nil {
					logger.Debug("response: " + fmt.Sprintf("%+v", output))
				}
				if err != nil {
					break
				}
			}
			return err
		},
		exporterhelper.WithStart(func(ctx context.Context, host component.Host) error {
			if metadata.ExporterAwsxrayDontEmitV0HTTPNetworkConventionsFeatureGate.IsEnabled() &&
				!metadata.ExporterAwsxrayEmitV1HTTPNetworkConventionsFeatureGate.IsEnabled() {
				return errors.New("feature gate exporter.awsxray.DontEmitV0HTTPNetworkConventions requires exporter.awsxray.EmitV1HTTPNetworkConventions to also be enabled")
			}
			if metadata.ExporterAwsxrayDontEmitV0DBConventionsFeatureGate.IsEnabled() &&
				!metadata.ExporterAwsxrayEmitV1DBConventionsFeatureGate.IsEnabled() {
				return errors.New("feature gate exporter.awsxray.DontEmitV0DBConventions requires exporter.awsxray.EmitV1DBConventions to also be enabled")
			}
			if cfg.MiddlewareID != nil {
				client.configure(logger, host, *cfg.MiddlewareID)
			}
			sender.Start(ctx)
			return nil
		}),
		exporterhelper.WithShutdown(func(context.Context) error {
			sender.Stop()
			_ = logger.Sync()
			return nil
		}),
	)
}

// Fork: middlewareXRayClient adds the awsmiddleware handlers to every X-Ray call.
// The handlers are only known at Start, after the client has been built.
type middlewareXRayClient struct {
	awsxray.XRayClient
	optFns []func(*xray.Options)
}

func (c *middlewareXRayClient) configure(logger *zap.Logger, host component.Host, id component.ID) {
	var cfg aws.Config
	awsmiddleware.TryConfigure(logger, host, id, awsmiddleware.SDKv2(&cfg))
	if len(cfg.APIOptions) == 0 {
		return
	}
	apiOptions := cfg.APIOptions
	c.optFns = []func(*xray.Options){func(o *xray.Options) {
		o.APIOptions = append(o.APIOptions, apiOptions...)
	}}
}

func (c *middlewareXRayClient) PutTraceSegments(ctx context.Context, params *xray.PutTraceSegmentsInput, optFns ...func(*xray.Options)) (*xray.PutTraceSegmentsOutput, error) {
	return c.XRayClient.PutTraceSegments(ctx, params, slices.Concat(c.optFns, optFns)...)
}

func (c *middlewareXRayClient) PutTelemetryRecords(ctx context.Context, params *xray.PutTelemetryRecordsInput, optFns ...func(*xray.Options)) (*xray.PutTelemetryRecordsOutput, error) {
	return c.XRayClient.PutTelemetryRecords(ctx, params, slices.Concat(c.optFns, optFns)...)
}

func extractResourceSpans(config component.Config, logger *zap.Logger, td ptrace.Traces) []string {
	documents := make([]string, 0, td.SpanCount())

	for i := 0; i < td.ResourceSpans().Len(); i++ {
		rspans := td.ResourceSpans().At(i)
		resource := rspans.Resource()
		for j := 0; j < rspans.ScopeSpans().Len(); j++ {
			spans := rspans.ScopeSpans().At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				documentsForSpan, localErr := translator.MakeSegmentDocuments(
					spans.At(k), resource,
					config.(*Config).IndexedAttributes,
					config.(*Config).IndexAllAttributes,
					config.(*Config).LogGroupNames,
					config.(*Config).skipTimestampValidation,
				)

				if localErr != nil {
					logger.Debug("Error translating span.", zap.Error(localErr))
					continue
				}

				documents = append(documents, documentsForSpan...)
			}
		}
	}
	return documents
}

// wrapErrorIfBadRequest marks an error permanent when the service responded
// with a non-5xx HTTP status. Errors without an HTTP response
// (network/timeout/canceled) stay retryable; the SDK wraps those in a
// ResponseError carrying a synthesized response with status code 0.
func wrapErrorIfBadRequest(err error) error {
	if re, ok := errors.AsType[*awshttp.ResponseError](err); ok {
		if code := re.HTTPStatusCode(); code != 0 && code < http.StatusInternalServerError {
			return consumererror.NewPermanent(err)
		}
	}

	return err
}

// encodeOtlpAsBase64 builds bytes from traces and generate base64 value for them
func encodeOtlpAsBase64(td ptrace.Traces, cfg *Config) ([]string, error) {
	var documents []string
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		// 1. build a new trace with one resource span
		singleTrace := ptrace.NewTraces()
		td.ResourceSpans().At(i).CopyTo(singleTrace.ResourceSpans().AppendEmpty())

		// 2. append index configuration to resource span as attributes, such that X-Ray Service build indexes based on them.
		injectIndexConfigIntoOtlpPayload(singleTrace.ResourceSpans().At(0), cfg)

		// 3. Marshal single trace into proto bytes
		bytes, err := ptraceotlp.NewExportRequestFromTraces(singleTrace).MarshalProto()
		if err != nil {
			return nil, fmt.Errorf("failed to marshal traces: %w", err)
		}

		// 4. build bytes into base64 and append with PROTOCOL HEADER at the beginning
		documents = append(documents, otlpFormatPrefix+base64.StdEncoding.EncodeToString(bytes))
	}

	return documents, nil
}

func injectIndexConfigIntoOtlpPayload(resourceSpan ptrace.ResourceSpans, cfg *Config) {
	attributes := resourceSpan.Resource().Attributes()
	attributes.PutBool(otlpFormatKeyIndexAllAttributes, cfg.IndexAllAttributes)
	indexAttributes := attributes.PutEmptySlice(otlpFormatKeyIndexAttributes)
	for _, indexAttribute := range cfg.IndexedAttributes {
		indexAttributes.AppendEmpty().SetStr(indexAttribute)
	}
}
