// Package fernet реализует расшифровку Fernet-токенов
// (https://github.com/fernet/spec) только на stdlib: HMAC-SHA256,
// AES-128-CBC и PKCS7-дополнение.
package fernet

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"time"
)

const (
	versionByte = 0x80
	headerSize  = 1 + 8 // версия + timestamp (big-endian, секунды Unix)
	ivSize      = aes.BlockSize
	macSize     = sha256.Size
	keySize     = 32 // 16 байт ключа подписи + 16 байт ключа шифрования
	minTokenLen = headerSize + ivSize + aes.BlockSize + macSize
)

var (
	errInvalidToken = errors.New("fernet: invalid token")
	errInvalidKey   = errors.New("fernet: invalid key")
)

// Decrypt расшифровывает Fernet-токен.
//
// key — содержимое файла-ключа (base64url, 32 байта: 16 signing + 16
// encryption); token — base64url-токен. Как и cryptography, допускаются
// base64url без выравнивания '=' и окружающий пробел/перевод строки.
// ttl==0 — без проверки срока (как cryptography); ttl!=0:
// issued+ttl < now → ошибка. issued — timestamp из токена (UTC).
func Decrypt(token, key []byte, ttl time.Duration, now time.Time) ([]byte, time.Time, error) {
	rawKey, err := decodeBase64URL(key)
	if err != nil || len(rawKey) != keySize {
		return nil, time.Time{}, errInvalidKey
	}

	rawToken, err := decodeBase64URL(token)
	if err != nil || len(rawToken) < minTokenLen {
		return nil, time.Time{}, errInvalidToken
	}
	ciphertextLen := len(rawToken) - headerSize - ivSize - macSize
	if ciphertextLen < aes.BlockSize || ciphertextLen%aes.BlockSize != 0 {
		return nil, time.Time{}, errInvalidToken
	}

	// HMAC-SHA256 (constant-time) над версией+timestamp+iv+ciphertext.
	signed := rawToken[:len(rawToken)-macSize]
	mac := hmac.New(sha256.New, rawKey[:16])
	mac.Write(signed)
	if !hmac.Equal(mac.Sum(nil), rawToken[len(rawToken)-macSize:]) {
		return nil, time.Time{}, errInvalidToken
	}

	// Проверка версии — после аутентификации подписи.
	if rawToken[0] != versionByte {
		return nil, time.Time{}, errInvalidToken
	}

	ts := int64(binary.BigEndian.Uint64(rawToken[1:headerSize]))
	issued := time.Unix(ts, 0).UTC()
	if ttl != 0 && issued.Add(ttl).Before(now) {
		return nil, time.Time{}, errInvalidToken
	}

	block, err := aes.NewCipher(rawKey[16:32])
	if err != nil {
		return nil, time.Time{}, errInvalidKey
	}
	iv := rawToken[headerSize : headerSize+ivSize]
	ciphertext := rawToken[headerSize+ivSize : len(rawToken)-macSize]
	plaintext := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)
	plaintext, err = unpadPKCS7(plaintext, aes.BlockSize)
	if err != nil {
		return nil, time.Time{}, errInvalidToken
	}
	return plaintext, issued, nil
}

// decodeBase64URL декодирует base64url с выравниванием или без него,
// игнорируя окружающие пробелы (поведение cryptography.Fernet).
func decodeBase64URL(data []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(data)
	raw, err := base64.URLEncoding.DecodeString(string(trimmed))
	if err == nil {
		return raw, nil
	}
	return base64.RawURLEncoding.DecodeString(string(trimmed))
}

// unpadPKCS7 снимает PKCS7-дополнение; подпись к этому моменту уже проверена.
func unpadPKCS7(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errInvalidToken
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > blockSize || pad > len(data) {
		return nil, errInvalidToken
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, errInvalidToken
		}
	}
	return data[:len(data)-pad], nil
}
