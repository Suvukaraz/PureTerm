package pureedit

// Limit concurrent tokenization across tabs. Each tab also allows at most one
// in-flight job; an obsolete job is never replaced by a backlog of snapshots.
var highlightSlots = make(chan struct{}, 2)

type highlightJob[T any] struct {
	revision uint64
	result   chan T
	cancel   chan struct{}
}

// highlightWorker is owned by the UI goroutine. Work only sees immutable
// snapshots. Cancellation discards the result; a lexer already running may
// finish, because Chroma does not provide a cancellation API.
type highlightWorker[T any] struct {
	revision uint64
	pending  bool
	job      *highlightJob[T]
}

func (w *highlightWorker[T]) Request() { w.revision++; w.pending = true }
func (w *highlightWorker[T]) Cancel() {
	w.revision++
	w.pending = false
	if w.job != nil {
		close(w.job.cancel)
		w.job = nil
	}
}
func (w *highlightWorker[T]) Ready() bool { return w.pending && w.job == nil }
func (w *highlightWorker[T]) Start(run func() T, invalidate func()) {
	if !w.Ready() {
		return
	}
	job := &highlightJob[T]{revision: w.revision, result: make(chan T, 1), cancel: make(chan struct{})}
	w.job = job
	w.pending = false
	go func() {
		select {
		case highlightSlots <- struct{}{}:
		case <-job.cancel:
			return
		}
		defer func() { <-highlightSlots }()
		select {
		case <-job.cancel:
			return
		default:
		}
		result := run()
		select {
		case <-job.cancel:
			return
		case job.result <- result:
		}
		if invalidate != nil {
			invalidate()
		}
	}()
}
func (w *highlightWorker[T]) Poll() (T, bool) {
	var zero T
	if w.job == nil {
		return zero, false
	}
	select {
	case result := <-w.job.result:
		rev := w.job.revision
		w.job = nil
		if rev == w.revision {
			return result, true
		}
	default:
	}
	return zero, false
}
