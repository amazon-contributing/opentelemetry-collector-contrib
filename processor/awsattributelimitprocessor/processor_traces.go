// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsattributelimitprocessor"

import (
	"context"

	"go.opentelemetry.io/collector/pdata/ptrace"
)

// Span event and link attributes are not counted or trimmed.
func (p *attributeLimitProcessor) processTraces(_ context.Context, td ptrace.Traces) (ptrace.Traces, error) {
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		rs := rss.At(i)
		resourceAttrs := rs.Resource().Attributes()
		p.removeUnconditionalAttributes(resourceAttrs)

		sss := rs.ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			ss := sss.At(j)
			scopeAttrs := ss.Scope().Attributes()
			spans := ss.Spans()
			for k := 0; k < spans.Len(); k++ {
				span := spans.At(k)
				if p.withinLimit(resourceAttrs, scopeAttrs, span.Attributes().Len()) {
					continue
				}
				enforceLimit(p, resourceAttrs, scopeAttrs, mapLeaf{span.Attributes()}, spanSubject(span))
			}
		}
	}
	return td, nil
}

func spanSubject(span ptrace.Span) string {
	if name := span.Name(); name != "" {
		return name
	}
	return "span"
}
