// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package otel

import (
	"context"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/processor"
)

func TestMetricsFilter(t *testing.T) {
	tests := []struct {
		name         string
		polarity     string
		matchType    string
		metricNames  []string
		want         []string
		inputMetrics []string
		wantKept     []string
	}{
		{
			name:         "include strict",
			polarity:     "include",
			matchType:    "strict",
			metricNames:  []string{"m1", "m2"},
			want:         []string{`metric.name != "m1" and metric.name != "m2"`},
			inputMetrics: []string{"m1", "m2", "m3"},
			wantKept:     []string{"m1", "m2"},
		},
		{
			name:         "include empty drops all",
			polarity:     "include",
			matchType:    "strict",
			metricNames:  nil,
			want:         []string{"metric.name != nil"},
			inputMetrics: []string{"m1", "m2"},
			wantKept:     nil,
		},
		{
			name:         "include regexp",
			polarity:     "include",
			matchType:    "regexp",
			metricNames:  []string{"^foo_.*", "^bar_.*"},
			want:         []string{`not IsMatch(metric.name, "^foo_.*") and not IsMatch(metric.name, "^bar_.*")`},
			inputMetrics: []string{"foo_a", "bar_b", "baz_c"},
			wantKept:     []string{"foo_a", "bar_b"},
		},
		{
			name:         "exclude strict",
			polarity:     "exclude",
			matchType:    "strict",
			metricNames:  []string{"m1", "m2"},
			want:         []string{`metric.name == "m1"`, `metric.name == "m2"`},
			inputMetrics: []string{"m1", "m2", "m3"},
			wantKept:     []string{"m3"},
		},
		{
			name:         "exclude empty produces non-nil slice",
			polarity:     "exclude",
			matchType:    "strict",
			metricNames:  nil,
			want:         []string{},
			inputMetrics: []string{"m1", "m2"},
			wantKept:     []string{"m1", "m2"},
		},
		{
			name:         "exclude regexp",
			polarity:     "exclude",
			matchType:    "regexp",
			metricNames:  []string{"^debug_.*"},
			want:         []string{`IsMatch(metric.name, "^debug_.*")`},
			inputMetrics: []string{"debug_info", "app_requests"},
			wantKept:     []string{"app_requests"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			comp := MetricsFilter(tc.polarity, tc.matchType, tc.metricNames...)
			require.Equal(t, "filter", comp.Type)
			cfg, ok := comp.Config.(map[string]interface{})
			require.True(t, ok)
			got, ok := cfg["metric_conditions"].([]string)
			require.True(t, ok)
			require.NotNil(t, got)
			require.Equal(t, tc.want, got)

			// Round-trip through YAML and validate with filterprocessor itself.
			rawYAML, err := yaml.Marshal(comp.Config)
			require.NoError(t, err)
			var parsed map[string]any
			require.NoError(t, yaml.Unmarshal(rawYAML, &parsed))
			factory := filterprocessor.NewFactory()
			fpCfg := factory.CreateDefaultConfig().(*filterprocessor.Config)
			require.NoError(t, confmap.NewFromStringMap(parsed).Unmarshal(fpCfg))
			require.NoError(t, fpCfg.Validate())

			// Execute the filter processor against a small batch to verify runtime drop/keep behavior.
			ctx := context.Background()
			sink := new(consumertest.MetricsSink)
			set := processor.Settings{
				ID:                component.NewID(factory.Type()),
				TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			}
			proc, err := factory.CreateMetrics(ctx, set, fpCfg, sink)
			require.NoError(t, err)
			require.NoError(t, proc.Start(ctx, componenttest.NewNopHost()))
			t.Cleanup(func() {
				require.NoError(t, proc.Shutdown(ctx))
			})

			require.NoError(t, proc.ConsumeMetrics(ctx, buildMetricsBatch(tc.inputMetrics...)))
			require.Equal(t, tc.wantKept, collectMetricNames(sink.AllMetrics()))
		})
	}
}

func buildMetricsBatch(names ...string) pmetric.Metrics {
	md := pmetric.NewMetrics()
	ms := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for _, name := range names {
		m := ms.AppendEmpty()
		m.SetName(name)
		m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
	}
	return md
}

func collectMetricNames(batches []pmetric.Metrics) []string {
	var names []string
	for _, batch := range batches {
		rms := batch.ResourceMetrics()
		for i := 0; i < rms.Len(); i++ {
			sms := rms.At(i).ScopeMetrics()
			for j := 0; j < sms.Len(); j++ {
				ms := sms.At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					names = append(names, ms.At(k).Name())
				}
			}
		}
	}
	return names
}

func TestMetricsFilterPanicsOnInvalidArgs(t *testing.T) {
	require.Panics(t, func() {
		MetricsFilter("invalid", "strict", "m1")
	})
	require.Panics(t, func() {
		MetricsFilter("include", "invalid", "m1")
	})
}
