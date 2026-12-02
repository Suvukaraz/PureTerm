package pureedit

import (
	"testing"
	"time"
)

func TestHighlightWorkerDropsStaleResults(t *testing.T) {
	var w highlightWorker[int]
	defer w.Cancel()
	started, release, notified := make(chan struct{}), make(chan struct{}), make(chan struct{}, 2)
	w.Request()
	w.Start(func() int { close(started); <-release; return 1 }, func() { notified <- struct{}{} })
	<-started
	w.Request()
	if w.Ready() {
		t.Fatal("second job allowed while first running")
	}
	close(release)
	select {
	case <-notified:
	case <-time.After(2 * time.Second):
		t.Fatal("worker blocked")
	}
	if _, ok := w.Poll(); ok {
		t.Fatal("applied stale result")
	}
	if !w.Ready() {
		t.Fatal("latest revision was lost")
	}
	w.Start(func() int { return 2 }, func() { notified <- struct{}{} })
	select {
	case <-notified:
	case <-time.After(2 * time.Second):
		t.Fatal("worker blocked")
	}
	if result, ok := w.Poll(); !ok || result != 2 {
		t.Fatalf("got %d %v", result, ok)
	}
}

func TestHighlightWorkerCancelDiscardsResult(t *testing.T) {
	var w highlightWorker[int]
	w.Request()
	w.Start(func() int { return 1 }, nil)
	w.Cancel()
	if _, ok := w.Poll(); ok || w.Ready() {
		t.Fatal("cancelled job is still active")
	}
}
