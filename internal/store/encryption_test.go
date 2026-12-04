package store

import (
	"bytes"
	"context"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/wire"
)

func TestEncryptStatePreservesLiveConfigurationAndAllPayloads(t *testing.T) {
	t.Setenv(StateKeyEnvironment, "")
	ctx := t.Context()
	dir := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	const secret = "dummy-external-secret-keep-exact-old-revision"
	s, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap := &config.Snapshot{Hash: "first", Hosts: []config.Host{
		{Name: "h", Macros: map[string]string{"{$SECRET}": secret}, Items: []config.Item{{Key: "k"}}},
	}}
	if err := s.Apply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	values := []wire.Value{{Key: "k", Value: new(secret), Clock: 100}, {Key: "k", Value: new(secret), Clock: 101}}
	if accepted, failed, err := s.Accept(ctx, snap, "h", "", values); err != nil || accepted != 2 || failed != 0 {
		t.Fatal(accepted, failed, err)
	}
	in, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, in, Result{History: []Sample{{ItemID: in.ItemID, Clock: 100, Value: secret}},
		Outputs: []Output{{Category: "metric", Payload: []byte(secret)}}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	t.Setenv(StateKeyEnvironment, keyFile)
	if other, err := Open(dir, 100); err == nil {
		other.Close()
		t.Fatal("plaintext state opened in encrypted mode without migrating")
	}
	if err := EncryptState(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(secret)) {
			t.Errorf("plaintext survived migration in %s", filepath.Base(path))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("cd", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(dir, 100); err == nil {
		other.Close()
		t.Fatal("state accepted a different encryption key")
	}
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Snapshot(ctx, snap.Revision)
	if err != nil || got.Hosts[0].Macros["{$SECRET}"] != secret {
		t.Fatal("configuration changed", err)
	}
	pending, err := reopened.Next(ctx)
	if err != nil || pending.Value.Clock != 101 || *pending.Value.Value != secret {
		t.Fatal("inbox changed", err)
	}
	out, err := reopened.Batch(ctx, "metric", 1)
	if err != nil || string(out.Payload) != secret {
		t.Fatal("outbox changed", err)
	}
	rows, err := reopened.History(ctx, in.ItemID, 0, 1)
	if err != nil || len(rows) != 1 || rows[0].Value != secret {
		t.Fatal("history changed", err, rows)
	}
}

func TestEncryptedReplicaPreservesUncertainIntent(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ee", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(StateKeyEnvironment, key)
	placement := ReplicaAssignment{Domain: "domain", Epoch: 1, Primary: "a", Standby: "b"}
	standby, err := OpenReplicated(filepath.Join(dir, "b"), 20, ReplicaOptions{ReplicaAssignment: placement, Node: "b"})
	if err != nil {
		t.Fatal(err)
	}
	defer standby.Close()
	const secret = "fake-secret-must-not-appear-in-replica-body"
	lost := true
	options := ReplicaOptions{ReplicaAssignment: placement, Node: "a", Send: func(ctx context.Context, body []byte) error {
		if bytes.Contains(body, []byte(secret)) {
			t.Error("replication carried plaintext")
		}
		if err := standby.ApplyReplica(ctx, "a", body); err != nil {
			return err
		}
		if lost {
			lost = false
			return context.DeadlineExceeded
		}
		return nil
	}}
	path := filepath.Join(dir, "a")
	primary, err := OpenReplicated(path, 20, options)
	if err != nil {
		t.Fatal(err)
	}
	snap := &config.Snapshot{Hash: "candidate", Sensitive: true, Hosts: []config.Host{{Name: "a", Macros: map[string]string{"{$S}": secret}}}}
	if err := primary.Apply(t.Context(), snap); err == nil {
		t.Fatal("expected lost replication response")
	}
	primary.Close()
	if err := EncryptState(t.Context(), path); err == nil || err.Error() != "resolve pending replication before encrypting state" {
		t.Fatalf("unexpected migration result: %v", err)
	}
	primary, err = OpenReplicated(path, 20, options)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	if err := primary.ResumeReplication(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{primary, standby} {
		got, err := s.Snapshot(t.Context(), 0)
		if err != nil || got.Hosts[0].Macros["{$S}"] != secret {
			t.Fatal("replicated configuration changed", err)
		}
	}
}

func TestEncryptedChunkedCheckpointRecoversReferences(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("af", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(StateKeyEnvironment, key)
	path := filepath.Join(dir, "state")
	s, snap := seedQueue(t, path)
	item := snap.Hosts[0].Items[0].ID
	secret := "secret-sentinel-persisted-in-a-checkpoint-chunk"
	tx := transaction{State: map[string]*string{"test:secret": &secret}}
	for i := int64(1); i <= 9000; i++ {
		tx.History = append(tx.History, Sample{ItemID: item, Clock: i, Value: "sample"})
	}
	s.mu.Lock()
	err := s.append(t.Context(), tx)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	checkpoint := filepath.Join(path, "checkpoint")
	body, err := os.ReadFile(checkpoint)
	if err != nil || !bytes.HasPrefix(body, []byte(chunkedCheckpointMagic)) || bytes.Contains(body, []byte(secret)) {
		t.Fatal("expected a sealed multi-frame checkpoint", err)
	}
	s, err = Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.HistoryAt(t.Context(), item, 4090, 4100, 0, 11)
	if err != nil || len(rows) != 11 || rows[0].Clock != 4100 || rows[10].Clock != 4090 {
		t.Fatal("history changed across checkpoint chunks", err, rows)
	}
	value, err := s.State(t.Context(), "test:secret")
	if err != nil || value != secret {
		t.Fatal("state chunk was not restored", err)
	}
	s.Close()
	if err := os.Truncate(checkpoint, int64(len(body)-1)); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, 100); err == nil {
		s.Close()
		t.Fatal("truncated checkpoint chunk was accepted")
	}
}

type stalledDecrypt struct {
	cipher.AEAD
	first           atomic.Bool
	entered, resume chan struct{}
}

func (a *stalledDecrypt) Open(dst, nonce, ciphertext, aad []byte) ([]byte, error) {
	if a.first.CompareAndSwap(false, true) {
		close(a.entered)
		<-a.resume
	}
	return a.AEAD.Open(dst, nonce, ciphertext, aad)
}

func TestConcurrentEncryptedReadsSurviveLRUEviction(t *testing.T) {
	ctx := t.Context()
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(StateKeyEnvironment, key)
	dir := t.TempDir()
	s, _ := seedQueue(t, dir)
	defer s.Close()
	for id := int64(1); id <= 18; id++ {
		if id == 1 {
			// A real legacy frame lets the test pause its decrypt without changing
			// the new per-record key derivation or the file-reader path.
			appendLegacyHistory(t, s)
		} else if err := appendFixture(s, ctx, transaction{History: []Sample{{ItemID: id, Clock: 100, Value: "original"}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Checkpoint(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id int64) error {
		rows, err := s.History(ctx, id, 0, 1)
		if err == nil && (len(rows) != 1 || rows[0].Value != "original") {
			return fmt.Errorf("history mismatch for item %d", id)
		}
		return err
	}
	if err := check(1); err != nil {
		t.Fatal(err)
	}
	first := s.readerOrder.Front().Value.(*readerHandle)
	delay := &stalledDecrypt{AEAD: s.cipher.legacyAEAD, entered: make(chan struct{}), resume: make(chan struct{})}
	s.cipher.legacyAEAD = delay
	resume := sync.OnceFunc(func() { close(delay.resume) })
	defer resume()
	one := make(chan error, 1)
	go func() { one <- check(1) }()
	<-delay.entered
	others := make(chan error, 1)
	go func() {
		for id := int64(2); id <= 18; id++ {
			if err := check(id); err != nil {
				others <- err
				return
			}
		}
		others <- nil
	}()
	select {
	case err := <-others:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("one decrypt blocked unrelated segment reads")
	}
	if !first.evicted || first.refs != 1 {
		t.Fatal("in-use reader was not evicted", first.evicted, first.refs)
	}
	if _, err := first.file.Stat(); err != nil {
		t.Fatal("evicted file closed during read", err)
	}
	resume()
	if err := <-one; err != nil {
		t.Fatal(err)
	}
	if _, err := first.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("released reader remains open", err)
	}
	s.Close()
	restored, err := Open(dir, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	for _, id := range []int64{1, 18} {
		rows, err := restored.History(ctx, id, 0, 1)
		if err != nil || len(rows) != 1 || rows[0].Value != "original" {
			t.Fatal("recovery lost mixed-version encrypted history", id, rows, err)
		}
	}
}

func appendLegacyHistory(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Checkpoint(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seq := s.sequence + 1
	tx := transaction{History: []Sample{{ItemID: 1, Clock: 100, Value: "original"}}}
	raw, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	sealed := legacySealed(s.cipher, raw, "wal:", seq)
	record := frame(seq, sealed)
	if err := os.WriteFile(filepath.Join(s.dir, segmentName(seq)), record, 0600); err != nil {
		t.Fatal(err)
	}
	s.apply(tx, recordRef{Segment: seq, Size: uint32(len(record)), Sequence: seq})
}

func legacySealed(c *stateCipher, raw []byte, purpose string, seq uint64) []byte {
	nonce := make([]byte, c.legacyAEAD.NonceSize())
	header := append([]byte(sealedMagicV1), nonce...)
	aad := binary.LittleEndian.AppendUint64([]byte(purpose), seq)
	return c.legacyAEAD.Seal(header, nonce, raw, aad)
}

func TestStateCipherV2AndLegacyV1(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("42", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(StateKeyEnvironment, key)
	c, err := configuredStateCipher(false)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("test state")
	const purpose, seq = "wal:metric", 17
	first, err := c.seal(raw, purpose, seq)
	if err != nil || !bytes.HasPrefix(first, []byte(sealedMagicV2)) {
		t.Fatal("missing v2 prefix", err)
	}
	second, err := c.seal(raw, purpose, seq)
	if err != nil || bytes.Equal(first[len(sealedMagicV2):len(sealedMagicV2)+stateSaltSize], second[len(sealedMagicV2):len(sealedMagicV2)+stateSaltSize]) {
		t.Fatal("v2 reused the per-record salt", err)
	}
	legacy := legacySealed(c, raw, purpose, seq)
	for _, sealed := range [][]byte{first, second, legacy} {
		plain, err := c.unseal(bytes.Clone(sealed), purpose, seq)
		if err != nil || !bytes.Equal(plain, raw) {
			t.Fatal("old or new record did not round trip", err)
		}
		if _, err := c.unseal(bytes.Clone(sealed), purpose, seq+1); err == nil {
			t.Fatal("wrong sequence authenticated")
		}
		if _, err := c.unseal(bytes.Clone(sealed), "checkpoint", seq); err == nil {
			t.Fatal("wrong purpose authenticated")
		}
	}
	damaged := bytes.Clone(first)
	damaged[len(sealedMagicV2)] ^= 1
	if _, err := c.unseal(damaged, purpose, seq); err == nil {
		t.Fatal("damaged v2 salt authenticated")
	}
	if _, err := c.unseal(first[:len(sealedMagicV2)+stateSaltSize], purpose, seq); err == nil {
		t.Fatal("truncated v2 frame accepted")
	}
}
