package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"zabbix-proxy/internal/config"
)

type previous struct {
	Value     string
	Time      float64
	Clock, NS int64
	Digest    string `json:",omitempty"`
	Length    int    `json:",omitempty"`
}

func (p *previous) compact() {
	if len(p.Value) > 64<<10 {
		digest := sha256.Sum256([]byte(p.Value))
		p.Digest, p.Length, p.Value = hex.EncodeToString(digest[:]), len(p.Value), ""
	}
}

func (p previous) sameValue(old previous, value string) bool {
	if old.Digest == "" {
		return old.Value == value
	}
	return old.Length == p.Length && old.Digest == p.Digest
}

func preprocessingPrefix(it config.Item) string {
	return fmt.Sprintf("preprocess:%d:%d:", it.ID, it.PreprocessingEpoch)
}
func statefulStep(kind string) bool {
	return kind == "SIMPLE_CHANGE" || kind == "CHANGE_PER_SECOND" || kind == "DISCARD_UNCHANGED" || kind == "DISCARD_UNCHANGED_HEARTBEAT"
}
func resetPreprocessing(it config.Item, updates map[string]string) {
	prefix := preprocessingPrefix(it)
	for i, step := range it.Preprocessing {
		if statefulStep(step.Type) {
			updates[fmt.Sprint(prefix, i)] = ""
		}
	}
}
