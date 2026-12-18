// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor

import (
	"fmt"
	"testing"

	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.uber.org/zap"
)

func benchMetrics(datapoints, attrs int) pmetric.Metrics {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "svc")
	m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m.SetName("bench_metric")
	g := m.SetEmptyGauge()
	for range datapoints {
		dp := g.DataPoints().AppendEmpty()
		dp.SetIntValue(1)
		for a := range attrs {
			dp.Attributes().PutStr(fmt.Sprintf("attr%03d", a), "v")
		}
	}
	return md
}

func benchProfiles(profiles, attrs int) pprofile.Profiles {
	pd := pprofile.NewProfiles()
	dic := pd.Dictionary()
	dic.StringTable().Append("")
	dic.AttributeTable().AppendEmpty()
	for a := range attrs {
		dic.StringTable().Append(fmt.Sprintf("attr%03d", a))
		kv := dic.AttributeTable().AppendEmpty()
		kv.SetKeyStrindex(int32(dic.StringTable().Len() - 1))
		kv.Value().SetStr("v")
	}
	rp := pd.ResourceProfiles().AppendEmpty()
	rp.Resource().Attributes().PutStr("service.name", "svc")
	sp := rp.ScopeProfiles().AppendEmpty()
	for range profiles {
		prof := sp.Profiles().AppendEmpty()
		for a := range attrs {
			prof.AttributeIndices().Append(int32(a + 1))
		}
	}
	return pd
}

func BenchmarkProcessMetrics_UnderLimit(b *testing.B) {
	md := benchMetrics(1000, 10)
	p := newProcessor(&Config{MaxTotalAttributes: maxAllowedAttributes}, zap.NewNop())

	// Under the limit md is not mutated, so it is reused across iterations.
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := p.processMetrics(b.Context(), md); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessMetrics_OverLimit(b *testing.B) {
	tmpl := benchMetrics(100, 200)
	p := newProcessor(&Config{MaxTotalAttributes: maxAllowedAttributes}, zap.NewNop())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		md := pmetric.NewMetrics()
		tmpl.CopyTo(md)
		b.StartTimer()
		if _, err := p.processMetrics(b.Context(), md); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessProfiles_UnderLimit(b *testing.B) {
	pd := benchProfiles(100, 100)
	p := newProcessor(&Config{MaxTotalAttributes: maxAllowedAttributes}, zap.NewNop())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := p.processProfiles(b.Context(), pd); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessProfiles_OverLimit(b *testing.B) {
	for _, attrs := range []int{200, 1000} {
		b.Run(fmt.Sprintf("attrs=%d", attrs), func(b *testing.B) {
			tmpl := benchProfiles(100, attrs)
			p := newProcessor(&Config{MaxTotalAttributes: maxAllowedAttributes}, zap.NewNop())

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				pd := pprofile.NewProfiles()
				tmpl.CopyTo(pd)
				b.StartTimer()
				if _, err := p.processProfiles(b.Context(), pd); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
