package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"
	"zabbix-proxy/internal/config"
)

type ProblemClose struct {
	TriggerID string `json:"trigger_id"`
	Fault     string `json:"fault"`
}
type Problem struct {
	Host        string `json:"host"`
	TriggerID   string `json:"trigger_id"`
	Name        string `json:"name"`
	Fault       string `json:"fault"`
	ManualClose bool   `json:"manual_close"`
}

func ManualCloseKey(host string, close ProblemClose) string {
	return "manual:queued:" + host + ":" + close.TriggerID + ":" + close.Fault
}
func problemFaults(raw string) ([]string, error) {
	var state struct {
		Problem bool
		Fault   string
		Faults  []string
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return nil, err
		}
	}
	if len(state.Faults) == 0 && state.Problem && state.Fault != "" {
		state.Faults = []string{state.Fault}
	}
	return state.Faults, nil
}
func (s *Store) Problems(ctx context.Context) ([]Problem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	snap, err := s.snapshot(0)
	if err != nil {
		return nil, err
	}
	result := []Problem{}
	for _, h := range snap.Hosts {
		for _, tr := range h.Triggers {
			faults, err := problemFaults(s.data.State["trigger:"+config.HostIdentity(h)+":"+tr.ID])
			if err != nil {
				return nil, err
			}
			for _, fault := range faults {
				var state struct{ FaultNames map[string]string }
				json.Unmarshal([]byte(s.data.State["trigger:"+config.HostIdentity(h)+":"+tr.ID]), &state)
				name := tr.Name
				if stored, ok := state.FaultNames[fault]; ok {
					name = stored
				}
				result = append(result, Problem{h.Name, tr.ID, name, fault, tr.ManualClose})
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.TriggerID != b.TriggerID {
			return a.TriggerID < b.TriggerID
		}
		return a.Fault < b.Fault
	})
	return result, nil
}

// QueueProblemClose is a durable task, serialized with accepted samples in the
// inbox. Returning success confirms the task, not its eventual event delivery.
func (s *Store) QueueProblemClose(ctx context.Context, host string, close ProblemClose) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return 0, err
	}
	snap, err := s.snapshot(0)
	if err != nil {
		return 0, err
	}
	allowed := false
	identity := host
	for _, h := range snap.Hosts {
		if h.Name == host {
			identity = config.HostIdentity(h)
			for _, tr := range h.Triggers {
				if tr.ID == close.TriggerID && tr.ManualClose {
					allowed = true
				}
			}
		}
	}
	if !allowed || close.Fault == "" {
		return 0, fmt.Errorf("trigger does not allow manual closure or problem is unspecified")
	}
	marker := ManualCloseKey(host, close)
	if queued := s.data.State[marker]; queued != "" {
		return strconv.ParseInt(queued, 10, 64)
	}
	faults, err := problemFaults(s.data.State["trigger:"+identity+":"+close.TriggerID])
	if err != nil {
		return 0, err
	}
	found := false
	for _, fault := range faults {
		found = found || fault == close.Fault
	}
	if !found {
		return 0, fmt.Errorf("problem is no longer open")
	}
	if len(s.data.Inbox)+len(s.data.Outbox) >= s.MaxPending {
		return 0, ErrFull
	}
	id := s.data.NextInput + 1
	queued := strconv.FormatInt(id, 10)
	input := Input{ID: id, Revision: snap.Revision, Host: host, Kind: "manual-close", Close: &close}
	input.Value.Clock = time.Now().Unix()
	return id, s.append(ctx, transaction{Inputs: []Input{input}, State: map[string]*string{marker: &queued}})
}

// TriggerStates returns a consistent read of the configured trigger states; event
// encoding and correlation matching happen after releasing the WAL lock.
func (s *Store) TriggerStates(ctx context.Context, snap *config.Snapshot) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, h := range snap.Hosts {
		for _, t := range h.Triggers {
			key := "trigger:" + config.HostIdentity(h) + ":" + t.ID
			if raw := s.data.State[key]; raw != "" {
				result[key] = raw
			}
		}
	}
	return result, nil
}
