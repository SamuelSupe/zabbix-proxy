package config

import "fmt"

// Align configured hosts by explicit/native source identity before projecting
// their discovered graph. First enrichment keeps the legacy name-based state.
func alignHostIdentities(previous []Host, next *Snapshot, revision int64) error {
	bySource, byName := map[string]int{}, map[string]int{}
	for i, h := range previous {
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
			index, found = byName[h.PreviousName]
			if !found {
				return fmt.Errorf("host %s: previous_host %s does not identify an existing host", h.Name, h.PreviousName)
			}
		}
		if !found {
			if h.StateIdentity == "" {
				for _, old := range previous {
					if HostIdentity(old) == h.Name {
						h.StateIdentity = "host/" + digest([]byte(fmt.Sprintf("%d/%s/%s", revision, next.Hash, h.Name)))[:32]
						break
					}
				}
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
		// Auto IDs are derived before the durable identity is restored. Preserve
		// the same logical trigger's ID instead of opening replacement problems.
		for j := range h.Triggers {
			after := &h.Triggers[j]
			for _, before := range old.Triggers {
				nativeID := nativeObjectID(after.APISourceID, after.SourceID, "trigger")
				priorID := nativeObjectID(before.APISourceID, before.SourceID, "trigger")
				if nativeID != "" && priorID != "" {
					if nativeID == priorID {
						after.ID = before.ID
						break
					}
					continue
				}
				sourceMatch := after.SourceID != "" && before.SourceID == after.SourceID
				legacyID := before.AutoID || before.ID == digest([]byte(HostIdentity(*old) + "\x00" + before.Name))[:32]
				legacyMatch := before.SourceID == "" && before.Name == after.Name && (after.AutoID && legacyID || before.ID == after.SourceID || legacyID && after.SourceID != "" && rebindReferences(before.Expression, map[string]string{old.Name: h.Name}) == after.Expression && rebindReferences(before.Recovery, map[string]string{old.Name: h.Name}) == after.Recovery)
				if sourceMatch || legacyMatch {
					after.ID = before.ID
					break
				}
			}
		}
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
