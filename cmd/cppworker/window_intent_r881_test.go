package main

// window_intent_r881_test.go — R881: env-дефолт не перебивает intent.
//
// ЖИВОЙ ДЕФЕКТ: клиент просил 32768, профиль тоже 32768, но env-дефолт 8192
// подставлялся ДО слияния профиля и становился «окном плана»: gpu_layers
// считались для 8192, загрузка шла на 32768 → 30/64 слоёв на GPU и 35 на CPU.

import "testing"

func TestR881_WindowIntentPrecedence(t *testing.T) {
	cases := []struct {
		name             string
		request, profile int
		env              int
		want             int
		wantSrc          string
	}{
		{"клиент важнее профиля и env", 32768, 65536, 8192, 32768, "request"},
		{"профиль важнее env", 0, 32768, 8192, 32768, "profile"},
		{"env только при отсутствии intent", 0, 0, 8192, 8192, "env_default"},
		{"нет ни intent, ни env", 0, 0, 0, 0, "env_default"},
		{"клиент 131072 при env 8192", 131072, 0, 8192, 131072, "request"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, src := resolveLoadWindowIntentR881(c.request, c.profile, c.env)
			if got != c.want || src != c.wantSrc {
				t.Fatalf("resolve = (%d,%q), want (%d,%q)", got, src, c.want, c.wantSrc)
			}
		})
	}
}
