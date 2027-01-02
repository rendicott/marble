package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rendicott/marble/internal/auth"
	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/clerk"
	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/cron"
	"github.com/rendicott/marble/internal/mcp"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/mpub"
	"github.com/rendicott/marble/internal/peerhub"
	"github.com/rendicott/marble/internal/session"
	"github.com/rendicott/marble/internal/shellpolicy"
	"github.com/rendicott/marble/internal/sink"
	"github.com/rendicott/marble/internal/tools"
	"github.com/rendicott/marble/internal/tts"
	"github.com/rendicott/marble/internal/watch"
	"github.com/rendicott/marble/internal/web"
	"github.com/rendicott/marble/internal/workspacefs"
)

// Server is the HTTP API + static UI host.
type Server struct {
	Cfg      config.Config
	Client   *model.Client
	Registry *session.Registry
	Daemon   *session.Daemon
	WS       *workspacefs.FS
	MCP      *mcp.Manager
	TTS      *tts.Manager
	Browser  *browser.Manager
	Sinks    *sink.Manager
	Policy   *shellpolicy.Policy
	Tools    *tools.Registry
	Mpub     *mpub.Store
	Cron     *cron.Manager
	Watch    *watch.Manager
	Auth     *auth.Manager
	PeerHub  *peerhub.Hub
	Clerk    *clerk.Manager
	// sealedTokens maps pairing_id → device_token once (pair confirm → peer poll).
	sealedTokens map[string]string
	enrollLimit  enrollLimiter // failed grant claims per address (ADR-0036)
	Mux          *http.ServeMux
}

// New constructs the HTTP server with routes.
func New(cfg config.Config, client *model.Client, reg *session.Registry, daemon *session.Daemon, ws *workspacefs.FS) *Server {
	s := &Server{Cfg: cfg, Client: client, Registry: reg, Daemon: daemon, WS: ws, Mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	if s.Auth != nil {
		s.Auth.RegisterRoutes(s.Mux)
	}
	s.Mux.HandleFunc("/api/health", s.handleHealth)
	s.Mux.HandleFunc("/api/sessions", s.handleSessions)
	s.Mux.HandleFunc("/api/sessions/", s.handleSessionSub)
	s.Mux.HandleFunc("/api/models", s.handleModels)
	s.Mux.HandleFunc("/api/models/", s.handleModels)
	s.Mux.HandleFunc("/api/agent-presets", s.handleAgentPresetsPublic)
	s.Mux.HandleFunc("/api/workspace", s.handleWorkspace)
	s.Mux.HandleFunc("/api/workspace/", s.handleWorkspace)
	s.Mux.HandleFunc("/api/settings", s.handleSettings)
	s.Mux.HandleFunc("/api/settings/", s.handleSettings)
	s.Mux.HandleFunc("/api/prompt", s.handlePrompt)
	s.Mux.HandleFunc("/api/cron", s.handleCron)
	s.Mux.HandleFunc("/api/cron/", s.handleCron)
	s.Mux.HandleFunc("/api/computers", s.handleComputers)
	s.Mux.HandleFunc("/api/computers/", s.handleComputers)
	s.Mux.HandleFunc("/api/clerk", s.handleClerk)
	s.Mux.HandleFunc("/api/clerk/", s.handleClerk)
	s.Mux.HandleFunc("/api/tool-log", s.handleToolLog)
	s.Mux.HandleFunc("/api/tool-log/", s.handleToolLog)
	s.Mux.HandleFunc("/api/memory-index", s.handleMemoryIndex)
	s.Mux.HandleFunc("/api/memory-index/", s.handleMemoryIndex)
	s.Mux.HandleFunc("/api/tts/status", s.handleTTSStatus)
	// Tailscale-reachable confirm Accept/Deny (before SPA catch-all)
	s.Mux.HandleFunc("/confirm/", s.handleConfirmPage)
	// mpub before SPA catch-all (ADR-0009)
	s.Mux.HandleFunc("/mpub", s.handleMpub)
	s.Mux.HandleFunc("/mpub/", s.handleMpub)
	s.Mux.Handle("/", web.Handler())
}

// Handler returns the root handler with security headers, auth middleware + logging.
func (s *Server) Handler() http.Handler {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lw := &statusWriter{ResponseWriter: w, code: 200}
		s.Mux.ServeHTTP(lw, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, lw.code, time.Since(start).Round(time.Millisecond))
	})
	if s.Auth != nil {
		h = s.Auth.Middleware(h)
	}
	h = globalSecurityHeaders(h)
	return h
}

// globalSecurityHeaders applies baseline headers to all responses (SPA + API).
// Stricter CSP is set only on /mpub (see setMpubSecurityHeaders).
func globalSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

// Hijack supports WebSocket upgrades through the logging wrapper (ADR-0020 peer WS).
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack not supported")
	}
	return h.Hijack()
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

var _ http.Flusher = (*statusWriter)(nil)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Google mode + anonymous: minimal public probe (no paths, model URL, or internal status).
	if s.Auth != nil && s.Auth.Enabled() && auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":          true,
			"auth_mode":   "google",
			"tls_enabled": s.Cfg.TLSEnabled(),
			"detail":      "authenticate for full health",
		})
		return
	}
	ctx := r.Context()
	modelOK := true
	modelErr := ""
	if s.Client != nil {
		if !s.Client.HealthKnown() {
			hctx, cancel := context.WithTimeout(ctx, model.HealthProbeTimeout)
			_ = s.Client.Probe(hctx)
			cancel()
		}
		modelOK = s.Client.ModelOK()
		modelErr = s.Client.LastHealthError()
	}
	out := map[string]interface{}{
		"ok":              true,
		"model_ok":        modelOK,
		"model_error":     modelErr,
		"base_url":        s.Cfg.BaseURL,
		"model":           s.Cfg.Model,
		"context_limit":   s.Cfg.ContextLimit,
		"max_output":      s.Cfg.MaxOutput,
		"context_reserve": s.Cfg.ContextReserve,
		"budget":          s.Cfg.Budget(),
		"workspace":       s.Cfg.Workspace,
		"memory":          s.Cfg.Memory,
	}
	if d := s.db(); d != nil && d.Writable() {
		if total, enabled, err := d.CountModelCatalog(); err == nil {
			out["model_catalog_count"] = total
			out["model_catalog_enabled"] = enabled
		}
	}
	for k, v := range s.Cfg.ModelAuthPublic() {
		out[k] = v
	}
	for k, v := range s.Cfg.AuthPublicHealth() {
		out[k] = v
	}
	if s.Registry != nil {
		if store := s.Registry.Store(); store != nil {
			for k, v := range store.Health() {
				out[k] = v
			}
		}
	}
	if s.Daemon != nil {
		for k, v := range s.Daemon.Health() {
			out[k] = v
		}
	}
	if s.MCP != nil {
		for k, v := range s.MCP.Health() {
			out[k] = v
		}
	}
	if s.TTS != nil {
		st := s.TTS.Status()
		out["tts_enabled"] = st.Enabled
		out["tts_provider"] = st.Provider
		out["tts_configured"] = st.Configured
		out["tts_ready"] = st.Ready
		if st.ReadyHint != "" {
			out["tts_ready_hint"] = st.ReadyHint
		}
		if st.LastError != "" {
			out["tts_last_error"] = st.LastError
		}
	}
	if s.Sinks != nil {
		st := s.Sinks.Status()
		out["sinks_configured"] = st["configured"]
		out["sinks_count"] = st["sinks"]
		out["sinks_enabled"] = st["enabled"]
	}
	if s.Mpub != nil {
		out["mpub_count"] = s.Mpub.Count()
		out["mpub_path"] = "/mpub"
	}
	if s.Watch != nil {
		for k, v := range s.Watch.Health() {
			out[k] = v
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list := s.Registry.List()
		s.markCronSessions(list)
		writeJSON(w, http.StatusOK, map[string]interface{}{"sessions": list})
	case http.MethodPost:
		var body struct {
			Title  string                   `json:"title"`
			Client *session.ClientAdvertise `json:"client"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sess := s.Registry.Create(body.Title)
		// ADR-0025: body client is normative; header-only ⇒ name without protocol.
		applyClientAdvertise(sess, body.Client, r.Header.Get("X-Marble-Client"))
		sum := sess.Summary()
		s.markCronSession(&sum)
		writeJSON(w, http.StatusCreated, sum)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleSessionSearch serves GET /api/sessions/search?q= (ADR-0037).
// Operator auth only: the route is not in isPublicPath. A non-writable
// marble.db is 503. The body is id, description, and updated_at — no snippet.
func (s *Server) handleSessionSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.Registry == nil || s.Registry.DB() == nil || !s.Registry.DB().Writable() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search unavailable"})
		return
	}
	hits, err := s.Registry.SearchSessions(r.URL.Query().Get("q"))
	if err != nil {
		if errors.Is(err, session.ErrSearchUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search unavailable"})
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]sessionSearchHit, 0, len(hits))
	for _, h := range hits {
		out = append(out, sessionSearchHit{
			ID:          h.ID,
			Description: h.Description,
			UpdatedAt:   h.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"hits": out})
}

type sessionSearchHit struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	UpdatedAt   string `json:"updated_at"`
}

// markCronSessions sets Summary.Cron / CronJobs for list rows (ADR-0015 UI badge).
func (s *Server) markCronSessions(list []session.Summary) {
	bound := map[string][]string{}
	if s.Cron != nil {
		bound = s.Cron.BoundSessions()
	}
	for i := range list {
		if names, ok := bound[list[i].ID]; ok {
			list[i].Cron = true
			list[i].CronJobs = names
		} else if isCronTitle(list[i].Title) {
			list[i].Cron = true
		}
	}
}

func (s *Server) markCronSession(sum *session.Summary) {
	if sum == nil {
		return
	}
	if s.Cron != nil {
		if names, ok := s.Cron.BoundSessions()[sum.ID]; ok {
			sum.Cron = true
			sum.CronJobs = names
			return
		}
	}
	if isCronTitle(sum.Title) {
		sum.Cron = true
	}
}

func isCronTitle(title string) bool {
	t := strings.TrimSpace(title)
	return strings.HasPrefix(strings.ToLower(t), "cron:")
}

func (s *Server) handleSessionSub(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	path = strings.Trim(path, "/")
	if path == "" {
		http.NotFound(w, r)
		return
	}
	// ADR-0037. Not a session id — generated ids are 10 characters, and this
	// must stay off isPublicPath so only an operator session can call it.
	if path == "search" {
		s.handleSessionSearch(w, r)
		return
	}
	parts := strings.Split(path, "/")
	id := parts[0]

	if len(parts) == 2 && parts[1] == "close" {
		s.handleClose(w, r, id)
		return
	}
	if len(parts) == 2 && parts[1] == "info" {
		s.handleSessionInfo(w, r, id)
		return
	}
	if len(parts) == 2 && parts[1] == "progress" {
		s.handleSessionProgress(w, r, id)
		return
	}
	if len(parts) == 2 && parts[1] == "pending" {
		s.handleSessionPending(w, r, id)
		return
	}
	if len(parts) == 2 && parts[1] == "queue" {
		s.handleSessionQueue(w, r, id)
		return
	}
	if len(parts) == 3 && parts[1] == "queue" {
		s.handleSessionQueueCancel(w, r, id, parts[2])
		return
	}
	if len(parts) == 2 && parts[1] == "stop" {
		s.handleSessionStop(w, r, id)
		return
	}
	if len(parts) == 4 && parts[1] == "watches" && parts[3] == "cancel" {
		s.handleWatchCancel(w, r, id, parts[2])
		return
	}
	if len(parts) >= 2 && parts[1] == "attachments" {
		s.handleSessionAttachments(w, r, id, parts[2:])
		return
	}
	if len(parts) >= 2 && parts[1] == "tts" {
		// ADR-0027: allowed while busy — handler does not start a turn.
		s.handleSessionTTS(w, r, id, parts[2:])
		return
	}

	// A session open may cold-trim; subroutes must not, because GET /trim is a
	// preview and a load side effect would mutate what it promised not to change.
	coldTrim := len(parts) == 1 && r.Method == http.MethodGet
	var (
		sess *session.Session
		err  error
	)
	if coldTrim {
		sess, err = s.Registry.EnsureLoaded(id)
	} else {
		sess, err = s.Registry.EnsureLoadedNoTrim(id)
	}
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			sum := sess.Summary()
			s.markCronSession(&sum)
			var me map[string]interface{}
			if s.Registry != nil {
				if em, err := s.Registry.EffectiveModelFor(id); err == nil {
					me = em.Public()
					sum.Model = em.Model
					sum.ImageLimit = sess.ImageLimitFor(em)
				}
			}
			msgs, total, hasMore, paginated, bad := sessionTranscriptPage(sess, r)
			if bad != "" {
				http.Error(w, bad, http.StatusBadRequest)
				return
			}
			// message_count stays the full transcript length (Summary), not the page.
			out := map[string]interface{}{
				"session":         sum,
				"messages":        msgs,
				"model_effective": me,
			}
			if paginated {
				out["total"] = total
				out["has_more"] = hasMore
			}
			if s.Sinks != nil {
				out["sinks"] = s.Sinks.PublicSinks()
			}
			writeJSON(w, http.StatusOK, out)
			return
		case http.MethodPatch:
			s.handleSessionPatch(w, r, id)
			return
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
	}

	switch parts[1] {
	case "messages":
		s.handleMessages(w, r, id)
	case "events":
		s.handleEvents(w, r, sess)
	case "computer":
		s.handleSessionComputer(w, r, id)
	case "overage-rescue":
		s.handleOverageRescue(w, r, id)
	case "fork":
		s.handleSessionFork(w, r, id)
	case "trim":
		s.handleSessionTrim(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

// sessionTranscriptPage reads ?limit=&before= for GET /api/sessions/{id}.
// With neither param it returns the full transcript and paginated=false so
// the response shape stays {session, messages, model_effective, sinks}.
// limit <= 0 and an unknown before id are rejected. limit absent with before
// set returns every row strictly before that id.
func sessionTranscriptPage(sess *session.Session, r *http.Request) (msgs []session.Message, total int, hasMore, paginated bool, bad string) {
	q := r.URL.Query()
	_, limitSet := q["limit"]
	_, beforeSet := q["before"]
	if !limitSet && !beforeSet {
		return sess.UIMessages(), 0, false, false, ""
	}
	limit := 0
	if limitSet {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n <= 0 {
			return nil, 0, false, true, "bad limit"
		}
		limit = n
	}
	before := ""
	if beforeSet {
		before = q.Get("before")
		if before == "" {
			return nil, 0, false, true, "bad before"
		}
	}
	var ok bool
	msgs, total, hasMore, ok = sess.UIMessagesWindow(limit, before)
	if !ok {
		return nil, 0, false, true, "before not found"
	}
	if msgs == nil {
		msgs = []session.Message{}
	}
	return msgs, total, hasMore, true, ""
}

// handleSessionInfo serves GET /api/sessions/{id}/info (ADR-0008).
func (s *Server) handleSessionInfo(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	info, err := s.Registry.Info(id)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	if s.Tools != nil {
		info.SetAvailableTools(s.Tools.Catalog())
	} else {
		info.SetAvailableTools(tools.NativeCatalog())
	}
	// Cron badge fields for session info modal
	if s.Cron != nil {
		if names, ok := s.Cron.BoundSessions()[id]; ok {
			info.Session.Cron = true
			info.Session.CronJobs = names
		}
	}
	if !info.Session.Cron && isCronTitle(info.Session.Title) {
		info.Session.Cron = true
	}
	info.TTS = s.sessionTTSInfo(id)
	writeJSON(w, http.StatusOK, info)
}

// handleSessionProgress serves GET /api/sessions/{id}/progress (ADR-0010).
func (s *Server) handleSessionProgress(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	prog, err := s.Registry.Progress(id)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, prog)
}

// handleSessionStop serves POST /api/sessions/{id}/stop (ADR-0010).
func (s *Server) handleSessionStop(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	u := auth.UserFromContext(r.Context())
	auth.LogAction("stop", "session="+id, u)
	if s.Registry != nil {
		email, name := "", ""
		if u != nil {
			email, name = u.Email, u.Name
		}
		s.Registry.LogActorEventEmail(id, "stop", email, name)
	}
	if err := s.Registry.Stop(id); err != nil {
		if session.IsNotBusy(err) {
			http.Error(w, "session not busy", http.StatusConflict)
			return
		}
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status": "stopping",
		"id":     id,
	})
}

func (s *Server) handleClose(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.Registry.Close(id); err != nil {
		if session.IsBusy(err) {
			http.Error(w, "session busy", http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_ = s.Registry.CompactToday()
	writeJSON(w, http.StatusOK, map[string]string{"status": "closed", "id": id})
}

func (s *Server) handleSessionPatch(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		ModelID         *string           `json:"model_id"`
		AgentPresetID   *string           `json:"agent_preset_id"`
		AgentCWD        *string           `json:"agent_cwd"`
		Title           *string           `json:"title"`
		ReasoningEffort *string           `json:"reasoning_effort"`
		SinkOverrides   map[string]string `json:"sink_overrides"`
		// ImageLimit is a number (1-100), "model", or "default".
		ImageLimit json.RawMessage `json:"image_limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if body.ModelID == nil && body.AgentPresetID == nil && body.AgentCWD == nil && body.Title == nil && body.ReasoningEffort == nil && body.SinkOverrides == nil && len(body.ImageLimit) == 0 {
		http.Error(w, "model_id, agent_preset_id, agent_cwd, title, reasoning_effort, sink_overrides, or image_limit required", http.StatusBadRequest)
		return
	}

	u := auth.UserFromContext(r.Context())
	var sess *session.Session
	var em session.EffectiveModel
	var err error

	// Title rename (permanent pin) — allowed while busy.
	if body.Title != nil {
		sess, err = s.Registry.SetSessionTitle(id, *body.Title)
		if err != nil {
			if strings.Contains(err.Error(), "required") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		auth.LogAction("session_rename", "session="+id+" title="+*body.Title, u)
	}

	if body.ModelID != nil {
		// UI PATCH model: reject while busy (ADR-0018 Q11).
		sess, em, err = s.Registry.SetSessionModelUI(id, *body.ModelID)
		if err != nil {
			if session.IsBusy(err) {
				http.Error(w, "session busy", http.StatusConflict)
				return
			}
			if strings.Contains(err.Error(), "closed") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		auth.LogAction("session_set_model", "session="+id+" model_id="+*body.ModelID, u)
	}

	if body.AgentPresetID != nil {
		sess, err = s.Registry.SetSessionAgentPresetUI(id, *body.AgentPresetID)
		if err != nil {
			if session.IsBusy(err) {
				http.Error(w, "session busy", http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		auth.LogAction("session_set_agent_preset", "session="+id+" preset="+*body.AgentPresetID, u)
	}

	if body.AgentCWD != nil {
		sess, err = s.Registry.SetSessionAgentCWD(id, *body.AgentCWD)
		if err != nil {
			if session.IsBusy(err) {
				http.Error(w, "session busy", http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		auth.LogAction("session_set_agent_cwd", "session="+id+" cwd="+*body.AgentCWD, u)
	}

	if body.ReasoningEffort != nil {
		sess, err = s.Registry.SetSessionReasoningEffort(id, *body.ReasoningEffort)
		if err != nil {
			if strings.Contains(err.Error(), "reasoning_effort") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		auth.LogAction("session_set_reasoning", "session="+id+" effort="+*body.ReasoningEffort, u)
	}

	if len(body.ImageLimit) > 0 {
		raw := strings.Trim(strings.TrimSpace(string(body.ImageLimit)), `"`)
		if raw == "null" {
			raw = ""
		}
		sess, err = s.Registry.SetSessionImageLimit(id, raw)
		if err != nil {
			if strings.Contains(err.Error(), "image_limit") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		auth.LogAction("session_set_image_limit", "session="+id+" image_limit="+raw, u)
	}

	if body.SinkOverrides != nil {
		sess, err = s.Registry.SetSessionSinkOverrides(id, body.SinkOverrides)
		if err != nil {
			if strings.Contains(err.Error(), "sink override") {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		auth.LogAction("session_set_sinks", "session="+id, u)
	}

	if sess == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	sum := sess.Summary()
	s.markCronSession(&sum)
	out := map[string]interface{}{"session": sum}
	if body.ModelID != nil {
		sum.Model = em.Model
		sum.ImageLimit = sess.ImageLimitFor(em)
		out["session"] = sum
		out["model_effective"] = em.Public()
	} else if s.Registry != nil {
		if eff, e2 := s.Registry.EffectiveModelFor(id); e2 == nil {
			sum.Model = eff.Model
			sum.ImageLimit = sess.ImageLimitFor(eff)
			out["session"] = sum
			out["model_effective"] = eff.Public()
		}
	}
	if s.Sinks != nil {
		out["sinks"] = s.Sinks.PublicSinks()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Content       string                   `json:"content"`
		AttachmentIDs []string                 `json:"attachment_ids"`
		Client        *session.ClientAdvertise `json:"client"`
		AgentPresetID string                   `json:"agent_preset_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Content) == "" && len(body.AttachmentIDs) == 0 {
		http.Error(w, "content or attachment_ids required", http.StatusBadRequest)
		return
	}
	// ADR-0025 Q7: last postMessage may override sticky client for this turn.
	if sess, err := s.Registry.EnsureLoaded(id); err == nil && sess != nil {
		applyClientAdvertise(sess, body.Client, r.Header.Get("X-Marble-Client"))
	}
	var actor *session.Actor
	if u := auth.UserFromContext(r.Context()); u != nil {
		actor = &session.Actor{Email: u.Email, Name: u.Name, Sub: u.Sub}
	}
	opts := session.TurnOpts{AgentPresetID: strings.TrimSpace(body.AgentPresetID)}
	queued, item, err := s.Registry.PostOrEnqueueUser(id, body.Content, actor, body.AttachmentIDs, opts)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if queued {
		writeJSON(w, http.StatusAccepted, map[string]interface{}{
			"status": "queued",
			"id":     item.ID,
			"item":   item,
		})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

// applyClientAdvertise sets sticky client from body (normative) or header-only name (Q8).
// If body is nil and header is empty, sticky is left unchanged.
func applyClientAdvertise(sess *session.Session, body *session.ClientAdvertise, headerName string) {
	if sess == nil {
		return
	}
	if body != nil {
		sess.SetClientAdvertise(body)
		return
	}
	headerName = strings.TrimSpace(headerName)
	if headerName == "" {
		return
	}
	// Header-only ⇒ name without protocol (no enrichment assumptions).
	sess.SetClientAdvertise(&session.ClientAdvertise{Name: headerName, Protocol: 0})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		if sw, ok2 := w.(*statusWriter); ok2 {
			if f, ok3 := sw.ResponseWriter.(http.Flusher); ok3 {
				flusher = f
				ok = true
			}
		}
	}
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Disable proxy buffering (nginx etc.) so turn events flush promptly.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch := sess.Subscribe()
	defer sess.Unsubscribe(ch)

	// hello tells the client to resync transcript (SSE has no catch-up).
	fmt.Fprintf(w, "event: hello\ndata: {\"session_id\":%q,\"resync\":true}\n\n", sess.ID)
	flusher.Flush()

	notify := r.Context().Done()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-notify:
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
