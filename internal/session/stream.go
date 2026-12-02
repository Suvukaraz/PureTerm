package session

import (
	"encoding/base64"
	"sync"
	"sync/atomic"
	"time"
)

const (
	RingBufferSize = 2 * 1024 * 1024 // 2 MiB
	BatchSize      = 64 * 1024       // 64 KiB
	BatchInterval  = 16 * time.Millisecond
	HighWatermark  = 1024 * 1024 // 1 MiB unacknowledged
	LowWatermark   = 256 * 1024  // 256 KiB resume
)

// Sink defines the interface for emitting terminal data events to the GUI.
type Sink interface {
	Send(seq uint64, b64 string)
}

// EventPayload represents the stream packet delivered to the GUI.
type StreamPacket struct {
	Seq uint64 `json:"seq"`
	B64 string `json:"b64"`
}

// RingBuffer stores the last 2 MiB of terminal output.
type RingBuffer struct {
	mu    sync.RWMutex
	buf   []byte
	start int
	size  int
}

func NewRingBuffer(capacity int) *RingBuffer {
	return &RingBuffer{
		buf: make([]byte, capacity),
	}
}

func (r *RingBuffer) Write(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()

	n := len(p)
	cap := len(r.buf)
	if n >= cap {
		// If data is larger than buffer, keep only the trailing cap bytes
		copy(r.buf, p[n-cap:])
		r.start = 0
		r.size = cap
		return
	}

	// Copy in at most two contiguous blocks instead of byte by byte.
	end := (r.start + r.size) % cap
	first := copy(r.buf[end:], p)
	if first < n {
		copy(r.buf, p[first:])
	}
	r.size += n
	if r.size > cap {
		r.start = (r.start + (r.size - cap)) % cap
		r.size = cap
	}
}

func (r *RingBuffer) Bytes() []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make([]byte, r.size)
	first := copy(out, r.buf[r.start:])
	copy(out[first:], r.buf[:r.size-first])
	return out
}

// Stream manages the terminal stream batching, sequencing, and flow control.
type Stream struct {
	tmpID       string
	ring        *RingBuffer
	sink        Sink
	seq         uint64
	mu          sync.Mutex
	cond        *sync.Cond
	pending     []byte
	flushTimer  *time.Timer
	timerActive bool

	unackBytes int64
	attached   bool
	closed     bool

	// Track bytes per seq for ack calculation
	seqBytes map[uint64]int

	// Listener registration, ring writes and queue insertion share mu.
	listeners      map[int]*streamListener
	nextListenerID int
	deliveries     []streamDelivery
	dispatching    bool

	written uint64 // total bytes written to the ring (guarded by mu)
}

type streamListener struct {
	fn      func([]byte)
	removed atomic.Bool
}

type streamDelivery struct {
	data      []byte
	listeners []*streamListener
	done      chan struct{}
}

func NewStream(tmpID string, sink Sink) *Stream {
	s := &Stream{
		tmpID:     tmpID,
		ring:      NewRingBuffer(RingBufferSize),
		sink:      sink,
		seqBytes:  make(map[uint64]int),
		attached:  true,
		listeners: make(map[int]*streamListener),
	}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// AddListener registers a callback that receives subsequent incoming bytes.
// Callbacks may remove or register listeners, but must not synchronously call
// Write on this same Stream (a write waits for its ordered delivery).
func (s *Stream) AddListener(fn func([]byte)) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextListenerID
	s.nextListenerID++
	s.listeners[id] = &streamListener{fn: fn}
	return id
}

// Mark returns the current output offset (see AddListenerFrom).
func (s *Stream) Mark() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written
}

// AddListenerFrom registers a listener and queues the retained backlog before
// any future chunks for that listener. If a dispatcher is already active,
// replay is asynchronous; otherwise it is delivered before returning.
func (s *Stream) AddListenerFrom(fn func([]byte), mark uint64) int {
	s.mu.Lock()
	var backlog []byte
	if s.written > mark {
		all := s.ring.Bytes()
		n := min(s.written-mark, uint64(len(all)))
		backlog = all[len(all)-int(n):]
	}
	id := s.nextListenerID
	s.nextListenerID++
	l := &streamListener{fn: fn}
	s.listeners[id] = l
	owner := false
	if len(backlog) != 0 {
		owner = s.enqueueLocked(streamDelivery{data: backlog, listeners: []*streamListener{l}})
	}
	s.mu.Unlock()
	if owner {
		s.dispatch()
	}
	return id
}

// RemoveListener prevents future delivery. A callback already in flight may
// finish; it is safe for callbacks to remove themselves.
func (s *Stream) RemoveListener(id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.listeners[id]; l != nil {
		l.removed.Store(true)
		delete(s.listeners, id)
	}
}

// enqueueLocked elects exactly one dispatcher. Queue order is ring order.
func (s *Stream) enqueueLocked(d streamDelivery) bool {
	s.deliveries = append(s.deliveries, d)
	if s.dispatching {
		return false
	}
	s.dispatching = true
	return true
}

// dispatch invokes callbacks without holding a stream mutex. Concurrent
// writers wait for their own delivery, bounding queued data by the number of
// in-flight writes rather than the speed of the producer.
func (s *Stream) dispatch() {
	for {
		s.mu.Lock()
		if len(s.deliveries) == 0 {
			s.deliveries = nil
			s.dispatching = false
			s.mu.Unlock()
			return
		}
		d := s.deliveries[0]
		s.deliveries[0] = streamDelivery{}
		s.deliveries = s.deliveries[1:]
		s.mu.Unlock()
		for _, l := range d.listeners {
			if !l.removed.Load() {
				l.fn(d.data)
			}
		}
		if d.done != nil {
			close(d.done)
		}
	}
}

// Write receives raw bytes from the session (SSH channel, Telnet, or PTY Master).
func (s *Stream) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, nil
	}

	// Flow control backpressure if attached
	for s.attached && !s.closed && s.unackBytes >= HighWatermark {
		s.cond.Wait()
	}

	if s.closed {
		s.mu.Unlock()
		return 0, nil
	}

	// Record to the ring buffer under s.mu so an Attach snapshot and the
	// sequence numbers always agree (no duplicated or lost output on replay).
	s.ring.Write(p)
	s.written += uint64(len(p))
	var done chan struct{}
	owner := false
	if len(s.listeners) != 0 {
		listeners := make([]*streamListener, 0, len(s.listeners))
		for _, l := range s.listeners {
			listeners = append(listeners, l)
		}
		done = make(chan struct{})
		owner = s.enqueueLocked(streamDelivery{data: p, listeners: listeners, done: done})
	}
	// Detached (native GUIs read through listeners): nothing is batched for
	// the GUI; Attach replays the ring buffer instead.
	if s.attached {
		s.pending = append(s.pending, p...)
	}

	// Keep batching and ring order consistent, then deliver outside mu.

	// If pending batch reached 64 KiB, flush immediately
	if len(s.pending) >= BatchSize {
		s.flushLocked()
	} else if !s.timerActive && s.attached {
		s.timerActive = true
		if s.flushTimer == nil {
			s.flushTimer = time.AfterFunc(BatchInterval, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.timerActive = false
				if !s.closed && len(s.pending) > 0 {
					s.flushLocked()
				}
			})
		} else {
			s.flushTimer.Reset(BatchInterval)
		}
	}

	s.mu.Unlock()
	if owner {
		s.dispatch()
	} else if done != nil {
		<-done
	}
	return len(p), nil
}

func (s *Stream) flushLocked() {
	if len(s.pending) == 0 || !s.attached || s.closed {
		return
	}

	currentSeq := atomic.AddUint64(&s.seq, 1)
	chunkLen := len(s.pending)
	b64 := base64.StdEncoding.EncodeToString(s.pending)

	s.seqBytes[currentSeq] = chunkLen
	s.unackBytes += int64(chunkLen)
	s.pending = nil

	if s.sink != nil {
		s.sink.Send(currentSeq, b64)
	}
}

// Ack handles client acknowledgment of received output up to seq.
func (s *Stream) Ack(seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var acknowledgedBytes int64
	for sSeq, bLen := range s.seqBytes {
		if sSeq <= seq {
			acknowledgedBytes += int64(bLen)
			delete(s.seqBytes, sSeq)
		}
	}

	if acknowledgedBytes > 0 {
		s.unackBytes -= acknowledgedBytes
		if s.unackBytes < 0 {
			s.unackBytes = 0
		}
		if s.unackBytes <= LowWatermark {
			s.cond.Broadcast()
		}
	}
}

// Attach returns the full ring buffer content and last sequence for initial replay.
func (s *Stream) Attach() (replayB64 string, lastSeq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.attached = true
	// Flush any pending
	s.flushLocked()

	replayBytes := s.ring.Bytes()
	replayB64 = base64.StdEncoding.EncodeToString(replayBytes)
	lastSeq = atomic.LoadUint64(&s.seq)
	return replayB64, lastSeq
}

// Detach pauses event emission and resets backpressure so background reads
// don't block. Native GUIs detach and read the output through listeners.
func (s *Stream) Detach() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.attached = false
	s.pending = nil
	s.unackBytes = 0
	s.seqBytes = make(map[uint64]int)
	s.cond.Broadcast()
}

// Close terminates the stream and releases waiting goroutines.
func (s *Stream) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closed = true
	if s.flushTimer != nil {
		s.flushTimer.Stop()
	}
	s.cond.Broadcast()
}
