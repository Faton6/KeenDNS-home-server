package runx

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExecExitAndStreams(t *testing.T) {
	code, out, errOut := Exec().Run(context.Background(), 5*time.Second, "sh", "-c", "printf out; printf err >&2; exit 3")
	if code != 3 || out != "out" || errOut != "err" {
		t.Fatalf("Run = (%d, %q, %q), ожидалось (3, \"out\", \"err\")", code, out, errOut)
	}
}

func TestExecSuccessUTF8(t *testing.T) {
	code, out, errOut := Exec().Run(context.Background(), 5*time.Second, "sh", "-c", "printf привет")
	if code != 0 || out != "привет" || errOut != "" {
		t.Fatalf("Run = (%d, %q, %q)", code, out, errOut)
	}
}

func TestExecTimeout(t *testing.T) {
	started := time.Now()
	code, out, errOut := Exec().Run(context.Background(), 100*time.Millisecond, "sleep", "5")
	if code != 1 || out != "" || errOut != "TimeoutExpired" {
		t.Fatalf("Run = (%d, %q, %q), ожидалось (1, \"\", \"TimeoutExpired\")", code, out, errOut)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("таймаут сработал слишком поздно: %v", elapsed)
	}
}

func TestExecNotFound(t *testing.T) {
	code, out, errOut := Exec().Run(context.Background(), 5*time.Second, "no-such-command-t25")
	if code != 1 || out != "" || errOut != "FileNotFoundError" {
		t.Fatalf("Run = (%d, %q, %q), ожидалось (1, \"\", \"FileNotFoundError\")", code, out, errOut)
	}
}

func TestExecPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-exec")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	code, out, errOut := Exec().Run(context.Background(), 5*time.Second, path)
	if code != 1 || out != "" || errOut != "PermissionError" {
		t.Fatalf("Run = (%d, %q, %q), ожидалось (1, \"\", \"PermissionError\")", code, out, errOut)
	}
}
