// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsattributelimitprocessor"

import (
	"context"
	"sync"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pprofile"
)

// A profile's attributes are indices into the request-wide dictionary. Only the
// profile's own index list is changed: the shared tables are also referenced by
// other profiles, samples and locations.
type profileAttrLeaf struct {
	indices pcommon.Int32Slice
	table   pprofile.KeyValueAndUnitSlice
	strings pcommon.StringSlice
}

func (l profileAttrLeaf) keyAt(tableIdx int32) string {
	i := int(tableIdx)
	if i < 0 || i >= l.table.Len() {
		return ""
	}
	keyIdx := int(l.table.At(i).KeyStrindex())
	if keyIdx < 0 || keyIdx >= l.strings.Len() {
		return ""
	}
	return l.strings.At(keyIdx)
}

func (l profileAttrLeaf) Len() int { return l.indices.Len() }

func (l profileAttrLeaf) appendKeys(dst []string) []string {
	for i := 0; i < l.indices.Len(); i++ {
		dst = append(dst, l.keyAt(l.indices.At(i)))
	}
	return dst
}

func (l profileAttrLeaf) appendDroppable(dst []attrEntry) []attrEntry {
	for i := 0; i < l.indices.Len(); i++ {
		dst = appendDroppableDatapoint(dst, l.keyAt(l.indices.At(i)))
	}
	return dst
}

// pendingRemovalPool reuses the per-profile key counts across profiles and
// requests, so trimming a profile does not allocate a new map each time.
var pendingRemovalPool = sync.Pool{
	New: func() any { return make(map[string]int) },
}

// removeEntries removes the indices in one pass. A profile can reference the
// same key more than once, so each entry removes a single occurrence.
func (l profileAttrLeaf) removeEntries(entries []attrEntry) {
	pending := pendingRemovalPool.Get().(map[string]int)
	defer func() {
		clear(pending)
		pendingRemovalPool.Put(pending)
	}()
	for _, e := range entries {
		if e.source == attrSourceDatapoint {
			pending[e.key]++
		}
	}
	if len(pending) == 0 {
		return
	}
	l.indices.RemoveIf(func(idx int32) bool {
		key := l.keyAt(idx)
		if pending[key] == 0 {
			return false
		}
		pending[key]--
		return true
	})
}

// Sample attributes are not counted or trimmed; the backend limits them
// separately per sample.
func (p *attributeLimitProcessor) processProfiles(_ context.Context, pd pprofile.Profiles) (pprofile.Profiles, error) {
	dic := pd.Dictionary()
	table := dic.AttributeTable()
	strs := dic.StringTable()

	rps := pd.ResourceProfiles()
	for i := 0; i < rps.Len(); i++ {
		rp := rps.At(i)
		resourceAttrs := rp.Resource().Attributes()

		p.removeUnconditionalAttributes(resourceAttrs)

		sps := rp.ScopeProfiles()
		for j := 0; j < sps.Len(); j++ {
			sp := sps.At(j)
			scopeAttrs := sp.Scope().Attributes()

			profs := sp.Profiles()
			for k := 0; k < profs.Len(); k++ {
				prof := profs.At(k)
				if p.withinLimit(resourceAttrs, scopeAttrs, prof.AttributeIndices().Len()) {
					continue
				}
				leaf := profileAttrLeaf{indices: prof.AttributeIndices(), table: table, strings: strs}
				enforceLimit(p, resourceAttrs, scopeAttrs, leaf, profileSubject(prof, strs))
			}
		}
	}
	return pd, nil
}

func profileSubject(prof pprofile.Profile, strs pcommon.StringSlice) string {
	idx := int(prof.SampleType().TypeStrindex())
	if idx >= 0 && idx < strs.Len() {
		if s := strs.At(idx); s != "" {
			return s
		}
	}
	return "profile"
}
