package main

import "testing"

func TestWindowFitsTheScreen(t *testing.T) {
	for _, tc := range []struct{ areaW, areaH, w, h int }{
		{1920, 1040, 1220, 820},
		{1366, 728, 1220, 678},
		{1024, 720, 1004, 670},
		{0, 0, 1220, 820}, // unknown screen
	} {
		if w, h := windowSize(tc.areaW, tc.areaH); w != tc.w || h != tc.h {
			t.Errorf("screen %dx%d: window %dx%d, want %dx%d", tc.areaW, tc.areaH, w, h, tc.w, tc.h)
		}
	}
}
