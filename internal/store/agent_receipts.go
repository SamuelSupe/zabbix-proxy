package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
)

type agentReceipt struct {
	Session  string
	IDs      []uint64
	Observed int64 `json:",omitempty"`
}

const (
	agentReceiptLastSeen = "agent:receipt-last:"
	maxReceiptRanges     = 4096
	maxAgentSessions     = 64
	maxSessionBytes      = 256
)

// Each range is inclusive. Recent gaps admit delayed values. Once full,
// the lowest ranges become a watermark covering the oldest gaps.
type receiptIDs [][2]uint64

func (ids receiptIDs) contains(id uint64) bool {
	i := sort.Search(len(ids), func(i int) bool { return ids[i][1] >= id })
	return i < len(ids) && ids[i][0] <= id
}

func (ids receiptIDs) add(id uint64) receiptIDs {
	if id == 0 {
		return ids
	}
	i := sort.Search(len(ids), func(i int) bool { return ids[i][1] >= id-1 })
	if i == len(ids) {
		return boundRanges(append(ids, [2]uint64{id, id}))
	}
	if ids[i][0] <= id {
		if ids[i][1] < id {
			ids[i][1] = id
			if i+1 < len(ids) && ids[i+1][0]-1 == id {
				ids[i][1] = ids[i+1][1]
				return slices.Delete(ids, i+1, i+2)
			}
		}
		return ids
	}
	if ids[i][0]-1 == id {
		ids[i][0] = id
		return ids
	}
	return boundRanges(slices.Insert(ids, i, [2]uint64{id, id}))
}

func boundRanges(ids receiptIDs) receiptIDs {
	if excess := len(ids) - maxReceiptRanges; excess > 0 {
		ids[excess][0] = ids[0][0]
		ids = ids[excess:]
		if excess >= maxReceiptRanges {
			return slices.Clone(ids)
		}
	}
	return ids
}

func receiptIdentity(session string) [2]string {
	var key [2]string
	_ = json.Unmarshal([]byte(session), &key)
	return key
}

func (s *Store) trackAgentSession(session string, incoming bool) {
	identity := receiptIdentity(session)
	host := identity[0]
	if len(identity[1]) > maxSessionBytes {
		s.dropAgentSession(session)
		return
	}
	if s.agentSessions == nil {
		s.agentSessions = make(map[string]map[string]struct{})
	}
	sessions := s.agentSessions[host]
	if sessions == nil {
		sessions = make(map[string]struct{})
		s.agentSessions[host] = sessions
	}
	sessions[session] = struct{}{}
	if len(sessions) <= maxAgentSessions {
		return
	}
	oldest := session
	earliest, _ := strconv.ParseInt(s.data.State[agentReceiptLastSeen+session], 10, 64)
	for key := range sessions {
		if key == session {
			continue
		}
		stamp, _ := strconv.ParseInt(s.data.State[agentReceiptLastSeen+key], 10, 64)
		if stamp < earliest || stamp == earliest && (key < oldest || incoming && oldest == session) {
			oldest, earliest = key, stamp
		}
	}
	s.dropAgentSession(oldest)
}

func (s *Store) dropAgentSession(session string) {
	delete(s.data.AgentReceipts, session)
	key := agentReceiptLastSeen + session
	delete(s.data.State, key)
	delete(s.nonTrendState, key)
	host := receiptIdentity(session)[0]
	sessions := s.agentSessions[host]
	delete(sessions, session)
	if len(sessions) == 0 {
		delete(s.agentSessions, host)
	}
}

func (s *Store) rebuildAgentSessions() {
	s.agentSessions = nil
	for _, key := range slices.Sorted(maps.Keys(s.data.AgentReceipts)) {
		s.data.AgentReceipts[key] = boundRanges(s.data.AgentReceipts[key])
		s.trackAgentSession(key, false)
	}
}

func (s *Store) migrateAgentReceipts() error {
	if s.data.AgentReceipts == nil {
		s.data.AgentReceipts = map[string]receiptIDs{}
	}
	// Iteration over a legacy checkpoint is unordered. Sort each session once
	// before merging so sparse legacy IDs do not require repeated slice shifts.
	legacy := map[string][]uint64{}
	for raw, accepted := range s.data.Dedup {
		if !accepted {
			continue
		}
		var key struct {
			Host, Session string
			ID            uint64
		}
		if err := json.Unmarshal([]byte(raw), &key); err != nil || key.ID == 0 || key.Session == "" {
			return fmt.Errorf("invalid legacy Agent receipt")
		}
		session := identityKey(key.Host, key.Session)
		legacy[session] = append(legacy[session], key.ID)
	}
	for session, values := range legacy {
		slices.Sort(values)
		ids := s.data.AgentReceipts[session]
		for _, id := range values {
			ids = ids.add(id)
		}
		s.data.AgentReceipts[session] = ids
	}
	if len(legacy) != 0 {
		s.rebuildAgentSessions()
	}
	s.data.Dedup = nil
	return nil
}
