package config

import (
	"fmt"
	"time"
)

type AgentAvailability struct {
	UnreachablePeriod string `yaml:"unreachable_period" json:"unreachable_period"`
	UnreachableDelay  string `yaml:"unreachable_delay" json:"unreachable_delay"`
	UnavailableDelay  string `yaml:"unavailable_delay" json:"unavailable_delay"`
}

func (a AgentAvailability) Durations() (period, retry, unavailable int64, err error) {
	values := []string{a.UnreachablePeriod, a.UnreachableDelay, a.UnavailableDelay}
	defaults := []string{"45s", "15s", "60s"}
	seconds := make([]int64, 3)
	for i, v := range values {
		if v == "" {
			v = defaults[i]
		}
		d, e := Duration(v)
		if e != nil || d < time.Second || d > time.Hour || d%time.Second != 0 {
			return 0, 0, 0, fmt.Errorf("agent_availability durations must be whole seconds in 1s..1h")
		}
		seconds[i] = int64(d / time.Second)
	}
	return seconds[0], seconds[1], seconds[2], nil
}
