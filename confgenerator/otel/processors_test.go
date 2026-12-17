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
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
)

func TestMetricsFilter(t *testing.T) {
	tests := []struct {
		name        string
		polarity    string
		matchType   string
		metricNames []string
		want        []string
	}{
		{
			name:        "include strict",
			polarity:    "include",
			matchType:   "strict",
			metricNames: []string{"m1", "m2"},
			want:        []string{`metric.name != "m1" and metric.name != "m2"`},
		},
		{
			name:        "include empty drops all",
			polarity:    "include",
			matchType:   "strict",
			metricNames: nil,
			want:        []string{"metric.name != nil"},
		},
		{
			name:        "include regexp",
			polarity:    "include",
			matchType:   "regexp",
			metricNames: []string{"^foo_.*", "^bar_.*"},
			want:        []string{`not IsMatch(metric.name, "^foo_.*") and not IsMatch(metric.name, "^bar_.*")`},
		},
		{
			name:        "exclude strict",
			polarity:    "exclude",
			matchType:   "strict",
			metricNames: []string{"m1", "m2"},
			want:        []string{`metric.name == "m1"`, `metric.name == "m2"`},
		},
		{
			name:        "exclude empty produces non-nil slice",
			polarity:    "exclude",
			matchType:   "strict",
			metricNames: nil,
			want:        []string{},
		},
		{
			name:        "exclude regexp",
			polarity:    "exclude",
			matchType:   "regexp",
			metricNames: []string{"^debug_.*"},
			want:        []string{`IsMatch(metric.name, "^debug_.*")`},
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
			fpCfg := filterprocessor.NewFactory().CreateDefaultConfig().(*filterprocessor.Config)
			require.NoError(t, confmap.NewFromStringMap(parsed).Unmarshal(fpCfg))
			require.NoError(t, fpCfg.Validate())
		})
	}
}

func TestMetricsFilterPanicsOnInvalidArgs(t *testing.T) {
	require.Panics(t, func() {
		MetricsFilter("invalid", "strict", "m1")
	})
	require.Panics(t, func() {
		MetricsFilter("include", "invalid", "m1")
	})
}
