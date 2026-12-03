/*
Copyright 2026 Aviz Networks.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package onesclient

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var onesUp = prometheus.NewGauge(prometheus.GaugeOpts{
	Name: "aviz_operator_ones_up",
	Help: "1 if the last check that ONES answers and accepts the operator's login succeeded, 0 if not.",
})

func init() { metrics.Registry.MustRegister(onesUp) }

// Monitor checks every Interval that ONES answers, sets the
// aviz_operator_ones_up metric, and logs when the result changes. It does not
// affect readiness: the operator keeps running, and retrying, while ONES is
// down.
type Monitor struct {
	ONES     interface{ Ping(context.Context) error }
	Interval time.Duration
}

// NeedLeaderElection is false so that every replica reports the metric.
func (m *Monitor) NeedLeaderElection() bool { return false }

// Start runs the checks until ctx is done.
func (m *Monitor) Start(ctx context.Context) error {
	log := logf.Log.WithName("ones-monitor")
	tick := time.NewTicker(m.Interval)
	defer tick.Stop()
	var last error
	first := true
	for {
		pctx, cancel := context.WithTimeout(ctx, m.Interval)
		err := m.ONES.Ping(pctx)
		cancel()
		if err == nil {
			onesUp.Set(1)
			if first || last != nil {
				log.Info("ONES is reachable")
			}
		} else {
			onesUp.Set(0)
			if first || last == nil {
				log.Error(err, "ONES is not reachable")
			}
		}
		last, first = err, false
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
