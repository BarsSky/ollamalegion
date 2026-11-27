package types

import "testing"

func TestDecideMediaVRAM(t *testing.T) {
	cases := []struct {
		name      string
		settings  ImageResourceSettings
		required  int
		freeKnown bool
		free      int
		wantAllow bool
		wantCode  MediaGateReason
	}{
		{"гейт выключен", ImageResourceSettings{GateDisabled: true}, 9000, true, 100, true, MediaGateDisabled},
		{"оценки нет — мягкий режим разрешает", ImageResourceSettings{}, 0, true, 100, true, MediaGateOK},
		{"оценки нет — строгий режим отказывает", ImageResourceSettings{BlockOnUnknownVRAMEstimate: true}, 0, true, 100, false, MediaGateUnknownEstimate},
		{"свободная VRAM неизвестна — мягкий режим", ImageResourceSettings{}, 4000, false, 0, true, MediaGateOK},
		{"свободная VRAM неизвестна — строгий режим", ImageResourceSettings{BlockOnUnknownVRAMEstimate: true}, 4000, false, 0, false, MediaGateUnknownFree},
		{"влезает с запасом", ImageResourceSettings{}, 4000, true, 8000, true, MediaGateOK},
		{"не влезает: 4000+1024 > 4500", ImageResourceSettings{}, 4000, true, 4500, false, MediaGateInsufficientVRAM},
		{"явный запас 256 меняет вердикт", ImageResourceSettings{VramHeadroomMB: 256}, 4000, true, 4500, true, MediaGateOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DecideMediaVRAM(tc.settings, tc.required, tc.freeKnown, tc.free, "test")
			if got.Allowed != tc.wantAllow || got.ReasonCode != tc.wantCode {
				t.Fatalf("DecideMediaVRAM = {allowed:%v code:%s}, want {allowed:%v code:%s}",
					got.Allowed, got.ReasonCode, tc.wantAllow, tc.wantCode)
			}
			if !got.Allowed && got.Hint == "" {
				t.Fatalf("отказ без hint: %+v", got)
			}
		})
	}
}

func TestDecideMediaVRAM_DefaultHeadroom(t *testing.T) {
	v := DecideMediaVRAM(ImageResourceSettings{}, 4000, true, 8000, "test")
	if v.HeadroomMB != mediaDefaultHeadroomMB {
		t.Fatalf("headroom = %d, want %d", v.HeadroomMB, mediaDefaultHeadroomMB)
	}
}
