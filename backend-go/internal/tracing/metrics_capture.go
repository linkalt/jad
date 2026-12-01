package tracing

import (
	"sort"
	"strings"
	"time"

	"jad/backend-go/internal/sessionfs"
)

// CaptureMetrics installs a recorder for settings and returns a reader of what it holds, for
// the tests of packages that start runs; restore puts the previous recorder back. read(name)
// gives the value of each series of the metric (a count's or gauge's value, a histogram's
// number of observations), keyed by its attributes as "name=value" pairs joined by commas in
// name order ("" when it has none).
func CaptureMetrics(settings sessionfs.MetricsSettings) (read func(name string) map[string]float64, restore func()) {
	recorder := newMetricsRecorder(settings, time.Now())
	restore = InstallMetrics(recorder)
	return recorder.values, restore
}

func (m *metricsRecorder) values(name string) map[string]float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]float64{}
	for _, series := range m.series {
		if series.name != name {
			continue
		}
		pairs := make([]string, 0, len(series.attributes))
		for _, pair := range series.attributes {
			pairs = append(pairs, pair[0]+"="+pair[1])
		}
		sort.Strings(pairs)
		value := series.value
		if series.kind == metricKindHistogram {
			value = float64(series.count)
		}
		out[strings.Join(pairs, ",")] = value
	}
	return out
}
