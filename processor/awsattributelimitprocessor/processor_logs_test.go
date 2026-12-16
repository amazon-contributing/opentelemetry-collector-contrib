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
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap/zapcore"
)

func newTestLogs() (ld plog.Logs, resource, scope pcommon.Map, lr plog.LogRecord) {
	ld = plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()
	lr = sl.LogRecords().AppendEmpty()
	return ld, rl.Resource().Attributes(), sl.Scope().Attributes(), lr
}

func putLeafKeys(m pcommon.Map, n int) {
	for i := range n {
		m.PutStr(fmt.Sprintf("leaf.key%03d", i), "v")
	}
}

func TestLogs_UnderLimit_NoChange(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	scope.PutStr("scope.attr", "v")
	putLeafKeys(lr.Attributes(), 10)

	p, logs := newTestProcessorWithLogs(150)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)

	assert.Equal(t, 12, resource.Len()+scope.Len()+lr.Attributes().Len())
	assert.Empty(t, logs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestLogs_Boundary150And151(t *testing.T) {
	for _, tc := range []struct{ leaf, wantLeaf, wantWarn int }{{145, 145, 0}, {146, 145, 1}} {
		ld, resource, _, lr := newTestLogs()
		for i := range 5 {
			resource.PutStr(fmt.Sprintf("res.key%d", i), "v")
		}
		putLeafKeys(lr.Attributes(), tc.leaf)

		p, logs := newTestProcessorWithLogs(150)
		_, err := p.processLogs(t.Context(), ld)
		require.NoError(t, err)
		assert.Equal(t, tc.wantLeaf, lr.Attributes().Len(), "leaf=%d", tc.leaf)
		assert.Equal(t, 5, resource.Len())
		assert.Len(t, logs.FilterLevelExact(zapcore.WarnLevel).All(), tc.wantWarn, "leaf=%d", tc.leaf)
	}
}

func TestLogs_TrimsToLimit(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	resource.PutStr("service.instance.id", "i-1")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("cloud.resource_id", "arn:...")
	resource.PutStr("telemetry.sdk.name", "otel")
	putLeafKeys(lr.Attributes(), 160)

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)

	assert.Equal(t, 150, resource.Len()+scope.Len()+lr.Attributes().Len())
	assert.Equal(t, 145, lr.Attributes().Len())
	assert.Equal(t, 5, resource.Len())
	_, firstKept := lr.Attributes().Get("leaf.key000")
	_, lastKept := lr.Attributes().Get("leaf.key159")
	assert.False(t, firstKept, "alphabetically first leaf keys go first")
	assert.True(t, lastKept)
}

func TestLogs_NeverDropsIdentity(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	ids := []string{"service.name", "service.instance.id", "k8s.pod.uid", "k8s.pod.name", "cloud.resource_id"}
	for _, k := range ids {
		resource.PutStr(k, "v")
	}
	putLeafKeys(lr.Attributes(), 20)

	p, _ := newTestProcessorWithLogs(5)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)

	assert.Equal(t, 5, resource.Len()+scope.Len()+lr.Attributes().Len())
	assert.Equal(t, 0, lr.Attributes().Len())
	for _, k := range ids {
		_, ok := resource.Get(k)
		assert.Truef(t, ok, "identity attr %q must never be dropped", k)
	}
}

func TestLogs_TierOrder_ResourceLabelsThenScopeThenLeaf(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.custom-node", "val")
	scope.PutStr("scope.droppable", "v")
	lr.Attributes().PutStr("leaf.a", "v")
	lr.Attributes().PutStr("leaf.b", "v")

	p, _ := newTestProcessorWithLogs(4)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	_, labelKept := resource.Get("k8s.node.label.custom-node")
	_, scopeKept := scope.Get("scope.droppable")
	assert.False(t, labelKept, "droppable resource label goes first")
	assert.True(t, scopeKept)
	assert.Equal(t, 2, lr.Attributes().Len())

	p, _ = newTestProcessorWithLogs(3)
	_, err = p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	_, scopeKept = scope.Get("scope.droppable")
	assert.False(t, scopeKept, "scope attr goes before leaf attrs")
	assert.Equal(t, 2, lr.Attributes().Len(), "both leaf attrs survive")
}

func TestLogs_ForcePruneWhenAllProtected(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("cloud.resource_id", "arn:...")

	p, logs := newTestProcessorWithLogs(2)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)

	assert.Equal(t, 2, resource.Len()+scope.Len()+lr.Attributes().Len())
	assert.NotEmpty(t, logs.FilterLevelExact(zapcore.ErrorLevel).All(), "force-prune should log an error")
}

func TestLogs_SecondResourceUntouched(t *testing.T) {
	ld, _, _, lr := newTestLogs()
	putLeafKeys(lr.Attributes(), 200)
	rl2 := ld.ResourceLogs().AppendEmpty()
	rl2.Resource().Attributes().PutStr("k8s.node.label.custom", "v")
	lr2 := rl2.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr2.Attributes().PutStr("leaf.only", "v")

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	assert.Equal(t, 150, lr.Attributes().Len())
	assert.Equal(t, 1, rl2.Resource().Attributes().Len())
	assert.Equal(t, 1, lr2.Attributes().Len())
}

func TestLogs_OtherRecordsUnderSameResourceUntouched(t *testing.T) {
	ld, _, _, valid := newTestLogs()
	valid.Attributes().PutStr("leaf.a", "v")
	over := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
	putLeafKeys(over.Attributes(), 160)

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	assert.Equal(t, 150, over.Attributes().Len())
	assert.Equal(t, 1, valid.Attributes().Len())
}

func TestLogs_SubjectUsesEventName(t *testing.T) {
	ld, _, _, lr := newTestLogs()
	lr.SetEventName("my.event")
	putLeafKeys(lr.Attributes(), 151)

	p, logs := newTestProcessorWithLogs(150)
	p.subjectField = "log"
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	warns := logs.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warns, 1)
	assert.Equal(t, "my.event", warns[0].ContextMap()["log"])
	assert.Equal(t, "log", logSubject(plog.NewLogRecord()))
}

func TestLogs_CreateAndConsume(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	var captured plog.Logs
	next, err := consumer.NewLogs(func(_ context.Context, ld plog.Logs) error {
		captured = ld
		return nil
	})
	require.NoError(t, err)

	proc, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(typ), cfg, next)
	require.NoError(t, err)
	require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))

	ld, resource, _, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	putLeafKeys(lr.Attributes(), 200)
	require.NoError(t, proc.ConsumeLogs(t.Context(), ld))
	require.NoError(t, proc.Shutdown(t.Context()))

	out := captured.ResourceLogs().At(0)
	outLR := out.ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, 150, out.Resource().Attributes().Len()+outLR.Attributes().Len())
	_, ok := out.Resource().Attributes().Get("service.name")
	assert.True(t, ok, "service.name preserved")
}

func TestLogs_ForcePrunesProtectedRecordAttributes(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	for _, k := range []string{"cpu", "device", "mode"} {
		lr.Attributes().PutStr(k, "v")
	}
	p, logs := newTestProcessorWithLogs(2)
	p.subjectField = "log"
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	assert.Equal(t, 2, resource.Len()+scope.Len()+lr.Attributes().Len())
	_, cpu := lr.Attributes().Get("cpu")
	assert.True(t, cpu, "alphabetically last keys are force-pruned first")
	_, ok := resource.Get("service.name")
	assert.True(t, ok, "record attributes are force-pruned before resource attributes")
	errs := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].ContextMap(), "log")
}

func TestLogs_UnconditionalRemoval(t *testing.T) {
	ld, resource, _, _ := newTestLogs()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.topology.kubernetes.io/zone", "z")
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	_, ok := resource.Get("k8s.node.label.topology.kubernetes.io/zone")
	assert.False(t, ok)
}

func TestLogs_SecondScopeTrimmed(t *testing.T) {
	ld, _, _, first := newTestLogs()
	first.Attributes().PutStr("leaf.a", "v")
	over := ld.ResourceLogs().At(0).ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	putLeafKeys(over.Attributes(), 160)
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	assert.Equal(t, 1, first.Attributes().Len())
	assert.Equal(t, 150, over.Attributes().Len())
}

func TestLogs_SameKeyOnScopeAndRecord_OnlyScopeDropped(t *testing.T) {
	ld, resource, scope, lr := newTestLogs()
	resource.PutStr("service.name", "svc")
	scope.PutStr("shared.key", "s")
	lr.Attributes().PutStr("shared.key", "r")
	p, _ := newTestProcessorWithLogs(2)
	_, err := p.processLogs(t.Context(), ld)
	require.NoError(t, err)
	_, inScope := scope.Get("shared.key")
	_, inRecord := lr.Attributes().Get("shared.key")
	assert.False(t, inScope)
	assert.True(t, inRecord)
}
