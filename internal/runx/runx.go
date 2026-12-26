// Package runx — общий запуск внешних команд для сервисов AI Home Lab
// (lab-bridge, home-catalog): порт run(args, timeout=10) из Python —
// захват stdout/stderr, таймаут, ошибки запуска и таймаута как exit 1 со
// stderr = именем исключения Python.
package runx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// Runner — запуск внешней команды с таймаутом. exit — код возврата (как
// returncode в subprocess.run), stdout/stderr — захваченный вывод. Ошибка
// запуска или таймаут: exit 1, пустой stdout, stderr = имя ошибки Python:
// "FileNotFoundError", "PermissionError", "TimeoutExpired", "OSError".
type Runner interface {
	Run(ctx context.Context, timeout time.Duration, name string, args ...string) (exit int, stdout, stderr string)
}

// Exec возвращает Runner поверх os/exec (аналог subprocess.run).
func Exec() Runner { return execRunner{} }

type execRunner struct{}

func (execRunner) Run(ctx context.Context, timeout time.Duration, name string, args ...string) (int, string, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(runCtx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return 1, "", startErrorName(err)
	}
	waitErr := cmd.Wait()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return 1, "", "TimeoutExpired"
	}
	if ctx.Err() != nil {
		// Родительский контекст отменён (в Python аналога нет).
		return 1, "", "Canceled"
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return exitErr.ExitCode(), stdout.String(), stderr.String()
		}
		return 1, "", startErrorName(waitErr)
	}
	return 0, stdout.String(), stderr.String()
}

// startErrorName — имя исключения Python, которое поднял бы subprocess.run
// при ошибке запуска: FileNotFoundError / PermissionError / OSError.
func startErrorName(err error) string {
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return "FileNotFoundError"
	case errors.Is(err, os.ErrPermission):
		return "PermissionError"
	default:
		return "OSError"
	}
}
