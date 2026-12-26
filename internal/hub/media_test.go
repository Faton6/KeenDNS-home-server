package hub

// Тесты потокового скачивания оригинала (fetchOriginal): таймаут чтения —
// простой между порциями (как timeout=100 в requests(..., stream=True)), а не
// общий дедлайн на весь запрос.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFetchOriginalReadTimeout(t *testing.T) {
	ctx := context.Background()

	t.Run("stall", func(t *testing.T) {
		oldTimeout := mediaReadTimeout
		mediaReadTimeout = 100 * time.Millisecond
		t.Cleanup(func() { mediaReadTimeout = oldTimeout })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("first "))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-time.After(350 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte("second"))
		}))
		t.Cleanup(srv.Close)

		f := genFixture(t, genEnv(map[string]string{"IMMICH_KEY": "example"}),
			map[string]string{"immich": srv.URL})
		dst := filepath.Join(t.TempDir(), "original")
		err := f.app.fetchOriginal(ctx, item{"id": "slow"}, dst)
		if err == nil {
			t.Fatal("fetchOriginal завершился успешно, ожидался ReadTimeout")
		}
		if name := pythonErrorName(err); name != "ReadTimeout" {
			t.Fatalf("ошибка = %v (%s), ожидался ReadTimeout", err, name)
		}
		if !isTimeoutError(err) {
			t.Errorf("isTimeoutError(%v) = false", err)
		}
	})

	t.Run("long stream with short gaps", func(t *testing.T) {
		oldTimeout := mediaReadTimeout
		idle := 100 * time.Millisecond
		mediaReadTimeout = idle
		t.Cleanup(func() { mediaReadTimeout = oldTimeout })

		const chunks = 6
		chunk := []byte("0123456789")
		// 6 порций с паузами по 30 мс: каждый промежуток < idle,
		// но суммарно ~180 мс > idle.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			for i := 0; i < chunks; i++ {
				_, _ = w.Write(chunk)
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(30 * time.Millisecond)
			}
		}))
		t.Cleanup(srv.Close)

		f := genFixture(t, genEnv(map[string]string{"IMMICH_KEY": "example"}),
			map[string]string{"immich": srv.URL})
		dst := filepath.Join(t.TempDir(), "original")
		start := time.Now()
		err := f.app.fetchOriginal(ctx, item{"id": "stream"}, dst)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("fetchOriginal: %v (за %s, idle %s)", err, elapsed, idle)
		}
		if elapsed <= idle {
			t.Fatalf("загрузка уложилась в %s (idle %s) — тест не превысил таймаут простоя", elapsed, idle)
		}
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("чтение файла: %v", err)
		}
		if want := bytes.Repeat(chunk, chunks); !bytes.Equal(got, want) {
			t.Errorf("содержимое = %q, ожидалось %q", got, want)
		}
	})
}
