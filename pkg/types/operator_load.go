// operator_load.go — R1115 A+: operator-only загрузочные возможности MoE/MTP.
//
// ВАЖНО: этот блок НЕ входит в LlamaAdvanced и НЕ извлекается из inference-тела
// (request_load_params.go читает LlamaAdvanced через reflection). Поля задаёт
// только оператор: профиль модели или явный административный load/reload.
// Клиентский inference-запрос не может включить MoE/MTP-политику.
//
// nil-указатель = «не задано/наследовать»; явный 0/false — осмысленное
// значение. Значения проверяются здесь и повторно на воркере; неизвестная
// модель/сборка должна давать явный отказ, а не молчаливый fallback.
package types

import "fmt"

// LoadCapabilities — R1115 A+: что реально доступно для модели на этом
// воркере. Это capability, а не запрос: MTP пока false, пока helper не
// реализован; MoECache/NCPUMoe зависят от feature gate и наличия экспертов.
type LoadCapabilities struct {
	Reason     string `json:"reason,omitempty"`
	Source     string `json:"source,omitempty"`
	Mode       string `json:"mode,omitempty"`
	MoE        bool   `json:"moe"`
	MoECache   bool   `json:"moeCache"`
	NCPUMoe    bool   `json:"nCpuMoe"`
	MTPModel   bool   `json:"mtpModel"`
	MTPFeature bool   `json:"mtpFeature"`
	MTP        bool   `json:"mtp"`
}

type OperatorLoadOptions struct {
	// MoECacheMib — размер GPU-кэша экспертов MoE в MiB (0 = выключен).
	MoECacheMib *int `json:"moeCacheMib,omitempty"`
	// MoECacheCPUShare — доля промахов кэша, считаемая CPU (0..1), только при
	// включённом MoECacheMib.
	MoECacheCPUShare *float64 `json:"moeCacheCpuShare,omitempty"`
	// NCPUMoe — число первых слоёв, чьи эксперты MoE остаются в CPU. Это
	// first-class политика: воркер компилирует её в tensor buft overrides.
	NCPUMoe *int `json:"nCpuMoe,omitempty"`
	// MTP — явное включение MTP/draft-MTP; дополнительно требуется capability
	// модели/сборки и feature gate воркера. Default off.
	MTP *bool `json:"mtp,omitempty"`
}

func (o *OperatorLoadOptions) IsZero() bool {
	if o == nil {
		return true
	}
	return o.MoECacheMib == nil && o.MoECacheCPUShare == nil &&
		o.NCPUMoe == nil && o.MTP == nil
}

func (o *OperatorLoadOptions) Clone() *OperatorLoadOptions {
	if o == nil {
		return nil
	}
	out := &OperatorLoadOptions{}
	if o.MoECacheMib != nil {
		v := *o.MoECacheMib
		out.MoECacheMib = &v
	}
	if o.MoECacheCPUShare != nil {
		v := *o.MoECacheCPUShare
		out.MoECacheCPUShare = &v
	}
	if o.NCPUMoe != nil {
		v := *o.NCPUMoe
		out.NCPUMoe = &v
	}
	if o.MTP != nil {
		v := *o.MTP
		out.MTP = &v
	}
	return out
}

// MergeOperatorLoad — field-wise merge: каждый непустой указатель override
// побеждает. Явные 0/false сохраняются (это значение, а не «не задано»).
func MergeOperatorLoad(base, override *OperatorLoadOptions) *OperatorLoadOptions {
	out := base.Clone()
	if out == nil {
		out = &OperatorLoadOptions{}
	}
	if override == nil {
		if out.IsZero() {
			return nil
		}
		return out
	}
	if override.MoECacheMib != nil {
		v := *override.MoECacheMib
		out.MoECacheMib = &v
	}
	if override.MoECacheCPUShare != nil {
		v := *override.MoECacheCPUShare
		out.MoECacheCPUShare = &v
	}
	if override.NCPUMoe != nil {
		v := *override.NCPUMoe
		out.NCPUMoe = &v
	}
	if override.MTP != nil {
		v := *override.MTP
		out.MTP = &v
	}
	if out.IsZero() {
		return nil
	}
	return out
}

func (o *OperatorLoadOptions) Validate() error {
	if o == nil {
		return nil
	}
	if o.MoECacheMib != nil && *o.MoECacheMib < 0 {
		return fmt.Errorf("operatorLoad: moeCacheMib must be >= 0, got %d", *o.MoECacheMib)
	}
	if o.MoECacheCPUShare != nil {
		v := *o.MoECacheCPUShare
		if v < 0 || v > 1 {
			return fmt.Errorf("operatorLoad: moeCacheCpuShare must be in [0,1], got %v", v)
		}
		if o.MoECacheMib == nil || *o.MoECacheMib <= 0 {
			return fmt.Errorf("operatorLoad: moeCacheCpuShare requires moeCacheMib > 0")
		}
	}
	if o.NCPUMoe != nil && *o.NCPUMoe < 0 {
		return fmt.Errorf("operatorLoad: nCpuMoe must be >= 0, got %d", *o.NCPUMoe)
	}
	return nil
}
