package wire

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
)

func Read(r io.Reader, max int) ([]byte, error) {
	return ReadAdmitted(r, max, nil)
}

// ReadAdmitted reserves the advertised frame bytes before allocating them.
// The caller owns the reservation until it releases the decoded request.
func ReadAdmitted(r io.Reader, max int, admit func(int64) bool) ([]byte, error) {
	var header [5]byte
	if _, e := io.ReadFull(r, header[:]); e != nil {
		return nil, e
	}
	if string(header[:4]) != "ZBXD" || header[4]&1 == 0 || header[4]&^byte(7) != 0 {
		return nil, fmt.Errorf("invalid Zabbix header")
	}
	n := 8
	if header[4]&4 != 0 {
		n = 16
	}
	length := make([]byte, n)
	if _, e := io.ReadFull(r, length); e != nil {
		return nil, e
	}
	size, uncompressed := uint64(binary.LittleEndian.Uint32(length)), uint64(binary.LittleEndian.Uint32(length[4:]))
	if n == 16 {
		size = binary.LittleEndian.Uint64(length)
		uncompressed = binary.LittleEndian.Uint64(length[8:])
	}
	if size > uint64(max) || (header[4]&2 != 0 && uncompressed > uint64(max)) {
		return nil, fmt.Errorf("frame exceeds %d bytes", max)
	}
	reserve := int64(size)
	if header[4]&2 != 0 {
		reserve += int64(uncompressed)
	}
	if admit != nil && !admit(reserve) {
		return nil, fmt.Errorf("frame admission capacity reached")
	}
	b := make([]byte, int(size))
	if _, e := io.ReadFull(r, b); e != nil {
		return nil, e
	}
	if header[4]&2 != 0 {
		z, e := zlib.NewReader(bytes.NewReader(b))
		if e != nil {
			return nil, e
		}
		defer z.Close()
		b, e = io.ReadAll(io.LimitReader(z, int64(uncompressed)+1))
		if e != nil {
			return nil, e
		}
		if len(b) > max || uint64(len(b)) != uncompressed {
			return nil, fmt.Errorf("invalid decompressed length")
		}
	} else {
		// Agent 2 6.0 fills the reserved slot even without compression.
		// Only the compression flag makes it an uncompressed-length field.
	}
	return b, nil
}
func Write(w io.Writer, b []byte, compressed bool) error {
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
