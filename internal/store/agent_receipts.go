package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

type agentReceipt struct {
	Session  string
	IDs      []uint64
	Observed int64 `json:",omitempty"`
}

const agentReceiptLastSeen = "agent:receipt-last:"

// Each range is inclusive. Preserve holes so a delayed value can still arrive.
type receiptIDs [][2]uint64

func (ids receiptIDs) contains(id uint64) bool {
	i := sort.Search(len(ids), func(i int) bool { return ids[i][1] >= id })
	return i < len(ids) && ids[i][0] <= id
}

func (ids receiptIDs) add(id uint64) receiptIDs {
	i := sort.Search(len(ids), func(i int) bool { return ids[i][1] >= id-1 })
	if i == len(ids) {
		return append(ids, [2]uint64{id, id})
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
	return slices.Insert(ids, i, [2]uint64{id, id})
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
	s.data.Dedup = nil
	return nil
}
