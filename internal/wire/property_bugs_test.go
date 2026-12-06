package wire

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"sync"
	"testing"

	"zabbix-proxy/internal/proptest"
)

// WIRE-01: Unbounded frame allocation, negative max, and decompression overflow.
func TestProp_WIRE01_BoundsAndHeaderOnlyAllocation(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		maxLim := g.IntRange(-64, 4096)
		flags := proptest.Pick[byte](g, 0x01, 0x03)
		var size, uncomp uint32
		switch g.IntN(5) {
		case 0:
			size = uint32(g.IntRange(0, 8192))
		case 1:
			size = math.MaxUint32
		case 2:
			size = uint32(max(0, maxLim) + 1)
		case 3:
			size = uint32(g.IntRange(1, 256))
			uncomp = math.MaxUint32
		default:
			size = math.MaxUint32 - 1
			uncomp = math.MaxUint32 - 1
		}
		var hdr [13]byte
		copy(hdr[:4], "ZBXD")
		hdr[4] = flags
		binary.LittleEndian.PutUint32(hdr[5:9], size)
		binary.LittleEndian.PutUint32(hdr[9:13], uncomp)

		// Header-only truncated stream (0 payload bytes).
		admitCalls := 0
		_, err := ReadAdmitted(bytes.NewReader(hdr[:]), maxLim, func(n int64) bool {
			admitCalls++
			return n >= 0 && n <= int64(maxLim)
		})
		if maxLim < 0 || int64(size) > int64(maxLim) || (flags == 0x03 && (int64(uncomp) > int64(maxLim) || int64(size)+int64(uncomp) < 0)) {
			if err == nil {
				t.Fatalf("expected error for flags=%#x size=%d uncomp=%d max=%d", flags, size, uncomp, maxLim)
			}
			if admitCalls != 0 && (maxLim < 0 || int64(size) > int64(maxLim) || (flags == 0x03 && int64(uncomp) > int64(maxLim))) {
				t.Fatalf("admit called %d times on over-limit header", admitCalls)
			}
		} else if size > 0 && err == nil {
			t.Fatalf("header-only stream with size=%d unexpectedly succeeded", size)
		}
	})
}

// WIRE-02: Compressed frame round-trip and rejection of corrupted checksums,
// wrong uncompressed lengths, and trailing garbage bytes.
func TestProp_WIRE02_CompressedIntegrityAndTrailingRejection(t *testing.T) {
	proptest.Check(t, 150, func(t *testing.T, g *proptest.Gen) {
		payload := g.Bytes(0, 4096)
		var frame bytes.Buffer
		if err := Write(&frame, payload, true); err != nil {
			t.Fatalf("Write compressed failed: %v", err)
		}
		got, err := Read(bytes.NewReader(frame.Bytes()), max(64, len(payload)+128))
		if err != nil {
			t.Fatalf("Read valid compressed frame failed: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("round-trip mismatch: got %d bytes want %d", len(got), len(payload))
		}

		// Mutation 1: corrupt any Adler-32 trailer byte (last 4 bytes of zlib stream).
		badCRC := append([]byte(nil), frame.Bytes()...)
		pos := len(badCRC) - 1 - g.IntN(4)
		badCRC[pos] ^= byte(g.IntRange(1, 255))
		if _, err := Read(bytes.NewReader(badCRC), max(64, len(payload)+128)); err == nil {
			t.Fatalf("corrupted zlib Adler-32 byte at %d was accepted", pos)
		}

		// Mutation 2: wrong declared uncompressed length.
		badLen := append([]byte(nil), frame.Bytes()...)
		wrong := uint32(len(payload) + 1)
		if len(payload) > 0 && g.Bool() {
			wrong = uint32(len(payload) - 1)
		}
		binary.LittleEndian.PutUint32(badLen[9:13], wrong)
		if _, err := Read(bytes.NewReader(badLen), max(64, len(payload)+128)); err == nil {
			t.Fatalf("wrong uncompressed length %d (actual %d) was accepted", wrong, len(payload))
		}

		// Mutation 3: trailing padding inside declared compressed frame size is
		// drained completely so a back-to-back second ZBXD frame remains aligned.
		var zb bytes.Buffer
		zw := zlib.NewWriter(&zb)
		_, _ = zw.Write(payload)
		_ = zw.Close()
		pad := g.Bytes(1, 16)
		zb.Write(pad)
		var hdr [13]byte
		copy(hdr[:4], "ZBXD")
		hdr[4] = 0x03
		binary.LittleEndian.PutUint32(hdr[5:9], uint32(zb.Len()))
		binary.LittleEndian.PutUint32(hdr[9:13], uint32(len(payload)))
		var twoFrames bytes.Buffer
		twoFrames.Write(hdr[:])
		twoFrames.Write(zb.Bytes())
		second := g.Bytes(1, 128)
		if err := Write(&twoFrames, second, false); err != nil {
			t.Fatal(err)
		}
		r := bytes.NewReader(twoFrames.Bytes())
		got1, err := Read(r, max(64, len(payload)+zb.Len()+128))
		if err != nil || !bytes.Equal(got1, payload) {
			t.Fatalf("first frame failed: err=%v len=%d/%d", err, len(got1), len(payload))
		}
		got2, err := Read(r, 1024)
		if err != nil || !bytes.Equal(got2, second) {
			t.Fatalf("second frame after drained padding misaligned: err=%v", err)
		}
	})
}

// WIRE-03 & WIRE-04: Uncompressed/compressed framing header exactness &
// concurrent multi-goroutine frame isolation under -race.
func TestProp_WIRE03_04_HeaderExactnessAndConcurrentIsolation(t *testing.T) {
	proptest.Check(t, 40, func(t *testing.T, g *proptest.Gen) {
		nWorkers := g.IntRange(2, 6)
		payloads := make([][]byte, nWorkers)
		compressed := make([]bool, nWorkers)
		for i := range nWorkers {
			payloads[i] = g.Bytes(0, 8192)
			compressed[i] = g.Bool()
		}
		var wg sync.WaitGroup
		errCh := make(chan error, nWorkers)
		for i := range nWorkers {
			wg.Add(1)
			go func(p []byte, comp bool) {
				defer wg.Done()
				var buf bytes.Buffer
				if err := Write(&buf, p, comp); err != nil {
					errCh <- err
					return
				}
				raw := buf.Bytes()
				if len(raw) < 13 || string(raw[:4]) != "ZBXD" {
					errCh <- fmt.Errorf("bad header")
					return
				}
				declSize := binary.LittleEndian.Uint32(raw[5:9])
				if int(declSize) != len(raw)-13 {
					errCh <- fmt.Errorf("size mismatch: header=%d actual=%d", declSize, len(raw)-13)
					return
				}
				if comp {
					declUncomp := binary.LittleEndian.Uint32(raw[9:13])
					if int(declUncomp) != len(p) {
						errCh <- fmt.Errorf("uncomp mismatch: header=%d actual=%d", declUncomp, len(p))
						return
					}
				}
				got, err := Read(bytes.NewReader(raw), max(128, len(p)+len(raw)+64))
				if err != nil {
					errCh <- err
					return
				}
				if !bytes.Equal(got, p) {
					errCh <- fmt.Errorf("payload mismatch")
					return
				}
				// Mutate returned slice to verify no aliasing with shared buffers.
				for j := range got {
					got[j] ^= 0xff
				}
			}(payloads[i], compressed[i])
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}

// WIRE-05: Differential oracle for Value.UnmarshalJSON legacy logeventid vs
// canonical eventid conflict, explicit zero, struct reuse, and unicode escapes.
func TestProp_WIRE05_ValueUnmarshalJSONOracle(t *testing.T) {
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		hasEventID := g.Bool()
		hasLegacy := g.Bool()
		evVal := g.IntRange(0, 5)
		legVal := g.IntRange(0, 5)
		escapeLegacy := g.Bool()
		decoyInValue := g.Bool()

		var fields []string
		valStr := g.Ident(1, 8)
		if decoyInValue {
			valStr = `logeventid":"99" \u006cogeventid`
		}
		vq, _ := json.Marshal(valStr)
		fields = append(fields, `"value":`+string(vq))
		if hasEventID {
			fields = append(fields, `"eventid":`+strconv.Itoa(evVal))
		}
		if hasLegacy {
			key := `"logeventid"`
			if escapeLegacy {
				key = `"\u006cogeventid"`
			}
			fields = append(fields, key+`:`+strconv.Itoa(legVal))
		}
		if g.Bool() {
			// Reverse field order to test key-order invariance.
			for i, j := 0, len(fields)-1; i < j; i, j = i+1, j-1 {
				fields[i], fields[j] = fields[j], fields[i]
			}
		}
		raw := []byte("{" + string(bytes.Join(func() [][]byte {
			out := make([][]byte, len(fields))
			for i, f := range fields {
				out[i] = []byte(f)
			}
			return out
		}(), []byte(","))) + "}")

		// Reuse a pre-populated Value struct to verify stale EventID is cleared.
		v := Value{EventID: 777, Host: "stale"}
		err := json.Unmarshal(raw, &v)

		wantConflict := hasEventID && hasLegacy && evVal != legVal
		if wantConflict {
			if err == nil {
				t.Fatalf("expected conflict error for %s, got %+v", raw, v)
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected error for %s: %v", raw, err)
		}
		wantEV := 0
		if hasEventID {
			wantEV = evVal
		} else if hasLegacy {
			wantEV = legVal
		}
		if v.EventID != int64(wantEV) {
			t.Fatalf("EventID mismatch for %s: got %d want %d", raw, v.EventID, wantEV)
		}
		if v.Value == nil || *v.Value != valStr {
			t.Fatalf("Value mismatch for %s: got %v want %q", raw, v.Value, valStr)
		}
		if v.Host != "" {
			t.Fatalf("stale Host not cleared on struct reuse: %q", v.Host)
		}
	})
}
