package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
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

type chunkReader struct {
	io.Reader
	largest int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	r.largest = max(r.largest, len(p))
	return r.Reader.Read(p)
}

func TestIncrementalFrameReadsAndBoundaries(t *testing.T) {
	payload := bytes.Repeat([]byte("frame payload"), 50000)
	for _, compressed := range []bool{false, true} {
		var stream bytes.Buffer
		if err := Write(&stream, payload, compressed); err != nil {
			t.Fatal(err)
		}
		if err := Write(&stream, []byte("next"), false); err != nil {
			t.Fatal(err)
		}
		reader := &chunkReader{Reader: &stream}
		got, err := Read(reader, len(payload))
		if err != nil || !bytes.Equal(got, payload) || reader.largest > 256<<10 {
			t.Fatalf("compressed=%v length=%d largest read=%d err=%v", compressed, len(got), reader.largest, err)
		}
		next, err := Read(reader, len(payload))
		if err != nil || string(next) != "next" {
			t.Fatalf("lost frame boundary: %q %v", next, err)
		}
	}
}

func TestCompressedFrameRequiresExactLengthAndChecksum(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, []byte("fixture"), true); err != nil {
		t.Fatal(err)
	}
	for _, length := range []uint32{6, 8} {
		frame := bytes.Clone(b.Bytes())
		binary.LittleEndian.PutUint32(frame[9:13], length)
		if _, err := Read(bytes.NewReader(frame), 1024); err == nil {
			t.Fatal("accepted incorrect decoded length", length)
		}
	}
	frame := b.Bytes()
	frame[len(frame)-1] ^= 1
	if _, err := Read(bytes.NewReader(frame), 1024); err == nil {
		t.Fatal("accepted invalid checksum")
	}
}

func TestEventIDAliasesIncludeExplicitZero(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
		id    int64
	}{
		{`{"eventid":0,"logeventid":1}`, false, 0},
		{`{"eventid":7,"logeventid":7}`, true, 7},
		{`{"eventid":null,"logeventid":8}`, true, 8},
	} {
		var v Value
		err := json.Unmarshal([]byte(tc.raw), &v)
		if (err == nil) != tc.valid || v.EventID != tc.id {
			t.Fatal(tc.raw, v.EventID, err)
		}
	}
}

func BenchmarkReadAgentFrame(b *testing.B) {
	payload := bytes.Repeat([]byte("agent data\n"), 16384)
	for _, compressed := range []bool{false, true} {
		b.Run(fmt.Sprint("compressed=", compressed), func(b *testing.B) {
			var frame bytes.Buffer
			if err := Write(&frame, payload, compressed); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Read(bytes.NewReader(frame.Bytes()), len(payload)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestHeaderOnlyLargeFrameKeepsFirstReadBounded(t *testing.T) {
	const size = 16 << 20
	var header [14]byte
	copy(header[:], "ZBXD\x01")
	binary.LittleEndian.PutUint32(header[5:9], size)
	reader := &chunkReader{Reader: bytes.NewReader(header[:])}
	if _, err := Read(reader, size); err != io.ErrUnexpectedEOF || reader.largest > 64<<10 {
		t.Fatalf("truncated large frame requested %d bytes on the first body read: %v", reader.largest, err)
	}
}

func BenchmarkReadLargeAgentFrame(b *testing.B) {
	const size = 16 << 20
	frame := make([]byte, 13+size)
	copy(frame, "ZBXD\x01")
	binary.LittleEndian.PutUint32(frame[5:9], size)
	b.SetBytes(size)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Read(bytes.NewReader(frame), size); err != nil {
			b.Fatal(err)
		}
	}
}
