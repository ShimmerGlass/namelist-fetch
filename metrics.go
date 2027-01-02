package main

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	metricListStatus = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "namelistfetch_list_status",
		Help: "1=Successful reload 0=Failure",
	}, []string{"name"})

	metricListReloadTime = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "namelistfetch_list_reload_time_seconds",
		Help: "Time taken to reload a list",
	}, []string{"name"})

	metricListLastFetch = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "namelistfetch_list_last_fetch_unix",
		Help: "Last unix timestamp when the list was refreshed",
	}, []string{"name"})

	metricListChanged = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "namelistfetch_list_changed_unix",
		Help: "Last unix timestamp when the content of the list changed",
	}, []string{"name"})

	metricListSize = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "namelistfetch_list_size",
		Help: "Number of entries in list",
	}, []string{"name"})

	metricSize = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "namelistfetch_total_size",
		Help: "Number of entries in output",
	})

	metricBlockingEnabled = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "namelistfetch_blocking_enabled",
		Help: "1=Blocking enabled 0=Blocking disabled, target file is empty",
	})

	metricListEnabled = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "namelistfetch_list_enabled",
		Help: "1=List is in the target file 0=List is left out or was never downloaded",
	}, []string{"name"})
)

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
