package synctime

import (
	"testing"

	"github.com/xinkaiwang/shardmanager/libs/xklib/kcommon"
)

func TestIsInBubble(t *testing.T) {
	if IsInBubble() {
		t.Fatal("plain test must not be detected as in-bubble")
	}
	RunWithSyncTestProvider(t, func(t *testing.T) {
		if !IsInBubble() {
			t.Fatal("inside Run must be detected as in-bubble")
		}
	})
}

func TestRun_virtualTime(t *testing.T) {
	RunWithSyncTestProvider(t, func(t *testing.T) {
		fired := false
		kcommon.ScheduleRun(60*60*1000, func() { fired = true }) // 1h
		start := kcommon.GetMonoTimeMs()
		kcommon.SleepMs(t.Context(), 2*60*60*1000) // 2h, returns immediately in real time
		if got := kcommon.GetMonoTimeMs() - start; got != 2*60*60*1000 {
			t.Fatalf("elapsed virtual ms = %d", got)
		}
		if !fired {
			t.Fatal("timer scheduled for 1h did not fire within 2h")
		}
	})
}

func TestNewSyncTestProvider_outsideBubblePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic outside bubble")
		}
	}()
	NewSyncTestProvider()
}
