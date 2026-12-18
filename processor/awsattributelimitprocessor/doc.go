// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

// Package awsattributelimitprocessor implements an OTel processor that keeps
// the attribute count of each metric data point, log record, span or profile
// at or below a configured limit using a three-step approach: unconditional
// removal of configurable redundant attributes, priority-based tier dropping,
// and force-pruning as a last resort.
package awsattributelimitprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsattributelimitprocessor"
