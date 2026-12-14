package wire

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
)

func Read(r io.Reader, max int) ([]byte, error) {
	return ReadAdmitted(r, max, nil)
}

// ReadAdmitted asks for admission once, before reading the frame body. The
// caller releases a granted reservation on read failure or after consuming the
// returned payload. Compressed input is streamed within its declared length.
func ReadAdmitted(r io.Reader, max int, admit func(int64) bool) ([]byte, error) {
	var head [21]byte
	header := head[:5]
	if _, e := io.ReadFull(r, header); e != nil {
		return nil, e
	}
	if string(header[:4]) != "ZBXD" || header[4]&1 == 0 || header[4]&^byte(7) != 0 {
		return nil, fmt.Errorf("invalid Zabbix header")
	}
	n := 8
	if header[4]&4 != 0 {
		n = 16
	}
	length := head[5 : 5+n]
	if _, e := io.ReadFull(r, length); e != nil {
		return nil, e
	}
	size, uncompressed := uint64(binary.LittleEndian.Uint32(length)), uint64(binary.LittleEndian.Uint32(length[4:]))
	if n == 16 {
		size = binary.LittleEndian.Uint64(length)
		uncompressed = binary.LittleEndian.Uint64(length[8:])
	}
	if max < 0 || size > uint64(max) || (header[4]&2 != 0 && (uncompressed > uint64(max) || size > math.MaxInt64-uncompressed)) {
		return nil, fmt.Errorf("frame exceeds %d bytes", max)
	}
	reserve := int64(size)
	if header[4]&2 != 0 {
		reserve += int64(uncompressed)
	}
	if admit != nil && !admit(reserve) {
		return nil, fmt.Errorf("frame admission capacity reached")
	}
	if header[4]&2 == 0 {
		return readPayload(r, int(size))
	}
	// Bound the inflater's input to this frame, even if it reads ahead.
	frame := io.LimitedReader{R: r, N: int64(size)}
	zr, err := zlib.NewReader(&frame)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	payload, err := readPayload(zr, int(uncompressed))
	if err != nil {
		return nil, err
	}
	var extra [1]byte
	if n, err := io.ReadFull(zr, extra[:]); n != 0 || err != io.EOF {
		return nil, fmt.Errorf("invalid decompressed length or checksum")
	}
	if frame.N > 0 {
		if _, err := io.CopyN(io.Discard, &frame, frame.N); err != nil {
			return nil, err
		}
	}
	return payload, nil
}

// A declared length only buys one bounded chunk until bytes arrive.
func readPayload(r io.Reader, size int) ([]byte, error) {
	const firstChunk = 64 << 10
	if size <= firstChunk {
		first := make([]byte, size)
		if _, err := io.ReadFull(r, first); err != nil {
			return nil, err
		}
		return first, nil
	}
	var chunks [][]byte
	nextSize := firstChunk
	for remaining := size; remaining > 0; {
		n := min(nextSize, remaining)
		chunk := make([]byte, n)
		if _, err := io.ReadFull(r, chunk); err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
		remaining -= n
		nextSize = min(2*nextSize, 256<<10)
	}
	payload := make([]byte, size)
	offset := 0
	for _, chunk := range chunks {
		offset += copy(payload[offset:], chunk)
	}
	return payload, nil
}
func Write(w io.Writer, b []byte, compressed bool) error {
	if uint64(len(b)) > math.MaxUint32 {
		return fmt.Errorf("frame payload exceeds 32-bit Zabbix header limit")
	}
	var h [13]byte
	copy(h[:], "ZBXD")
	h[4] = 1
	if compressed {
		binary.LittleEndian.PutUint32(h[9:], uint32(len(b)))
		var buf bytes.Buffer
		z := zlib.NewWriter(&buf)
		if _, e := z.Write(b); e != nil {
			return e
		}
		if e := z.Close(); e != nil {
			return e
		}
		b = buf.Bytes()
		if uint64(len(b)) > math.MaxUint32 {
			return fmt.Errorf("compressed frame exceeds 32-bit Zabbix header limit")
		}
		h[4] |= 2
	}
	binary.LittleEndian.PutUint32(h[5:], uint32(len(b)))
	if e := writeAll(w, h[:]); e != nil {
		return e
	}
	return writeAll(w, b)
}
func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, e := w.Write(b)
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}
func JSON(w io.Writer, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return Write(w, b, false)
}

type Request struct {
	Request   string  `json:"request"`
	Host      string  `json:"host"`
	Version   string  `json:"version"`
	Variant   int     `json:"variant"`
	Session   string  `json:"session"`
	Revision  int64   `json:"config_revision"`
	Heartbeat int     `json:"heartbeat_freq"`
	Data      []Value `json:"data"`
}

// SenderValue is a single source observation before proxy preprocessing.
type SenderValue struct {
	Host  string `json:"host"`
	Key   string `json:"key"`
	Value string `json:"value"`
	Clock int64  `json:"clock"`
	NS    int64  `json:"ns"`
	// SourceItemID is retained locally for keyless HTTP Stream records only.
	SourceItemID uint64 `json:"source_itemid,omitempty"`
}

type Value struct {
	ID          uint64  `json:"id"`
	ItemID      int64   `json:"itemid"`
	Host        string  `json:"host,omitempty"`
	Key         string  `json:"key,omitempty"`
	Value       *string `json:"value,omitempty"`
	Clock       int64   `json:"clock"`
	NS          int64   `json:"ns"`
	State       int     `json:"state"`
	LastLogSize *uint64 `json:"lastlogsize,omitempty"`
	Mtime       *int64  `json:"mtime,omitempty"`
	Timestamp   int64   `json:"timestamp,omitempty"`
	Source      string  `json:"source,omitempty"`
	Severity    int     `json:"severity,omitempty"`
	EventID     int64   `json:"eventid,omitempty"`
}

// Agent packets use eventid. Accept the old gateway spelling when replaying
// existing WAL records; conflicting aliases must not silently change identity.
func (v *Value) UnmarshalJSON(data []byte) error {
	type value Value
	if !hasLegacyLogEventID(data) {
		*v = Value{}
		return json.Unmarshal(data, (*value)(v))
	}
	var decoded struct {
		value
		Canonical *int64 `json:"eventid"`
		Legacy    *int64 `json:"logeventid"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Canonical != nil && decoded.Legacy != nil && *decoded.Canonical != *decoded.Legacy {
		return fmt.Errorf("conflicting log event IDs")
	}
	if decoded.Canonical != nil {
		decoded.value.EventID = *decoded.Canonical
	} else if decoded.Legacy != nil {
		decoded.value.EventID = *decoded.Legacy
	}
	*v = Value(decoded.value)
	return nil
}

func hasLegacyLogEventID(data []byte) bool {
	const key = "logeventid"
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		start := i + 1
		i++
		hasUnicodeEsc := false
		for i < len(data) {
			c := data[i]
			if c == '\\' {
				if i+1 < len(data) && data[i+1] == 'u' {
					hasUnicodeEsc = true
				}
				i += 2
				continue
			}
			if c == '"' {
				break
			}
			i++
		}
		if i >= len(data) {
			return true
		}
		tok := data[start:i]
		// Only object keys (strings followed by optional whitespace and ':') can match logeventid.
		j := i + 1
		for j < len(data) && (data[j] == ' ' || data[j] == '\t' || data[j] == '\r' || data[j] == '\n') {
			j++
		}
		if j >= len(data) || data[j] != ':' {
			continue
		}
		if hasUnicodeEsc {
			return true
		}
		if len(tok) == len(key) {
			matched := true
			for k := 0; k < len(key); k++ {
				if (tok[k] | 0x20) != key[k] {
					matched = false
					break
				}
			}
			if matched {
				return true
			}
		}
	}
	return false
}
