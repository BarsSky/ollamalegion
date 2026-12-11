package cppbackend

// compute_reserve_test.go — R872: один резерв под compute-буферы на обе стороны.
//
// Числа обязаны совпадать с живым замером архива diag-a1af3c1e: ~2.3 ГБ сверх
// «весов и KV» на окне 131072 (Ternary-Bonsai-2.5-27B-Q2_0).

import "testing"

func TestR872_ComputeBufferReserveFormula(t *testing.T) {
	cases := []struct {
		window int
		want   int
	}{
		{0, 0},
		{256, 512 + 4},
		{8192, 640},
		{32768, 1024},
		{131072, 2560}, // 512 + 2048 — живой замер ~2.3 ГБ, округление вверх
		{262144, 3072}, // оконная часть упёрлась в потолок 2560: 512 + 2560
		{1048576, 3072},
	}
	for _, c := range cases {
		if got := ComputeBufferReserveMB(c.window); got != c.want {
			t.Errorf("ComputeBufferReserveMB(%d) = %d, want %d", c.window, got, c.want)
		}
	}
}
