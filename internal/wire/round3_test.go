package wire

import (
	"bytes"
	"strings"
	"testing"
)

func TestHasLegacyLogEventIDRestrictsEscapeFallbackToKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"plain_key", `{"request":"agent data","data":[{"key":"log[/a]","value":"ok","logeventid":7}]}`, true},
		{"escaped_key", `{"request":"agent data","data":[{"key":"log[/a]","\u006cogeventid":7}]}`, true},
		{"escaped_value_only", `{"request":"agent data","data":[{"key":"k","value":"\u006cogeventid"}]}`, false},
		{"literal_in_value_only", `{"request":"agent data","data":[{"key":"k","value":"logeventid"}]}`, false},
		{"unicode_escape_in_unrelated_value", `{"request":"agent data","data":[{"key":"k","value":"hello \u4e2d\u6587"}]}`, false},
		{"nested_escaped_key", `{"request":"agent data","data":[{"meta":{"log\u0065ventid":1}}]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasLegacyLogEventID([]byte(tc.raw)); got != tc.want {
				t.Fatalf("hasLegacyLogEventID(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestCompressedWriteReadRoundTripPoolIsolation(t *testing.T) {
	for i := range 8 {
		payload := []byte(strings.Repeat("zabbix-frame-body-", 100+i*17))
		var buf bytes.Buffer
		if err := Write(&buf, payload, true); err != nil {
			t.Fatalf("Write #%d: %v", i, err)
		}
		got, err := Read(&buf, 1<<20)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("Read #%d: len=%d err=%v", i, len(got), err)
		}
	}
}
