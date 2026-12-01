package session

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Fork copies srcID into a new user session (transcript, model, preset, cwd,
// subprocess context, and the other fields SnapshotDoc carries) whose parent
// is the source. When text or attachmentIDs is non-empty, that payload is
// posted as the new session's first user turn. An empty payload only forks.
func (r *Registry) Fork(srcID, text string, actor *Actor, attachmentIDs []string, opts TurnOpts) (Summary, error) {
	if r == nil {
		return Summary{}, errors.New("session not found")
	}
	src, err := r.EnsureLoaded(srcID)
	if err != nil {
		return Summary{}, errors.New("session not found")
	}
	if src.Status == "closed" {
		return Summary{}, errors.New("session is closed")
	}
	if src.IsBusy() {
		return Summary{}, errBusy
	}

	doc := src.SnapshotDoc(r.workspace, r.model)
	title := forkTitle(doc.Title)
	newSess := r.create(title, "user", srcID)
	now := time.Now().UTC()
	doc.ID = newSess.ID
	doc.Title = title
	doc.TitleCustom = true
	doc.Kind = "user"
	doc.ParentID = srcID
	doc.CreatedAt = now
	doc.UpdatedAt = now
	doc.ClosedAt = nil
	doc.Status = "active"
	doc.MessageCount = len(doc.Messages)
	// LoadFromDoc keeps the source model (it replaces the catalog default create pins).
	newSess.LoadFromDoc(doc)
	if err := r.PersistSession(newSess); err != nil {
		return Summary{}, err
	}

	if strings.TrimSpace(text) != "" || len(attachmentIDs) > 0 {
		if r.runner == nil {
			return Summary{}, errors.New("runner not configured")
		}
		if err := r.PostUserMessageWithOpts(newSess.ID, text, actor, attachmentIDs, opts); err != nil {
			return Summary{}, err
		}
	}
	return newSess.Summary(), nil
}

// forkTitle is "Fork · " plus the source title, capped at 120 runes.
func forkTitle(src string) string {
	const max = 120
	title := "Fork · " + strings.TrimSpace(src)
	if utf8.RuneCountInString(title) <= max {
		return title
	}
	runes := []rune(title)
	return string(runes[:max-1]) + "…"
}
