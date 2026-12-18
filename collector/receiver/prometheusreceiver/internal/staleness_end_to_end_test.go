// Copyright The OpenTelemetry Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//       http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package internal_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/provider/fileprovider"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/otelcol"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/batchprocessor"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/service/telemetry/otelconftelemetry"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/GoogleCloudPlatform/run-gmp-sidecar/collector/receiver/prometheusreceiver"
)

// Test that staleness markers are emitted for timeseries that intermittently disappear.
// This test runs the entire collector and end-to-end scrapes then checks with an in-memory
// exporter that staleness markers (NoRecordedValue) are emitted per timeseries.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/3413
func TestStalenessMarkersEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("This test can take a long time")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Setup the server that sends series that intermittently appear and disappear.
	n := &atomic.Uint64{}
	scrapeServer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		// Increment the scrape count atomically per scrape.
		i := n.Add(1)

		select {
		case <-ctx.Done():
			return
		default:
		}

		// Alternate metrics per scrape so that every one of
		// them will be reported as stale.
		if i%2 == 0 {
			fmt.Fprintf(rw, `
# HELP test_metric_a First test gauge metric.
# TYPE test_metric_a gauge
test_metric_a{series="a"} %.1f`, float64(i))
		} else {
			fmt.Fprintf(rw, `
# HELP test_metric_b Second test gauge metric.
# TYPE test_metric_b gauge
test_metric_b{series="b"} %.1f`, float64(i))
		}
	}))
	defer scrapeServer.Close()

	serverURL, err := url.Parse(scrapeServer.URL)
	require.NoError(t, err)

	// 2. Set up an in-memory exporter to capture emitted metrics.
	type inMemoryExporterConfig struct{}

	metricBatches := make(chan pmetric.Metrics)
	inMemoryExporterFactory := exporter.NewFactory(
		component.MustNewType("inmemory"),
		func() component.Config { return &inMemoryExporterConfig{} },
		exporter.WithMetrics(func(expCtx context.Context, set exporter.Settings, cfg component.Config) (exporter.Metrics, error) {
			return exporterhelper.NewMetrics(expCtx, set, cfg, func(_ context.Context, md pmetric.Metrics) error {
				cloned := pmetric.NewMetrics()
				md.CopyTo(cloned)
				select {
				case <-ctx.Done():
					return nil
				case metricBatches <- cloned:
					return nil
				}
			})
		}, component.StabilityLevelDevelopment),
	)

	// 3. Set the OpenTelemetry Prometheus receiver.
	cfg := fmt.Sprintf(`
receivers:
  prometheus:
    config:
      scrape_configs:
        - job_name: 'test'
          scrape_interval: 2ms
          static_configs:
            - targets: [%q]

processors:
  batch:
exporters:
  inmemory:

service:
  pipelines:
    metrics:
      receivers: [prometheus]
      processors: [batch]
      exporters: [inmemory]`, serverURL.Host)

	confFile, err := os.CreateTemp(os.TempDir(), "conf-")
	require.Nil(t, err)
	defer os.Remove(confFile.Name())
	_, err = confFile.Write([]byte(cfg))
	require.Nil(t, err)
	// 4. Run the OpenTelemetry Collector.
	receivers, err := otelcol.MakeFactoryMap[receiver.Factory](prometheusreceiver.NewFactory())
	require.Nil(t, err)
	exporters, err := otelcol.MakeFactoryMap[exporter.Factory](inMemoryExporterFactory)
	require.Nil(t, err)
	processors, err := otelcol.MakeFactoryMap[processor.Factory](batchprocessor.NewFactory())
	require.Nil(t, err)

	factories := otelcol.Factories{
		Receivers:  receivers,
		Exporters:  exporters,
		Processors: processors,
		Telemetry:  otelconftelemetry.NewFactory(),
	}

	appSettings := otelcol.CollectorSettings{
		Factories: func() (otelcol.Factories, error) { return factories, nil },
		ConfigProviderSettings: otelcol.ConfigProviderSettings{
			ResolverSettings: confmap.ResolverSettings{
				URIs:              []string{confFile.Name()},
				ProviderFactories: []confmap.ProviderFactory{fileprovider.NewFactory()},
			},
		},
		BuildInfo: component.BuildInfo{
			Command:     "otelcol",
			Description: "OpenTelemetry Collector",
			Version:     "tests",
		},
		LoggingOptions: []zap.Option{
			// Turn off the verbose logging from the collector.
			zap.WrapCore(func(zapcore.Core) zapcore.Core {
				return zapcore.NewNopCore()
			}),
		},
	}

	app, err := otelcol.NewCollector(appSettings)
	require.Nil(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.NoError(t, app.Run(context.Background()))
	}()
	defer func() {
		cancel()
		app.Shutdown()
		<-done
	}()

	// Wait until the collector has actually started.
	for notYetStarted := true; notYetStarted; {
		state := app.GetState()
		switch state {
		case otelcol.StateRunning, otelcol.StateClosed, otelcol.StateClosing:
			notYetStarted = false
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.Equal(t, otelcol.StateRunning, app.GetState(), "collector failed to start")

	// 5. Let's wait on 10 fetches (accounting for InitialScrapeOffset + batch flushes).
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()

	var batches []pmetric.Metrics
	for i := 0; i < 10; i++ {
		select {
		case md := <-metricBatches:
			batches = append(batches, md)
		case <-done:
			t.Fatal("collector exited before emitting 10 metric batches")
		case <-timeout.C:
			t.Fatalf("timed out waiting for metric batch %d/10", i+1)
		}
	}
	cancel()

	// 6. Assert that each alternating metric emits both normal samples and stale markers (NoRecordedValue).
	type seriesCounts struct {
		normal int
		stale  int
	}
	expectedMetrics := map[string]*seriesCounts{
		"test_metric_a": {},
		"test_metric_b": {},
	}
	require.NotEmpty(t, batches, "Expecting at least one metric batch")
	for i, md := range batches {
		name := fmt.Sprintf("Batch#%d", i)
		require.True(t, md.MetricCount() > 0, "Expecting at least 1 metric for:: "+name)
		for r := 0; r < md.ResourceMetrics().Len(); r++ {
			rm := md.ResourceMetrics().At(r)
			for s := 0; s < rm.ScopeMetrics().Len(); s++ {
				sm := rm.ScopeMetrics().At(s)
				for m := 0; m < sm.Metrics().Len(); m++ {
					metric := sm.Metrics().At(m)
					// Strictly count series directly included in the scrapes, ignoring
					// internal timeseries like "up" or "scrape_duration_seconds".
					counts, ok := expectedMetrics[metric.Name()]
					if !ok {
						continue
					}
					require.Equal(t, pmetric.MetricTypeGauge, metric.Type())
					dps := metric.Gauge().DataPoints()
					assert.True(t, dps.Len() > 0, "Expected at least 1 DataPoint in:: "+name+"/"+metric.Name())
					for d := 0; d < dps.Len(); d++ {
						if dps.At(d).Flags().NoRecordedValue() {
							counts.stale++
						} else {
							counts.normal++
						}
					}
				}
			}
		}
	}

	staleMarkerCount := 0
	totalSamples := 0
	for metricName, counts := range expectedMetrics {
		require.Greater(t, counts.normal, 0, "Expected normal samples for %s", metricName)
		require.Greater(t, counts.stale, 0, "Expected stale markers for %s", metricName)
		staleMarkerCount += counts.stale
		totalSamples += counts.normal + counts.stale
	}

	// On every alternating scrape the prior scrape will be reported as stale.
	// Expect at least:
	//    * The first scrape will NOT return stale markers
	//    * (N-1 / alternatives) = ((10-1) / 2) = ~40% chance of stale markers being emitted.
	chance := float64(staleMarkerCount) / float64(totalSamples)
	require.GreaterOrEqual(t, chance, 0.4, fmt.Sprintf("Expected at least 40%% stale markers: %.3f", chance))
}
