package session

import (
	"fmt"
	"strings"
	"time"
)

const maxQueuedMessages = 32

// QueuedMessage is a chat message waiting for the current turn to finish.
type QueuedMessage struct {
	ID            string    `json:"id"`
	Content       string    `json:"content"`
	Kind          string    `json:"kind"` // user | continuation
	CreatedAt     time.Time `json:"created_at"`
	Cancelable    bool      `json:"cancelable"`
	AttachmentIDs []string  `json:"attachment_ids,omitempty"`
}

type queuedItem struct {
	QueuedMessage
	continuation  bool
	actor         *Actor
	opts          TurnOpts
	attachmentIDs []string
}

func (s *Session) queueSnapshotLocked() []QueuedMessage {
	if len(s.queue) == 0 {
		return []QueuedMessage{}
	}
	out := make([]QueuedMessage, len(s.queue))
	for i, item := range s.queue {
		out[i] = item.QueuedMessage
	}
	return out
}

// QueuedMessages returns a copy of messages waiting for the current turn.
func (s *Session) QueuedMessages() []QueuedMessage {
	if s == nil {
		return []QueuedMessage{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queueSnapshotLocked()
}

func (s *Session) publishQueue() {
	s.publish(Event{Type: "queue", Queue: s.QueuedMessages()})
}

func (s *Session) enqueueLocked(item queuedItem) (QueuedMessage, error) {
	if s.Status == "closed" {
		return QueuedMessage{}, fmt.Errorf("session is closed")
	}
	if len(s.queue) >= maxQueuedMessages {
		return QueuedMessage{}, fmt.Errorf("message queue is full")
	}
	item.ID = s.nextID("q")
	item.CreatedAt = time.Now()
	item.QueuedMessage.AttachmentIDs = append([]string(nil), item.attachmentIDs...)
	item.QueuedMessage.Cancelable = !item.continuation
	if item.continuation {
		item.Kind = "continuation"
	} else {
		item.Kind = "user"
	}
	item.Content = item.QueuedMessage.Content
	s.queue = append(s.queue, item)
	return item.QueuedMessage, nil
}

func (s *Session) popQueue() (queuedItem, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return queuedItem{}, false
	}
	item := s.queue[0]
	s.queue = s.queue[1:]
	return item, true
}

func (s *Session) pushQueueFront(item queuedItem) {
	s.mu.Lock()
	s.queue = append([]queuedItem{item}, s.queue...)
	s.mu.Unlock()
}

// CancelQueued removes a waiting message. Continuation callbacks cannot be cancelled.
func (s *Session) CancelQueued(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("queue id required")
	}
	s.mu.Lock()
	found := -1
	for i, item := range s.queue {
		if item.ID == id {
			found = i
			break
		}
	}
	if found < 0 {
		s.mu.Unlock()
		return fmt.Errorf("queued message not found")
	}
	if !s.queue[found].Cancelable {
		s.mu.Unlock()
		return fmt.Errorf("queued continuation cannot be cancelled")
	}
	s.queue = append(s.queue[:found], s.queue[found+1:]...)
	s.mu.Unlock()
	s.publishQueue()
	return nil
}

func (r *Runner) enqueueMessage(s *Session, text string, continuation bool, actor *Actor, opts TurnOpts, attachmentIDs []string) (QueuedMessage, error) {
	text = strings.TrimSpace(text)
	if text == "" && len(attachmentIDs) == 0 {
		return QueuedMessage{}, nil
	}
	s.mu.Lock()
	item := queuedItem{
		QueuedMessage: QueuedMessage{Content: text},
		continuation:  continuation,
		actor:         actor,
		opts:          opts,
		attachmentIDs: append([]string(nil), attachmentIDs...),
	}
	pub, err := s.enqueueLocked(item)
	s.mu.Unlock()
	if err != nil {
		return QueuedMessage{}, err
	}
	s.publishQueue()
	// The turn may have ended between the busy check and the enqueue.
	if !s.IsBusy() {
		r.submitNextQueued(s)
	}
	return pub, nil
}

// submitNextQueued starts the next waiting message if the session is idle.
func (r *Runner) submitNextQueued(s *Session) {
	if r == nil || s == nil {
		return
	}
	if s.IsBusy() {
		return
	}
	s.mu.Lock()
	closed := s.Status == "closed"
	s.mu.Unlock()
	if closed {
		return
	}
	item, ok := s.popQueue()
	if !ok {
		return
	}
	s.publishQueue()
	if r.postMessage(s, item.Content, item.continuation, item.actor, item.opts, item.attachmentIDs) {
		return
	}
	s.pushQueueFront(item)
	s.publishQueue()
}

// EnqueueContinuation injects a continuation now, or queues it until the turn ends.
func (r *Runner) EnqueueContinuation(s *Session, text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return true
	}
	if !strings.HasPrefix(text, "[scheduled continuation]") {
		text = "[scheduled continuation]\n" + text
	}
	if r.postMessage(s, text, true, nil, TurnOpts{}, nil) {
		return true
	}
	s.mu.Lock()
	closed := s.Status == "closed"
	s.mu.Unlock()
	if closed {
		return false
	}
	_, err := r.enqueueMessage(s, text, true, nil, TurnOpts{}, nil)
	return err == nil
}
