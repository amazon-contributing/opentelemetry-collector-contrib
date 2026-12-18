// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestMetrics_ForcePrunesProtectedDatapointAttrs(t *testing.T) {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "svc")
	dp := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
	for _, k := range []string{"cpu", "device", "mode"} {
		dp.Attributes().PutStr(k, "v")
	}
	p, _ := newTestProcessorWithLogs(2)
	_, err := p.processMetrics(t.Context(), md)
	require.NoError(t, err)
	_, cpu := dp.Attributes().Get("cpu")
	assert.Equal(t, 1, dp.Attributes().Len())
	assert.True(t, cpu)
}

func TestMetrics_SameKeyOnScopeAndDatapoint_OnlyScopeDropped(t *testing.T) {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "svc")
	sm := rm.ScopeMetrics().AppendEmpty()
	sm.Scope().Attributes().PutStr("shared.key", "s")
	dp := sm.Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
	dp.Attributes().PutStr("shared.key", "d")
	p, _ := newTestProcessorWithLogs(2)
	_, err := p.processMetrics(t.Context(), md)
	require.NoError(t, err)
	_, inDP := dp.Attributes().Get("shared.key")
	assert.True(t, inDP)
	assert.Equal(t, 0, sm.Scope().Attributes().Len())
}
