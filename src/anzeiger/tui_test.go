package anzeiger

import (
	"testing"
	"time"
)

func TestTransferRateAndETA(t *testing.T) {
	rate, eta := transferRateAndETA(1<<20, 3<<20, 2*time.Second)
	if rate != "512.0 KB/s" || eta != "4s" {
		t.Fatalf("transferRateAndETA() = (%q, %q), want (%q, %q)", rate, eta, "512.0 KB/s", "4s")
	}
}

func TestTransferRateAndETAWithoutKnownCompletion(t *testing.T) {
	for _, progress := range []struct {
		sent    uint64
		total   uint64
		elapsed time.Duration
	}{
		{sent: 1 << 20, total: 0, elapsed: time.Second},
		{sent: 2 << 20, total: 1 << 20, elapsed: time.Second},
		{sent: 1 << 20, total: 2 << 20},
	} {
		rate, eta := transferRateAndETA(progress.sent, progress.total, progress.elapsed)
		if eta != "--" {
			t.Errorf("ETA for %#v = %q, want unknown", progress, eta)
		}
		if progress.elapsed <= 0 && rate != "--" {
			t.Errorf("rate for %#v = %q, want unknown", progress, rate)
		}
	}
}

func TestIsQuitKey(t *testing.T) {
	for _, key := range []string{"q", "Q", "<C-c>"} {
		if !isQuitKey(key) {
			t.Errorf("isQuitKey(%q) = false, want true", key)
		}
	}
	if isQuitKey("x") {
		t.Error("isQuitKey(\"x\") = true, want false")
	}
}
