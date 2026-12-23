package mcp

import (
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"mini-sre/internal/session"
)

const (
	maxDialogs = 32
	maxActive  = 4
	dialogTTL  = time.Hour
	// Every question resends the history, so long dialogs would keep getting slower and costlier.
	maxDialogTurns = 10
)

type dialog struct {
	id      string
	session *session.Session
	busy    bool
	usedAt  time.Time
}

// dialogs keeps bounded in-memory conversations; each handles one question at a time.
type dialogs struct {
	newSession func() *session.Session
	now        func() time.Time

	mu     sync.Mutex
	byID   map[string]*dialog
	active int
}

func newDialogs(newSession func() *session.Session) *dialogs {
	return &dialogs{newSession: newSession, now: time.Now, byID: make(map[string]*dialog)}
}

// acquire reserves an existing dialog, or a new one when id is empty.
func (d *dialogs) acquire(id string) (*dialog, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var oldest *dialog
	for key, item := range d.byID {
		if item.busy {
			continue
		}
		if d.now().Sub(item.usedAt) > dialogTTL {
			delete(d.byID, key)
			continue
		}
		if oldest == nil || item.usedAt.Before(oldest.usedAt) {
			oldest = item
		}
	}
	item := d.byID[id]
	if id != "" && item == nil {
		return nil, errors.New("unknown or expired dialog; omit dialog to start a new one and repeat the context")
	}
	if item != nil && item.busy {
		return nil, errors.New("this dialog is still answering the previous question; wait for that answer")
	}
	if d.active >= maxActive {
		return nil, errors.New("too many investigations are running; retry later")
	}
	if item == nil {
		// At most maxActive dialogs are busy, so a full map always has an idle one.
		if len(d.byID) >= maxDialogs {
			delete(d.byID, oldest.id)
		}
		s := d.newSession()
		s.SystemPrompt = session.DefaultSystemPrompt + agentPrompt
		s.MaxHistoryTurns = maxDialogTurns
		item = &dialog{id: rand.Text(), session: s}
		d.byID[item.id] = item
	}
	item.busy = true
	d.active++
	return item, nil
}

func (d *dialogs) release(item *dialog) {
	d.mu.Lock()
	defer d.mu.Unlock()
	item.busy = false
	item.usedAt = d.now()
	d.active--
}
