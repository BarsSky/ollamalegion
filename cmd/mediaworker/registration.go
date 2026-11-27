// registration.go — саморегистрация медиа-воркера в балансере.
//
// ЗАЧЕМ. Без неё бэкенд приходится добавлять руками (curl/WebUI), и «поднял
// контейнер — оно работает» не выполняется. Тот же протокол, что у sdworker и
// cppworker: POST /api/v1/backends с типом media_gen и своим портом, метка
// auto-registered (по ней балансер разрешает идемпотентную перерегистрацию).
//
// ПОЧЕМУ ОДИН РАЗ С ПОВТОРАМИ, А НЕ HEARTBEAT. Heartbeat нужен для метрик
// агента; у медиа-воркера агента нет, а живость балансер определяет
// health-check'ом (/health на mediaPort). Повторные попытки закрывают гонку
// «воркер стартовал раньше балансера» — типичный случай в compose.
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

// registerConfig — параметры саморегистрации. Пустой BalancerURL = выключено.
type registerConfig struct {
	BalancerURL   string
	Token         string
	BackendID     string
	AdvertiseHost string
	Port          int
	Disable       bool
}

// registerOnce отправляет POST /api/v1/backends. Возвращает (готово, ошибка):
// готово=true означает, что повторять не нужно (201/200/409 — запись есть).
func registerOnce(ctx context.Context, cfg registerConfig) (bool, error) {
	payload := map[string]interface{}{
		"id":          cfg.BackendID,
		"name":        "mediaworker",
		"host":        cfg.AdvertiseHost,
		"mediaPort":   cfg.Port,
		"backendType": "media_gen",
		"apiStyle":    "openai-compatible",
		// Метка auto-registered — контракт с балансером (R70/R-Image): по ней
		// разрешена идемпотентная перерегистрация с изменившимся адресом, но
		// запрещена перезапись ручной записи оператора.
		"labels": []string{"auto-registered"},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	url := cfg.BalancerURL + "/api/v1/backends"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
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
	case http.StatusCreated, http.StatusOK:
		return true, nil
	case http.StatusConflict:
		// Запись уже есть (например, после рестарта балансера она пересоздана
		// агентом/оператором). Это не ошибка: health-check всё равно опросит
		// наш порт. Повторять бессмысленно.
		return true, nil
	default:
		return false, fmt.Errorf("балансер ответил HTTP %d", resp.StatusCode)
	}
}

// startRegistration — фоновые попытки зарегистрироваться (до 12 раз по 5 с).
// Останавливается по ctx (SIGTERM) или после успеха.
func startRegistration(ctx context.Context, cfg registerConfig) {
	if cfg.Disable || cfg.BalancerURL == "" || cfg.BackendID == "" || cfg.AdvertiseHost == "" {
		if cfg.BalancerURL != "" && !cfg.Disable {
			fmt.Fprintln(os.Stderr, "WARN: саморегистрация mediaworker пропущена (нет MEDIA_BACKEND_ID/MEDIA_ADVERTISE_HOST)")
		}
		return
	}
	go func() {
		for attempt := 1; attempt <= 12; attempt++ {
			// Первая попытка — сразу (в compose балансер обычно уже поднят:
			// mediaworker зависит от него), дальше пауза 5 с.
			done, err := registerOnce(ctx, cfg)
			if done {
				fmt.Printf("mediaworker: зарегистрирован в балансере как %s (%s:%d)\n",
					cfg.BackendID, cfg.AdvertiseHost, cfg.Port)
				return
			}
			if attempt < 12 {
				fmt.Fprintf(os.Stderr, "mediaworker: регистрация, попытка %d/12: %v\n", attempt, err)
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
