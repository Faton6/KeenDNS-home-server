package hub

// push.go — Web Push (VAPID) для напоминаний viblearn: ключ DATA/push.pem
// (EC P-256, PKCS8 PEM, как hub/study.py::push_key()), публичный ключ —
// несжатая точка X9.62 в base64url без '='; отправка через webpush-go
// (TTL 3600, таймаут 12 с). Удаление подписки на 404/410 — study_workers.go.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// pushKeyGuard — сериализует создание/чтение DATA/push.pem (key_guard в Python).
var pushKeyGuard sync.Mutex

func (a *App) pushKeyPath() string {
	return filepath.Join(a.cfg.DataDir, "push.pem")
}

// pushPrivateKey — чтение DATA/push.pem: PKCS8 PEM, ключ ECDSA P-256.
func (a *App) pushPrivateKey() (*ecdsa.PrivateKey, error) {
	raw, err := os.ReadFile(a.pushKeyPath())
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errBadRequest // cryptography ValueError → 400
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errBadRequest
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errBadRequest
	}
	return key, nil
}

// pushPublicKey — study.push_key(): если DATA/push.pem ещё нет, создаёт
// новый ключ P-256 (PKCS8 PEM, O_EXCL) и возвращает публичный ключ —
// несжатую точку base64url без '=' (как public_bytes(X962, UncompressedPoint)
// + urlsafe_b64encode().rstrip("=")).
func (a *App) pushPublicKey() (string, error) {
	pushKeyGuard.Lock()
	defer pushKeyGuard.Unlock()
	path := a.pushKeyPath()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return "", err
		}
		encoded := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return "", err
		}
		if _, err := file.Write(encoded); err != nil {
			_ = file.Close()
			return "", err
		}
		if err := file.Close(); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	key, err := a.pushPrivateKey()
	if err != nil {
		return "", err
	}
	public, err := key.PublicKey.ECDH()
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(public.Bytes()), nil
}

// pushCredentials — ключи VAPID для webpush-go из DATA/push.pem: публичный —
// несжатая точка base64url, приватный — 32-байтовый скаляр D base64url.
func (a *App) pushCredentials() (publicKey, privateKey string, err error) {
	key, err := a.pushPrivateKey()
	if err != nil {
		return "", "", err
	}
	public, err := key.PublicKey.ECDH()
	if err != nil {
		return "", "", err
	}
	scalar := key.D.FillBytes(make([]byte, 32))
	return base64.RawURLEncoding.EncodeToString(public.Bytes()),
		base64.RawURLEncoding.EncodeToString(scalar), nil
}

// pushNotify — отправка сообщения msg на подписку sub через webpush-go с
// параметрами pywebpush из study.remind(): sub=PUSH_CONTACT, TTL 3600,
// таймаут 12 с. Возвращает HTTP-статус ответа push-сервиса.
func (a *App) pushNotify(ctx context.Context, sub map[string]any, msg string) (int, error) {
	endpointRaw, has := sub["endpoint"]
	if !has {
		return 0, errors.New("hub: push: подписка без endpoint")
	}
	endpoint, ok := endpointRaw.(string)
	if !ok {
		return 0, errors.New("hub: push: endpoint не строка")
	}
	keysRaw, has := sub["keys"]
	if !has {
		return 0, errors.New("hub: push: подписка без keys")
	}
	keys, ok := keysRaw.(map[string]any)
	if !ok {
		return 0, errors.New("hub: push: keys не объект")
	}
	auth, _ := keys["auth"].(string)
	p256dh, _ := keys["p256dh"].(string)
	publicKey, privateKey, err := a.pushCredentials()
	if err != nil {
		return 0, err
	}
	subscription := &webpush.Subscription{
		Endpoint: endpoint,
		Keys:     webpush.Keys{Auth: auth, P256dh: p256dh},
	}
	// webpush-go сам добавляет "mailto:" к подписчику без "https:", а в
	// конфиге PUSH_CONTACT уже "mailto:…" или https-origin; pywebpush шлёт sub
	// как есть, поэтому снимаем префикс, чтобы JWT-claim sub совпал.
	subscriber := strings.TrimPrefix(a.env("PUSH_CONTACT"), "mailto:")
	options := &webpush.Options{
		Subscriber:      subscriber,
		VAPIDPublicKey:  publicKey,
		VAPIDPrivateKey: privateKey,
		TTL:             3600,
		HTTPClient:      a.client(12*time.Second, true),
	}
	resp, err := webpush.SendNotificationWithContext(ctx, []byte(msg), subscription, options)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}
