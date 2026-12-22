package queue

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
)

var (
	// ErrQueueShutdown the queue is released and closed.
	ErrQueueShutdown = errors.New("queue has been closed and released")
	// ErrMaxCapacity Maximum size limit reached
	ErrMaxCapacity = errors.New("golang-queue: maximum size limit reached")
	// ErrNoTaskInQueue there is nothing in the queue
	ErrNoTaskInQueue = errors.New("golang-queue: no Task in queue")
)

type (
	Scheduler interface {
		// Queue add a new Task into the queue
		Queue(task Task) error
		// Request get a new Task from the queue
		Request() (Task, error)
		// Next returns when the first of the waiting tasks is due, in Unix seconds, and 0 without any
		Next() int64
		// Shutdown stop all worker
		Shutdown() error
	}
	fifoScheduler struct {
		sync.Mutex
		taskQueue taskHeap
		capacity  int
		count     int
		logger    logging.Logger
		stopFlag  int32
	}
	taskHeap []Task
)

// Queue send Task to the buffer channel
func (s *fifoScheduler) Queue(task Task) error {
	if atomic.LoadInt32(&s.stopFlag) == 1 {
		return ErrQueueShutdown
	}
	s.Lock()
	if s.capacity > 0 && s.count >= s.capacity {
		s.Unlock()
		return ErrMaxCapacity
	}
	s.taskQueue.Push(task)
	s.count++
	s.Unlock()

	return nil
}

// Request a new Task from channel
func (s *fifoScheduler) Request() (Task, error) {
	if atomic.LoadInt32(&s.stopFlag) == 1 {
		return nil, ErrQueueShutdown
	}

	s.Lock()
	if s.count == 0 {
		s.Unlock()
		return nil, ErrNoTaskInQueue
	}
	// Fylvo: the last one that is due. One that waits does not hold up those before it.
	now := time.Now().Unix()
	for i := len(s.taskQueue) - 1; i >= len(s.taskQueue)-s.count; i-- {
		if t := s.taskQueue[i]; t.ResumeTime() <= now {
			s.taskQueue = slices.Delete(s.taskQueue, i, i+1)
			s.count--
			s.Unlock()
			return t, nil
		}
	}
	s.Unlock()
	return nil, ErrNoTaskInQueue
}

// Next returns when the first of the waiting tasks is due, in Unix seconds, and 0 without any (Fylvo).
func (s *fifoScheduler) Next() int64 {
	s.Lock()
	defer s.Unlock()
	next := int64(0)
	for _, t := range s.taskQueue[len(s.taskQueue)-s.count:] {
		if at := t.ResumeTime(); next == 0 || at < next {
			next = at
		}
	}
	return next
}

// Shutdown the worker
func (s *fifoScheduler) Shutdown() error {
	if !atomic.CompareAndSwapInt32(&s.stopFlag, 0, 1) {
		return ErrQueueShutdown
	}

	return nil
}

// NewFifoScheduler for create new Scheduler instance
func NewFifoScheduler(queueSize int, logger logging.Logger) Scheduler {
	w := &fifoScheduler{
		taskQueue: make([]Task, 2),
		capacity:  queueSize,
		logger:    logger,
	}

	return w
}

// Implement heap.Interface
func (h taskHeap) Len() int {
	return len(h)
}

func (h taskHeap) Less(i, j int) bool {
	return h[i].ResumeTime() < h[j].ResumeTime()
}

func (h taskHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
}

func (h *taskHeap) Push(x any) {
	*h = append(*h, x.(Task))
}

func (h *taskHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[0 : n-1]
	return x
}
