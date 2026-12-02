package session

import (
	"bytes"
	"sync"
	"testing"
	"time"
)

func TestStreamConcurrentDeliveryMatchesRing(t *testing.T) {
	s := NewStream("order", nil)
	defer s.Close()
	s.Detach()
	var got bytes.Buffer
	s.AddListener(func(p []byte) { got.Write(p) })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(b byte) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_, _ = s.Write([]byte{b})
			}
		}(byte(i))
	}
	wg.Wait()
	if !bytes.Equal(got.Bytes(), s.ring.Bytes()) {
		t.Fatal("listener order differs from ring order")
	}
}

func TestStreamListenerCanRemoveItself(t *testing.T) {
	s := NewStream("remove", nil)
	s.Detach()
	defer s.Close()
	count := 0
	var id int
	id = s.AddListener(func([]byte) { count++; s.RemoveListener(id) })
	done := make(chan struct{})
	go func() { s.Write([]byte("a")); s.Write([]byte("b")); close(done) }()
	select {
	case <-done:
		if count != 1 {
			t.Fatalf("got %d callbacks", count)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("self-removal deadlocked")
	}
}

func TestStreamReplayDuringDelivery(t *testing.T) {
	s := NewStream("replay", nil)
	s.Detach()
	defer s.Close()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.AddListener(func([]byte) { once.Do(func() { close(started); <-release }) })
	go func() { s.Write([]byte("a")); close(done) }()
	<-started
	var got bytes.Buffer
	s.AddListenerFrom(func(p []byte) { got.Write(p) }, 0)
	close(release)
	<-done
	s.Write([]byte("b"))
	if got.String() != "ab" {
		t.Fatalf("replay = %q", got.String())
	}
}

func FuzzRingBuffer(f *testing.F) {
	f.Add([]byte("abcdef"), uint8(4), uint8(3))
	f.Fuzz(func(t *testing.T, data []byte, capacity, split uint8) {
		cap := int(capacity) + 1
		r := NewRingBuffer(cap)
		n := int(split) % (len(data) + 1)
		r.Write(data[:n])
		r.Write(data[n:])
		want := data[max(0, len(data)-cap):]
		if !bytes.Equal(r.Bytes(), want) {
			t.Fatal("wrong retained suffix")
		}
	})
}
