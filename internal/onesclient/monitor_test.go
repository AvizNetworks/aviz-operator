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
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

type pinger func() error

func (p pinger) Ping(context.Context) error { return p() }

// TestMonitorSetsMetric checks that the metric follows the ONES check.
func TestMonitorSetsMetric(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want float64
	}{{nil, 1}, {errors.New("down"), 0}} {
		ctx, cancel := context.WithCancel(context.Background())
		checked := make(chan struct{}, 1)
		m := &Monitor{Interval: time.Hour, ONES: pinger(func() error {
			checked <- struct{}{}
			return tc.err
		})}
		done := make(chan error)
		go func() { done <- m.Start(ctx) }()
		<-checked
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Start: %v", err)
		}
		if got := testutil.ToFloat64(onesUp); got != tc.want {
			t.Errorf("ping error %v: aviz_operator_ones_up = %v, want %v", tc.err, got, tc.want)
		}
	}
}
