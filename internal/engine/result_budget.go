package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"unicode/utf8"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

const maxDependentResultBytes = 128 << 20

// One text master can fit in a WAL record even if every byte needs JSON escaping.
const maxMasterResultBytes = 240 << 20

const resultBudgetProblem = "item result exceeds the computation WAL byte budget"

type itemStatus struct {
	Error string
	Fault string
}

func stateBytes(key, value string) int {
	return 4 + jsonSize(key, maxMasterResultBytes) + jsonSize(value, maxMasterResultBytes)
}

func outputBytes(out store.Output) int {
	return 256 + base64.StdEncoding.EncodedLen(len(out.Payload)) +
		jsonSize(out.Stream, maxMasterResultBytes) + jsonSize(out.TriggerHost, maxMasterResultBytes) +
		jsonSize(out.TriggerID, maxMasterResultBytes)
}

func resultMetadataBytes(r *store.Result) int {
	size := 0
	for key, value := range r.State {
		size += stateBytes(key, value)
	}
	for _, out := range r.Outputs {
		size += outputBytes(out)
	}
	return size
}

func sampleBytes(sample store.Sample, limit int) int {
	size := 128
	if sample.Log != nil {
		size += 128 + jsonSize(sample.Log.Source, limit-size)
	}
	if size > limit {
		return size
	}
	return size + jsonSize(sample.Value, limit-size)
}

func stageItemError(r *store.Result, in *store.Input, h *config.Host, item config.Item, key string, old itemStatus, problem string, minimal bool) error {
	problem = boundedProblem(problem)
	if old.Error != problem {
		if old.Fault == "" {
			old.Fault = stable("fault", h.Name, strconv.FormatInt(item.ID, 10), strconv.FormatInt(in.ID, 10))
		}
		if minimal {
			// Keep the same item stream without copying the input or configured tags.
			host := config.Host{Name: runePrefix(h.Name, 255), StateIdentity: config.HostIdentity(*h)}
			h = &host
			item.Name, item.Key, item.Tags = runePrefix(item.Name, 255), runePrefix(item.Key, 255), nil
			input := *in
			input.Value.Source = ""
			in = &input
		}
		out, err := event(in, h, item, "unsupported", "error", problem, old.Fault)
		if err != nil {
			return err
		}
		r.Outputs = append(r.Outputs, out)
	}
	old.Error = problem
	encoded, _ := json.Marshal(old)
	r.State[key] = string(encoded)
	return nil
}

func (e *Engine) commitResult(ctx context.Context, in *store.Input, result store.Result) error {
	err := e.Store.Commit(ctx, in, result)
	if !errors.Is(err, store.ErrRecordTooLarge) {
		return err
	}
	slog.Error("discarding oversized computation result", "input", in.ID, "item", in.ItemID, "revision", in.Revision, "error", err)
	snap, plan, err := e.processingPlan(ctx, in.Revision)
	if err != nil {
		return err
	}
	fallback := store.Result{State: map[string]string{}}
	switch in.Kind {
	case "calculated", "internal":
		fallback.State[fmt.Sprintf("calculated:queued:%d", in.ItemID)] = ""
	case "host-object":
		fallback.State["hostobject:queued:"+in.Host] = ""
	case "manual-close":
		if in.Close != nil {
			fallback.State[store.ManualCloseKey(in.Host, *in.Close)] = ""
		}
	}
	if selection, ok := plan.targets[in.ItemID]; ok {
		host := &snap.Hosts[selection.host]
		item := host.Items[selection.item]
		key := fmt.Sprintf("item:%d", item.ID)
		raw, err := e.Store.State(ctx, key)
		if err != nil {
			return err
		}
		var old itemStatus
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &old); err != nil {
				return err
			}
		}
		item.PreprocessingEpoch = snap.PreprocessingEpochs[item.ID]
		resetPreprocessing(item, fallback.State)
		if err := stageItemError(&fallback, in, host, item, key, old, store.ErrRecordTooLarge.Error(), true); err != nil {
			return err
		}
	}
	return e.Store.Commit(ctx, in, fallback)
}

func boundedProblem(problem string) string {
	const suffix = "..."
	if len(problem) <= maxProblemBytes {
		return problem
	}
	end := maxProblemBytes - len(suffix)
	for end > maxProblemBytes-len(suffix)-utf8.UTFMax && !utf8.RuneStart(problem[end]) {
		end--
	}
	return problem[:end] + suffix
}
