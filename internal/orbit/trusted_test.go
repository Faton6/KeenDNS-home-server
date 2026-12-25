package orbit_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/orbit"
)

// --------------------------------------------------------------------------
// Фикстура каталога (testdata/gen.py → testdata/fixture.json)

type trustedFixture struct {
	Key    string `json:"key"`
	Token  string `json:"token"`
	Issued int64  `json:"issued"`
}

func loadTrustedFixture(t *testing.T) trustedFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/fixture.json")
	if err != nil {
		t.Fatalf("ReadFile fixture: %v", err)
	}
	var f trustedFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("Unmarshal fixture: %v", err)
	}
	return f
}

// fernetEncryptAtTime шифрует Fernet-токен ключом фикстуры с заданным
// timestamp (аналог cryptography Fernet.encrypt_at_time). Нужен, чтобы тест
// публиковал новые снимки каталога (offset 1/2) без моков fetch.
func fernetEncryptAtTime(t *testing.T, key string, plaintext []byte, ts int64) []byte {
	t.Helper()
	rawKey, err := base64.URLEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(rawKey) != 32 {
		t.Fatalf("decode key: %v (len %d)", err, len(rawKey))
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		t.Fatalf("rand iv: %v", err)
	}
	block, err := aes.NewCipher(rawKey[16:32])
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)
	signed := make([]byte, 0, 1+8+len(iv)+len(ciphertext))
	signed = append(signed, 0x80)
	signed = binary.BigEndian.AppendUint64(signed, uint64(ts))
	signed = append(signed, iv...)
	signed = append(signed, ciphertext...)
	mac := hmac.New(sha256.New, rawKey[:16])
	mac.Write(signed)
	token := append(signed, mac.Sum(nil)...)
	return []byte(base64.URLEncoding.EncodeToString(token))
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	out := append([]byte(nil), data...)
	return append(out, bytes.Repeat([]byte{byte(pad)}, pad)...)
}

// --------------------------------------------------------------------------
// Тестовый DNS-резолвер (net.Pipe, без реальной сети/портов)

// fakeResolver отвечает A-записями из hosts через net.Pipe: Go-резолвер
// открывает соединение и, поскольку net.Pipe не PacketConn, шлёт запрос в
// потоковом DNS-кадре (2 байта длины + сообщение). Неизвестные имена —
// NXDOMAIN, AAAA для известных — NODATA.
func fakeResolver(t *testing.T, hosts map[string]string) *net.Resolver {
	t.Helper()
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				var lenBuf [2]byte
				if _, err := io.ReadFull(server, lenBuf[:]); err != nil {
					return
				}
				n := int(binary.BigEndian.Uint16(lenBuf[:]))
				if n <= 0 || n > 4096 {
					return
				}
				query := make([]byte, n)
				if _, err := io.ReadFull(server, query); err != nil {
					return
				}
				reply := dnsReply(query, hosts)
				if reply == nil {
					return
				}
				out := make([]byte, 2+len(reply))
				binary.BigEndian.PutUint16(out[:2], uint16(len(reply)))
				copy(out[2:], reply)
				_, _ = server.Write(out)
			}()
			return client, nil
		},
	}
}

func dnsReply(query []byte, hosts map[string]string) []byte {
	if len(query) < 12 {
		return nil
	}
	pos := 12
	var labels []string
	for pos < len(query) {
		l := int(query[pos])
		pos++
		if l == 0 {
			break
		}
		if pos+l > len(query) {
			return nil
		}
		labels = append(labels, strings.ToLower(string(query[pos:pos+l])))
		pos += l
	}
	if pos+4 > len(query) {
		return nil
	}
	question := query[12 : pos+4]
	qtype := binary.BigEndian.Uint16(query[pos : pos+2])
	name := strings.Join(labels, ".")
	ipStr, found := hosts[name]
	ip := net.ParseIP(ipStr)

	flags := uint16(0x8180) // QR=1, RD=1, RA=1, NOERROR
	var answer []byte
	switch {
	case qtype == 1 && found && ip != nil && ip.To4() != nil:
		answer = []byte{0xC0, 0x0C, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4}
		answer = append(answer, ip.To4()...)
	case qtype != 1 && qtype != 28:
		// прочие типы — NODATA
	case !found:
		flags = 0x8183 // NXDOMAIN
	}
	reply := make([]byte, 12, 12+len(question)+len(answer))
	copy(reply[0:2], query[0:2]) // ID
	binary.BigEndian.PutUint16(reply[2:4], flags)
	binary.BigEndian.PutUint16(reply[4:6], 1) // QDCOUNT
	an := uint16(0)
	if answer != nil {
		an = 1
	}
	binary.BigEndian.PutUint16(reply[6:8], an)
	binary.BigEndian.PutUint16(reply[8:10], 0)
	binary.BigEndian.PutUint16(reply[10:12], 0)
	reply = append(reply, question...)
	reply = append(reply, answer...)
	return reply
}

// --------------------------------------------------------------------------
// Тестовый TLS-сервер: самоподписанный CA + сертификат на example.test

type capturedRequest struct {
	Method     string
	Host       string
	RequestURI string
	ServerName string
	Header     http.Header
}

type tlsTestServer struct {
	addr  string
	roots *x509.CertPool

	mu       sync.Mutex
	status   int
	encoding string
	location string
	body     []byte
	requests []capturedRequest
}

func newTLSTestServer(t *testing.T, dnsNames ...string) *tlsTestServer {
	t.Helper()
	notBefore := time.Now().Add(-time.Hour)
	notAfter := time.Now().Add(24 * time.Hour)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "orbit test CA"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("ca parse: %v", err)
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("srv key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		DNSNames:     dnsNames,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("srv cert: %v", err)
	}
	cert := tls.Certificate{Certificate: [][]byte{srvDER}, PrivateKey: srvKey}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &tlsTestServer{addr: ln.Addr().String(), roots: x509.NewCertPool()}
	s.roots.AddCert(caCert)
	srv := &http.Server{Handler: http.HandlerFunc(s.handle)}
	go func() {
		_ = srv.Serve(tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}}))
	}()
	t.Cleanup(func() { _ = srv.Close() })
	return s
}

func (s *tlsTestServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, capturedRequest{
		Method: r.Method, Host: r.Host, RequestURI: r.URL.RequestURI(),
		ServerName: r.TLS.ServerName, Header: r.Header.Clone(),
	})
	status, enc, loc, body := s.status, s.encoding, s.location, s.body
	s.mu.Unlock()
	if enc != "" {
		w.Header().Set("Content-Encoding", enc)
	}
	if loc != "" {
		w.Header().Set("Location", loc)
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *tlsTestServer) set(body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.encoding, s.location, s.body = 0, "", "", body
}

func (s *tlsTestServer) setStatus(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = code
}

func (s *tlsTestServer) setEncoding(enc string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.encoding = enc
}

func (s *tlsTestServer) setLocation(loc string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.location = loc
}

func (s *tlsTestServer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *tlsTestServer) lastRequest(t *testing.T) capturedRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		t.Fatal("сервер не получил ни одного запроса")
	}
	return s.requests[len(s.requests)-1]
}

// --------------------------------------------------------------------------
// Управляемые часы и окружение Trusted + Store

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *testClock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

type trustedEnv struct {
	t        *testing.T
	dir      string
	db       *orbit.Store
	keyPath  string
	key      string
	issued   int64
	clock    *testClock
	server   *tlsTestServer
	resolver *net.Resolver
	url      string
	trusted  *orbit.Trusted
	user     map[string]any
}

func newTrustedEnv(t *testing.T) *trustedEnv {
	t.Helper()
	fx := loadTrustedFixture(t)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "catalog.key")
	if err := os.WriteFile(keyPath, []byte(fx.Key+"\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	srv := newTLSTestServer(t, "example.test", "catalog.test")
	resolver := fakeResolver(t, map[string]string{
		"catalog.test": "127.0.0.1",
		"example.test": "93.184.216.34",
		"lan.test":     "192.168.1.5",
		"local.test":   "127.0.0.1",
	})
	db, err := orbit.OpenStore(filepath.Join(dir, "orbit.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	env := &trustedEnv{
		t: t, dir: dir, db: db, keyPath: keyPath, key: fx.Key, issued: fx.Issued,
		clock:    &testClock{now: time.Unix(fx.Issued+25, 0).UTC()},
		server:   srv,
		resolver: resolver,
		url:      "https://catalog.test:" + portOf(t, srv.addr) + "/catalog",
		user:     accountMap(),
	}
	env.trusted = orbit.NewTrusted(orbit.TrustedConfig{
		URL:      env.url,
		KeyPath:  keyPath,
		Now:      env.clock.Now,
		Resolver: resolver,
		RootCAs:  srv.roots,
	})
	if !env.publish([]map[string]any{env.user}, 0) {
		t.Fatalf("начальная публикация каталога не удалась")
	}
	return env
}

func portOf(t *testing.T, addr string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", addr, err)
	}
	return port
}

// publish шифрует документ каталога ключом фикстуры на issued+offset,
// кладёт его в ответ тестового сервера и вызывает Refresh (аналог
// publish() в orbit/test_trusted.py с patch.object(trusted, "fetch")).
func (e *trustedEnv) publish(accounts []map[string]any, offset int64) bool {
	e.t.Helper()
	doc, err := json.Marshal(map[string]any{"version": 1, "accounts": accounts})
	if err != nil {
		e.t.Fatalf("marshal document: %v", err)
	}
	token := fernetEncryptAtTime(e.t, e.key, doc, e.issued+offset)
	e.server.set(token)
	return e.trusted.Refresh(e.db)
}

func accountMap() map[string]any {
	const realityKey = "9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI"
	home := fmt.Sprintf("vless://%s@home.example.org:443?security=tls&type=tcp", uuid.NewString())
	lte := fmt.Sprintf("vless://%s@lte.example.org:443?security=reality&flow=xtls-rprx-vision&pbk=%s&sid=1234",
		uuid.NewString(), realityKey)
	return map[string]any{"name": "Test", "ref": refHex(), "home": home, "lte": lte}
}

func copyAccount(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func refHex() string { return strings.ReplaceAll(uuid.NewString(), "-", "") }

var (
	trustedRefRe = regexp.MustCompile(`^[a-f0-9]{32}$`)
	nonceRe      = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

var defaultServices = []string{"telegram", "instagram", "youtube"}

type userRow struct {
	ID       int
	Name     string
	Token    string
	Endpoint string
}

func (e *trustedEnv) users() []userRow {
	e.t.Helper()
	var out []userRow
	err := e.db.ReadTx(context.Background(), func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(context.Background(), "SELECT id,name,token,endpoint FROM users ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u userRow
			if err := rows.Scan(&u.ID, &u.Name, &u.Token, &u.Endpoint); err != nil {
				return err
			}
			out = append(out, u)
		}
		return rows.Err()
	})
	if err != nil {
		e.t.Fatalf("users: %v", err)
	}
	return out
}

func (e *trustedEnv) linkRefs() map[int]string {
	e.t.Helper()
	out := map[int]string{}
	err := e.db.ReadTx(context.Background(), func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(context.Background(), "SELECT uid,ref FROM trusted_links")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var uid int
			var ref string
			if err := rows.Scan(&uid, &ref); err != nil {
				return err
			}
			out[uid] = ref
		}
		return rows.Err()
	})
	if err != nil {
		e.t.Fatalf("trusted_links: %v", err)
	}
	return out
}

func (e *trustedEnv) exec(query string, args ...any) {
	e.t.Helper()
	if err := e.execErr(query, args...); err != nil {
		e.t.Fatalf("exec %q: %v", query, err)
	}
}

func (e *trustedEnv) execErr(query string, args ...any) error {
	return e.db.WithTx(context.Background(), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(context.Background(), query, args...)
		return err
	})
}

func (e *trustedEnv) scalarInt(query string, args ...any) int {
	e.t.Helper()
	n := 0
	err := e.db.ReadTx(context.Background(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(context.Background(), query, args...).Scan(&n)
	})
	if err != nil {
		e.t.Fatalf("query %q: %v", query, err)
	}
	return n
}

// freeRefs повторяет расчёт свободных профилей из dashboard():
// аккаунты каталога, на которые нет строки в trusted_links.
func (e *trustedEnv) freeRefs() map[string]bool {
	e.t.Helper()
	_, accounts := e.trusted.Read(e.db)
	assigned := map[string]bool{}
	for _, ref := range e.linkRefs() {
		assigned[ref] = true
	}
	free := map[string]bool{}
	for ref := range accounts {
		if !assigned[ref] {
			free[ref] = true
		}
	}
	return free
}

// dashboardUser повторяет user_info() из app.py::dashboard на данных trusted:
// host берётся из settings.address доверенного профиля или legacy-endpoint.
func (e *trustedEnv) dashboardUser(u userRow) map[string]any {
	e.t.Helper()
	_, accounts := e.trusted.Read(e.db)
	ref := e.linkRefs()[u.ID]
	account, hasAccount := accounts[ref]
	host := "Профиль недоступен"
	switch {
	case ref == "":
		node, err := orbit.ParseVLESS(u.Endpoint)
		if err != nil {
			e.t.Fatalf("endpoint пользователя %d: %v", u.ID, err)
		}
		host = orbit.Address(node)
	case hasAccount:
		host = orbit.Address(account.Home)
	}
	var trustedName, trustedRef any
	if hasAccount {
		trustedName = account.Name
	}
	if ref != "" {
		trustedRef = ref
	}
	return map[string]any{
		"id":           u.ID,
		"name":         u.Name,
		"link":         "http://127.0.0.1:8765/sub/" + u.Token,
		"host":         host,
		"trusted_ref":  trustedRef,
		"trusted_name": trustedName,
	}
}

func assertHTTPError(t *testing.T, err error, status int, detail string) {
	t.Helper()
	if err == nil {
		t.Fatalf("ожидалась HTTPError %d %q, получено nil", status, detail)
	}
	var he *orbit.HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("ожидалась *orbit.HTTPError, получено %T: %v", err, err)
	}
	if he.Status != status || he.Detail != detail {
		t.Fatalf("HTTPError = %d %q, ожидалось %d %q", he.Status, he.Detail, status, detail)
	}
}

// vlessOutbound возвращает первый outbound с protocol=vless (node() из
// orbit/test_trusted.py).
func vlessOutbound(t *testing.T, profile map[string]any) map[string]any {
	t.Helper()
	out, ok := profile["outbounds"].([]any)
	if !ok {
		t.Fatalf("outbounds: %T", profile["outbounds"])
	}
	for _, item := range out {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if proto, _ := m["protocol"].(string); proto == "vless" {
			return m
		}
	}
	t.Fatalf("в профиле нет vless-аутбаунда")
	return nil
}

func nodeFromJSON(t *testing.T, text string) orbit.Node {
	t.Helper()
	var n orbit.Node
	if err := json.Unmarshal([]byte(text), &n); err != nil {
		t.Fatalf("endpoint JSON %q: %v", text, err)
	}
	return n
}

// --------------------------------------------------------------------------
// Decode: фикстура, TTL 1800 и валидация документа

func TestDecodeFixtureAndTTL(t *testing.T) {
	fx := loadTrustedFixture(t)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "catalog.key")
	if err := os.WriteFile(keyPath, []byte(fx.Key+"\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	issued := time.Unix(fx.Issued, 0).UTC()
	newTrusted := func(keyFile string, now time.Time) *orbit.Trusted {
		return orbit.NewTrusted(orbit.TrustedConfig{
			URL: "https://catalog.test/catalog", KeyPath: keyFile,
			Now: func() time.Time { return now },
		})
	}
	tr := newTrusted(keyPath, issued)

	gotIssued, accounts, err := tr.Decode([]byte(fx.Token))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !gotIssued.Equal(issued) {
		t.Errorf("issued = %v, ожидалось %v", gotIssued, issued)
	}
	if len(accounts) != 1 {
		t.Fatalf("accounts = %d, ожидался 1", len(accounts))
	}
	account, ok := accounts["0123456789abcdef0123456789abcdef"]
	if !ok {
		t.Fatalf("в каталоге нет фикстурного ref: %v", accounts)
	}
	if account.Name != "Test" {
		t.Errorf("name = %q, ожидалось Test", account.Name)
	}
	if got := orbit.Address(account.Home); got != "home.example.org" {
		t.Errorf("address(home) = %q, ожидалось home.example.org", got)
	}
	if got := orbit.Address(account.LTE); got != "lte.example.org" {
		t.Errorf("address(lte) = %q, ожидалось lte.example.org", got)
	}
	if sec := account.Home.StreamSettings["security"]; sec != "tls" {
		t.Errorf("home security = %v, ожидалось tls", sec)
	}
	if sec := account.LTE.StreamSettings["security"]; sec != "reality" {
		t.Errorf("lte security = %v, ожидалось reality", sec)
	}
	if got := orbit.Address(orbit.Node{}); got != "" {
		t.Errorf("Address пустой ноды = %q, ожидалось пусто", got)
	}

	// TTL 1800 с: issued+1800 ещё допустимо, +1801 — истекло.
	if _, _, err := newTrusted(keyPath, issued.Add(1800*time.Second)).Decode([]byte(fx.Token)); err != nil {
		t.Errorf("issued+1800 должно быть допустимо: %v", err)
	}
	if _, _, err := newTrusted(keyPath, issued.Add(1801*time.Second)).Decode([]byte(fx.Token)); err == nil {
		t.Error("issued+1801 должно быть просрочено")
	}

	// Порча токена, чужой ключ, отсутствующий файл ключа.
	bad := []byte(fx.Token)
	bad[len(bad)/2] ^= 'A' ^ 'B'
	if _, _, err := tr.Decode(bad); err == nil {
		t.Error("порча токена: ожидалась ошибка")
	}
	foreignKey := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	otherPath := filepath.Join(dir, "other.key")
	if err := os.WriteFile(otherPath, []byte(foreignKey+"\n"), 0o600); err != nil {
		t.Fatalf("write other key: %v", err)
	}
	if _, _, err := newTrusted(otherPath, issued).Decode([]byte(fx.Token)); err == nil {
		t.Error("чужой ключ: ожидалась ошибка")
	}
	if _, _, err := newTrusted(filepath.Join(dir, "missing.key"), issued).Decode([]byte(fx.Token)); err == nil {
		t.Error("отсутствующий файл ключа: ожидалась ошибка")
	}

	realityKey := "9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI"
	homeTLS := func() string {
		return fmt.Sprintf("vless://%s@home.example.org:443?security=tls&type=tcp", uuid.NewString())
	}
	homeReality := func() string {
		return fmt.Sprintf("vless://%s@home.example.org:443?security=reality&flow=xtls-rprx-vision&pbk=%s&sid=1234",
			uuid.NewString(), realityKey)
	}
	lteReality := func() string {
		return fmt.Sprintf("vless://%s@lte.example.org:443?security=reality&flow=xtls-rprx-vision&pbk=%s&sid=1234",
			uuid.NewString(), realityKey)
	}
	lteTLS := func() string {
		return fmt.Sprintf("vless://%s@lte.example.org:443?security=tls&type=tcp", uuid.NewString())
	}
	validRef := "0123456789abcdef0123456789abcdef"
	entry := func(overrides map[string]any) map[string]any {
		a := map[string]any{"ref": validRef, "name": "Test", "home": homeTLS(), "lte": lteReality()}
		for k, v := range overrides {
			a[k] = v
		}
		return a
	}
	encDoc := func(doc any) []byte {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal document: %v", err)
		}
		return fernetEncryptAtTime(t, fx.Key, raw, fx.Issued)
	}

	t.Run("пустой список аккаунтов", func(t *testing.T) {
		_, accounts, err := tr.Decode(encDoc(map[string]any{"version": 1, "accounts": []any{}}))
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if len(accounts) != 0 {
			t.Errorf("accounts = %v, ожидалось пусто", accounts)
		}
	})

	t.Run("имя обрезается и допускает 60 рун", func(t *testing.T) {
		_, accounts, err := tr.Decode(encDoc(map[string]any{"version": 1, "accounts": []any{
			entry(map[string]any{"name": "  Test  "}),
		}}))
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if accounts[validRef].Name != "Test" {
			t.Errorf("name = %q, ожидалось Test", accounts[validRef].Name)
		}
		longName := strings.Repeat("я", 60)
		_, accounts, err = tr.Decode(encDoc(map[string]any{"version": 1, "accounts": []any{
			entry(map[string]any{"name": longName}),
		}}))
		if err != nil {
			t.Fatalf("Decode (60 рун): %v", err)
		}
		if accounts[validRef].Name != longName {
			t.Errorf("name = %q, ожидалось 60 рун", accounts[validRef].Name)
		}
	})

	badDocs := []struct {
		name    string
		doc     any
		wantErr string // "" — любая ошибка
	}{
		{"версия не 1", map[string]any{"version": 2, "accounts": []any{}}, "Unsupported catalogue"},
		{"accounts не список", map[string]any{"version": 1, "accounts": map[string]any{}}, "Unsupported catalogue"},
		{"accounts null", map[string]any{"version": 1, "accounts": nil}, "Unsupported catalogue"},
		{"ref не hex", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"ref": "zzzz" + validRef[4:]})}}, "Invalid account"},
		{"ref верхний регистр", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"ref": strings.ToUpper(validRef)})}}, "Invalid account"},
		{"ref 31 символ", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"ref": validRef[:31]})}}, "Invalid account"},
		{"дубликат ref", map[string]any{"version": 1, "accounts": []any{entry(nil), entry(nil)}}, "Invalid account"},
		{"имя пустое", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"name": "   "})}}, "Invalid account"},
		{"имя 61 руна", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"name": strings.Repeat("я", 61)})}}, "Invalid account"},
		{"home не tls", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"home": homeReality()})}}, "Unexpected transport"},
		{"lte не reality", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"lte": lteTLS()})}}, "Unexpected transport"},
		{"битая home ссылка", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"home": "https://not-vless"})}}, ""},
		{"битая lte ссылка", map[string]any{"version": 1, "accounts": []any{entry(map[string]any{"lte": "vless://broken"})}}, ""},
	}
	for _, tc := range badDocs {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := tr.Decode(encDoc(tc.doc))
			if err == nil {
				t.Fatalf("Decode: ожидалась ошибка")
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, ожидался текст %q", err, tc.wantErr)
			}
		})
	}
}

// --------------------------------------------------------------------------
// Fetch: https, nonce, заголовки, лимит 2 МБ, HTTP_PROXY игнорируется

func TestFetchCatalogue(t *testing.T) {
	fx := loadTrustedFixture(t)
	env := newTrustedEnv(t)

	t.Run("запрос и одноразовый nonce", func(t *testing.T) {
		env.server.set([]byte(fx.Token))
		data, err := env.trusted.Fetch()
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		if !bytes.Equal(data, []byte(fx.Token)) {
			t.Fatalf("Fetch вернул %d байт, ожидалось тело ответа", len(data))
		}
		req := env.server.lastRequest(t)
		if req.Method != http.MethodGet {
			t.Errorf("method = %q, ожидалось GET", req.Method)
		}
		u, err := url.Parse(req.RequestURI)
		if err != nil {
			t.Fatalf("RequestURI %q: %v", req.RequestURI, err)
		}
		if u.Path != "/catalog" {
			t.Errorf("path = %q, ожидалось /catalog", u.Path)
		}
		q := u.Query()
		if len(q) != 1 || len(q["request"]) != 1 {
			t.Fatalf("query = %v, ожидался только request", q)
		}
		nonce := q.Get("request")
		if !nonceRe.MatchString(nonce) {
			t.Errorf("request = %q, ожидались 16 hex-символов", nonce)
		}
		if cc := req.Header.Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("Cache-Control = %q, ожидалось no-cache", cc)
		}
		if ae := req.Header.Get("Accept-Encoding"); ae != "identity" {
			t.Errorf("Accept-Encoding = %q, ожидалось identity", ae)
		}
		wantHost := strings.TrimSuffix(strings.TrimPrefix(env.url, "https://"), "/catalog")
		if req.Host != wantHost {
			t.Errorf("Host = %q, ожидалось %q", req.Host, wantHost)
		}
		if req.ServerName != "catalog.test" {
			t.Errorf("SNI = %q, ожидалось catalog.test", req.ServerName)
		}
		if _, err := env.trusted.Fetch(); err != nil {
			t.Fatalf("Fetch 2: %v", err)
		}
		u2, err := url.Parse(env.server.lastRequest(t).RequestURI)
		if err != nil {
			t.Fatalf("RequestURI 2: %v", err)
		}
		if u2.Query().Get("request") == nonce {
			t.Error("nonce не меняется между запросами")
		}
	})

	t.Run("не 2xx и редирект не принимаются", func(t *testing.T) {
		env.server.set([]byte("bad"))
		env.server.setStatus(500)
		if _, err := env.trusted.Fetch(); err == nil {
			t.Error("500: ожидалась ошибка")
		}
		env.server.set([]byte("moved"))
		env.server.setStatus(302)
		env.server.setLocation("https://catalog.test/other")
		before := env.server.requestCount()
		if _, err := env.trusted.Fetch(); err == nil {
			t.Error("302: ожидалась ошибка")
		}
		if env.server.requestCount() != before+1 {
			t.Errorf("запросов %d, ожидался 1 (редирект не выполняется)", env.server.requestCount()-before)
		}
		env.server.set([]byte(fx.Token))
		if _, err := env.trusted.Fetch(); err != nil {
			t.Errorf("Fetch после ошибок: %v", err)
		}
	})

	t.Run("лимит каталога 2 МБ", func(t *testing.T) {
		env.server.set(bytes.Repeat([]byte("a"), 2_000_000))
		data, err := env.trusted.Fetch()
		if err != nil || len(data) != 2_000_000 {
			t.Fatalf("2_000_000 байт: len=%d err=%v", len(data), err)
		}
		env.server.set(bytes.Repeat([]byte("a"), 2_000_001))
		_, err = env.trusted.Fetch()
		if err == nil || !strings.Contains(err.Error(), "Oversized catalogue") {
			t.Fatalf("2_000_001 байт: err = %v, ожидалось Oversized catalogue", err)
		}
	})

	t.Run("неверный URL", func(t *testing.T) {
		for _, raw := range []string{
			"http://catalog.test/catalog",
			"ftp://catalog.test/catalog",
			"https:///catalog",
			"https://user@catalog.test/catalog",
			"",
		} {
			tr := orbit.NewTrusted(orbit.TrustedConfig{URL: raw, KeyPath: env.keyPath, Now: env.clock.Now})
			_, err := tr.Fetch()
			if err == nil || !strings.Contains(err.Error(), "Invalid catalogue URL") {
				t.Errorf("URL %q: err = %v, ожидалось Invalid catalogue URL", raw, err)
			}
		}
	})

	t.Run("HTTP_PROXY из окружения игнорируется", func(t *testing.T) {
		for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy"} {
			t.Setenv(name, "http://127.0.0.1:1")
		}
		env.server.set([]byte(fx.Token))
		if _, err := env.trusted.Fetch(); err != nil {
			t.Errorf("Fetch (Client из конфига) при HTTP_PROXY: %v", err)
		}
		// Клиент из конфига Task 23: httpx.Client(12s, false) — Proxy: nil.
		hc := httpx.Client(12*time.Second, false)
		tr := hc.Transport.(*http.Transport)
		tr.TLSClientConfig = &tls.Config{RootCAs: env.server.roots}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, env.server.addr)
		}
		configured := orbit.NewTrusted(orbit.TrustedConfig{
			URL: env.url, KeyPath: env.keyPath, Now: env.clock.Now, Client: hc,
		})
		if _, err := configured.Fetch(); err != nil {
			t.Errorf("Fetch (httpx.Client) при HTTP_PROXY: %v", err)
		}
	})
}

// --------------------------------------------------------------------------
// Download: https:443, резолв+пиннинг с SNI, лимит 4 МБ, identity, BOM, прокси

type dialRec struct {
	mu    sync.Mutex
	addrs []string
}

func (d *dialRec) record(addr string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addrs = append(d.addrs, addr)
}

func (d *dialRec) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.addrs)
}

func (d *dialRec) last() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.addrs) == 0 {
		return ""
	}
	return d.addrs[len(d.addrs)-1]
}

func TestDownload(t *testing.T) {
	env := newTrustedEnv(t)
	ctx := context.Background()

	// makeClient имитирует httpx.Client(timeout=12, trust_env=False) с
	// подменённым диалером: соединение на пинованный IP уходит на локальный
	// TLS-сервер, а сертификат проверяется по тестовому CA.
	makeClient := func(useEnvProxy bool) (*http.Client, *dialRec) {
		rec := &dialRec{}
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: env.server.roots},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				rec.record(addr)
				var d net.Dialer
				return d.DialContext(ctx, network, env.server.addr)
			},
		}
		if useEnvProxy {
			tr.Proxy = http.ProxyFromEnvironment
		} else {
			tr.Proxy = nil
		}
		return &http.Client{Timeout: 12 * time.Second, Transport: tr}, rec
	}

	t.Run("только https:443 без userinfo", func(t *testing.T) {
		client, rec := makeClient(false)
		env.server.set([]byte("vless://ok"))
		bad := []string{
			"http://example.test/sub",
			"ftp://example.test/sub",
			"https://example.test:8443/sub",
			"https://example.test:0/sub",
			"https://user@example.test/sub",
			"https://user:pass@example.test/sub",
			"https:///sub",
			"https://example.test:abc/sub",
			"://bad",
			"",
		}
		for _, raw := range bad {
			got, err := orbit.Download(ctx, raw, client, env.resolver, orbit.DownloadMaxBytes)
			if err == nil {
				t.Errorf("Download(%q) = %q, ожидалась ошибка", raw, got)
				continue
			}
			if got != "" {
				t.Errorf("Download(%q) вернул %q при ошибке", raw, got)
			}
			if !strings.Contains(err.Error(), "Нужна HTTPS-подписка на порту 443") {
				t.Errorf("Download(%q): err = %v, ожидался текст про HTTPS:443", raw, err)
			}
		}
		if n := rec.count(); n != 0 {
			t.Errorf("невалидные URL не должны соединяться: dial %d раз", n)
		}
	})

	t.Run("резолв в IP и пиннинг с SNI исходного домена", func(t *testing.T) {
		client, rec := makeClient(false)
		env.server.set([]byte("  vless://feed\n"))
		got, err := orbit.Download(ctx, "https://example.test/sub/abc?token=1", client, env.resolver, orbit.DownloadMaxBytes)
		if err != nil {
			t.Fatalf("Download: %v", err)
		}
		if got != "  vless://feed\n" {
			t.Errorf("тело = %q", got)
		}
		if dialed := rec.last(); dialed != "93.184.216.34:443" {
			t.Errorf("соединение ушло на %q, ожидался пинованный 93.184.216.34:443", dialed)
		}
		req := env.server.lastRequest(t)
		if req.Host != "example.test" {
			t.Errorf("Host = %q, ожидалось example.test", req.Host)
		}
		if req.ServerName != "example.test" {
			t.Errorf("TLS ServerName = %q, ожидалось example.test", req.ServerName)
		}
		if req.RequestURI != "/sub/abc?token=1" {
			t.Errorf("RequestURI = %q", req.RequestURI)
		}
		if req.Method != http.MethodGet {
			t.Errorf("method = %q", req.Method)
		}
		if ua := req.Header.Get("User-Agent"); ua != "Happ/1.0" {
			t.Errorf("User-Agent = %q, ожидалось Happ/1.0", ua)
		}
		if ae := req.Header.Get("Accept-Encoding"); ae != "identity" {
			t.Errorf("Accept-Encoding = %q, ожидалось identity", ae)
		}
	})

	t.Run("служебные адреса и неизвестный хост отклоняются", func(t *testing.T) {
		client, rec := makeClient(false)
		for _, raw := range []string{
			"https://lan.test/sub",
			"https://local.test/sub",
			"https://127.0.0.1/sub",
			"https://[::1]/sub",
		} {
			_, err := orbit.Download(ctx, raw, client, env.resolver, orbit.DownloadMaxBytes)
			if err == nil {
				t.Errorf("%s: ожидалась ошибка служебного адреса", raw)
				continue
			}
			if !strings.Contains(err.Error(), "Служебный адрес") {
				t.Errorf("%s: err = %v, ожидался текст про служебный адрес", raw, err)
			}
		}
		if n := rec.count(); n != 0 {
			t.Errorf("соединение не должно устанавливаться: dial %d раз", n)
		}
		if _, err := orbit.Download(ctx, "https://missing.test/sub", client, env.resolver, orbit.DownloadMaxBytes); err == nil {
			t.Error("missing.test: ожидалась ошибка резолва")
		}
	})

	t.Run("лимит размера ответа", func(t *testing.T) {
		client, _ := makeClient(false)
		env.server.set(bytes.Repeat([]byte("a"), 4_000_000))
		got, err := orbit.Download(ctx, "https://example.test/big", client, env.resolver, orbit.DownloadMaxBytes)
		if err != nil || len(got) != 4_000_000 {
			t.Fatalf("4_000_000 байт: len=%d err=%v", len(got), err)
		}
		env.server.set(bytes.Repeat([]byte("a"), 4_000_001))
		_, err = orbit.Download(ctx, "https://example.test/big", client, env.resolver, orbit.DownloadMaxBytes)
		if err == nil || !strings.Contains(err.Error(), "Слишком большой ответ") {
			t.Fatalf("4_000_001 байт: err = %v, ожидалось Слишком большой ответ", err)
		}
		// Явный лимит и дефолт при maxBytes <= 0.
		env.server.set([]byte("1234567890"))
		if got, err := orbit.Download(ctx, "https://example.test/x", client, env.resolver, 10); err != nil || got != "1234567890" {
			t.Errorf("лимит 10, тело 10: got=%q err=%v", got, err)
		}
		env.server.set([]byte("12345678901"))
		if _, err := orbit.Download(ctx, "https://example.test/x", client, env.resolver, 10); err == nil || !strings.Contains(err.Error(), "Слишком большой ответ") {
			t.Errorf("лимит 10, тело 11: err = %v", err)
		}
		env.server.set(bytes.Repeat([]byte("a"), 4_000_000))
		if got, err := orbit.Download(ctx, "https://example.test/big", client, env.resolver, 0); err != nil || len(got) != 4_000_000 {
			t.Errorf("maxBytes=0 → дефолт 4 МБ: len=%d err=%v", len(got), err)
		}
	})

	t.Run("статус и Content-Encoding", func(t *testing.T) {
		client, _ := makeClient(false)
		checkErr := func(name string, wantErr bool) {
			t.Helper()
			_, err := orbit.Download(ctx, "https://example.test/sub", client, env.resolver, orbit.DownloadMaxBytes)
			if wantErr {
				if err == nil || err.Error() != "Источник не выдал список VLESS" {
					t.Errorf("%s: err = %v, ожидалось «Источник не выдал список VLESS»", name, err)
				}
			} else if err != nil {
				t.Errorf("%s: неожиданная ошибка: %v", name, err)
			}
		}
		env.server.set([]byte("vless://feed"))
		env.server.setStatus(404)
		checkErr("404", true)
		env.server.set([]byte("vless://feed"))
		env.server.setStatus(500)
		checkErr("500", true)
		env.server.set([]byte("vless://feed"))
		env.server.setStatus(302)
		env.server.setLocation("https://example.test/other")
		checkErr("302", true)
		env.server.set([]byte("vless://feed"))
		env.server.setEncoding("gzip")
		checkErr("gzip", true)
		env.server.set([]byte("vless://feed"))
		env.server.setEncoding("br")
		checkErr("br", true)
		env.server.set([]byte("vless://feed"))
		env.server.setEncoding("identity")
		checkErr("identity", false)
	})

	t.Run("BOM снимается, utf-8 проверяется", func(t *testing.T) {
		client, _ := makeClient(false)
		env.server.set([]byte("\xef\xbb\xbfvless://bom"))
		got, err := orbit.Download(ctx, "https://example.test/sub", client, env.resolver, orbit.DownloadMaxBytes)
		if err != nil || got != "vless://bom" {
			t.Errorf("BOM: got=%q err=%v", got, err)
		}
		env.server.set([]byte("\xef\xbb\xbf"))
		if got, err := orbit.Download(ctx, "https://example.test/sub", client, env.resolver, orbit.DownloadMaxBytes); err != nil || got != "" {
			t.Errorf("только BOM: got=%q err=%v", got, err)
		}
		env.server.set([]byte{'v', 'l', 'e', 's', 's', ':', '/', '/', 0xff})
		if _, err := orbit.Download(ctx, "https://example.test/sub", client, env.resolver, orbit.DownloadMaxBytes); err == nil {
			t.Error("невалидный utf-8: ожидалась ошибка")
		}
	})

	t.Run("HTTP_PROXY из окружения игнорируется", func(t *testing.T) {
		for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy"} {
			t.Setenv(name, "http://127.0.0.1:1")
		}
		env.server.set([]byte("vless://direct"))
		client, rec := makeClient(false)
		got, err := orbit.Download(ctx, "https://example.test/sub", client, env.resolver, orbit.DownloadMaxBytes)
		if err != nil || got != "vless://direct" {
			t.Fatalf("Download (httpx-подобный клиент): got=%q err=%v", got, err)
		}
		if rec.last() != "93.184.216.34:443" {
			t.Errorf("dial = %q, ожидался пинованный IP", rec.last())
		}
		// Даже транспорт, унаследовавший ProxyFromEnvironment, Download
		// клонирует с Proxy:nil (trust_env=False).
		proxyClient, rec2 := makeClient(true)
		got, err = orbit.Download(ctx, "https://example.test/sub", proxyClient, env.resolver, orbit.DownloadMaxBytes)
		if err != nil || got != "vless://direct" {
			t.Fatalf("Download (транспорт с ProxyFromEnvironment): got=%q err=%v", got, err)
		}
		if rec2.last() != "93.184.216.34:443" {
			t.Errorf("dial = %q, ожидался пинованный IP", rec2.last())
		}
	})
}

// --------------------------------------------------------------------------
// Store: схема, seed config, foreign_keys, транзакции

func TestStoreSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orbit.db")
	db, err := orbit.OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var tables []string
	if err := db.ReadTx(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			tables = append(tables, name)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("sqlite_master: %v", err)
	}
	// sqlite_sequence создаёт AUTOINCREMENT у users/providers.
	wantTables := []string{"config", "providers", "service_networks", "sqlite_sequence", "trusted_links", "trusted_snapshot", "usage", "users"}
	if !equalStrings(tables, wantTables) {
		t.Fatalf("таблицы = %v, ожидалось %v", tables, wantTables)
	}

	var services, domains string
	var modern int
	if err := db.ReadTx(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "SELECT services, domains, modern FROM config WHERE id=1").Scan(&services, &domains, &modern)
	}); err != nil {
		t.Fatalf("config seed: %v", err)
	}
	if services != `["telegram","instagram","youtube"]` || domains != `[]` || modern != 1 {
		t.Errorf("config = (%q, %q, %d), ожидалось seed из app.py", services, domains, modern)
	}

	// PRAGMA foreign_keys=ON: удаление пользователя чистит trusted_links и usage.
	var uid, pid int
	if err := db.WithTx(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, "INSERT INTO users(name,token,endpoint) VALUES('u1','t1','{}')")
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		uid = int(id)
		if _, err := conn.ExecContext(ctx, "INSERT INTO trusted_links(uid,ref) VALUES(?,?)", uid, "0123456789abcdef0123456789abcdef"); err != nil {
			return err
		}
		res, err = conn.ExecContext(ctx,
			`INSERT INTO providers(name,priority,limit_gb,source,mode,nodes,checked,skipped) VALUES('p1',1,0,'','auto','{"home":[],"lte":[]}',0,0)`)
		if err != nil {
			return err
		}
		pid64, err := res.LastInsertId()
		if err != nil {
			return err
		}
		pid = int(pid64)
		_, err = conn.ExecContext(ctx, "INSERT INTO usage(uid,pid,amount) VALUES(?,?,?)", uid, pid, 1.5)
		return err
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := db.WithTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "DELETE FROM users WHERE id=?", uid)
		return err
	}); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		n := 0
		if err := db.ReadTx(ctx, func(conn *sql.Conn) error {
			return conn.QueryRowContext(ctx, query, args...).Scan(&n)
		}); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	if n := count("SELECT count(*) FROM trusted_links"); n != 0 {
		t.Errorf("trusted_links после удаления пользователя = %d, ожидалось 0 (ON DELETE CASCADE)", n)
	}
	if n := count("SELECT count(*) FROM usage"); n != 0 {
		t.Errorf("usage после удаления пользователя = %d, ожидалось 0 (ON DELETE CASCADE)", n)
	}
	if n := count("SELECT count(*) FROM providers WHERE id=?", pid); n != 1 {
		t.Errorf("провайдер удалён вместе с пользователем")
	}

	// WithTx откатывает изменения при ошибке.
	boom := errors.New("boom")
	err = db.WithTx(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "INSERT INTO users(name,token,endpoint) VALUES('rollback','tr','{}')"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx: err = %v, ожидалась boom", err)
	}
	if n := count("SELECT count(*) FROM users WHERE name='rollback'"); n != 0 {
		t.Errorf("rollback-пользователь сохранён")
	}

	// Нарушение UNIQUE распознаётся как constraint error (sqlite3.IntegrityError).
	if err := db.WithTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "INSERT INTO users(name,token,endpoint) VALUES('dup','td','{}')")
		return err
	}); err != nil {
		t.Fatalf("insert dup: %v", err)
	}
	err = db.WithTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "INSERT INTO users(name,token,endpoint) VALUES('dup','td2','{}')")
		return err
	})
	if err == nil || !orbit.IsConstraintError(err) {
		t.Errorf("дубликат name: err = %v, ожидался constraint error", err)
	}
	if orbit.IsConstraintError(errors.New("не constraint")) {
		t.Error("IsConstraintError на посторонней ошибке = true")
	}

	// Повторное открытие той же БД идемпотентно и сохраняет данные.
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db2, err := orbit.OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore повторно: %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	var n int
	if err := db2.ReadTx(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE name='dup'").Scan(&n)
	}); err != nil {
		t.Fatalf("повторное открытие: чтение не удалось: %v", err)
	}
	if n != 1 {
		t.Errorf("после повторного открытия dup = %d, ожидалось 1", n)
	}
	// seed не дублируется.
	n = 0
	if err := db2.ReadTx(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "SELECT count(*) FROM config").Scan(&n)
	}); err != nil {
		t.Fatalf("config count: %v", err)
	}
	if n != 1 {
		t.Errorf("config строк = %d, ожидалась 1", n)
	}
}

// --------------------------------------------------------------------------
// Порт orbit/test_trusted.py (5 тестов)

func TestDashboardAliasAndFreeProfiles(t *testing.T) {
	env := newTrustedEnv(t)
	user := env.user
	second := accountMap()
	second["name"] = "Second"
	if !env.publish([]map[string]any{user, second}, 1) {
		t.Fatal("publish([user, second], 1) = false")
	}

	ref := user["ref"].(string)
	ref2 := second["ref"].(string)
	free := func() map[string]bool { return env.freeRefs() }
	assertFree := func(want ...string) {
		t.Helper()
		got := free()
		if len(got) != len(want) {
			t.Fatalf("свободные профили = %v, ожидалось %v", got, want)
		}
		for _, r := range want {
			if !got[r] {
				t.Fatalf("свободные профили = %v, ожидалось %v", got, want)
			}
		}
	}
	assertFree(ref, ref2)

	// post(name="Другой логин", trusted_ref=ref, data="") → 200
	if err := env.trusted.LinkUser(env.db, 0, "Другой логин", ref, ""); err != nil {
		t.Fatalf("LinkUser: %v", err)
	}
	users := env.users()
	if len(users) != 1 {
		t.Fatalf("users = %d, ожидался 1", len(users))
	}
	info := env.dashboardUser(users[0])
	if info["name"] != "Другой логин" || info["trusted_name"] != "Test" {
		t.Errorf("user info = (name %v, trusted_name %v), ожидалось (Другой логин, Test)", info["name"], info["trusted_name"])
	}
	if info["trusted_ref"] != ref || info["host"] != "home.example.org" {
		t.Errorf("user info = (trusted_ref %v, host %v)", info["trusted_ref"], info["host"])
	}
	if users[0].Endpoint != "{}" {
		t.Errorf("endpoint = %q, ожидалось {}", users[0].Endpoint)
	}
	assertFree(ref2)

	// post(name="Другой логин", trusted_ref=second.ref) → 400 (дубль имени)
	err := env.trusted.LinkUser(env.db, 0, "Другой логин", ref2, "")
	if err == nil {
		t.Fatal("повтор имени: ожидалась ошибка UNIQUE")
	}
	var he *orbit.HTTPError
	if errors.As(err, &he) {
		t.Fatalf("повтор имени: ожидалась ошибка ограничения SQLite, получено %v", err)
	}
	if !orbit.IsConstraintError(err) {
		t.Fatalf("повтор имени: err = %v, ожидался constraint error", err)
	}

	// post(name="Duplicate", trusted_ref=ref) → 409
	assertHTTPError(t, env.trusted.LinkUser(env.db, 0, "Duplicate", ref, ""),
		409, "Для этого профиля уже выпущена подписка")
	// post(name="Unknown", trusted_ref=uuid4().hex) → 404
	assertHTTPError(t, env.trusted.LinkUser(env.db, 0, "Unknown", refHex(), ""),
		404, "Профиль отключён или отсутствует в VLESS Manager")

	// post(name="Другой логин", uid=user.id, trusted_ref=second.ref) → 200
	uid := users[0].ID
	tokenBefore := users[0].Token
	if err := env.trusted.LinkUser(env.db, uid, "Другой логин", ref2, ""); err != nil {
		t.Fatalf("LinkUser(uid, second): %v", err)
	}
	assertFree(ref)
	users = env.users()
	if len(users) != 1 {
		t.Fatalf("users = %d, ожидался 1", len(users))
	}
	if users[0].Token != tokenBefore {
		t.Errorf("токен изменился при смене выхода: %q → %q", tokenBefore, users[0].Token)
	}
	if users[0].Endpoint != "{}" || users[0].Name != "Другой логин" {
		t.Errorf("строка пользователя = %+v", users[0])
	}
	if refs := env.linkRefs(); refs[uid] != ref2 {
		t.Errorf("trusted_links[%d] = %q, ожидалось %q", uid, refs[uid], ref2)
	}
	// Ссылка (по токену) не изменилась — как в Python-тесте.
	if link := env.dashboardUser(users[0])["link"]; link != "http://127.0.0.1:8765/sub/"+tokenBefore {
		t.Errorf("link = %v", link)
	}
}

func TestIssueRotationAndRemoval(t *testing.T) {
	env := newTrustedEnv(t)
	user := env.user
	ref := user["ref"].(string)

	// post(trusted_ref=ref) → 200: пользователь с именем из каталога.
	if err := env.trusted.LinkUser(env.db, 0, "", ref, ""); err != nil {
		t.Fatalf("LinkUser: %v", err)
	}
	// post(name="Alias", trusted_ref=ref) → 409.
	assertHTTPError(t, env.trusted.LinkUser(env.db, 0, "Alias", ref, ""),
		409, "Для этого профиля уже выпущена подписка")

	users := env.users()
	if len(users) != 1 {
		t.Fatalf("users = %d, ожидался 1", len(users))
	}
	u := users[0]
	if u.Name != "Test" || u.Endpoint != "{}" {
		t.Errorf("пользователь = %+v, ожидалось имя Test и endpoint {}", u)
	}

	// Состояние /api не содержит vless:// и UUID домашней ноды.
	info, accounts := env.trusted.Read(env.db)
	links := env.linkRefs()
	assigned := map[string]int{}
	for uid, r := range links {
		assigned[r] = uid
	}
	accountList := []map[string]any{}
	for r, a := range accounts {
		var uid any
		if id, ok := assigned[r]; ok {
			uid = id
		}
		accountList = append(accountList, map[string]any{"ref": r, "name": a.Name, "uid": uid})
	}
	stateJSON, err := json.Marshal(map[string]any{
		"trusted": map[string]any{
			"configured": info.Configured, "issued": info.Issued, "checked": info.Checked,
			"failed": info.Failed, "available": info.Available, "accounts": accountList,
		},
		"users": []map[string]any{env.dashboardUser(u)},
	})
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(stateJSON), "vless://") {
		t.Error("состояние /api содержит vless://")
	}
	homeLink := user["home"].(string)
	homeUUID := strings.Split(homeLink, "@")[0][len("vless://"):]
	if strings.Contains(string(stateJSON), homeUUID) {
		t.Error("состояние /api содержит UUID домашней ноды")
	}

	// Подписка: два профиля из доверенного аккаунта (exit home tls, lte reality).
	acc, err := env.trusted.RequireAccount(env.db, ref)
	if err != nil {
		t.Fatalf("RequireAccount: %v", err)
	}
	profiles := []map[string]any{
		orbit.Build(acc.Home, nil, defaultServices, nil, false, nil, nil),
		orbit.Build(acc.LTE, nil, defaultServices, nil, true, nil, &acc.Home),
	}
	remarks := []string{profiles[0]["remarks"].(string), profiles[1]["remarks"].(string)}
	if !equalStrings(remarks, []string{"Домашний", "Мобильный"}) {
		t.Errorf("remarks = %v", remarks)
	}
	homeNode := vlessOutbound(t, profiles[0])
	lteNode := vlessOutbound(t, profiles[1])
	if sec := homeNode["streamSettings"].(map[string]any)["security"]; sec != "tls" {
		t.Errorf("home security = %v, ожидалось tls", sec)
	}
	if sec := lteNode["streamSettings"].(map[string]any)["security"]; sec != "reality" {
		t.Errorf("lte security = %v, ожидалось reality", sec)
	}
	settings := homeNode["settings"].(map[string]any)
	if _, ok := settings["address"]; !ok {
		t.Error("settings без address (плоский VLESS)")
	}
	if _, ok := settings["vnext"]; ok {
		t.Error("settings содержит vnext")
	}

	// Ротация: новый home при issued+1 → профиль меняется.
	rotated := copyAccount(user)
	rotated["home"] = accountMap()["home"]
	if !env.publish([]map[string]any{rotated}, 1) {
		t.Fatal("publish(ротация, 1) = false")
	}
	acc2, err := env.trusted.RequireAccount(env.db, ref)
	if err != nil {
		t.Fatalf("RequireAccount после ротации: %v", err)
	}
	rotatedProfile := orbit.Build(acc2.Home, nil, defaultServices, nil, false, nil, nil)
	if canonicalJSON(t, rotatedProfile) == canonicalJSON(t, profiles[0]) {
		t.Error("профиль не изменился после ротации home")
	}

	// Удаление: пустой каталог при issued+2 → профиль отключён (404).
	if !env.publish([]map[string]any{}, 2) {
		t.Fatal("publish([], 2) = false")
	}
	_, err = env.trusted.RequireAccount(env.db, ref)
	assertHTTPError(t, err, 404, "Профиль отключён или отсутствует в VLESS Manager")

	// Более старый issued не откатывает снимок.
	if env.publish([]map[string]any{user}, 0) {
		t.Error("publish со старым issued вернул true")
	}
	_, err = env.trusted.RequireAccount(env.db, ref)
	assertHTTPError(t, err, 404, "Профиль отключён или отсутствует в VLESS Manager")
}

func TestFallbackExpiryAndLegacy(t *testing.T) {
	env := newTrustedEnv(t)
	ref := env.user["ref"].(string)
	homeLink := env.user["home"].(string)

	// post(name="test") → подбор аккаунта по имени (casefold, как в Python).
	if err := env.trusted.LinkUser(env.db, 0, "test", "", ""); err != nil {
		t.Fatalf("LinkUser(test): %v", err)
	}
	users := env.users()
	if len(users) != 1 {
		t.Fatalf("users = %d, ожидался 1", len(users))
	}
	u := users[0]
	if u.Name != "test" || u.Endpoint != "{}" {
		t.Errorf("пользователь = %+v", u)
	}
	if got := env.linkRefs()[u.ID]; got != ref {
		t.Errorf("trusted_links = %q, ожидалось %q", got, ref)
	}
	if info := env.dashboardUser(u); info["trusted_name"] != "Test" || info["trusted_ref"] != ref {
		t.Errorf("user info = %v", info)
	}

	// post(name="Manual", data=home) → ручной профиль без привязки к каталогу.
	if err := env.trusted.LinkUser(env.db, 0, "Manual", "", homeLink); err != nil {
		t.Fatalf("LinkUser(Manual): %v", err)
	}
	users = env.users()
	if len(users) != 2 {
		t.Fatalf("users = %d, ожидалось 2", len(users))
	}
	legacy := users[1]
	wantNode, err := orbit.ParseVLESS(homeLink)
	if err != nil {
		t.Fatalf("ParseVLESS(home): %v", err)
	}
	var legacyNode map[string]any
	if err := json.Unmarshal([]byte(legacy.Endpoint), &legacyNode); err != nil {
		t.Fatalf("endpoint ручного профиля не JSON: %v", err)
	}
	if canonicalJSON(t, legacyNode) != canonicalJSON(t, wantNode) {
		t.Errorf("endpoint ручного профиля = %s, ожидалось %s", legacy.Endpoint, canonicalJSON(t, wantNode))
	}
	if _, ok := env.linkRefs()[legacy.ID]; ok {
		t.Error("ручной профиль не должен иметь trusted_links")
	}

	// Битый ответ каталога: refresh false, снимок и пользователи сохраняются.
	env.server.set([]byte("untrusted content"))
	if env.trusted.Refresh(env.db) {
		t.Error("Refresh(битый ответ) = true")
	}
	info, accounts := env.trusted.Read(env.db)
	if !info.Available {
		t.Errorf("старый снимок должен оставаться доступным: %+v", info)
	}
	if !info.Failed {
		t.Error("failed должен стать true после неудачного обновления")
	}
	if len(accounts) != 1 {
		t.Errorf("accounts = %d, ожидался 1", len(accounts))
	}
	if info.Issued == nil || *info.Issued != env.issued {
		t.Errorf("issued = %v, ожидалось %d", info.Issued, env.issued)
	}
	if _, err := env.trusted.RequireAccount(env.db, ref); err != nil {
		t.Fatalf("RequireAccount до истечения TTL: %v", err)
	}

	// +3600 с: TTL каталога (1800 с) истёк, linked-профиль → 503, legacy работает.
	env.clock.advance(3600 * time.Second)
	info, _ = env.trusted.Read(env.db)
	if info.Available || !info.Failed {
		t.Errorf("истёкший каталог: available=%v failed=%v, ожидалось false/true", info.Available, info.Failed)
	}
	_, err = env.trusted.RequireAccount(env.db, ref)
	assertHTTPError(t, err, 503, "Каталог VPN недоступен. Обновите его и повторите попытку.")
	users = env.users()
	legacy = users[1]
	legacyOrbit := nodeFromJSON(t, legacy.Endpoint)
	if mobile := orbit.Build(legacyOrbit, nil, defaultServices, nil, true, nil, nil); mobile["remarks"] != "Мобильный" {
		t.Errorf("legacy-профиль не собирается: remarks = %v", mobile["remarks"])
	}

	// Время вернулось — каталог снова доступен.
	env.clock.set(time.Unix(env.issued+25, 0).UTC())
	if info, _ := env.trusted.Read(env.db); !info.Available {
		t.Errorf("каталог не ожил после возврата времени: %+v", info)
	}

	// remove-user: каскад снимает trusted_links, затем name-only снова работает.
	if err := env.execErr("DELETE FROM users WHERE id=?", u.ID); err != nil {
		t.Fatalf("remove-user: %v", err)
	}
	if _, ok := env.linkRefs()[u.ID]; ok {
		t.Error("trusted_links не удалён каскадом")
	}
	if err := env.trusted.LinkUser(env.db, 0, "Test", "", ""); err != nil {
		t.Fatalf("LinkUser(Test) после удаления: %v", err)
	}
	users = env.users()
	if len(users) != 2 {
		t.Fatalf("users = %d, ожидалось 2", len(users))
	}
	created := users[1]
	if created.Name != "Test" || env.linkRefs()[created.ID] != ref {
		t.Errorf("созданный пользователь = %+v, links = %v", created, env.linkRefs())
	}
}

// TestNetworkBoundary — HTTP-граница сети (middleware local() в app.py:
// при заданном ORBIT_CATALOG_URL запросы не с localhost/172.30.0.1 → 403 для
// всего кроме /sub/) проверяется на уровне HTTP в Task 23 (app_test.go).
// Здесь пиним условие, которым она включается: TrustedInfo.Configured.
func TestNetworkBoundary(t *testing.T) {
	env := newTrustedEnv(t)
	info, accounts := env.trusted.Read(env.db)
	if !info.Configured {
		t.Error("Configured = false при заданном URL")
	}
	if !info.Available || len(accounts) == 0 {
		t.Errorf("снимок каталога недоступен: %+v", info)
	}
	// Без URL (локальный режим, как в TestClient-тесте с пустым trusted.URL)
	// граница выключена; read() возвращает пустой каталог, но метаданные строки.
	local := orbit.NewTrusted(orbit.TrustedConfig{URL: "", KeyPath: env.keyPath, Now: env.clock.Now})
	localInfo, localAccounts := local.Read(env.db)
	if localInfo.Configured {
		t.Error("Configured = true при пустом URL")
	}
	if localInfo.Available || len(localAccounts) != 0 {
		t.Errorf("без URL read() должен возвращать available=false и пустой каталог: %+v, %d", localInfo, len(localAccounts))
	}
	if localInfo.Issued == nil || *localInfo.Issued != env.issued {
		t.Errorf("issued без URL = %v, ожидалось %d", localInfo.Issued, env.issued)
	}
}

func TestMobileWSUSesTrustedTLS(t *testing.T) {
	env := newTrustedEnv(t)

	// post(name="Test") → привязка к профилю каталога по имени.
	if err := env.trusted.LinkUser(env.db, 0, "Test", "", ""); err != nil {
		t.Fatalf("LinkUser(Test): %v", err)
	}
	users := env.users()
	if len(users) != 1 {
		t.Fatalf("users = %d, ожидался 1", len(users))
	}
	u := users[0]
	ref := env.linkRefs()[u.ID]
	if ref != env.user["ref"].(string) {
		t.Fatalf("trusted_links = %q", ref)
	}

	// post(action="provider", name="relay", mode="lte", data=relay): ws-нода
	relayLink := strings.Replace(env.user["home"].(string), "type=tcp", "type=ws", 1)
	nodes, skipped, err := orbit.Feed(relayLink, "lte")
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("skipped = %d, ожидалось 0", skipped)
	}
	nodesJSON, err := json.Marshal(nodes)
	if err != nil {
		t.Fatalf("marshal nodes: %v", err)
	}
	env.exec(`INSERT INTO providers(name,priority,limit_gb,source,mode,nodes,checked,skipped) VALUES(?,?,?,?,?,?,?,?)`,
		"relay", 1, 0.0, "", "lte", string(nodesJSON), env.clock.Now().Unix(), skipped)

	// Снимок как в app.py: providers ORDER BY priority,id; usage; users count.
	var providers []orbit.Provider
	if err := env.db.ReadTx(context.Background(), func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(context.Background(), "SELECT id,priority,limit_gb,nodes FROM providers ORDER BY priority,id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p orbit.Provider
			var limit float64
			var nodesText string
			if err := rows.Scan(&p.ID, &p.Priority, &limit, &nodesText); err != nil {
				return err
			}
			p.LimitGB = limit
			if err := json.Unmarshal([]byte(nodesText), &p.Nodes); err != nil {
				return err
			}
			providers = append(providers, p)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("providers: %v", err)
	}
	pools := orbit.Eligible(providers, map[[2]int]float64{}, len(users), u.ID, "lte")
	if len(pools) != 1 || pools[0].ProviderID != 1 {
		t.Fatalf("pools = %+v, ожидался 1 пул провайдера relay", pools)
	}

	acc, err := env.trusted.RequireAccount(env.db, ref)
	if err != nil {
		t.Fatalf("RequireAccount: %v", err)
	}
	// profiles() для lte: exit — доверенный lte (reality), ws_exit — его home (tls).
	mobile := orbit.Build(acc.LTE, pools, defaultServices, nil, true, nil, &acc.Home)
	out := map[string]map[string]any{}
	for _, item := range mobile["outbounds"].([]any) {
		o := item.(map[string]any)
		if tag, ok := o["tag"].(string); ok {
			out[tag] = o
		}
	}
	security := func(tag string) string {
		t.Helper()
		o, ok := out[tag]
		if !ok {
			t.Fatalf("нет outbound %q", tag)
		}
		ss, _ := o["streamSettings"].(map[string]any)
		sec, _ := ss["security"].(string)
		return sec
	}
	if got := security("via-0-0"); got != "reality" {
		t.Errorf("via-0-0 security = %q, ожидалось reality", got)
	}
	if got := security("via-1-0"); got != "tls" {
		t.Errorf("via-1-0 security = %q, ожидалось tls", got)
	}
	sock, _ := out["via-1-0"]["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
	if sock["dialerProxy"] != "entry-via-1-0" {
		t.Errorf("via-1-0 sockopt.dialerProxy = %v, ожидалось entry-via-1-0", sock["dialerProxy"])
	}
	settings10, _ := out["via-1-0"]["settings"].(map[string]any)
	id, _ := settings10["id"].(string)
	if id == "" || !strings.Contains(env.user["home"].(string), id) {
		t.Errorf("via-1-0 settings.id = %q, ожидался UUID домашнего профиля каталога", id)
	}
}
