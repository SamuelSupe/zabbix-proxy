package config

import "fmt"

// Align configured hosts by explicit/native source identity before projecting
// their discovered graph. First enrichment keeps the legacy name-based state.
func alignHostIdentities(previous []Host, next *Snapshot, revision int64) error {
	bySource, byName := map[string]int{}, map[string]int{}
	identitiesInUse := make(map[string]bool, len(previous))
	for i, h := range previous {
		identitiesInUse[HostIdentity(h)] = true
		if h.DiscoveryParent != 0 {
			continue
		}
		byName[h.Name] = i
		if h.SourceID != "" {
			bySource[h.SourceID] = i
		}
	}
	reserved := map[int]int{}
	for i, h := range next.Hosts {
		if h.DiscoveryParent != 0 {
			continue
		}
		index, found := bySource[h.SourceID]
		if h.SourceID == "" {
			found = false
		}
		if !found && h.PreviousName != "" {
			index, found = byName[h.PreviousName]
		}
		if found {
			if owner, exists := reserved[index]; exists && owner != i {
				return fmt.Errorf("host identity is claimed twice: %s", previous[index].Name)
			}
			reserved[index] = i
		}
	}
	claimed := map[int]bool{}
	renames := map[string]string{}
	for i := range next.Hosts {
		h := &next.Hosts[i]
		if h.DiscoveryParent != 0 {
			continue
		}
		index, found := bySource[h.SourceID]
		if h.SourceID == "" {
			found = false
		}
		if !found && h.PreviousName != "" {
			index, found = byName[h.PreviousName]
		}
		if !found {
			index, found = byName[h.Name]
			if owner, exists := reserved[index]; found && exists && owner != i {
				found = false
			}
			if found && h.SourceID != "" && previous[index].SourceID != "" && h.SourceID != previous[index].SourceID {
				found = false
			}
		}
		if !found && h.PreviousName != "" {
			return fmt.Errorf("host %s: previous_host %s does not identify an existing host", h.Name, h.PreviousName)
		}
		if !found {
			if h.StateIdentity == "" && identitiesInUse[h.Name] {
				h.StateIdentity = "host/" + digest([]byte(fmt.Sprintf("%d/%s/%s", revision, next.Hash, h.Name)))[:32]
			}
			continue
		}
		if claimed[index] {
			return fmt.Errorf("host identity is claimed twice: %s", previous[index].Name)
		}
		claimed[index] = true
		old := &previous[index]
		h.StateIdentity = HostIdentity(*old)
		if old.Name != h.Name {
			renames[old.Name] = h.Name
		}
		old.SourceID = h.SourceID
		alignTriggerIdentities(old, h)
	}
	if len(renames) > 0 {
		for i := range previous {
			if name, ok := renames[previous[i].Name]; ok {
				previous[i].Name = name
			}
		}
		RebindHostReferences(previous, renames)
	}
	identities := map[string]bool{}
	for _, h := range next.Hosts {
		identity := HostIdentity(h)
		if identities[identity] {
			return fmt.Errorf("duplicate durable host identity for %s; set distinct source_id values", h.Name)
		}
		identities[identity] = true
	}
	return nil
}

// Use the earliest matching prior declaration, including first enrichment of
// legacy automatic IDs. Native IDs take precedence when present on both sides.
func alignTriggerIdentities(old, next *Host) {
	if len(old.Triggers) == 0 || len(next.Triggers) == 0 {
		return
	}
	byNative := map[string]int{}
	bySource, byLegacyName := map[string][]int{}, map[string][]int{}
	for i, tr := range old.Triggers {
		if id := nativeObjectID(tr.APISourceID, tr.SourceID, "trigger"); id != "" {
			if _, exists := byNative[id]; !exists {
				byNative[id] = i
			}
		}
		if tr.SourceID != "" {
			bySource[tr.SourceID] = append(bySource[tr.SourceID], i)
		} else {
			byLegacyName[tr.Name] = append(byLegacyName[tr.Name], i)
		}
	}
	renames := map[string]string{old.Name: next.Name}
	for i := range next.Triggers {
		after := &next.Triggers[i]
		native := nativeObjectID(after.APISourceID, after.SourceID, "trigger")
		first, ok := byNative[native]
		if !ok {
			first = len(old.Triggers)
			for _, j := range bySource[after.SourceID] {
				before := old.Triggers[j]
				if native == "" || nativeObjectID(before.APISourceID, before.SourceID, "trigger") == "" {
					first = min(first, j)
					break
				}
			}
			for _, j := range byLegacyName[after.Name] {
				if j >= first {
					break
				}
				before := old.Triggers[j]
				if native != "" && before.APISourceID != "" {
					continue
				}
				legacy := before.AutoID || before.ID == digest([]byte(HostIdentity(*old) + "\x00" + before.Name))[:32]
				if before.ID == after.SourceID || legacy && (after.AutoID || after.SourceID != "" && rebindReferences(before.Expression, renames) == after.Expression && rebindReferences(before.Recovery, renames) == after.Recovery) {
					first = j
					break
				}
			}
		}
		if first < len(old.Triggers) {
			after.ID = old.Triggers[first].ID
		}
	}
}
