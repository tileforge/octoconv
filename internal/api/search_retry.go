package api

import (
	"time"

	"github.com/google/uuid"
)

const maxSearchRetries = 1024

// Each dispatch reconciles the entire owner. A slow retry must never
// postpone a pending job poll, even when the schedule is full.
type searchRetries map[uuid.UUID]time.Time

func (pending searchRetries) schedule(owner uuid.UUID, due time.Time) {
	previous, exists := pending[owner]
	if (exists && due.Before(previous)) || (!exists && len(pending) < maxSearchRetries) {
		pending[owner] = due
	}
}

func (pending searchRetries) wakeDue(now time.Time, wake chan<- uuid.UUID) {
	for owner, due := range pending {
		if now.Before(due) {
			continue
		}
		select {
		case wake <- owner:
			delete(pending, owner)
		default:
			return // Keep due owners until the queue has space.
		}
	}
}
