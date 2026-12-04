package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
)

// Keep the historical expanded definition hash independent of the snapshot's
// persisted representation. Stream one host at a time to bound scratch space.
func (s *Snapshot) computeHash() error {
	hash := sha256.New()
	io.WriteString(hash, "[")
	if s.Hosts == nil {
		io.WriteString(hash, "null")
	} else {
		io.WriteString(hash, "[")
		for i, host := range s.Hosts {
			if i > 0 {
				io.WriteString(hash, ",")
			}
			encoded, err := json.Marshal(host)
			if err != nil {
				return err
			}
			hash.Write(encoded)
		}
		io.WriteString(hash, "]")
	}
	tail := []any{s.HostObjects, s.AgentAvailability, s.SNMPAvailability, s.Correlations}
	if s.SNMPObjects != nil {
		tail = append(tail, s.SNMPObjects)
	}
	encoded, err := json.Marshal(tail)
	if err != nil {
		return err
	}
	io.WriteString(hash, ",")
	hash.Write(encoded[1:])
	s.Hash = hex.EncodeToString(hash.Sum(nil))
	return nil
}
