package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"errors"
	"os/exec"
	"strings"
	"sync"
)

// On macOS the app encrypts with Chromium's scheme: a password in the login
// keychain ("Claude Safe Storage"), stretched with PBKDF2, and values prefixed
// "v10" encrypted with AES-128-CBC. macOS asks once whether the switcher may
// read that keychain item.

var (
	keyMu  sync.Mutex
	keyVal []byte
)

func appKey() ([]byte, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	if keyVal != nil {
		return keyVal, nil
	}
	val, err := loadAppKey()
	if err != nil {
		return nil, err
	}
	keyVal = val
	return keyVal, nil
}

func loadAppKey() ([]byte, error) {
	out, err := exec.Command("security", "find-generic-password", "-w", "-s", "Claude Safe Storage").Output()
	if err != nil {
		return nil, errors.New("could not read \"Claude Safe Storage\" from the keychain")
	}
	return pbkdf2.Key(sha1.New, strings.TrimSpace(string(out)), []byte("saltysalt"), 1003, 16)
}

func decryptValue(data []byte) ([]byte, error) {
	if len(data) < 3+aes.BlockSize || string(data[:3]) != "v10" {
		return nil, errors.New("unexpected encrypted value format")
	}
	key, err := appKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	ct := data[3:]
	if len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("bad ciphertext length")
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
