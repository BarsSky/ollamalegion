// registration.go — саморегистрация unimateworker в балансере (R903).
//
// Тот же протокол, что у mediaworker/trainer: POST /api/v1/backends с типом
// unimate и своим портом unimatePort, метка auto-registered (по ней балансер
// разрешает идемпотентную перерегистрацию). Повторы закрывают гонку «воркер
// стартовал раньше балансера»; живость дальше проверяет /health.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
)

type registerConfig struct {
	BalancerURL   string
	Token         string
	BackendID     string
	AdvertiseHost string
	Port          int
	Disable       bool
}

// registerOnce отправляет POST /api/v1/backends. done=true — повторять не надо
// (201/200/409).
func registerOnce(ctx context.Context, cfg registerConfig) (bool, error) {
	payload := map[string]any{
		"id":          cfg.BackendID,
		"name":        "unimateworker",
		"host":        cfg.AdvertiseHost,
		"unimatePort": cfg.Port,
		"backendType": "unimate",
		"apiStyle":    "openai-compatible",
		"labels":      []string{"auto-registered"},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BalancerURL+"/api/v1/backends", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Token != "" {
		req.Header.Set("X-API-Token", cfg.Token)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusOK, http.StatusConflict:
		return true, nil
	default:
		return false, fmt.Errorf("балансер ответил HTTP %d", resp.StatusCode)
	}
}

// startRegistration — фоновые попытки (до 12 раз по 5 с).
func startRegistration(ctx context.Context, cfg registerConfig) {
	if cfg.Disable || cfg.BalancerURL == "" || cfg.BackendID == "" || cfg.AdvertiseHost == "" {
		if cfg.BalancerURL != "" && !cfg.Disable {
			fmt.Fprintln(os.Stderr, "WARN: саморегистрация unimateworker пропущена (нет UNIMATE_BACKEND_ID/UNIMATE_ADVERTISE_HOST)")
		}
		return
	}
	go func() {
		for attempt := 1; attempt <= 12; attempt++ {
			done, err := registerOnce(ctx, cfg)
			if done {
				fmt.Printf("unimateworker: зарегистрирован в балансере как %s (%s:%d)\n",
					cfg.BackendID, cfg.AdvertiseHost, cfg.Port)
				return
			}
			if attempt < 12 {
				fmt.Fprintf(os.Stderr, "unimateworker: регистрация, попытка %d/12: %v\n", attempt, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		fmt.Fprintln(os.Stderr, "WARN: не удалось зарегистрироваться в балансере за 12 попыток — бэкенд можно добавить вручную")
	}()
}
