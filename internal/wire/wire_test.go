package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func TestFrameBoundsAndCompression(t *testing.T) {
	for _, z := range []bool{false, true} {
		var b bytes.Buffer
		want := []byte(`{"request":"agent data","data":[]}`)
		if e := Write(&b, want, z); e != nil {
			t.Fatal(e)
		}
		got, e := Read(&b, 1024)
		if e != nil || !bytes.Equal(got, want) {
			t.Fatal(string(got), e)
		}
	}
	var h [13]byte
	copy(h[:], "ZBXD\x01")
	binary.LittleEndian.PutUint32(h[5:], 1<<30)
	if _, e := Read(bytes.NewReader(h[:]), 1024); e == nil {
		t.Fatal("unbounded allocation allowed")
	}
	var b bytes.Buffer
	Write(&b, bytes.Repeat([]byte("a"), 2048), true)
	if _, e := Read(&b, 1024); e == nil {
		t.Fatal("compressed bomb accepted")
	}
}

func TestEventIDPacketAndLegacyWALAlias(t *testing.T) {
	for _, payload := range []string{`{"value":"event","eventid":4625,"severity":4,"clock":1700000000}`, `{"value":"event","logeventid":4625,"severity":4,"clock":1700000000}`} {
		var value Value
		if err := json.Unmarshal([]byte(payload), &value); err != nil {
			t.Fatal(err)
		}
		if value.EventID != 4625 || value.Severity != 4 || value.Value == nil || *value.Value != "event" {
			t.Fatal(value)
		}
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var replay Value
		if err = json.Unmarshal(b, &replay); err != nil || replay.EventID != 4625 {
			t.Fatal(replay, err)
		}
	}
	var invalid Value
	if err := json.Unmarshal([]byte(`{"eventid":4625,"logeventid":1}`), &invalid); err == nil {
		t.Fatal("ambiguous event ID accepted")
	}
}
func FuzzRead(f *testing.F) {
	var b bytes.Buffer
	Write(&b, []byte("{}"), false)
	f.Add(b.Bytes())
	f.Fuzz(func(t *testing.T, b []byte) { Read(bytes.NewReader(b), 65536) })
}

func TestAgent2SixReservedLengthWithoutCompression(t *testing.T) {
	var b bytes.Buffer
	if e := Write(&b, []byte("1"), false); e != nil {
		t.Fatal(e)
	}
	frame := b.Bytes()
	binary.LittleEndian.PutUint32(frame[9:], 1)
	got, e := Read(bytes.NewReader(frame), 16)
	if e != nil || string(got) != "1" {
		t.Fatal(string(got), e)
	}
}
