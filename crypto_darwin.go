package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// On macOS the app encrypts with Chromium's scheme: a password in the login
// keychain ("Claude Safe Storage"), stretched with PBKDF2, and values prefixed
// "v10" encrypted with AES-128-CBC. macOS asks once whether the switcher may
// read that keychain item.

var (
	keyMu        sync.Mutex
	keyVal       []byte
	keyFailUntil time.Time
)

const (
	keychainTimeout      = 15 * time.Second
	keychainFailCooldown = 5 * time.Minute
)

func appKey(ctx context.Context, forceReload bool) ([]byte, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	if !forceReload && keyVal != nil {
		return keyVal, nil
	}
	if !forceReload && time.Now().Before(keyFailUntil) {
		return nil, errors.New("could not read \"Claude Safe Storage\" from the keychain")
	}
	val, err := loadAppKey(ctx)
	if err != nil {
		keyFailUntil = time.Now().Add(keychainFailCooldown)
		return nil, err
	}
	keyVal = val
	keyFailUntil = time.Time{}
	return keyVal, nil
}

func loadAppKey(ctx context.Context) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, keychainTimeout)
		defer cancel()
	}
	out, err := exec.CommandContext(ctx, "security", "find-generic-password", "-w", "-s", "Claude Safe Storage").Output()
	if err != nil {
		return nil, errors.New("could not read \"Claude Safe Storage\" from the keychain")
	}
	return pbkdf2.Key(sha1.New, strings.TrimSpace(string(out)), []byte("saltysalt"), 1003, 16)
}

func decryptValue(ctx context.Context, data []byte) ([]byte, error) {
	if len(data) < 3+aes.BlockSize || string(data[:3]) != "v10" {
		return nil, errors.New("unexpected encrypted value format")
	}
	ct := data[3:]
	if len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("bad ciphertext length")
	}
	key, err := appKey(ctx, false)
	if err != nil {
		return nil, err
	}
	plain, err := decryptCBC(key, ct)
	if err != nil {
		// Retry once with a freshly loaded key in case the Keychain entry rotated.
		if fresh, kerr := appKey(ctx, true); kerr == nil && !bytes.Equal(fresh, key) {
			return decryptCBC(fresh, ct)
		}
	}
	return plain, err
}

func decryptCBC(key, ct []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, bytes.Repeat([]byte{' '}, aes.BlockSize)).CryptBlocks(plain, ct)
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("bad padding")
	}
	for _, b := range plain[len(plain)-pad:] {
		if b != byte(pad) {
			return nil, errors.New("bad padding")
		}
	}
	return plain[:len(plain)-pad], nil
}
