package session

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/memory"
	"github.com/rendicott/marble/internal/model"
)

// Registry holds live sessions and coordinates persistence.
type Registry struct {
	mu        sync.RWMutex
	sessions  map[string]*Session
	runner    *Runner
	store     *memory.Store
	sqldb     *db.DB
	workspace string
	model     string
	diskIndex map[string]memory.SessionMeta

	// Optional process managers (set by main).
	OnSessionClose func(sessionID string)
	// OnSessionIdle is called when a turn ends (busy→idle). Used by Clerk (ADR-0023).
	OnSessionIdle func(s *Session)
	// OnSessionBusy is called when a turn starts. Used by Clerk (ADR-0023).
	OnSessionBusy func(sessionID string)
	// OnUserMessage is called after a user message is accepted. Used by Clerk snippets.
	OnUserMessage func(sessionID, display string)
	// OnSessionOpen is called when a session becomes live (create or load).
	// Used by turn sinks (ADR-0028) to Subscribe() without touching the turn loop.
	OnSessionOpen func(s *Session)
}

// NewRegistry creates a registry. sqldb may be limp (non-writable).
func NewRegistry(runner *Runner, store *memory.Store, sqldb *db.DB, workspace, modelName string) *Registry {
	r := &Registry{
		sessions:  make(map[string]*Session),
		runner:    runner,
		store:     store,
		sqldb:     sqldb,
		workspace: workspace,
		model:     modelName,
		diskIndex: make(map[string]memory.SessionMeta),
	}
	if store != nil {
		r.refreshDiskIndex()
	}
	return r
}

// DB returns the sqlite wrapper (may be limp).
func (r *Registry) DB() *db.DB { return r.sqldb }

// GetComputerID returns the bound peer computer for a session.
func (r *Registry) GetComputerID(sessionID string) (string, error) {
	if s, ok := r.Get(sessionID); ok {
		s.mu.Lock()
		cid := s.ComputerID
		s.mu.Unlock()
		if cid != "" {
			return cid, nil
		}
	}
	if r.sqldb == nil {
		return "", nil
	}
	return r.sqldb.GetSessionComputerID(sessionID)
}

// SetComputerID binds a session to a computer (ADR-0020).
func (r *Registry) SetComputerID(sessionID, computerID string) error {
	if r.sqldb != nil && r.sqldb.Writable() {
		if err := r.sqldb.SetSessionComputerID(sessionID, computerID); err != nil {
			return err
		}
	}
	s, err := r.EnsureLoaded(sessionID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ComputerID = computerID
	s.dirty = true
	s.mu.Unlock()
	return r.PersistSession(s)
}

// GetBrowserProfile returns the session's local browser profile override.
func (r *Registry) GetBrowserProfile(sessionID string) (string, error) {
	if s, ok := r.Get(sessionID); ok {
		s.mu.Lock()
		p := s.BrowserProfile
		s.mu.Unlock()
		if p != "" {
			return p, nil
		}
	}
	if r.sqldb == nil {
		return "", nil
	}
	return r.sqldb.GetSessionBrowserProfile(sessionID)
}

// SetBrowserProfile stores a configured profile name on the session (ADR-0044).
func (r *Registry) SetBrowserProfile(sessionID, profile string) error {
	if r.sqldb != nil && r.sqldb.Writable() {
		if err := r.sqldb.SetSessionBrowserProfile(sessionID, profile); err != nil {
			return err
		}
	}
	s, err := r.EnsureLoaded(sessionID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.BrowserProfile = profile
	s.dirty = true
	s.mu.Unlock()
	return r.PersistSession(s)
}

// SetLastPeerAction records the latest computer_* blurb on a loaded session (session info).
func (r *Registry) SetLastPeerAction(sessionID, summary string) {
	if r == nil || sessionID == "" {
		return
	}
	s, ok := r.Get(sessionID)
	if !ok {
		return
	}
	s.SetLastPeerAction(summary)
}

// Runner returns the agent runner (may be nil before wire).
func (r *Registry) Runner() *Runner { return r.runner }

func (r *Registry) refreshDiskIndex() {
	if r.store == nil {
		return
	}
	metas, err := r.store.ListSessionMeta()
	if err != nil {
		log.Printf("memory index: %v", err)
		return
	}
	idx := make(map[string]memory.SessionMeta, len(metas))
	for _, m := range metas {
		idx[m.ID] = m
	}
	r.diskIndex = idx
}

// Create adds a new user session with a short id.
func (r *Registry) Create(title string) *Session {
	return r.create(title, "user", "")
}

// CreateSystem adds a system-agent session (ADR-0005 Q4).
func (r *Registry) CreateSystem(title, parentID string) *Session {
	return r.create(title, "system", parentID)
}

func (r *Registry) create(title, kind, parentID string) *Session {
	id := memory.NewSessionID()
	for i := 0; i < 5; i++ {
		r.mu.RLock()
		_, live := r.sessions[id]
		_, disk := r.diskIndex[id]
		r.mu.RUnlock()
		if !live && !disk {
			break
		}
		id = memory.NewSessionID()
	}
	s := newSession(id, title)
	s.Kind = kind
	if s.Kind == "" {
		s.Kind = "user"
	}
	s.ParentID = parentID
	// New user sessions start on the saved catalog default when that model
	// can still take a chat turn. Otherwise ModelID stays empty and the
	// harness launch model is used. System sessions stay on the launch model.
	if s.Kind == "user" {
		if id := r.availableDefaultModelID(); id != "" {
			s.ModelID = id
		}
	}
	// Explicit create titles (system agents, cron-named sessions) stay pinned.
	if s.Kind == "system" {
		s.TitleCustom = true
	} else if t := strings.TrimSpace(title); t != "" && !strings.EqualFold(t, "New session") {
		s.TitleCustom = true
	}
	s.dirty = true
	r.bindSession(s)
	r.mu.Lock()
	r.sessions[id] = s
	r.mu.Unlock()
	_ = r.PersistSession(s)
	r.syncSessionRow(s)
	r.notifyOpen(s)
	return s
}

// availableDefaultModelID is the catalog slug to pin, or "" for the launch model.
func (r *Registry) availableDefaultModelID() string {
	if r == nil || r.sqldb == nil || !r.sqldb.Writable() {
		return ""
	}
	id, err := r.sqldb.AvailableDefaultModelID()
	if err != nil {
		return ""
	}
	return id
}

func (r *Registry) notifyOpen(s *Session) {
	if r != nil && r.OnSessionOpen != nil && s != nil {
		r.OnSessionOpen(s)
	}
}

func (r *Registry) bindSession(s *Session) {
	if r == nil || s == nil {
		return
	}
	s.searchFlush = r.flushSearch
	s.onIdle = func() {
		if r.runner != nil {
			r.runner.submitNextQueued(s)
		}
	}
}

// ForEachLive calls fn for every in-memory session (no disk-only rows).
func (r *Registry) ForEachLive(fn func(*Session)) {
	if r == nil || fn == nil {
		return
	}
	r.mu.RLock()
	ss := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		ss = append(ss, s)
	}
	r.mu.RUnlock()
	for _, s := range ss {
		fn(s)
	}
}

// SetSessionTitle permanently renames a session (title_custom=true). Empty title rejected.
func (r *Registry) SetSessionTitle(id, title string) (*Session, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, fmt.Errorf("title required")
	}
	if len(title) > 120 {
		title = title[:120]
	}
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.Title = title
	s.TitleCustom = true
	s.UpdatedAt = time.Now()
	s.dirty = true
	s.mu.Unlock()
	_ = r.PersistSession(s)
	r.syncSessionRow(s)
	s.publish(Event{
		Type:        "session_meta",
		SessionID:   s.ID,
		Title:       title,
		TitleCustom: true,
		At:          time.Now(),
	})
	return s, nil
}

// SetSessionReasoningEffort sets none|low|medium|high (empty clears to provider default).
// Allowed while busy so operator can adjust mid-turn for the next model call.
func (r *Registry) SetSessionReasoningEffort(id, effort string) (*Session, error) {
	raw := strings.TrimSpace(effort)
	norm := model.NormalizeReasoningEffort(raw)
	if raw != "" && norm == "" {
		return nil, fmt.Errorf("reasoning_effort must be none, low, medium, or high")
	}
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.ReasoningEffort = norm
	s.UpdatedAt = time.Now()
	s.dirty = true
	s.mu.Unlock()
	_ = r.PersistSession(s)
	r.syncSessionRow(s)
	return s, nil
}

// SetSessionSinkOverrides replaces the per-session sink inherit/on/off map (ADR-0028).
func (r *Registry) SetSessionSinkOverrides(id string, ov map[string]string) (*Session, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	for k, v := range ov {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || v == "inherit" || v == SinkOn || v == SinkOff {
			continue
		}
		return nil, fmt.Errorf("sink override for %s must be inherit, on, or off", k)
	}
	s.SetSinkOverrides(ov)
	_ = r.PersistSession(s)
	r.syncSessionRow(s)
	return s, nil
}

// Get returns a loaded live session.
func (r *Registry) Get(id string) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sessions[id]
	return s, ok
}

// EnsureLoaded loads a session from disk into the live map if needed, and
// cold-open trims it when it is oversized. Callers that only read or preview
// must use ensureLoadedNoTrim so a GET does not mutate (see Trim dry-run).
func (r *Registry) EnsureLoaded(id string) (*Session, error) {
	return r.ensureLoaded(id, true)
}

// EnsureLoadedNoTrim loads a session without the cold-open trim side effect.
// Read-only and preview subroutes must use this: a GET that reports dry_run
// must not mutate the transcript.
func (r *Registry) EnsureLoadedNoTrim(id string) (*Session, error) {
	return r.ensureLoaded(id, false)
}

func (r *Registry) ensureLoaded(id string, coldTrim bool) (*Session, error) {
	if s, ok := r.Get(id); ok {
		return s, nil
	}
	if r.store == nil {
		return nil, fmt.Errorf("session not found")
	}
	doc, err := r.store.ReadSession(id)
	if err != nil {
		return nil, fmt.Errorf("session not found")
	}
	s := newSession(doc.ID, doc.Title)
	s.LoadFromDoc(doc)
	r.bindSession(s)
	if r.sqldb != nil && r.sqldb.Writable() {
		if cid, err := r.sqldb.GetSessionComputerID(id); err == nil {
			s.ComputerID = cid
		}
		if bp, err := r.sqldb.GetSessionBrowserProfile(id); err == nil {
			s.BrowserProfile = bp
		}
	}
	r.mu.Lock()
	if existing, ok := r.sessions[id]; ok {
		r.mu.Unlock()
		return existing, nil
	}
	r.sessions[id] = s
	r.mu.Unlock()
	// Cold-open trim runs outside r.mu. trimLoaded takes BeginExclusive
	// (the same turn lock as postMessage) and persists, so holding r.mu
	// here would invert the lock order. The session looks busy for that
	// window and a concurrent postMessage is rejected; below the size
	// threshold AutoTrimIfIdle returns without taking the lock.
	// Skipped for preview/read loads: a GET must not mutate the transcript.
	if coldTrim {
		r.AutoTrimIfIdle(s)
	}
	r.syncSessionRow(s)
	r.notifyOpen(s)
	return s, nil
}

// List returns session summaries (live + disk), newest first.
func (r *Registry) List() []Summary {
	r.mu.RLock()
	live := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		live = append(live, s)
	}
	disk := make([]memory.SessionMeta, 0, len(r.diskIndex))
	for _, m := range r.diskIndex {
		disk = append(disk, m)
	}
	r.mu.RUnlock()

	seen := make(map[string]bool)
	out := make([]Summary, 0, len(live)+len(disk))
	liveByID := make(map[string]*Session, len(live))

	for _, s := range live {
		out = append(out, s.Summary())
		seen[s.ID] = true
		liveByID[s.ID] = s
	}
	for _, m := range disk {
		if seen[m.ID] {
			continue
		}
		kind := m.Kind
		if kind == "" {
			kind = "user"
		}
		out = append(out, Summary{
			ID:           m.ID,
			Title:        m.Title,
			Kind:         kind,
			ParentID:     m.ParentID,
			CreatedAt:    m.CreatedAt,
			UpdatedAt:    m.UpdatedAt,
			ClosedAt:     m.ClosedAt,
			Status:       m.Status,
			MessageCount: m.MessageCount,
			Busy:         false,
			Loaded:       false,
			Dirty:        false,
			AgentCWD:     m.AgentCWD,
		})
	}
	// Prefer DB list when writable for closed flags accuracy
	if r.sqldb != nil && r.sqldb.Writable() {
		if rows, err := r.sqldb.ListSessions(true); err == nil {
			byID := make(map[string]Summary, len(out))
			for _, s := range out {
				byID[s.ID] = s
			}
			for _, row := range rows {
				sum := byID[row.ID]
				sum.ID = row.ID
				sum.Title = row.Title
				sum.Status = row.Status
				sum.MessageCount = row.MessageCount
				sum.Dirty = row.Dirty
				if t, err := time.Parse(time.RFC3339, row.CreatedAt); err == nil {
					sum.CreatedAt = t
				}
				if t, err := time.Parse(time.RFC3339, row.UpdatedAt); err == nil {
					sum.UpdatedAt = t
				}
				if row.ClosedAt.Valid {
					if t, err := time.Parse(time.RFC3339, row.ClosedAt.String); err == nil {
						sum.ClosedAt = &t
					}
				}
				// preserve busy/loaded from live
				if liveSess, ok := liveByID[row.ID]; ok {
					ls := liveSess.Summary()
					sum.Busy = ls.Busy
					sum.Loaded = true
				} else if sum.AgentCWD == "" {
					sum.AgentCWD = row.AgentCWD
				}
				byID[row.ID] = sum
			}
			out = out[:0]
			for _, s := range byID {
				out = append(out, s)
			}
		}
	}

	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].UpdatedAt.After(out[i].UpdatedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// PostUserMessage routes a message to a session via the runner.
// actor may be nil in open mode.
func (r *Registry) PostUserMessage(id, text string, actor *Actor) error {
	return r.PostUserMessageWithAttachments(id, text, actor, nil)
}

// PostUserMessageWithAttachments includes staged attachment ids (ADR-0019).
func (r *Registry) PostUserMessageWithAttachments(id, text string, actor *Actor, attachmentIDs []string) error {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return err
	}
	if s.Status == "closed" {
		return fmt.Errorf("session is closed")
	}
	return r.postUserMessageOpts(s, text, actor, attachmentIDs, TurnOpts{})
}

// PostUserMessageWithOpts is PostUserMessageWithAttachments plus turn-scoped routing (ADR-0030).
func (r *Registry) PostUserMessageWithOpts(id, text string, actor *Actor, attachmentIDs []string, opts TurnOpts) error {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return err
	}
	if s.Status == "closed" {
		return fmt.Errorf("session is closed")
	}
	return r.postUserMessageOpts(s, text, actor, attachmentIDs, opts)
}

func (r *Registry) postUserMessageOpts(s *Session, text string, actor *Actor, attachmentIDs []string, opts TurnOpts) error {
	_, _, err := r.postOrEnqueueUser(s, text, actor, attachmentIDs, opts)
	return err
}

// PostOrEnqueueUser starts a turn, or queues the message when a turn is busy.
func (r *Registry) PostOrEnqueueUser(id, text string, actor *Actor, attachmentIDs []string, opts TurnOpts) (queued bool, item QueuedMessage, err error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return false, QueuedMessage{}, err
	}
	if s.Status == "closed" {
		return false, QueuedMessage{}, fmt.Errorf("session is closed")
	}
	return r.postOrEnqueueUser(s, text, actor, attachmentIDs, opts)
}

func (r *Registry) postOrEnqueueUser(s *Session, text string, actor *Actor, attachmentIDs []string, opts TurnOpts) (bool, QueuedMessage, error) {
	if r.runner.postMessage(s, text, false, actor, opts, attachmentIDs) {
		return false, QueuedMessage{}, nil
	}
	if s.Status == "closed" {
		return false, QueuedMessage{}, fmt.Errorf("session is closed")
	}
	item, err := r.runner.enqueueMessage(s, text, false, actor, opts, attachmentIDs)
	if err != nil {
		return false, QueuedMessage{}, err
	}
	return true, item, nil
}

// ListQueued returns messages waiting for the current turn.
func (r *Registry) ListQueued(id string) ([]QueuedMessage, error) {
	s, err := r.EnsureLoadedNoTrim(id)
	if err != nil {
		return nil, err
	}
	return s.QueuedMessages(), nil
}

// CancelQueued drops a waiting user message.
func (r *Registry) CancelQueued(id, queueID string) error {
	s, err := r.EnsureLoadedNoTrim(id)
	if err != nil {
		return err
	}
	return s.CancelQueued(queueID)
}

// LogActorEventEmail records an attributed operator action (ADR-0017 Q17).
// Does not inject chat/model noise.
func (r *Registry) LogActorEventEmail(sessionID, action, email, name string) {
	s, err := r.EnsureLoaded(sessionID)
	if err != nil {
		return
	}
	detail := action
	if email != "" {
		detail = action + " by=" + email
		if name != "" {
			detail += " name=" + name
		}
	}
	r.logEvent(s, "actor_action", "system", detail, "", "", "", nil, nil, nil, nil, nil, "", "")
}

// Stop requests cancel of the in-flight turn (ADR-0010).
// Returns errBusy-style not-busy when session is idle.
func (r *Registry) Stop(id string) error {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return err
	}
	if !s.RequestStop() {
		return errNotBusy
	}
	return nil
}

// Progress returns turn progress for a session (active or last completed).
func (r *Registry) Progress(id string) (TurnProgress, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return TurnProgress{}, err
	}
	return s.Progress(), nil
}

// SetSessionModel sets durable catalog model_id for a session (ADR-0018).
// modelID empty clears to process default. Applies on the *next* turn (current turn already resolved).
// Safe to call while a turn is busy (agent tool path); closed sessions are rejected.
// Non-empty modelID must exist and be enabled in the catalog.
func (r *Registry) SetSessionModel(id, modelID string) (*Session, EffectiveModel, error) {
	return r.setSessionModel(id, modelID, true)
}

// SetSessionModelUI is like SetSessionModel but rejects when the session is busy (PATCH / UI).
func (r *Registry) SetSessionModelUI(id, modelID string) (*Session, EffectiveModel, error) {
	return r.setSessionModel(id, modelID, false)
}

func (r *Registry) setSessionModel(id, modelID string, allowBusy bool) (*Session, EffectiveModel, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, EffectiveModel{}, err
	}
	s.mu.Lock()
	if s.Status == "closed" {
		s.mu.Unlock()
		return nil, EffectiveModel{}, fmt.Errorf("session is closed")
	}
	if s.busy && !allowBusy {
		s.mu.Unlock()
		return nil, EffectiveModel{}, errBusy
	}
	wasBusy := s.busy
	s.mu.Unlock()

	modelID = strings.TrimSpace(modelID)
	if modelID == ProcessCatalogID {
		modelID = ""
	}
	// Validate catalog entry exists when selecting a non-process model.
	if modelID != "" {
		if r.sqldb == nil || !r.sqldb.Writable() {
			return nil, EffectiveModel{}, fmt.Errorf("model catalog unavailable")
		}
		row, err := r.sqldb.GetModelCatalog(modelID)
		if err != nil || row == nil {
			return nil, EffectiveModel{}, fmt.Errorf("model_id %q not in catalog — add it under Settings → Models first (or pass empty for process default)", modelID)
		}
		if !row.Enabled {
			return nil, EffectiveModel{}, fmt.Errorf("model_id %q is disabled in the catalog", modelID)
		}
		if db.NormalizeModelKind(row.Kind) == "image" {
			return nil, EffectiveModel{}, fmt.Errorf("model_id %q is an image-generation model; pick a chat model and use the generate_image tool", modelID)
		}
	}

	s.mu.Lock()
	s.ModelID = modelID
	if modelID != "" {
		s.AgentPresetID = ""
	}
	s.dirty = true
	s.UpdatedAt = time.Now()
	s.mu.Unlock()

	em := r.runner.resolveEffective(s, TurnOpts{})
	s.mu.Lock()
	s.ProviderModel = em.Model
	storedID := s.ModelID
	s.mu.Unlock()

	r.syncSessionRow(s)
	_ = r.PersistSession(s)

	// Advisory when history likely exceeds new budget (Q17) — estimate only
	if r.runner != nil {
		s.mu.Lock()
		est := estimateAll(s.history)
		s.mu.Unlock()
		if est > em.Budget() {
			r.runner.advisory(s, fmt.Sprintf(
				"[harness] history ~%d tokens exceeds new model budget %d; next turn will trim/auto-compact",
				est, em.Budget(),
			))
		}
		if wasBusy {
			r.runner.advisory(s, fmt.Sprintf(
				"[harness] model_id set to %q for next turn (current turn keeps its already-resolved model)",
				func() string {
					if storedID == "" {
						return "process"
					}
					return storedID
				}(),
			))
		}
	}

	s.publish(Event{
		Type:          "session_meta",
		ModelID:       storedID,
		AgentPresetID: "",
		Model:         em.Model,
		ModelEff:      em.Public(),
	})
	return s, em, nil
}

// SetSessionAgentPreset locks the session to a subprocess preset (ADR-0030).
// Empty clears the lock. Mutually exclusive with model_id.
func (r *Registry) SetSessionAgentPreset(id, presetID string) (*Session, error) {
	return r.setSessionAgentPreset(id, presetID, true)
}

// SetSessionAgentPresetUI rejects while busy.
func (r *Registry) SetSessionAgentPresetUI(id, presetID string) (*Session, error) {
	return r.setSessionAgentPreset(id, presetID, false)
}

func (r *Registry) setSessionAgentPreset(id, presetID string, allowBusy bool) (*Session, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.Status == "closed" {
		s.mu.Unlock()
		return nil, fmt.Errorf("session is closed")
	}
	if s.busy && !allowBusy {
		s.mu.Unlock()
		return nil, errBusy
	}
	s.mu.Unlock()

	presetID = strings.TrimSpace(presetID)
	presetID = strings.TrimPrefix(presetID, "agent:")
	if presetID != "" {
		if r.sqldb == nil || !r.sqldb.Writable() {
			return nil, fmt.Errorf("agent presets unavailable")
		}
		row, err := r.sqldb.GetAgentPreset(presetID)
		if err != nil || row == nil {
			return nil, fmt.Errorf("agent preset %q not found", presetID)
		}
		if !row.Enabled {
			return nil, fmt.Errorf("agent preset %q is disabled", presetID)
		}
	}

	s.mu.Lock()
	s.AgentPresetID = presetID
	if presetID != "" {
		s.ModelID = ""
	}
	s.dirty = true
	s.UpdatedAt = time.Now()
	stored := s.AgentPresetID
	s.mu.Unlock()

	r.syncSessionRow(s)
	_ = r.PersistSession(s)
	s.publish(Event{
		Type:          "session_meta",
		ModelID:       "",
		AgentPresetID: stored,
	})
	return s, nil
}

// SetSessionAgentCWD sets the project directory for routed subprocess turns.
// rel is relative to the workspace; empty means the workspace root.
// The directory must already exist. Rejects while the session is busy.
func (r *Registry) SetSessionAgentCWD(id, rel string) (*Session, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.Status == "closed" {
		s.mu.Unlock()
		return nil, fmt.Errorf("session is closed")
	}
	if s.busy {
		s.mu.Unlock()
		return nil, errBusy
	}
	s.mu.Unlock()

	rel, err = NormalizeAgentCWD(rel)
	if err != nil {
		return nil, err
	}
	if rel != "" {
		abs, jerr := agentproc.JoinUnderWorkspace(r.workspace, rel)
		if jerr != nil {
			return nil, jerr
		}
		st, serr := os.Stat(abs)
		if serr != nil {
			return nil, fmt.Errorf("project directory %q: %w", rel, serr)
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("project directory %q is not a directory", rel)
		}
	}

	s.mu.Lock()
	s.AgentCWD = rel
	s.dirty = true
	s.UpdatedAt = time.Now()
	stored := s.AgentCWD
	s.mu.Unlock()

	r.syncSessionRow(s)
	_ = r.PersistSession(s)
	s.publish(Event{Type: "session_meta", AgentCWD: &stored})
	return s, nil
}

// SetSessionSubprocessContext sets or clears the ADR-0031 session override.
func (r *Registry) SetSessionSubprocessContext(id string, spec agentproc.ContextSpec, clear bool) (*Session, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.Status == "closed" {
		s.mu.Unlock()
		return nil, fmt.Errorf("session is closed")
	}
	if clear {
		s.subprocessContext = agentproc.ContextSpec{}
	} else {
		s.subprocessContext = spec
		s.subprocessContext.Set = true
	}
	s.dirty = true
	s.UpdatedAt = time.Now()
	s.mu.Unlock()
	r.syncSessionRow(s)
	_ = r.PersistSession(s)
	return s, nil
}

// SessionFallbackChain returns the per-session override, if any.
func (r *Registry) SessionFallbackChain(id string) ([]string, bool, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyStringSlice(s.FallbackChain), s.FallbackChainSet, nil
}

// SetSessionFallbackChain sets a per-session override of the global fallback chain.
// inherit=true clears the override so the session uses Settings → Models.
// An empty chain with inherit=false means this session does not fall back.
func (r *Registry) SetSessionFallbackChain(id string, chain []string, inherit bool) (*Session, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.Status == "closed" {
		s.mu.Unlock()
		return nil, fmt.Errorf("session is closed")
	}
	s.mu.Unlock()

	var stored []string
	if !inherit {
		var verr error
		stored, verr = ValidateFallbackChainIDs(r.sqldb, chain)
		if verr != nil {
			return nil, verr
		}
	}

	s.mu.Lock()
	if inherit {
		s.FallbackChain = nil
		s.FallbackChainSet = false
	} else {
		s.FallbackChain = stored
		s.FallbackChainSet = true
	}
	s.dirty = true
	s.UpdatedAt = time.Now()
	s.mu.Unlock()

	r.syncSessionRow(s)
	_ = r.PersistSession(s)
	return s, nil
}

// EffectiveModelFor returns resolve for session (interactive opts).
func (r *Registry) EffectiveModelFor(id string) (EffectiveModel, error) {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return EffectiveModel{}, err
	}
	return r.runner.resolveEffective(s, TurnOpts{}), nil
}

var errNotBusy = fmt.Errorf("session not busy")

// IsNotBusy reports whether err means stop was rejected because idle.
func IsNotBusy(err error) bool {
	return err == errNotBusy
}

// Close flushes the session, marks closed, updates DB.
func (r *Registry) Close(id string) error {
	s, err := r.EnsureLoaded(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return errBusy
	}
	now := time.Now()
	s.Status = "closed"
	s.ClosedAt = &now
	s.UpdatedAt = now
	s.dirty = true
	s.mu.Unlock()

	if r.OnSessionClose != nil {
		r.OnSessionClose(id)
	}

	if err := r.PersistSession(s); err != nil {
		return err
	}
	if r.sqldb != nil && r.sqldb.Writable() {
		_ = r.sqldb.MarkClosed(id, now)
		r.syncSessionRow(s)
	}

	r.mu.Lock()
	delete(r.sessions, id)
	if r.store != nil {
		if doc, err := r.store.ReadSession(id); err == nil {
			r.diskIndex[id] = doc.SessionMeta
		}
	}
	r.mu.Unlock()

	s.publish(Event{Type: "status", Status: "closed"})
	return nil
}

// PersistSession writes markdown session file.
func (r *Registry) PersistSession(s *Session) error {
	if r.store == nil || s == nil {
		return nil
	}
	doc := s.SnapshotDoc(r.workspace, r.model)
	if err := r.store.WriteSession(doc); err != nil {
		return err
	}
	s.clearDirty()
	r.mu.Lock()
	r.diskIndex[s.ID] = doc.SessionMeta
	r.mu.Unlock()
	r.syncSessionRow(s)
	return nil
}

// PersistDirty flushes all dirty live sessions to Markdown.
func (r *Registry) PersistDirty() (flushed int, err error) {
	r.mu.RLock()
	list := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		if s.IsDirty() {
			list = append(list, s)
		}
	}
	r.mu.RUnlock()

	var firstErr error
	for _, s := range list {
		if e := r.PersistSession(s); e != nil {
			if firstErr == nil {
				firstErr = e
			}
			log.Printf("persist %s: %v", s.ID, e)
			continue
		}
		flushed++
	}
	return flushed, firstErr
}

// DirtyCount returns number of dirty live sessions.
func (r *Registry) DirtyCount() int {
	r.mu.RLock()
	list := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		list = append(list, s)
	}
	r.mu.RUnlock()
	n := 0
	for _, s := range list {
		if s.IsDirty() {
			n++
		}
	}
	return n
}

// LiveCount returns loaded session count.
func (r *Registry) LiveCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.sessions)
}

// CompactToday runs daily compaction for the local calendar day if activity exists.
func (r *Registry) CompactToday() error {
	if r.store == nil {
		return nil
	}
	return r.store.CompactDailyIfNeeded(time.Now())
}

// Store returns the markdown store.
func (r *Registry) Store() *memory.Store {
	return r.store
}

// RunMaintenance prune + blob GC (normal mode only).
func (r *Registry) RunMaintenance() (pruned, blobs int, err error) {
	if r.sqldb == nil || !r.sqldb.Writable() {
		return 0, 0, nil
	}
	maxClosed := r.sqldb.SettingInt("closed_session_max_age_days", 4)
	ids, err := r.sqldb.PruneClosed(maxClosed)
	if err != nil {
		return 0, 0, err
	}
	pruned = len(ids)
	for _, id := range ids {
		n, e := r.sqldb.DeleteSessionBlobs(id)
		blobs += n
		if e != nil && err == nil {
			err = e
		}
		if _, e2 := r.sqldb.DeleteSessionAttachments(id); e2 != nil && err == nil {
			err = e2
		}
		// ADR-0023: drop clerk dashboard state with the pruned session
		_ = r.sqldb.DeleteClerkState(id)
		_ = r.sqldb.DeleteSessionSearch(id)
		r.forgetSession(id)
	}
	if n, e := r.sqldb.GCStagedAttachments(0); e == nil {
		blobs += n
	}
	maxBlob := r.sqldb.SettingInt("blob_max_age_days", 4)
	n, e := r.sqldb.GCBlobs(maxBlob)
	blobs += n
	if e != nil && err == nil {
		err = e
	}
	return pruned, blobs, err
}

// forgetSession drops a session from the live map and disk index. Markdown
// files are left in place.
func (r *Registry) forgetSession(id string) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	delete(r.sessions, id)
	delete(r.diskIndex, id)
	r.mu.Unlock()
}

// ForgetSessions unloads purged sessions from memory so List() cannot revive them
// from the disk index. Markdown files are left in place.
func (r *Registry) ForgetSessions(ids []string) {
	if r == nil {
		return
	}
	for _, id := range ids {
		r.forgetSession(id)
	}
}

var errBusy = fmt.Errorf("session busy")

// IsBusy reports whether err is the busy error.
func IsBusy(err error) bool {
	return err == errBusy
}
