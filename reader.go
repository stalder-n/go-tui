//go:build !windows

package tui

import (
	"os"
	"sync/atomic"
	"syscall"
	"time"
)

// stdinReader implements EventReader for a real terminal.
type stdinReader struct {
	fd      int         // stdin file descriptor
	buf     []byte      // Read buffer for escape sequences
	parser  inputParser // Stateful parser across Read() boundaries
	pending []Event     // Parsed events waiting to be returned

	// Interrupt mechanism for blocking mode
	interruptPipe [2]int // [0]=read, [1]=write
	hasInterrupt  bool   // Whether interrupt is enabled

	paused atomic.Bool // When true, PollEvent returns immediately
}

const escFollowupTimeout = 10 * time.Millisecond

// Ensure stdinReader implements InterruptibleReader and PausableReader.
var (
	_ InterruptibleReader = (*stdinReader)(nil)
	_ PausableReader      = (*stdinReader)(nil)
)

// NewEventReader creates an EventReader for the given terminal input.
// The terminal should already be in raw mode.
func NewEventReader(in *os.File) (EventReader, error) {
	r := &stdinReader{
		fd:  int(in.Fd()),
		buf: make([]byte, 256),
	}
	return r, nil
}

// Pause causes PollEvent to return immediately without reading stdin.
// Interrupts any in-progress blocking read via the interrupt pipe.
// If EnableInterrupt has not been called, the in-progress PollEvent will
// unblock only on its next timeout cycle; Kitty negotiation may race
// with the stuck read until then.
func (r *stdinReader) Pause() {
	r.paused.Store(true)
	if r.hasInterrupt {
		r.Interrupt()
	}
}

// Resume allows PollEvent to read stdin again.
func (r *stdinReader) Resume() {
	r.paused.Store(false)
}

// PollEvent reads the next event with a timeout.
// Returns (event, true) if an event was read, or (nil, false) on timeout.
func (r *stdinReader) PollEvent(timeout time.Duration) (Event, bool) {
	var deadline time.Time
	hasDeadline := timeout >= 0
	if hasDeadline {
		deadline = time.Now().Add(timeout)
	}

	for !r.paused.Load() {
		if len(r.pending) > 0 {
			ev := r.pending[0]
			r.pending = r.pending[1:]
			return ev, true
		}

		wait := timeout
		if hasDeadline {
			wait = max(time.Until(deadline), 0)
		}
		if r.parser.hasLoneEsc() {
			if !hasDeadline || escFollowupTimeout < wait {
				wait = escFollowupTimeout
			}
		}

		var ready bool
		var err error
		if r.hasInterrupt {
			var interrupted bool
			ready, interrupted, err = selectWithTimeoutAndInterrupt(r.fd, r.interruptPipe[0], wait)
			if interrupted {
				return nil, false
			}
		} else {
			ready, err = selectWithTimeout(r.fd, wait)
		}

		if err != nil {
			return nil, false
		}
		if !ready {
			if r.parser.hasLoneEsc() {
				r.pending = append(r.pending, r.parser.Flush()...)
				if len(r.pending) > 0 {
					ev := r.pending[0]
					r.pending = r.pending[1:]
					return ev, true
				}
			}
			if !hasDeadline {
				// Blocking poll woke from an uncapped wait without data; only loop if
				// waiting on a partial sequence, otherwise report timeout.
				if !r.parser.hasLoneEsc() {
					return nil, false
				}
				continue
			}
			return nil, false
		}

		n, readErr := syscall.Read(r.fd, r.buf)
		if n > 0 {
			r.pending = append(r.pending, r.parser.Feed(r.buf[:n])...)
		}
		if readErr != nil || n == 0 {
			r.pending = append(r.pending, r.parser.Flush()...)
			if len(r.pending) > 0 {
				ev := r.pending[0]
				r.pending = r.pending[1:]
				return ev, true
			}
			return nil, false
		}
	}

	return nil, false
}

// Close releases resources.
func (r *stdinReader) Close() error {
	if r.hasInterrupt {
		syscall.Close(r.interruptPipe[0])
		syscall.Close(r.interruptPipe[1])
	}
	return nil
}

// EnableInterrupt sets up the interrupt mechanism using a self-pipe.
// This allows Interrupt() to wake up a blocking PollEvent call.
func (r *stdinReader) EnableInterrupt() error {
	if r.hasInterrupt {
		return nil // Already enabled
	}
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		return err
	}
	r.interruptPipe = fds
	r.hasInterrupt = true
	return nil
}

// Interrupt wakes up a blocking PollEvent call by writing to the interrupt pipe.
func (r *stdinReader) Interrupt() error {
	if !r.hasInterrupt {
		return nil
	}
	_, err := syscall.Write(r.interruptPipe[1], []byte{0})
	return err
}
