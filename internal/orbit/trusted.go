// trusted.go — шифрованный каталог VLESS Manager (порт orbit/trusted.py):
// загрузка Fernet-снимка, декодирование с TTL 1800 с, обновление без
// отката на более старый issued, чтение для панели и привязка подписок.
package orbit

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/fernet"
)

const (
	// TrustedMaxAge — TTL снимка каталога в секундах (MAX_AGE в trusted.py).
	TrustedMaxAge = 1800
	// TrustedPollInterval — период опроса каталога (POLL_SECONDS) для
	// цикла sync_trusted в Task 23.
	TrustedPollInterval = 300 * time.Second

	trustedMaxAge        = TrustedMaxAge * time.Second
	trustedFetchTimeout  = 10 * time.Second
	trustedFetchMaxBytes = 2_000_000
	trustedDefaultKey    = "/etc/orbit/catalog.key"
)

var (
	errInvalidCatalogueURL = errors.New("Invalid catalogue URL")
	errOversizedCatalogue  = errors.New("Oversized catalogue")
	errUnsupportedCatalog  = errors.New("Unsupported catalogue")
	errInvalidAccount      = errors.New("Invalid account")
	errUnexpectedTransport = errors.New("Unexpected transport")
)

var trustedRefRe = regexp.MustCompile(`^[a-f0-9]{32}$`)

// HTTPError — ошибка с HTTP-статусом и detail (аналог fastapi.HTTPException):
// слой API (Task 23) отдаёт её как {"detail": Detail} со статусом Status.
type HTTPError struct {
	Status int
	Detail string
}

func (e *HTTPError) Error() string { return e.Detail }

// Account — профиль каталога: имя и два узла (домашний TLS и мобильный REALITY).
type Account struct {
	Name string `json:"name"`
	Home Node   `json:"home"`
	LTE  Node   `json:"lte"`
}

// TrustedInfo — метаданные снимка каталога (info из read() в trusted.py);
// список accounts для /api добавляет слой API (Task 23).
type TrustedInfo struct {
	Configured bool   `json:"configured"`
	Issued     *int64 `json:"issued"`
	Checked    *int64 `json:"checked"`
	Failed     bool   `json:"failed"`
	Available  bool   `json:"available"`
}

// TrustedConfig — параметры Trusted. Resolver и RootCAs используются только
// при Client == nil (тесты/инъекция): DNS-резолв и доверенные корни TLS.
type TrustedConfig struct {
	URL      string // ORBIT_CATALOG_URL
	KeyPath  string // ORBIT_CATALOG_KEY, default /etc/orbit/catalog.key
	Now      func() time.Time
	Client   *http.Client   // httpx.Client(12s,false); nil → httpx-подобный с Resolver/RootCAs
	Resolver *net.Resolver  // nil → net.DefaultResolver
	RootCAs  *x509.CertPool // nil → системные
}

// Trusted — каталог VLESS Manager. Методы безопасны для конкурентного
// использования; Refresh не запускается параллельно (try-lock, как LOCK в
// trusted.py).
type Trusted struct {
	TrustedConfig
	mu sync.Mutex
}

// NewTrusted создаёт каталог с дефолтами: ключ /etc/orbit/catalog.key и
// часы time.Now.
func NewTrusted(cfg TrustedConfig) *Trusted {
	if cfg.KeyPath == "" {
		cfg.KeyPath = trustedDefaultKey
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Trusted{TrustedConfig: cfg}
}

// client — исходящий клиент Fetch: Client из конфига или httpx-подобный
// (таймаут 12 с, без редиректов, Proxy: nil — HTTP_PROXY игнорируется).
// Resolver/RootCAs применяются только в последнем случае.
func (t *Trusted) client() *http.Client {
	if t.Client != nil {
		return t.Client
	}
	tr := &http.Transport{Proxy: nil}
	if t.RootCAs != nil {
		tr.TLSClientConfig = &tls.Config{RootCAs: t.RootCAs}
	}
	if t.Resolver != nil {
		resolver := t.Resolver
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if net.ParseIP(host) == nil {
				ips, err := resolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, err
				}
				if len(ips) == 0 {
					return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
				}
				host = ips[0].IP.String()
			}
			var d net.Dialer
			return d.DialContext(ctx, network, net.JoinHostPort(host, port))
		}
	}
	return &http.Client{
		Timeout:   12 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func randomNonce() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// Fetch загружает зашифрованный снимок каталога (fetch() в trusted.py):
// GET с Cache-Control: no-cache, Accept-Encoding: identity, одноразовым
// request=<16 hex>, таймаут 10 с (timeout=10 в httpx.stream) и лимитом 2 МБ.
// Прокси из окружения игнорируются (trust_env=False в Python).
func (t *Trusted) Fetch() ([]byte, error) {
	u, err := url.Parse(t.URL)
	// В Python проверяется parsed.username; пустой userinfo тоже отвергаем.
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, errInvalidCatalogueURL
	}
	nonce, err := randomNonce()
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("request", nonce)
	u.RawQuery = q.Encode()

	ctx, cancel := context.WithTimeout(context.Background(), trustedFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errInvalidCatalogueURL
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := t.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// URL и тело ответа не попадают в ошибку/логи (как в trusted.py).
		return nil, fmt.Errorf("orbit: статус каталога %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, trustedFetchMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > trustedFetchMaxBytes {
		return nil, errOversizedCatalogue
	}
	return data, nil
}

// Decode расшифровывает payload ключом из KeyPath (Fernet, TTL 1800 с) и
// проверяет документ {"version":1,"accounts":[...]}: ref — 32 hex в нижнем
// регистре без дублей, имя 1..60 рун после strip, home — VLESS с tls,
// lte — VLESS с reality. Возвращает timestamp токена и аккаунты.
func (t *Trusted) Decode(payload []byte) (time.Time, map[string]Account, error) {
	key, err := os.ReadFile(t.KeyPath)
	if err != nil {
		return time.Time{}, nil, err
	}
	plain, issued, err := fernet.Decrypt(payload, key, trustedMaxAge, t.Now())
	if err != nil {
		return time.Time{}, nil, err
	}
	var doc struct {
		Version  json.RawMessage `json:"version"`
		Accounts json.RawMessage `json:"accounts"`
	}
	if err := json.Unmarshal(plain, &doc); err != nil {
		return time.Time{}, nil, err
	}
	if strings.TrimSpace(string(doc.Version)) != "1" {
		return time.Time{}, nil, errUnsupportedCatalog
	}
	rawAccounts := bytes.TrimSpace(doc.Accounts)
	if len(rawAccounts) == 0 || rawAccounts[0] != '[' {
		// В Python: not isinstance(document["accounts"], list).
		return time.Time{}, nil, errUnsupportedCatalog
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(rawAccounts, &entries); err != nil {
		return time.Time{}, nil, errUnsupportedCatalog
	}
	accounts := make(map[string]Account, len(entries))
	for _, rawEntry := range entries {
		var entry struct {
			Ref  string `json:"ref"`
			Name string `json:"name"`
			Home string `json:"home"`
			LTE  string `json:"lte"`
		}
		if err := json.Unmarshal(rawEntry, &entry); err != nil {
			return time.Time{}, nil, err
		}
		ref := entry.Ref
		name := trimPySpace(entry.Name)
		if !trustedRefRe.MatchString(ref) {
			return time.Time{}, nil, errInvalidAccount
		}
		if _, dup := accounts[ref]; dup {
			return time.Time{}, nil, errInvalidAccount
		}
		if n := utf8.RuneCountInString(name); n < 1 || n > 60 {
			return time.Time{}, nil, errInvalidAccount
		}
		home, err := ParseVLESS(entry.Home)
		if err != nil {
			return time.Time{}, nil, err
		}
		lte, err := ParseVLESS(entry.LTE)
		if err != nil {
			return time.Time{}, nil, err
		}
		if streamSecurity(home) != "tls" || streamSecurity(lte) != "reality" {
			return time.Time{}, nil, errUnexpectedTransport
		}
		accounts[ref] = Account{Name: name, Home: home, LTE: lte}
	}
	return issued, accounts, nil
}

func streamSecurity(node Node) string {
	sec, _ := node.StreamSettings["security"].(string)
	return sec
}

// Refresh загружает и проверяет новый снимок и сохраняет его, если тот не
// старее сохранённого issued (refresh() в trusted.py). При любой ошибке
// (сеть, декод, пустой URL, занятый LOCK) помечает checked/failed=1, не
// трогая payload/issued, и возвращает false.
func (t *Trusted) Refresh(db *Store) bool {
	if t.URL == "" || !t.mu.TryLock() {
		return false
	}
	defer t.mu.Unlock()

	var (
		payload []byte
		issued  time.Time
	)
	data, err := t.Fetch()
	if err == nil {
		payload = data
		issued, _, err = t.Decode(payload)
	}
	if err != nil {
		// URL, тело ответа и исключения парсера не логируем (trusted.py).
		payload = nil
	}

	ok := false
	ctx := context.Background()
	txErr := db.WithTx(ctx, func(conn *sql.Conn) error {
		var previous sql.NullInt64
		err := conn.QueryRowContext(ctx, "SELECT issued FROM trusted_snapshot WHERE id=1").Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := t.Now().Unix()
		if payload == nil || (previous.Valid && previous.Int64 != 0 && issued.Unix() < previous.Int64) {
			_, err := conn.ExecContext(ctx,
				`INSERT INTO trusted_snapshot(id,checked,failed) VALUES(1,?,1)
				 ON CONFLICT(id) DO UPDATE SET checked=excluded.checked,failed=1`, now)
			return err
		}
		if _, err := conn.ExecContext(ctx,
			"INSERT OR REPLACE INTO trusted_snapshot VALUES(1,?,?,?,0)",
			payload, issued.Unix(), now); err != nil {
			return err
		}
		ok = true
		return nil
	})
	if txErr != nil {
		return false
	}
	return ok
}

// Read возвращает метаданные каталога и расшифрованные аккаунты (read() в
// trusted.py). При пустом URL, отсутствии снимка или ошибке декода (включая
// истёкший TTL) available=false; ошибка декода помечает failed=true.
func (t *Trusted) Read(db *Store) (TrustedInfo, map[string]Account) {
	ctx := context.Background()
	var (
		info     TrustedInfo
		accounts map[string]Account
	)
	err := db.ReadTx(ctx, func(conn *sql.Conn) error {
		var err error
		info, accounts, err = t.readTx(ctx, conn)
		return err
	})
	if err != nil {
		return TrustedInfo{Configured: t.URL != ""}, map[string]Account{}
	}
	return info, accounts
}

func (t *Trusted) readTx(ctx context.Context, conn *sql.Conn) (TrustedInfo, map[string]Account, error) {
	info := TrustedInfo{Configured: t.URL != ""}
	accounts := map[string]Account{}
	var (
		payload                 []byte
		issued, checked, failed sql.NullInt64
	)
	err := conn.QueryRowContext(ctx,
		"SELECT payload, issued, checked, failed FROM trusted_snapshot WHERE id=1").
		Scan(&payload, &issued, &checked, &failed)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return info, accounts, nil
		}
		return info, accounts, err
	}
	if issued.Valid {
		v := issued.Int64
		info.Issued = &v
	}
	if checked.Valid {
		v := checked.Int64
		info.Checked = &v
	}
	info.Failed = failed.Valid && failed.Int64 != 0
	if t.URL == "" || len(payload) == 0 {
		return info, accounts, nil
	}
	_, decoded, err := t.Decode(payload)
	if err != nil {
		info.Failed = true
		return info, accounts, nil
	}
	info.Available = true
	return info, decoded, nil
}

// RequireAccount — require_account() в trusted.py: 503, если каталог
// недоступен; 404, если профиль отключён или отсутствует в каталоге.
func (t *Trusted) RequireAccount(db *Store, ref string) (Account, error) {
	ctx := context.Background()
	var account Account
	err := db.ReadTx(ctx, func(conn *sql.Conn) error {
		var err error
		account, err = t.requireAccountTx(ctx, conn, ref)
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return account, nil
}

func (t *Trusted) requireAccountTx(ctx context.Context, conn *sql.Conn, ref string) (Account, error) {
	info, accounts, err := t.readTx(ctx, conn)
	if err != nil {
		return Account{}, err
	}
	if !info.Available {
		return Account{}, &HTTPError{Status: 503, Detail: "Каталог VPN недоступен. Обновите его и повторите попытку."}
	}
	account, ok := accounts[ref]
	if !ok {
		return Account{}, &HTTPError{Status: 404, Detail: "Профиль отключён или отсутствует в VLESS Manager"}
	}
	return account, nil
}

// LinkUser — link_user() в trusted.py: привязывает пользователя к профилю
// каталога (ref) или сохраняет ручной VLESS (data). Выполняется в собственной
// транзакции BEGIN IMMEDIATE; внутри уже открытой транзакции слой API (Task
// 23) вызывает linkUserTx. Ошибки: *HTTPError (400/404/409/503), ошибка
// разбора VLESS или ограничения SQLite (см. IsConstraintError — аналог
// sqlite3.IntegrityError).
func (t *Trusted) LinkUser(db *Store, uid int, name, ref, data string) error {
	ctx := context.Background()
	return db.WithTx(ctx, func(conn *sql.Conn) error {
		return t.linkUserTx(ctx, conn, uid, name, ref, data)
	})
}

func (t *Trusted) linkUserTx(ctx context.Context, conn *sql.Conn, uid int, name, ref, data string) error {
	if ref != "" && data != "" {
		return &HTTPError{Status: 400, Detail: "Выберите один источник подключения"}
	}
	endpoint := "{}"
	if data == "" {
		if ref == "" {
			// Совместимость с виджетом Homarr без каталога: подбор по имени.
			_, accounts, err := t.readTx(ctx, conn)
			if err != nil {
				return err
			}
			var matches []string
			for key, account := range accounts {
				// В Python casefold; strings.ToLower совпадает на обычных именах.
				if strings.ToLower(account.Name) == strings.ToLower(name) {
					matches = append(matches, key)
				}
			}
			if len(matches) != 1 {
				return &HTTPError{Status: 400, Detail: "Выберите пользователя из каталога VPN"}
			}
			ref = matches[0]
		}
		account, err := t.requireAccountTx(ctx, conn, ref)
		if err != nil {
			return err
		}
		var exists int
		err = conn.QueryRowContext(ctx,
			"SELECT 1 FROM trusted_links WHERE ref=? AND uid<>?", ref, uid).Scan(&exists)
		if err == nil {
			return &HTTPError{Status: 409, Detail: "Для этого профиля уже выпущена подписка"}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if name == "" {
			name = account.Name
		}
	} else {
		if name == "" {
			return &HTTPError{Status: 400, Detail: "Укажите имя пользователя"}
		}
		node, err := ParseVLESS(data)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(node)
		if err != nil {
			return err
		}
		endpoint = string(encoded)
	}
	if uid != 0 {
		if _, err := conn.ExecContext(ctx,
			"UPDATE users SET name=?,endpoint=? WHERE id=?", name, endpoint, uid); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "DELETE FROM trusted_links WHERE uid=?", uid); err != nil {
			return err
		}
	} else {
		token, err := tokenURLSafe(32)
		if err != nil {
			return err
		}
		res, err := conn.ExecContext(ctx,
			"INSERT INTO users(name,token,endpoint) VALUES(?,?,?)", name, token, endpoint)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		uid = int(id)
	}
	if ref != "" {
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO trusted_links(uid,ref) VALUES(?,?)", uid, ref); err != nil {
			return err
		}
	}
	return nil
}

// tokenURLSafe повторяет secrets.token_urlsafe(n): base64url без '='.
func tokenURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Address — address(node) в trusted.py: адрес из плоских settings.address.
// В Python отсутствие ключа — KeyError (500); здесь пустая строка.
func Address(node Node) string {
	if node.Settings == nil {
		return ""
	}
	addr, _ := node.Settings["address"].(string)
	return addr
}
