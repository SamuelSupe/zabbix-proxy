package engine

import (
	"fmt"
	"zabbix-proxy/internal/config"
)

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
