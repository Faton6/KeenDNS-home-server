package fernet_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/fernet"
)

type fixture struct {
	Key       string `json:"key"`
	Token     string `json:"token"`
	Plaintext string `json:"plaintext"`
	Timestamp int64  `json:"timestamp"`
}

func loadFixture(t *testing.T) fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/fixture.json")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	return f
}

func TestDecryptFixture(t *testing.T) {
	f := loadFixture(t)
	issued := time.Unix(f.Timestamp, 0)

	plaintext, gotIssued, err := fernet.Decrypt([]byte(f.Token), []byte(f.Key), 0, issued)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if string(plaintext) != f.Plaintext {
		t.Errorf("plaintext = %q, want %q", plaintext, f.Plaintext)
	}
	if gotIssued.Unix() != f.Timestamp {
		t.Errorf("issued.Unix() = %d, want %d", gotIssued.Unix(), f.Timestamp)
	}

	// Ключ читается из файла и может нести завершающий перевод строки.
	if _, _, err := fernet.Decrypt([]byte(f.Token), []byte(f.Key+"\n"), 0, issued); err != nil {
		t.Errorf("Decrypt с ключом из файла (с \\n): %v", err)
	}

	// Как и cryptography, принимаем base64url без выравнивания '=' и с переводом строки.
	unpaddedToken := strings.TrimRight(f.Token, "=") + "\n"
	unpaddedKey := strings.TrimRight(f.Key, "=") + "\n"
	if _, _, err := fernet.Decrypt([]byte(unpaddedToken), []byte(unpaddedKey), 0, issued); err != nil {
		t.Errorf("Decrypt без padding: %v", err)
	}
}

func TestTTL(t *testing.T) {
	f := loadFixture(t)
	key := []byte(f.Key)
	token := []byte(f.Token)
	issued := time.Unix(f.Timestamp, 0)

	if _, _, err := fernet.Decrypt(token, key, 0, issued); err != nil {
		t.Fatalf("ttl=0: %v", err)
	}
	if _, _, err := fernet.Decrypt(token, key, 0, issued.Add(365*24*time.Hour)); err != nil {
		t.Fatalf("ttl=0 при старом now: %v", err)
	}
	if _, _, err := fernet.Decrypt(token, key, -time.Second, issued); err == nil {
		t.Error("ttl=-time.Second: ожидалась ошибка")
	}
	if _, _, err := fernet.Decrypt(token, key, time.Hour, issued.Add(2*time.Hour)); err == nil {
		t.Error("ttl=1h, now=issued+2h: ожидалась ошибка")
	}
	// Граница: issued+ttl == now ещё допустимо, на секунду позже — уже ошибка.
	if _, _, err := fernet.Decrypt(token, key, time.Hour, issued.Add(time.Hour)); err != nil {
		t.Errorf("ttl=1h, now=issued+1h: %v", err)
	}
	if _, _, err := fernet.Decrypt(token, key, time.Hour, issued.Add(time.Hour+time.Second)); err == nil {
		t.Error("ttl=1h, now=issued+1h+1s: ожидалась ошибка")
	}
}

func TestTampered(t *testing.T) {
	f := loadFixture(t)
	key := []byte(f.Key)
	token := []byte(f.Token)
	issued := time.Unix(f.Timestamp, 0)

	t.Run("порча символа", func(t *testing.T) {
		corrupted := append([]byte(nil), token...)
		i := len(corrupted) / 2
		if corrupted[i] == 'A' {
			corrupted[i] = 'B'
		} else {
			corrupted[i] = 'A'
		}
		if _, _, err := fernet.Decrypt(corrupted, key, 0, issued); err == nil {
			t.Error("ожидалась ошибка для испорченного токена")
		}
	})

	t.Run("чужой ключ", func(t *testing.T) {
		foreign := make([]byte, 32)
		for i := range foreign {
			foreign[i] = byte(i)
		}
		foreignKey := []byte(base64.URLEncoding.EncodeToString(foreign))
		if _, _, err := fernet.Decrypt(token, foreignKey, 0, issued); err == nil {
			t.Error("ожидалась ошибка для чужого ключа")
		}
	})

	t.Run("версия не 0x80", func(t *testing.T) {
		rawKey, err := base64.URLEncoding.DecodeString(f.Key)
		if err != nil {
			t.Fatalf("decode key: %v", err)
		}
		rawToken, err := base64.URLEncoding.DecodeString(f.Token)
		if err != nil {
			t.Fatalf("decode token: %v", err)
		}
		rawToken[0] = 0x81
		// Пересчитываем HMAC, чтобы проверка версии не маскировалась ошибкой подписи.
		mac := hmac.New(sha256.New, rawKey[:16])
		mac.Write(rawToken[:len(rawToken)-sha256.Size])
		copy(rawToken[len(rawToken)-sha256.Size:], mac.Sum(nil))
		bad := []byte(base64.URLEncoding.EncodeToString(rawToken))
		if _, _, err := fernet.Decrypt(bad, key, 0, issued); err == nil {
			t.Error("ожидалась ошибка для версии 0x81")
		}
	})

	t.Run("не base64", func(t *testing.T) {
		if _, _, err := fernet.Decrypt([]byte("@@@not-base64@@@"), key, 0, issued); err == nil {
			t.Error("ожидалась ошибка для невалидного base64 токена")
		}
	})

	t.Run("битый ключ", func(t *testing.T) {
		if _, _, err := fernet.Decrypt(token, []byte("AAAA"), 0, issued); err == nil {
			t.Error("ожидалась ошибка для ключа неверной длины")
		}
	})
}
