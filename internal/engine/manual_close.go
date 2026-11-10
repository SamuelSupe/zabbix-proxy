package engine

import (
	"context"
	"encoding/json"
	"strconv"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func (e *Engine) closeProblem(ctx context.Context, snap *config.Snapshot, in *store.Input, r store.Result) (store.Result, error) {
	close := in.Close
	if close == nil {
		return r, nil
	}
	r.State[store.ManualCloseKey(in.Host, *close)] = ""
	var host *config.Host
	var trigger *config.Trigger
	for i := range snap.Hosts {
		h := &snap.Hosts[i]
		if h.Name != in.Host {
			continue
		}
		host = h
		for j := range h.Triggers {
			if h.Triggers[j].ID == close.TriggerID {
				trigger = &h.Triggers[j]
			}
		}
	}
	if host == nil || trigger == nil || !trigger.ManualClose {
		return r, nil
	}
	key := "trigger:" + config.HostIdentity(*host) + ":" + trigger.ID
	raw, err := e.Store.State(ctx, key)
	if err != nil {
		return r, err
	}
	var state triggerState
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return r, err
		}
	}
	if len(state.Faults) == 0 && state.Problem && state.Fault != "" {
		state.Faults = []string{state.Fault}
	}
	remaining := []string{}
	found := false
	for _, fault := range state.Faults {
		if fault != close.Fault {
			remaining = append(remaining, fault)
		} else {
			found = true
		}
	}
	if !found {
		return r, nil
	}
	t := *trigger
	if tags, ok := state.FaultTags[close.Fault]; ok {
		t.Tags = tags
	}
	if name, ok := state.FaultNames[close.Fault]; ok {
		t.EventName = name
	}
	out, err := triggerOutput(host, t, stable("manual-close", strconv.FormatInt(in.ID, 10), close.Fault), close.Fault, false, in.Value.Clock*1e9, "manually closed")
	if err != nil {
		return r, err
	}
	r.Outputs = append(r.Outputs, out)
	state.Faults = remaining
	delete(state.FaultTags, close.Fault)
	delete(state.FaultNames, close.Fault)
	if len(remaining) == 0 {
		state.Problem = false
		state.Unknown = false
		state.Fault = ""
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return r, err
	}
	r.State[key] = string(encoded)
	return r, nil
}
