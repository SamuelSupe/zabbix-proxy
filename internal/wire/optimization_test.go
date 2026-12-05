package wire

import (
	"encoding/json"
	"testing"
)

func TestValueUnmarshalJSONFastPathAndLegacyAlias(t *testing.T) {
	// Pre-populate struct to confirm fast path zeroes omitted fields.
	v := Value{EventID: 999, Source: "stale"}
	if err := json.Unmarshal([]byte(`{"id":1,"itemid":2,"clock":100,"eventid":42}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.EventID != 42 || v.Source != "" || v.ItemID != 2 {
		t.Fatalf("fast path unmarshal failed: %+v", v)
	}

	// Legacy logeventid alias (including case-folding & unicode escape).
	for _, raw := range []string{
		`{"itemid":3,"logeventid":77}`,
		`{"itemid":3,"LOGEVENTID":77}`,
		`{"itemid":3,"\u006cogeventid":77}`,
	} {
		var got Value
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got.EventID != 77 {
			t.Fatalf("%s: got EventID=%d want 77", raw, got.EventID)
		}
	}

	// Conflicting canonical and legacy IDs must still fail.
	var conflict Value
	if err := json.Unmarshal([]byte(`{"itemid":3,"eventid":1,"logeventid":2}`), &conflict); err == nil {
		t.Fatal("expected conflicting eventid and logeventid to fail")
	}
}
