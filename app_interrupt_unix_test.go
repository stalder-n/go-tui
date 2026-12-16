//go:build !windows

package tui

import (
	"syscall"
	"testing"
	"time"
)

func TestApp_WithOnInterrupt_TwoStageSIGINT(t *testing.T) {
	emu := NewEmulatorTerminal(40, 10)
	stages := make(chan int, 4)
	count := 0

	app, err := NewAppWithTerminal(emu, nil, WithOnInterrupt(func() bool {
		count++
		stages <- count
		return count >= 2
	}))
	if err != nil {
		t.Fatalf("NewAppWithTerminal() error = %v", err)
	}
	app.SetRoot(New(WithText("ready")))
	if err := app.Open(); err != nil {
		_ = app.Close()
		t.Fatalf("Open() error = %v", err)
	}
	defer app.Close()

	dispatchNext := func() {
		t.Helper()
		select {
		case ev := <-app.Events():
			app.Dispatch(ev)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for interrupt UpdateEvent")
		}
	}

	// First SIGINT cancels without stopping the app.
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("Kill(SIGINT #1) error = %v", err)
	}
	dispatchNext()
	select {
	case got := <-stages:
		if got != 1 {
			t.Fatalf("stage = %d, want 1", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first interrupt callback")
	}
	select {
	case <-app.StopCh():
		t.Fatal("app stopped on first SIGINT when onInterrupt returned false")
	default:
	}

	// Second SIGINT returns true and stops the app.
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("Kill(SIGINT #2) error = %v", err)
	}
	dispatchNext()
	select {
	case got := <-stages:
		if got != 2 {
			t.Fatalf("stage = %d, want 2", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for second interrupt callback")
	}
	select {
	case <-app.StopCh():
	case <-time.After(time.Second):
		t.Fatal("app did not stop after second SIGINT returned true")
	}
}
