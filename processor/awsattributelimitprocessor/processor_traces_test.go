// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap/zapcore"
)

func newTestTraces() (td ptrace.Traces, resource, scope pcommon.Map, span ptrace.Span) {
	td = ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	ss := rs.ScopeSpans().AppendEmpty()
	span = ss.Spans().AppendEmpty()
	return td, rs.Resource().Attributes(), ss.Scope().Attributes(), span
}

func TestTraces_UnderLimit_NoChange(t *testing.T) {
	td, resource, scope, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	scope.PutStr("scope.attr", "v")
	putLeafKeys(span.Attributes(), 10)

	p, logs := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	assert.Equal(t, 12, resource.Len()+scope.Len()+span.Attributes().Len())
	assert.Empty(t, logs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestTraces_Boundary150And151(t *testing.T) {
	for _, tc := range []struct{ leaf, wantLeaf, wantWarn int }{{145, 145, 0}, {146, 145, 1}} {
		td, resource, _, span := newTestTraces()
		for i := range 5 {
			resource.PutStr(fmt.Sprintf("res.key%d", i), "v")
		}
		putLeafKeys(span.Attributes(), tc.leaf)

		p, logs := newTestProcessorWithLogs(150)
		_, err := p.processTraces(t.Context(), td)
		require.NoError(t, err)
		assert.Equal(t, tc.wantLeaf, span.Attributes().Len(), "leaf=%d", tc.leaf)
		assert.Equal(t, 5, resource.Len())
		assert.Len(t, logs.FilterLevelExact(zapcore.WarnLevel).All(), tc.wantWarn, "leaf=%d", tc.leaf)
	}
}

func TestTraces_TrimsToLimit(t *testing.T) {
	td, resource, scope, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	resource.PutStr("service.instance.id", "i-1")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("cloud.resource_id", "arn:...")
	resource.PutStr("telemetry.sdk.name", "otel")
	putLeafKeys(span.Attributes(), 160)

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	assert.Equal(t, 150, resource.Len()+scope.Len()+span.Attributes().Len())
	assert.Equal(t, 145, span.Attributes().Len())
	assert.Equal(t, 5, resource.Len())
	_, firstKept := span.Attributes().Get("leaf.key000")
	_, lastKept := span.Attributes().Get("leaf.key159")
	assert.False(t, firstKept, "alphabetically first leaf keys go first")
	assert.True(t, lastKept)
}

func TestTraces_NeverDropsIdentity(t *testing.T) {
	td, resource, scope, span := newTestTraces()
	ids := []string{"service.name", "service.instance.id", "k8s.pod.uid", "k8s.pod.name", "cloud.resource_id"}
	for _, k := range ids {
		resource.PutStr(k, "v")
	}
	putLeafKeys(span.Attributes(), 20)

	p, _ := newTestProcessorWithLogs(5)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	assert.Equal(t, 5, resource.Len()+scope.Len()+span.Attributes().Len())
	assert.Equal(t, 0, span.Attributes().Len())
	for _, k := range ids {
		_, ok := resource.Get(k)
		assert.Truef(t, ok, "identity attr %q must never be dropped", k)
	}
}

func TestTraces_TierOrder_ResourceLabelsThenScopeThenLeaf(t *testing.T) {
	td, resource, scope, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.custom-node", "val")
	scope.PutStr("scope.droppable", "v")
	span.Attributes().PutStr("leaf.a", "v")
	span.Attributes().PutStr("leaf.b", "v")

	p, _ := newTestProcessorWithLogs(4)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	_, labelKept := resource.Get("k8s.node.label.custom-node")
	_, scopeKept := scope.Get("scope.droppable")
	assert.False(t, labelKept, "droppable resource label goes first")
	assert.True(t, scopeKept)
	assert.Equal(t, 2, span.Attributes().Len())

	p, _ = newTestProcessorWithLogs(3)
	_, err = p.processTraces(t.Context(), td)
	require.NoError(t, err)
	_, scopeKept = scope.Get("scope.droppable")
	assert.False(t, scopeKept, "scope attr goes before leaf attrs")
	assert.Equal(t, 2, span.Attributes().Len(), "both leaf attrs survive")
}

func TestTraces_ForcePruneWhenAllProtected(t *testing.T) {
	td, resource, scope, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("cloud.resource_id", "arn:...")

	p, logs := newTestProcessorWithLogs(2)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	assert.Equal(t, 2, resource.Len()+scope.Len()+span.Attributes().Len())
	assert.NotEmpty(t, logs.FilterLevelExact(zapcore.ErrorLevel).All(), "force-prune shoutd log an error")
}

func TestTraces_SecondResourceUntouched(t *testing.T) {
	td, _, _, span := newTestTraces()
	putLeafKeys(span.Attributes(), 200)
	rs2 := td.ResourceSpans().AppendEmpty()
	rs2.Resource().Attributes().PutStr("k8s.node.label.custom", "v")
	span2 := rs2.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span2.Attributes().PutStr("leaf.only", "v")

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	assert.Equal(t, 150, span.Attributes().Len())
	assert.Equal(t, 1, rs2.Resource().Attributes().Len())
	assert.Equal(t, 1, span2.Attributes().Len())
}

func TestTraces_OtherRecordsUnderSameResourceUntouched(t *testing.T) {
	td, _, _, valid := newTestTraces()
	valid.Attributes().PutStr("leaf.a", "v")
	over := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().AppendEmpty()
	putLeafKeys(over.Attributes(), 160)

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	assert.Equal(t, 150, over.Attributes().Len())
	assert.Equal(t, 1, valid.Attributes().Len())
}

func TestTraces_SubjectUsesSpanName(t *testing.T) {
	td, _, _, span := newTestTraces()
	span.SetName("GET /orders")
	putLeafKeys(span.Attributes(), 151)

	p, logs := newTestProcessorWithLogs(150)
	p.subjectField = "span"
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	warns := logs.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warns, 1)
	assert.Equal(t, "GET /orders", warns[0].ContextMap()["span"])
	assert.Equal(t, "span", spanSubject(ptrace.NewSpan()))
}

func TestTraces_SpanEventAndLinkAttributesNotCounted(t *testing.T) {
	td, resource, _, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	putLeafKeys(span.Attributes(), 149)
	putLeafKeys(span.Events().AppendEmpty().Attributes(), 50)
	putLeafKeys(span.Links().AppendEmpty().Attributes(), 50)

	p, logs := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	assert.Equal(t, 149, span.Attributes().Len())
	assert.Equal(t, 50, span.Events().At(0).Attributes().Len())
	assert.Equal(t, 50, span.Links().At(0).Attributes().Len())
	assert.Empty(t, logs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestTraces_CreateAndConsume(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	var captured ptrace.Traces
	next, err := consumer.NewTraces(func(_ context.Context, td ptrace.Traces) error {
		captured = td
		return nil
	})
	require.NoError(t, err)

	proc, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(typ), cfg, next)
	require.NoError(t, err)
	require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))

	td, resource, _, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	putLeafKeys(span.Attributes(), 200)
	require.NoError(t, proc.ConsumeTraces(t.Context(), td))
	require.NoError(t, proc.Shutdown(t.Context()))

	out := captured.ResourceSpans().At(0)
	outSpan := out.ScopeSpans().At(0).Spans().At(0)
	assert.Equal(t, 150, out.Resource().Attributes().Len()+outSpan.Attributes().Len())
	_, ok := out.Resource().Attributes().Get("service.name")
	assert.True(t, ok, "service.name preserved")
}

func TestTraces_ForcePrunesProtectedRecordAttributes(t *testing.T) {
	td, resource, scope, span := newTestTraces()
	resource.PutStr("service.name", "svc")
	for _, k := range []string{"cpu", "device", "mode"} {
		span.Attributes().PutStr(k, "v")
	}
	p, logs := newTestProcessorWithLogs(2)
	p.subjectField = "span"
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	assert.Equal(t, 2, resource.Len()+scope.Len()+span.Attributes().Len())
	_, cpu := span.Attributes().Get("cpu")
	assert.True(t, cpu, "alphabetically last keys are force-pruned first")
	_, ok := resource.Get("service.name")
	assert.True(t, ok, "record attributes are force-pruned before resource attributes")
	errs := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].ContextMap(), "span")
}

func TestTraces_UnconditionalRemoval(t *testing.T) {
	td, resource, _, _ := newTestTraces()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.topology.kubernetes.io/zone", "z")
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	_, ok := resource.Get("k8s.node.label.topology.kubernetes.io/zone")
	assert.False(t, ok)
}

func TestTraces_SecondScopeTrimmed(t *testing.T) {
	td, _, _, first := newTestTraces()
	first.Attributes().PutStr("leaf.a", "v")
	over := td.ResourceSpans().At(0).ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	putLeafKeys(over.Attributes(), 160)
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)
	assert.Equal(t, 1, first.Attributes().Len())
	assert.Equal(t, 150, over.Attributes().Len())
}
