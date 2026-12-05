package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"

	"zabbix-proxy/internal/config"
)

const StateKeyEnvironment = "ZABBIX_PROXY_STATE_KEY_FILE"
const (
	sealedMagicV1  = "ZPENC1\x00"
	sealedMagicV2  = "ZPENC2\x00"
	stateSaltSize  = 16
	stateNonceSize = 12
	stateTagSize   = 16
)

type stateCipher struct {
	key        [32]byte
	legacyAEAD cipher.AEAD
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
	return &stateCipher{key: [32]byte(key), legacyAEAD: aead, allowPlain: migration}, nil
}

func (c *stateCipher) recordAEAD(salt []byte, purpose string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, c.key[:], salt, "zabbix-proxy state v2:"+purpose, 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (c *stateCipher) seal(p []byte, purpose string, sequence uint64) ([]byte, error) {
	if c == nil {
		return p, nil
	}
	const headerSize = len(sealedMagicV2) + stateSaltSize + stateNonceSize
	dst := make([]byte, 0, headerSize+len(p)+stateTagSize)
	return c.sealAppend(dst, p, purpose, sequence)
}

func (c *stateCipher) sealedSize(plainLen int) int {
	if c == nil {
		return plainLen
	}
	return len(sealedMagicV2) + stateSaltSize + stateNonceSize + plainLen + stateTagSize
}

func (c *stateCipher) sealAppend(dst, p []byte, purpose string, sequence uint64) ([]byte, error) {
	if c == nil {
		return append(dst, p...), nil
	}
	const headerSize = len(sealedMagicV2) + stateSaltSize + stateNonceSize
	start := len(dst)
	dst = append(dst, make([]byte, headerSize)...)
	copy(dst[start:], sealedMagicV2)
	salt := dst[start+len(sealedMagicV2) : start+len(sealedMagicV2)+stateSaltSize]
	nonce := dst[start+len(sealedMagicV2)+stateSaltSize : start+headerSize]
	if _, err := rand.Read(dst[start+len(sealedMagicV2) : start+headerSize]); err != nil {
		return nil, err
	}
	aead, err := c.recordAEAD(salt, purpose)
	if err != nil {
		return nil, err
	}
	var aadBuf [64]byte
	aad := binary.LittleEndian.AppendUint64(append(aadBuf[:0], purpose...), sequence)
	return aead.Seal(dst, nonce, p, aad), nil
}

func (c *stateCipher) unseal(p []byte, purpose string, sequence uint64) ([]byte, error) {
	v2 := bytes.HasPrefix(p, []byte(sealedMagicV2))
	if !v2 && !bytes.HasPrefix(p, []byte(sealedMagicV1)) {
		if c != nil && !c.allowPlain {
			return nil, fmt.Errorf("plaintext state requires offline encrypt-state migration")
		}
		return p, nil
	}
	if c == nil {
		return nil, fmt.Errorf("encrypted state requires %s", StateKeyEnvironment)
	}
	p = p[len(sealedMagicV1):]
	aead := c.legacyAEAD
	if v2 {
		if len(p) < stateSaltSize+stateNonceSize+stateTagSize {
			return nil, fmt.Errorf("invalid encrypted state frame")
		}
		var err error
		aead, err = c.recordAEAD(p[:stateSaltSize], purpose)
		if err != nil {
			return nil, err
		}
		p = p[stateSaltSize:]
	}
	if len(p) < aead.NonceSize()+aead.Overhead() {
		return nil, fmt.Errorf("invalid encrypted state frame")
	}
	nonce, ciphertext := p[:aead.NonceSize()], p[aead.NonceSize():]
	aad := binary.LittleEndian.AppendUint64([]byte(purpose), sequence)
	dst := ciphertext[:0]
	if purpose == "replica" {
		// The encrypted bytes are also the replication digest and retry intent.
		dst = nil
	}
	value, err := aead.Open(dst, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("state authentication failed: incorrect key or damaged record")
	}
	return value, nil
}
