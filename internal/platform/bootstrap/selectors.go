package bootstrap

import (
	"fmt"
	"strings"
)

const (
	workerRelay      = "relay"
	workerExpiry     = "expiry"
	workerCleanup    = "cleanup"
	workerSimulation = "simulation"
)

// Workers says which loops the worker runs (MAMORI_WORKERS).
type Workers struct {
	Relay      bool
	Expiry     bool
	Cleanup    bool
	Simulation bool
}

func ParseWorkers(values []string) (Workers, error) {
	var w Workers
	flags := map[string]*bool{workerRelay: &w.Relay, workerExpiry: &w.Expiry, workerCleanup: &w.Cleanup, workerSimulation: &w.Simulation}
	for _, value := range values {
		flag, ok := flags[strings.TrimSpace(value)]
		if !ok {
			return Workers{}, fmt.Errorf("invalid MAMORI_WORKERS value %q, expected a list of relay, expiry, cleanup and simulation", value)
		}
		*flag = true
	}
	if w == (Workers{}) {
		return Workers{}, fmt.Errorf("MAMORI_WORKERS names no worker")
	}
	return w, nil
}
