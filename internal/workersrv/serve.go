// Package workersrv — общий каркас запуска маленьких воркеров: порт, healthcheck,
// корректная остановка и чтение env-дефолтов.
//
// ЗАЧЕМ. У mediaworker и trainer одинаковые требования к запуску (loopback,
// HEALTHCHECK без curl, отмена незавершённых заданий при SIGTERM). Копировать
// 40 строк в два main — значит однажды починить остановку только в одном.
package workersrv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

// Serve запускает srv и корректно останавливает его по SIGINT/SIGTERM.
func Serve(srv *http.Server, verbose bool) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if verbose {
		fmt.Printf("listening on %s\n", srv.Addr)
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
		os.Exit(1)
	}
}

// HealthCheck — one-shot проверка собственного /health для HEALTHCHECK в
// Dockerfile: в минимальном образе нет curl, а тащить его ради одной строки
// незачем.
func HealthCheck(port int) {
	client := &http.Client{Timeout: 5 * time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck failed: HTTP %d from %s\n", resp.StatusCode, url)
		os.Exit(1)
	}
}

// EnvStr — значение env или def (пустая строка считается «не задано»).
func EnvStr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// EnvInt — целое из env или def; мусор молча игнорируется (дефолт безопаснее
// падения контейнера из-за опечатки в .env).
func EnvInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
