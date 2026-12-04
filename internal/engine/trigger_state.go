package engine

import (
	"log/slog"
	"time"

	"zabbix-proxy/internal/config"
)

const maxOpenFaults = 1000
const maxFaultBytes = 16 << 20

// Include space for recovery output envelopes and escaped strings in WAL JSON.
func faultSize(name string, tags config.Tags) int {
	n := 512 + jsonSize(name, maxFaultBytes)
	for key, values := range tags {
		n += jsonSize(key, maxFaultBytes-n) + 8
		for _, v := range values {
			n += jsonSize(v, maxFaultBytes-n) + 8
			if n > maxFaultBytes {
				return n
			}
		}
	}
	return n
}
func (s *triggerState) trimFaults(recoverySize int) int {
	used, start := 0, len(s.Faults)
	for start > 0 && len(s.Faults)-start < maxOpenFaults {
		id := s.Faults[start-1]
		cost := max(recoverySize, faultSize(s.FaultNames[id], s.FaultTags[id]))
		if used+cost > maxFaultBytes {
			break
		}
		used += cost
		start--
	}
	for _, id := range s.Faults[:start] {
		delete(s.FaultNames, id)
		delete(s.FaultTags, id)
	}
	s.Faults = s.Faults[start:]
	if start > 0 && len(s.Faults) == 0 {
		s.Problem, s.ExpressionOK, s.Fault = false, false, ""
	}
	return start
}
func (e *Engine) warnEviction(trigger string, count int) {
	e.warnRetention(trigger, "open fault retention limit reached; oldest faults evicted", count)
}
func (e *Engine) warnRetention(trigger, message string, count int) {
	now := time.Now().Unix()
	last := e.lastEviction.Load()
	if now-last >= 60 && e.lastEviction.CompareAndSwap(last, now) {
		slog.Warn(message, "trigger", trigger, "count", count)
	}
}

type triggerState struct {
	Unknown      bool
	Problem      bool
	ExpressionOK bool `json:",omitempty"`
	Fault        string
	Faults       []string               `json:",omitempty"`
	FaultTags    map[string]config.Tags `json:",omitempty"`
	FaultNames   map[string]string      `json:",omitempty"`
}
