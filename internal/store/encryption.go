package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"

	"zabbix-proxy/internal/config"
)

const StateKeyEnvironment = "ZABBIX_PROXY_STATE_KEY_FILE"
const sealedMagic = "ZPENC1\x00"

type stateCipher struct {
	aead       cipher.AEAD
	allowPlain bool
}

func configuredStateCipher(migration bool) (*stateCipher, error) {
	path := os.Getenv(StateKeyEnvironment)
	if path == "" {
		if migration {
			return nil, fmt.Errorf("%s must be configured for migration", StateKeyEnvironment)
		}
		return nil, nil
	}
	file, err := config.OpenRegularFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open state encryption key: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("state encryption key must have owner-only permissions")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil {
		return nil, fmt.Errorf("cannot read state encryption key: %w", err)
	}
	defer clear(raw)
	key, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(raw) > 128 || len(key) != 32 {
		return nil, fmt.Errorf("state encryption key must be 32 bytes encoded as hexadecimal")
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &stateCipher{aead: aead, allowPlain: migration}, nil
}

func (c *stateCipher) seal(p []byte, purpose string, sequence uint64) ([]byte, error) {
	if c == nil {
		return p, nil
	}
	encoded := make([]byte, len(sealedMagic)+c.aead.NonceSize(), len(sealedMagic)+c.aead.NonceSize()+len(p)+c.aead.Overhead())
	copy(encoded, sealedMagic)
	nonce := encoded[len(sealedMagic):]
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	aad := binary.LittleEndian.AppendUint64([]byte(purpose), sequence)
	return c.aead.Seal(encoded, nonce, p, aad), nil
}

func (c *stateCipher) unseal(p []byte, purpose string, sequence uint64) ([]byte, error) {
	if !bytes.HasPrefix(p, []byte(sealedMagic)) {
		if c != nil && !c.allowPlain {
			return nil, fmt.Errorf("plaintext state requires offline encrypt-state migration")
		}
		return p, nil
	}
	if c == nil {
		return nil, fmt.Errorf("encrypted state requires %s", StateKeyEnvironment)
	}
	p = p[len(sealedMagic):]
	if len(p) < c.aead.NonceSize()+c.aead.Overhead() {
		return nil, fmt.Errorf("invalid encrypted state frame")
	}
	nonce, ciphertext := p[:c.aead.NonceSize()], p[c.aead.NonceSize():]
	aad := binary.LittleEndian.AppendUint64([]byte(purpose), sequence)
	dst := ciphertext[:0]
	if purpose == "replica" {
		// The encrypted bytes are also the replication digest and retry intent.
		dst = nil
	}
	value, err := c.aead.Open(dst, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("state authentication failed: incorrect key or damaged record")
	}
	return value, nil
}
