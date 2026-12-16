// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsattributelimitprocessor"

import (
	"context"

	"go.opentelemetry.io/collector/pdata/plog"
)

func (p *attributeLimitProcessor) processLogs(_ context.Context, ld plog.Logs) (plog.Logs, error) {
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		rl := rls.At(i)
		resourceAttrs := rl.Resource().Attributes()
		p.removeUnconditionalAttributes(resourceAttrs)

		sls := rl.ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			sl := sls.At(j)
			scopeAttrs := sl.Scope().Attributes()
			lrs := sl.LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lr := lrs.At(k)
				if p.withinLimit(resourceAttrs, scopeAttrs, lr.Attributes().Len()) {
					continue
				}
				enforceLimit(p, resourceAttrs, scopeAttrs, mapLeaf{lr.Attributes()}, logSubject(lr))
			}
		}
	}
	return ld, nil
}

// The body is not used as the log label: it can be large or contain sensitive
// data.
func logSubject(lr plog.LogRecord) string {
	if name := lr.EventName(); name != "" {
		return name
	}
	return "log"
}
