// registration.go — саморегистрация тренажёра в балансере.
//
// ЗАЧЕМ. До R853 тренажёр был «одной ручкой на адрес»: балансер знал только
// TRAINER_URL и не видел его как бэкенд. Следствия: тренажёр нельзя было
// выбрать на странице «Обучение», его не было в «Кластере», а на стенде с
// несколькими тренажёрами (разные карты/очереди) задание всегда уходило на
// один адрес. Протокол тот же, что у sdworker/mediaworker: POST
// /api/v1/backends с типом trainer и своим портом, метка auto-registered — по
// ней балансер разрешает идемпотентную перерегистрацию после пересоздания
// контейнера.
//
// ПОЧЕМУ ОДИН РАЗ С ПОВТОРАМИ, А НЕ HEARTBEAT. Heartbeat нужен для метрик
// агента; у тренажёра агента нет, а живость балансер определяет health-check'ом
// (/health на trainerPort, он без токена). Повторы закрывают гонку «тренажёр
// стартовал раньше балансера» — типичный случай в compose.
//
// ПОЧЕМУ НЕ АВТОРИТЕТ. Регистрация только СОЗДАЁТ/ОБНОВЛЯЕТ запись: выбор
// бэкенда и проксирование задания по-прежнему делает балансер (см.
// internal/balancer/train_router.go и internal/api/handlers_train.go).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"ollama-loadbalancer/internal/workersrv"
)

// trainerRegisterConfig — параметры саморегистрации.
// Пустой BalancerURL = выключено (стенд, где балансер поднимают позже вручную).
type trainerRegisterConfig struct {
	BalancerURL   string
	Token         string
	BackendID     string
	AdvertiseHost string
	Port          int
	Disable       bool
}

// trainerBackendID — id записи по умолчанию.
//
// В compose сервис называется trainer, и id=trainer — то, что оператор ожидает
// увидеть в панели. Суффикс хоста намеренно НЕ добавляется: контейнер один, а
// «trainer-<случайный hostname контейнера>» менялся бы при каждом пересоздании,
// оставляя в балансере мусорные записи. Второй тренажёр на стенде задаётся
// явно: TRAINER_BACKEND_ID=trainer-2.
func trainerBackendID() string {
	return "trainer"
}

// trainerRegisterOnce отправляет POST /api/v1/backends. Возвращает (готово, ошибка):
// готово=true означает, что повторять не нужно (201/200/409 — запись есть).
func trainerRegisterOnce(ctx context.Context, cfg trainerRegisterConfig) (bool, error) {
	payload := map[string]interface{}{
		"id":          cfg.BackendID,
		"name":        "trainer",
		"host":        cfg.AdvertiseHost,
		"trainerPort": cfg.Port,
		"backendType": "trainer",
		// Контроль-плоскость не говорит на Ollama-нативном API; стиль нужен для
		// полноты записи (EffectiveAPIStyle), текстовый прокси её не использует.
		"apiStyle": "openai-compatible",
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
		// Запись уже есть (например, пересоздана оператором/агентом). Это не
		// ошибка: health-check всё равно опросит наш порт. Повторять бессмысленно.
		return true, nil
	default:
		return false, fmt.Errorf("балансер ответил HTTP %d", resp.StatusCode)
	}
}

// startTrainerRegistration — фоновые попытки зарегистрироваться (до 12 раз по 5 с).
// Останавливается после успеха или по исчерпании попыток.
func startTrainerRegistration(ctx context.Context, cfg trainerRegisterConfig) {
	if cfg.Disable || cfg.BalancerURL == "" || cfg.BackendID == "" || cfg.AdvertiseHost == "" {
		if cfg.BalancerURL != "" && !cfg.Disable {
			fmt.Fprintln(os.Stderr, "WARN: саморегистрация тренажёра пропущена (нет TRAINER_BACKEND_ID/TRAINER_ADVERTISE_HOST)")
		}
		return
	}
	go func() {
		for attempt := 1; attempt <= 12; attempt++ {
			done, err := trainerRegisterOnce(ctx, cfg)
			if done {
				fmt.Printf("trainer: зарегистрирован в балансере как %s (%s:%d)\n",
					cfg.BackendID, cfg.AdvertiseHost, cfg.Port)
				return
			}
			if attempt < 12 {
				fmt.Fprintf(os.Stderr, "trainer: регистрация, попытка %d/12: %v\n", attempt, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		fmt.Fprintln(os.Stderr, "WARN: тренажёр не зарегистрировался в балансере за 12 попыток — бэкенд можно добавить вручную")
	}()
}

// trainerRegisterConfigFromEnv собирает параметры саморегистрации из окружения.
// Отдельная функция — чтобы main не разрастался env-разбором (и чтобы e2e-стенд
// мог задать всё одной строкой в .env).
func trainerRegisterConfigFromEnv(port int, trainerToken string) trainerRegisterConfig {
	// Токен балансера — не токен тренажёра: в bundled-стеке они совпадают
	// (CPPWORKER_API_TOKEN), но порядок явный.
	token := workersrv.EnvStr("TRAINER_BALANCER_TOKEN", "")
	if token == "" {
		token = workersrv.EnvStr("CPPWORKER_API_TOKEN", "")
	}
	if token == "" {
		token = trainerToken
	}
	return trainerRegisterConfig{
		BalancerURL:   workersrv.EnvStr("TRAINER_BALANCER_URL", ""),
		Token:         token,
		BackendID:     workersrv.EnvStr("TRAINER_BACKEND_ID", trainerBackendID()),
		AdvertiseHost: workersrv.EnvStr("TRAINER_ADVERTISE_HOST", ""),
		Port:          port,
		Disable:       workersrv.EnvStr("TRAINER_REGISTER_DISABLE", "false") == "true",
	}
}
