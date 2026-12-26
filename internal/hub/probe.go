package hub

// probe.go — health-probe домашних сервисов (hub/server.py::probe) и его
// 60-секундный цикл (threading.Thread(target=j.loop, args=(probe, 60))).

import (
	"context"
	"time"
)

// probeOnce — один шаг probe(): для каждого адреса из homes() с непустым URL
// проверяет home(name, url) и пишет checks[name] = (статус == "Доступно").
// Пустой URL пропускается, прежняя запись не удаляется — как в Python.
// state() отдаёт копию checks как health (healthChecks()).
func (a *App) probeOnce(ctx context.Context) {
	homes := a.homes()
	for _, name := range homeOrder {
		rawurl := homes[name]
		if rawurl == "" {
			continue
		}
		ok := a.home(ctx, name, rawurl) == "Доступно"
		a.srv.mu.Lock()
		a.srv.checks[name] = ok
		a.srv.mu.Unlock()
	}
}

// StartProbe — фоновый поток probe: первый шаг сразу, затем каждые 60 с до
// отмены ctx (как j.loop(probe, 60) в hub/server.py::__main__).
func (a *App) StartProbe(ctx context.Context) {
	go a.loop(ctx, 60*time.Second, func(ctx context.Context) error {
		a.probeOnce(ctx)
		return nil
	})
}
