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

type problemState struct {
	Problem    bool
	Fault      string
	Faults     []string
	FaultNames map[string]string
}

func decodeProblems(raw string) (problemState, error) {
	var state problemState
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return state, err
		}
	}
	if len(state.Faults) == 0 && state.Problem && state.Fault != "" {
		state.Faults = []string{state.Fault}
	}
	return state, nil
}
func (s *Store) Problems(ctx context.Context) ([]Problem, error) {
	s.mu.Lock()
	if err := s.readyRead(ctx); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	snap, err := s.activeView()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if len(s.openTriggerKeys) == 0 {
		s.mu.Unlock()
		return []Problem{}, nil
	}
	if s.activeTriggersSnap != snap {
		total := 0
		for i := range snap.Hosts {
			total += len(snap.Hosts[i].Triggers)
		}
		idx := make(map[string]Problem, total)
		for i := range snap.Hosts {
			h := &snap.Hosts[i]
			identity := config.HostIdentity(*h)
			for j := range h.Triggers {
				tr := &h.Triggers[j]
				idx["trigger:"+identity+":"+tr.ID] = Problem{Host: h.Name, TriggerID: tr.ID, Name: tr.Name, ManualClose: tr.ManualClose}
			}
		}
		s.activeTriggersSnap = snap
		s.activeTriggersByKey = idx
	}
	// Snapshot and state strings are immutable once published.
	type row struct {
		problem Problem
		raw     string
	}
	rows := make([]row, 0, len(s.openTriggerKeys))
	for key := range s.openTriggerKeys {
		if p, ok := s.activeTriggersByKey[key]; ok {
			if raw := s.data.State[key]; raw != "" {
				rows = append(rows, row{p, raw})
			}
		}
	}
	s.mu.Unlock()
	result := []Problem{}
	for _, row := range rows {
		state, err := decodeProblems(row.raw)
		if err != nil {
			return nil, err
		}
		for _, fault := range state.Faults {
			p := row.problem
			p.Fault = fault
			if name, ok := state.FaultNames[fault]; ok {
				p.Name = name
			}
			result = append(result, p)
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
	snap, err := s.activeView()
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
	state, err := decodeProblems(s.data.State["trigger:"+identity+":"+close.TriggerID])
	if err != nil {
		return 0, err
	}
	found := false
	for _, fault := range state.Faults {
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
	if err := s.readyRead(ctx); err != nil {
		return nil, err
	}
	result := map[string]string{}
	if len(s.triggerKeys) == 0 {
		return result, nil
	}
	for _, h := range snap.Hosts {
		if len(h.Triggers) == 0 {
			continue
		}
		prefix := "trigger:" + config.HostIdentity(h) + ":"
		for _, t := range h.Triggers {
			key := prefix + t.ID
			if raw := s.data.State[key]; raw != "" {
				result[key] = raw
			}
		}
	}
	return result, nil
}
