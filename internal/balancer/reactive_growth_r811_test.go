// reactive_growth_r811_test.go — R811 (2026-11-30): не отказывать там, где
// требуемое окно уже известно точно.
//
// ЖИВОЙ СЛУЧАЙ (bundle 12:47, ASTRA-I9). Клиент прислал num_ctx=32768, промпт
// требовал 65536. Воркер вернул 413 prompt-too-long — то есть нужное окно было
// ИЗВЕСТНО. Старый код отвечал терминальным отказом «увеличьте num_ctx», клиент
// повторял тот же ход и получал тот же отказ; снаружи это выглядело как
// зацикливание. Теперь балансер растит окно до доказанного required.
package balancer

import "testing"

func TestR811_ReactiveGrowthTarget(t *testing.T) {
	cases := []struct {
		name     string
		current  int
		required int
		maxVRAM  int
		want     int
		ok       bool
	}{
		{
			name: "живой случай: 32768 -> доказано 65536", current: 32768, required: 65536,
			maxVRAM: 0, want: 65536, ok: true,
		},
		{
			name: "потолок узла не мешает, если required ниже", current: 32768, required: 40960,
			maxVRAM: 65536, want: 40960, ok: true,
		},
		{
			name:    "required выше потолка узла — растим нельзя, нужен терминальный отказ",
			current: 32768, required: 65536, maxVRAM: 40960, want: 0, ok: false,
		},
		{
			name: "required не больше текущего — расти некуда", current: 65536, required: 32768,
			maxVRAM: 0, want: 0, ok: false,
		},
		{
			name: "required неизвестен (0) — решение не принимаем", current: 32768, required: 0,
			maxVRAM: 0, want: 0, ok: false,
		},
	}
	for _, c := range cases {
		got, ok := reactiveGrowthTargetR811(c.current, c.required, c.maxVRAM)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: reactiveGrowthTargetR811(%d,%d,%d) = (%d,%v), want (%d,%v)",
				c.name, c.current, c.required, c.maxVRAM, got, ok, c.want, c.ok)
		}
	}
}
