package types

// train_policy_test.go — R-Train (2026-11-27): правила VRAM-гейта тренера.
//
// ЗАЧЕМ. Гейт решает, начинать ли многочасовой прогон, и по умолчанию он МЯГКИЙ:
// «не знаю чисел» разрешает работу. Это осознанное правило (иначе костяк без
// карты перестал бы работать), но именно поэтому его нельзя оставлять без
// тестов: одна правка условия — и либо строгий режим перестанет отказывать,
// либо мягкий начнёт запрещать всё.
import "testing"

func TestDecideTrainVRAM_SoftByDefault(t *testing.T) {
	// Нет чисел — разрешаем. Это не «дыра»: без потребности и без измерения
	// гейт не может сказать ничего осмысленного.
	v := DecideTrainVRAM(false, false, 0, 0, false, 0, "unknown")
	if !v.Allowed || v.ReasonCode != TrainGateOK {
		t.Fatalf("нет чисел в мягком режиме: allowed=%v code=%s", v.Allowed, v.ReasonCode)
	}
	if v.HeadroomMB != TrainDefaultHeadroomMB {
		t.Fatalf("HeadroomMB = %d, want %d (умолчание)", v.HeadroomMB, TrainDefaultHeadroomMB)
	}
}

func TestDecideTrainVRAM_Insufficient(t *testing.T) {
	// 6000 + 1024 > 7000 — не влезает.
	v := DecideTrainVRAM(false, false, 6000, 1024, true, 7000, "nvidia_smi")
	if v.Allowed {
		t.Fatal("7000 МБ свободно при потребности 6000+1024 — обязан отказать")
	}
	if v.ReasonCode != TrainGateInsufficientVRAM {
		t.Fatalf("code = %s, want %s", v.ReasonCode, TrainGateInsufficientVRAM)
	}
	if v.Hint == "" || v.Message == "" {
		t.Fatal("отказ без hint/message: оператор не узнает следующий шаг")
	}
	if v.RequiredMB != 6000 || v.FreeMB != 7000 || v.HeadroomMB != 1024 {
		t.Fatalf("числа в отказе потеряны: %+v", v)
	}
}

func TestDecideTrainVRAM_Fits(t *testing.T) {
	// Ровно в притирку: 6000+1024 <= 7024 — разрешаем (граница включительна).
	v := DecideTrainVRAM(false, false, 6000, 1024, true, 7024, "nvidia_smi")
	if !v.Allowed || v.ReasonCode != TrainGateOK {
		t.Fatalf("ровно влезает: allowed=%v code=%s", v.Allowed, v.ReasonCode)
	}
}

func TestDecideTrainVRAM_StrictRefusesUnknown(t *testing.T) {
	// Потребность есть, карту измерить не удалось → строгий режим отказывает.
	v := DecideTrainVRAM(false, true, 6000, 1024, false, 0, "unknown")
	if v.Allowed || v.ReasonCode != TrainGateUnknownFree {
		t.Fatalf("строгий режим без измерения: allowed=%v code=%s", v.Allowed, v.ReasonCode)
	}

	// Потребность не задана → отдельный код, чтобы оператор правил нужное поле.
	v = DecideTrainVRAM(false, true, 0, 1024, true, 8000, "nvidia_smi")
	if v.Allowed || v.ReasonCode != TrainGateUnknownEstimate {
		t.Fatalf("строгий режим без потребности: allowed=%v code=%s", v.Allowed, v.ReasonCode)
	}
}

func TestDecideTrainVRAM_GateDisabled(t *testing.T) {
	// Гейт выключен оператором: даже явная нехватка не блокирует — но код
	// говорит, почему решения не было.
	v := DecideTrainVRAM(true, true, 6000, 1024, true, 100, "nvidia_smi")
	if !v.Allowed || v.ReasonCode != TrainGateDisabled {
		t.Fatalf("gateDisabled: allowed=%v code=%s", v.Allowed, v.ReasonCode)
	}
}
