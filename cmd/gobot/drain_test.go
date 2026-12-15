package main

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/app"
)

const (
	drainCompleted = "completed"
	drainHeld      = "held worker"
	drainTimeout   = "timeout"
)

func TestDrainGoroutines(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{drainCompleted, drainHeld, drainTimeout} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { checkDrainScenario(t, scenario) })
		})
	}
}

func checkDrainScenario(t *testing.T, scenario string) {
	t.Helper()
	var wg sync.WaitGroup
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer func() { unblock(); wg.Wait(); synctest.Wait() }()
	if scenario != drainCompleted {
		wg.Add(1)
		go func() { defer wg.Done(); <-release }()
	}
	done := make(chan struct{})
	var drainErr error
	go func() { drainErr = app.DrainGoroutines(&wg, time.Hour); close(done) }()
	synctest.Wait()
	if scenario == drainCompleted {
		if !drainSignalClosed(done) {
			t.Fatal("completed work did not drain")
		}
		if drainErr != nil {
			t.Fatalf("completed drain: %v", drainErr)
		}
		return
	}
	if drainSignalClosed(done) {
		t.Fatal("drain returned while worker held")
	}
	if scenario == drainTimeout {
		time.Sleep(time.Hour)
	} else {
		unblock()
	}
	synctest.Wait()
	if !drainSignalClosed(done) {
		t.Fatal("drain did not finish")
	}
	checkHeldDrainResult(t, scenario, drainErr, release)
}

func checkHeldDrainResult(t *testing.T, scenario string, drainErr error, release <-chan struct{}) {
	t.Helper()
	if scenario != drainTimeout {
		if drainErr != nil {
			t.Fatalf("held worker drain: %v", drainErr)
		}
		return
	}
	if !errors.Is(drainErr, app.ErrDrainTimeout) {
		t.Fatalf("timeout drain: %v", drainErr)
	}
	if drainSignalClosed(release) {
		t.Fatal("timeout released worker")
	}
}

func drainSignalClosed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}
