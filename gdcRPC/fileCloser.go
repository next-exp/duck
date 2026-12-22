package main

import (
	"fmt"
	"sync/atomic"
	"time"
)

type FileCloserChannels struct {
	EvtReceived  chan int
	EvtWritten   chan int
	EvtWithError chan int
	CloseFiles   chan struct{}
	incomplete   *atomic.Bool
	admitted     *atomic.Bool
}

// Each admitted event ends exactly once, in either the decoder or a writer.
// A late worker must not block after the subrun's drain timeout.
func (c FileCloserChannels) finish(eventID int, success bool) {
	ch := c.EvtWithError
	if success {
		ch = c.EvtWritten
	}
	select {
	case ch <- eventID:
	case <-c.CloseFiles:
	}
}

func fileCloser(s *server, c FileCloserChannels, subRun int, timeout time.Duration) {
	// Closing the channel broadcasts to every active writer, including those
	// that received no events. The producer closes EvtReceived after its last
	// submission, so all buffered admissions are counted before checking totals.
	defer close(c.CloseFiles)
	var pending int
	var deadline <-chan time.Time
	for c.EvtReceived != nil || pending != 0 {
		select {
		case _, ok := <-c.EvtReceived:
			if ok {
				c.admitted.Store(true)
				pending++
			} else {
				c.EvtReceived = nil
				deadline = time.After(timeout)
			}
		case <-c.EvtWritten:
			pending--
		case <-c.EvtWithError:
			pending--
		case <-deadline:
			c.incomplete.Store(true)
			s.stopOnLocalError(fmt.Sprintf("subrun %d timed out with %d pending events; leaving output incomplete", subRun, pending))
			return
		}
	}
}

func createFileCloserChannels(chSize int) FileCloserChannels {
	return FileCloserChannels{
		EvtReceived:  make(chan int, chSize),
		EvtWritten:   make(chan int, chSize),
		EvtWithError: make(chan int, chSize),
		CloseFiles:   make(chan struct{}),
		incomplete:   new(atomic.Bool),
		admitted:     new(atomic.Bool),
	}
}
