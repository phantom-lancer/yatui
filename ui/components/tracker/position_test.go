package tracker

import (
	"testing"
	"time"
)

func TestAudibleDurationSubtractsBuffers(t *testing.T) {
	// 44100 Hz * 2 channels * 2 bytes = 176400 bytes/s -> 42336 bytes = 240 ms.
	got := audibleDuration(100000, 0.308, true, 0, 42336, 44100, 240)
	want := 30380 * time.Millisecond
	if got != want {
		t.Fatalf("audibleDuration = %v, want %v", got, want)
	}
}

func TestAudibleDurationWhilePrimingReturnsTarget(t *testing.T) {
	got := audibleDuration(100000, 0.25, false, 0, 42336, 44100, 240)
	want := 25000 * time.Millisecond
	if got != want {
		t.Fatalf("audibleDuration (priming) = %v, want %v", got, want)
	}
}

func TestAudibleDurationRespectsSeekFloor(t *testing.T) {
	// While post-seek silence is draining, fedMs - bufferedMs - hwDelayMs is
	// below the seek target; audibleDuration must stay pinned at floorMs.
	gotPinned := audibleDuration(100000, 0.201, true, 0.20, 42336, 44100, 240)
	if gotPinned != 20000*time.Millisecond {
		t.Fatalf("pinned = %v, want 20s", gotPinned)
	}

	// Once enough PCM has been fed past the buffers, it advances past floor.
	gotAdvanced := audibleDuration(100000, 0.21, true, 0.20, 42336, 44100, 240)
	wantAdvanced := 20580 * time.Millisecond
	if gotAdvanced != wantAdvanced {
		t.Fatalf("advanced = %v, want %v", gotAdvanced, wantAdvanced)
	}
}

func TestPlayerBufferBytesAlignment(t *testing.T) {
	if got := playerBufferBytes(0, 44100); got != 0 {
		t.Fatalf("zero buffer = %d, want 0", got)
	}
	if got := playerBufferBytes(1, 44100); got != 4096 {
		t.Fatalf("min buffer = %d, want 4096", got)
	}
	got := playerBufferBytes(240, 44100)
	if got%4 != 0 {
		t.Fatalf("buffer %d is not 4-byte aligned", got)
	}
	if got != 42336 {
		t.Fatalf("240ms buffer = %d, want 42336", got)
	}
}
