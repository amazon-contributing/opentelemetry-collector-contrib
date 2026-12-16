// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsattributelimitprocessor

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestFactory_LogFieldPerSignal(t *testing.T) {
	newSet := func() (processor.Settings, *observer.ObservedLogs) {
		core, logs := observer.New(zapcore.WarnLevel)
		set := processortest.NewNopSettings(typ)
		set.Logger = zap.New(core)
		return set, logs
	}
	f := NewFactory()
	cfg := f.CreateDefaultConfig()

	t.Run("logs", func(t *testing.T) {
		set, logs := newSet()
		proc, err := f.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))
		ld, _, _, lr := newTestLogs()
		putLeafKeys(lr.Attributes(), 151)
		require.NoError(t, proc.ConsumeLogs(t.Context(), ld))
		require.NoError(t, proc.Shutdown(t.Context()))
		require.Len(t, logs.All(), 1)
		assert.Contains(t, logs.All()[0].ContextMap(), "log")
	})
	t.Run("traces", func(t *testing.T) {
		set, logs := newSet()
		proc, err := f.CreateTraces(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))
		td, _, _, span := newTestTraces()
		putLeafKeys(span.Attributes(), 151)
		require.NoError(t, proc.ConsumeTraces(t.Context(), td))
		require.NoError(t, proc.Shutdown(t.Context()))
		require.Len(t, logs.All(), 1)
		assert.Contains(t, logs.All()[0].ContextMap(), "span")
	})
	t.Run("profiles", func(t *testing.T) {
		set, logs := newSet()
		proc, err := f.(xprocessor.Factory).CreateProfiles(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))
		pd, _, _, dic, prof := newTestProfiles()
		for i := range 151 {
			addProfileAttr(dic, prof, fmt.Sprintf("leaf.key%03d", i))
		}
		require.NoError(t, proc.ConsumeProfiles(t.Context(), pd))
		require.NoError(t, proc.Shutdown(t.Context()))
		require.Len(t, logs.All(), 1)
		assert.Contains(t, logs.All()[0].ContextMap(), "profile")
	})
}
