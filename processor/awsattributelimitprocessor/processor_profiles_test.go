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
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func newTestProfiles() (pd pprofile.Profiles, resource, scope pcommon.Map, dic pprofile.ProfilesDictionary, prof pprofile.Profile) {
	pd = pprofile.NewProfiles()
	rp := pd.ResourceProfiles().AppendEmpty()
	sp := rp.ScopeProfiles().AppendEmpty()
	prof = sp.Profiles().AppendEmpty()
	dic = pd.Dictionary()
	seedProfileDict(dic)
	return pd, rp.Resource().Attributes(), sp.Scope().Attributes(), dic, prof
}

// OTLP reserves index 0 of the string and attribute tables for the zero value.
func seedProfileDict(dic pprofile.ProfilesDictionary) {
	if dic.StringTable().Len() == 0 {
		dic.StringTable().Append("")
	}
	if dic.AttributeTable().Len() == 0 {
		dic.AttributeTable().AppendEmpty()
	}
}

func addProfileAttr(dic pprofile.ProfilesDictionary, prof pprofile.Profile, key string) {
	st := dic.StringTable()
	keyIdx := -1
	for i := 0; i < st.Len(); i++ {
		if st.At(i) == key {
			keyIdx = i
			break
		}
	}
	if keyIdx == -1 {
		st.Append(key)
		keyIdx = st.Len() - 1
	}
	kv := dic.AttributeTable().AppendEmpty()
	kv.SetKeyStrindex(int32(keyIdx))
	kv.Value().SetStr("v")
	prof.AttributeIndices().Append(int32(dic.AttributeTable().Len() - 1))
}

func profileAttrKeys(dic pprofile.ProfilesDictionary, prof pprofile.Profile) map[string]struct{} {
	leaf := profileAttrLeaf{indices: prof.AttributeIndices(), table: dic.AttributeTable(), strings: dic.StringTable()}
	keys := make(map[string]struct{})
	for _, k := range leaf.appendKeys(nil) {
		keys[k] = struct{}{}
	}
	return keys
}

func totalProfileAttrs(resource, scope pcommon.Map, prof pprofile.Profile) int {
	return resource.Len() + scope.Len() + prof.AttributeIndices().Len()
}

func TestProfiles_UnderLimit_NoChange(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	scope.PutStr("scope.attr", "v")
	for i := range 10 {
		addProfileAttr(dic, prof, "leaf."+string(rune('a'+i)))
	}
	before := totalProfileAttrs(resource, scope, prof)
	require.Equal(t, 12, before)

	p, logs := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, before, totalProfileAttrs(resource, scope, prof), "nothing should be dropped under the limit")
	assert.Empty(t, logs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestProfiles_TrimsToLimit(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	resource.PutStr("service.instance.id", "i-1")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("cloud.resource_id", "arn:...")
	resource.PutStr("telemetry.sdk.name", "otel")
	for i := range 160 {
		addProfileAttr(dic, prof, "leaf.key"+fmt.Sprintf("%03d", i))
	}
	tableLenBefore := dic.AttributeTable().Len()

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, 150, totalProfileAttrs(resource, scope, prof), "total must be trimmed to exactly the limit")
	assert.Equal(t, 145, prof.AttributeIndices().Len(), "15 profile attrs dropped (the leaf/last-resort tier)")
	assert.Equal(t, 5, resource.Len(), "identity/non-droppable resource attrs must be kept")
	assert.Equal(t, tableLenBefore, dic.AttributeTable().Len(), "shared dictionary attribute table must not be mutated")
}

func TestProfiles_NeverDropsIdentity(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	resource.PutStr("service.instance.id", "i-1")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("k8s.pod.name", "pod-1")
	resource.PutStr("cloud.resource_id", "arn:...")
	for i := range 20 {
		addProfileAttr(dic, prof, "leaf.key"+fmt.Sprintf("%03d", i))
	}

	p, _ := newTestProcessorWithLogs(5)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, 5, totalProfileAttrs(resource, scope, prof))
	assert.Equal(t, 0, prof.AttributeIndices().Len(), "profile leaf attrs are dropped first to protect identity")
	for _, k := range []string{"service.name", "service.instance.id", "k8s.pod.uid", "k8s.pod.name", "cloud.resource_id"} {
		_, ok := resource.Get(k)
		assert.Truef(t, ok, "identity attr %q must never be dropped", k)
	}
}

func TestProfiles_TierOrder_ResourceLabelsBeforeProfileAttrs(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.custom-node", "val")
	addProfileAttr(dic, prof, "leaf.a")
	addProfileAttr(dic, prof, "leaf.b")

	p, _ := newTestProcessorWithLogs(3)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, 3, totalProfileAttrs(resource, scope, prof))
	_, labelKept := resource.Get("k8s.node.label.custom-node")
	assert.False(t, labelKept, "droppable resource label should be dropped before any profile attr")
	keys := profileAttrKeys(dic, prof)
	assert.Contains(t, keys, "leaf.a")
	assert.Contains(t, keys, "leaf.b")
}

func TestProfiles_ForcePruneWhenAllProtected(t *testing.T) {
	pd, resource, scope, _, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.pod.uid", "uid-1")
	resource.PutStr("cloud.resource_id", "arn:...")

	p, logs := newTestProcessorWithLogs(2)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, 2, totalProfileAttrs(resource, scope, prof), "force-prune must guarantee the configured limit")
	assert.GreaterOrEqual(t, len(logs.FilterLevelExact(zapcore.ErrorLevel).All()), 1, "force-prune should log an error")
}

func TestProfiles_SharedResourceTrimmedOncePerResourceProfiles(t *testing.T) {
	pd := pprofile.NewProfiles()
	rp := pd.ResourceProfiles().AppendEmpty()
	resource := rp.Resource().Attributes()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.droppable", "v")
	dic := pd.Dictionary()
	seedProfileDict(dic)
	sp := rp.ScopeProfiles().AppendEmpty()
	p1 := sp.Profiles().AppendEmpty()
	p2 := sp.Profiles().AppendEmpty()
	addProfileAttr(dic, p1, "leaf.a")
	addProfileAttr(dic, p2, "leaf.b")

	p, logs := newTestProcessorWithLogs(2)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Len(t, logs.FilterLevelExact(zapcore.WarnLevel).All(), 1, "only the first profile trims the shared resource")
	_, labelKept := resource.Get("k8s.node.label.droppable")
	assert.False(t, labelKept, "shared droppable resource label trimmed")
	assert.Equal(t, 1, p1.AttributeIndices().Len(), "leaf.a kept")
	assert.Equal(t, 1, p2.AttributeIndices().Len(), "leaf.b kept")
}

func TestProfiles_ScopeAttrsDroppedBeforeProfileAttrs(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	scope.PutStr("scope.droppable", "v")
	addProfileAttr(dic, prof, "leaf.a")
	addProfileAttr(dic, prof, "leaf.b")

	p, _ := newTestProcessorWithLogs(3)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, 3, totalProfileAttrs(resource, scope, prof))
	_, scopeKept := scope.Get("scope.droppable")
	assert.False(t, scopeKept, "droppable scope attr should go before profile leaf attrs")
	assert.Equal(t, 2, prof.AttributeIndices().Len(), "both profile attrs survive")
}

func TestProfileAttrLeaf_RemoveDropsOneOccurrence(t *testing.T) {
	_, _, _, dic, prof := newTestProfiles()
	addProfileAttr(dic, prof, "dup")
	prof.AttributeIndices().Append(prof.AttributeIndices().At(0))
	require.Equal(t, 2, prof.AttributeIndices().Len())

	leaf := profileAttrLeaf{indices: prof.AttributeIndices(), table: dic.AttributeTable(), strings: dic.StringTable()}
	dup := attrEntry{key: "dup", source: attrSourceDatapoint}
	leaf.removeEntries([]attrEntry{dup, {key: "dup", source: attrSourceScope}})
	assert.Equal(t, 1, prof.AttributeIndices().Len(), "one entry drops exactly one occurrence")
	leaf.removeEntries([]attrEntry{dup})
	assert.Equal(t, 0, prof.AttributeIndices().Len(), "second entry drops the other occurrence")

	addProfileAttr(dic, prof, "dup")
	prof.AttributeIndices().Append(prof.AttributeIndices().At(0))
	leaf.removeEntries([]attrEntry{dup, dup})
	assert.Equal(t, 0, prof.AttributeIndices().Len(), "two entries in one call drop both occurrences")
}

func TestProfileAttrLeaf_KeyAtOutOfRange(t *testing.T) {
	pd, resource, _, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	prof.AttributeIndices().Append(9999)

	leaf := profileAttrLeaf{indices: prof.AttributeIndices(), table: dic.AttributeTable(), strings: dic.StringTable()}
	assert.Empty(t, leaf.keyAt(9999), "out-of-range table index resolves to empty string")
	assert.Empty(t, leaf.keyAt(-1), "negative table index resolves to empty string")
	bad := dic.AttributeTable().AppendEmpty()
	bad.SetKeyStrindex(9999)
	assert.Empty(t, leaf.keyAt(int32(dic.AttributeTable().Len()-1)), "out-of-range string index resolves to empty string")

	p, _ := newTestProcessorWithLogs(150)
	require.NotPanics(t, func() {
		_, err := p.processProfiles(t.Context(), pd)
		require.NoError(t, err)
	})
}

func TestProfileSubject_Fallback(t *testing.T) {
	_, _, _, dic, prof := newTestProfiles()
	assert.Equal(t, "profile", profileSubject(prof, dic.StringTable()))
}

func TestProfiles_CreateAndConsume(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	var captured pprofile.Profiles
	next, err := xconsumer.NewProfiles(func(_ context.Context, pd pprofile.Profiles) error {
		captured = pd
		return nil
	})
	require.NoError(t, err)

	proc, err := factory.(xprocessor.Factory).CreateProfiles(t.Context(), processortest.NewNopSettings(typ), cfg, next)
	require.NoError(t, err)
	require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))

	pd, resource, _, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	for i := range 200 {
		addProfileAttr(dic, prof, "leaf.key"+fmt.Sprintf("%03d", i))
	}
	require.NoError(t, proc.ConsumeProfiles(t.Context(), pd))
	require.NoError(t, proc.Shutdown(t.Context()))

	require.Equal(t, 1, captured.ResourceProfiles().Len())
	outRP := captured.ResourceProfiles().At(0)
	outProf := outRP.ScopeProfiles().At(0).Profiles().At(0)
	assert.Equal(t, 150, outRP.Resource().Attributes().Len()+outProf.AttributeIndices().Len(),
		"over-cap profile delivered trimmed to the limit through the factory path")
	_, ok := outRP.Resource().Attributes().Get("service.name")
	assert.True(t, ok, "service.name preserved")
}

func TestProfiles_Boundary150And151(t *testing.T) {
	for _, tc := range []struct{ leaf, wantLeaf, wantWarn int }{{145, 145, 0}, {146, 145, 1}} {
		pd, resource, scope, dic, prof := newTestProfiles()
		for i := range 5 {
			resource.PutStr(fmt.Sprintf("res.key%d", i), "v")
		}
		for i := range tc.leaf {
			addProfileAttr(dic, prof, fmt.Sprintf("leaf.key%03d", i))
		}
		p, logs := newTestProcessorWithLogs(150)
		_, err := p.processProfiles(t.Context(), pd)
		require.NoError(t, err)
		assert.Equal(t, tc.wantLeaf, prof.AttributeIndices().Len(), "leaf=%d", tc.leaf)
		assert.Equal(t, 5, resource.Len())
		assert.Equal(t, 0, scope.Len())
		assert.Len(t, logs.FilterLevelExact(zapcore.WarnLevel).All(), tc.wantWarn, "leaf=%d", tc.leaf)
	}
}

func TestProfiles_SharedDictionaryIndices_MixedBatch(t *testing.T) {
	pd := pprofile.NewProfiles()
	rp := pd.ResourceProfiles().AppendEmpty()
	rp.Resource().Attributes().PutStr("service.name", "svc")
	dic := pd.Dictionary()
	seedProfileDict(dic)
	sp := rp.ScopeProfiles().AppendEmpty()
	under1 := sp.Profiles().AppendEmpty()
	over := sp.Profiles().AppendEmpty()
	under2 := sp.Profiles().AppendEmpty()

	for i := range 200 {
		addProfileAttr(dic, over, fmt.Sprintf("leaf.key%03d", i))
	}
	for i := range 10 {
		under1.AttributeIndices().Append(over.AttributeIndices().At(i))
		under2.AttributeIndices().Append(over.AttributeIndices().At(i))
	}
	tableLen, stringLen := dic.AttributeTable().Len(), dic.StringTable().Len()
	under1Before := under1.AttributeIndices().AsRaw()

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, 149, over.AttributeIndices().Len(), "over-cap profile trimmed to 150 with the resource attr")
	assert.Equal(t, under1Before, under1.AttributeIndices().AsRaw(), "valid profile before the over-cap one untouched")
	assert.Equal(t, under1Before, under2.AttributeIndices().AsRaw(), "valid profile after the over-cap one untouched")
	assert.Equal(t, tableLen, dic.AttributeTable().Len())
	assert.Equal(t, stringLen, dic.StringTable().Len())
	keys := profileAttrKeys(dic, under2)
	assert.Contains(t, keys, "leaf.key000", "shared entry dropped from the over-cap profile still resolves for the others")
	overKeys := profileAttrKeys(dic, over)
	assert.NotContains(t, overKeys, "leaf.key000", "alphabetically first leaf keys go first")
	assert.Contains(t, overKeys, "leaf.key199")
}

func TestProfiles_SecondResourceProfilesUnaffected(t *testing.T) {
	pd, _, _, dic, prof := newTestProfiles()
	for i := range 200 {
		addProfileAttr(dic, prof, fmt.Sprintf("leaf.key%03d", i))
	}
	rp2 := pd.ResourceProfiles().AppendEmpty()
	rp2.Resource().Attributes().PutStr("k8s.node.label.custom", "v")
	p2 := rp2.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	addProfileAttr(dic, p2, "leaf.only")

	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	assert.Equal(t, 150, prof.AttributeIndices().Len())
	assert.Equal(t, 1, rp2.Resource().Attributes().Len())
	assert.Equal(t, 1, p2.AttributeIndices().Len())
}

// Known limitation, same as metrics: force-prune ignores protection, so
// service.name can be removed when the resource alone exceeds the limit.
func TestProfiles_ForcePruneCanRemoveServiceName(t *testing.T) {
	pd, resource, _, _, _ := newTestProfiles()
	resource.PutStr("service.name", "svc")
	for i := range 160 {
		resource.PutStr(fmt.Sprintf("custom.attr%03d", i), "v")
	}
	p, logs := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	_, kept := resource.Get("service.name")
	assert.Len(t, logs.FilterLevelExact(zapcore.ErrorLevel).All(), 1)
	assert.Equal(t, 150, resource.Len())
	assert.False(t, kept, "force-prune removes alphabetically last keys, which can include service.name")
}

func TestProfiles_SampleAttributesNotCounted(t *testing.T) {
	pd, resource, _, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	for i := range 149 {
		addProfileAttr(dic, prof, fmt.Sprintf("leaf.key%03d", i))
	}
	s := prof.Samples().AppendEmpty()
	for i := range 50 {
		s.AttributeIndices().Append(prof.AttributeIndices().At(i))
	}
	p, logs := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	assert.Equal(t, 149, prof.AttributeIndices().Len())
	assert.Equal(t, 50, s.AttributeIndices().Len())
	assert.Empty(t, logs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestProfiles_MetricProtectedLeafKeysApplyToProfiles(t *testing.T) {
	pd, resource, _, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	addProfileAttr(dic, prof, "cpu")
	for i := range 150 {
		addProfileAttr(dic, prof, fmt.Sprintf("leaf.key%03d", i))
	}
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	assert.Contains(t, profileAttrKeys(dic, prof), "cpu")
	assert.Equal(t, 149, prof.AttributeIndices().Len())
}

func newTestProfilesProcessor(maxAttrs int) (*attributeLimitProcessor, *observer.ObservedLogs) {
	p, logs := newTestProcessorWithLogs(maxAttrs)
	p.subjectField = "profile"
	return p, logs
}

func TestProfiles_ForcePrunesProtectedLeafLastKeysFirst(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	for _, k := range []string{"cpu", "device", "mode"} {
		addProfileAttr(dic, prof, k)
	}
	p, logs := newTestProfilesProcessor(2)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	assert.Equal(t, 2, totalProfileAttrs(resource, scope, prof))
	assert.Equal(t, map[string]struct{}{"cpu": {}}, profileAttrKeys(dic, prof))
	_, ok := resource.Get("service.name")
	assert.True(t, ok, "profile attributes are force-pruned before resource attributes")
	errs := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].ContextMap(), "profile")
}

func TestProfiles_DuplicateKeyCountedPerEntry(t *testing.T) {
	pd, resource, scope, dic, prof := newTestProfiles()
	resource.PutStr("service.name", "svc")
	addProfileAttr(dic, prof, "cpu")
	addProfileAttr(dic, prof, "cpu")
	p, _ := newTestProcessorWithLogs(2)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	assert.Equal(t, 2, totalProfileAttrs(resource, scope, prof))
	assert.Equal(t, 1, prof.AttributeIndices().Len())
}

func TestProfiles_UnconditionalRemoval(t *testing.T) {
	pd, resource, _, _, _ := newTestProfiles()
	resource.PutStr("service.name", "svc")
	resource.PutStr("k8s.node.label.topology.kubernetes.io/zone", "z")
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	_, ok := resource.Get("k8s.node.label.topology.kubernetes.io/zone")
	assert.False(t, ok)
}

func TestProfiles_SubjectUsesSampleType(t *testing.T) {
	pd, _, _, dic, prof := newTestProfiles()
	dic.StringTable().Append("cpu")
	prof.SampleType().SetTypeStrindex(int32(dic.StringTable().Len() - 1))
	for i := range 151 {
		addProfileAttr(dic, prof, fmt.Sprintf("leaf.key%03d", i))
	}
	p, logs := newTestProfilesProcessor(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	w := logs.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, w, 1)
	assert.Equal(t, "cpu", w[0].ContextMap()["profile"])
}

func TestProfiles_SecondScopeProfilesTrimmed(t *testing.T) {
	pd, _, _, dic, first := newTestProfiles()
	addProfileAttr(dic, first, "leaf.a")
	over := pd.ResourceProfiles().At(0).ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	for i := range 160 {
		addProfileAttr(dic, over, fmt.Sprintf("leaf.key%03d", i))
	}
	p, _ := newTestProcessorWithLogs(150)
	_, err := p.processProfiles(t.Context(), pd)
	require.NoError(t, err)
	assert.Equal(t, 1, first.AttributeIndices().Len())
	assert.Equal(t, 150, over.AttributeIndices().Len())
}
