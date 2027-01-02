package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/tools"
)

// Runner owns shared deps for agent turns.
type Runner struct {
	Cfg    config.Config
	Client *model.Client
	Tools  *tools.Registry
	Reg    *Registry // set after construction for DB logging

	// CatalogGet optional override for tests; default uses Reg.sqldb.
	CatalogGet CatalogLookup

	// FillPresentationAudio optionally fills phase.audio for Wonderstand eager TTS (ADR-0027 M4).
	// Best-effort; must not fail the turn. May be nil.
	FillPresentationAudio func(sessionID, messageID string, pres *Presentation)

	clientMu    sync.Mutex
	clientCache map[string]*model.Client

	// learnedImageMax: base_url+model → image cap parsed from a provider 400.
	// Covers the process model (no catalog row) and survives until restart.
	imageMaxMu      sync.Mutex
	learnedImageMax map[string]int

	// promptSkew: base_url+model → cumulative provider/estimate prompt tokens.
	// Feeds the adaptive preflight margin. Process-lifetime only.
	skewMu     sync.Mutex
	promptSkew map[string]promptSkewAccum
}

// PostUserMessage appends a user message and runs the agent loop in a new goroutine.
// actor may be nil (open mode / anonymous).
func (r *Runner) PostUserMessage(s *Session, text string, actor *Actor) bool {
	return r.PostUserMessageWithAttachments(s, text, actor, nil)
}

// PostUserMessageWithAttachments commits optional staged attachment ids (ADR-0019).
// A message sent while the turn is busy is queued and submitted when the turn ends.
func (r *Runner) PostUserMessageWithAttachments(s *Session, text string, actor *Actor, attachmentIDs []string) bool {
	if r.postMessage(s, text, false, actor, TurnOpts{}, attachmentIDs) {
		return true
	}
	s.mu.Lock()
	closed := s.Status == "closed"
	s.mu.Unlock()
	if closed {
		return false
	}
	_, err := r.enqueueMessage(s, text, false, actor, TurnOpts{}, attachmentIDs)
	return err == nil
}

// PostContinuation injects a scheduled continuation prompt (same as user turn).
// If the session is busy the prompt is queued and submitted when the turn ends.
func (r *Runner) PostContinuation(s *Session, text string) bool {
	return r.EnqueueContinuation(s, text)
}

// PostCron injects a cron fire prompt (ADR-0015/0018). modelID is optional catalog pin for this fire only.
func (r *Runner) PostCron(s *Session, text, modelID string) bool {
	return r.postMessage(s, text, true, nil, TurnOpts{CronModelID: strings.TrimSpace(modelID)}, nil)
}

func (r *Runner) postMessage(s *Session, text string, continuation bool, actor *Actor, opts TurnOpts, attachmentIDs []string) bool {
	text = strings.TrimSpace(text)
	if text == "" && len(attachmentIDs) == 0 {
		return true
	}
	// Build multimodal content before taking busy lock validation for attachments
	content, uis, err := r.buildUserContent(s.ID, text, attachmentIDs)
	if err != nil && len(attachmentIDs) > 0 {
		// Never drop the typed text. Overflow is handled inside buildUserContent;
		// remaining resolve errors fall back to plain text plus a harness note.
		content = model.ContentFromText(text)
		content = appendHarnessNote(content, "[harness] attachment processing failed: "+err.Error()+". The typed message was kept; attachments were not inlined.")
		uis = nil
		err = nil
	}
	if err != nil {
		// no attachments path: empty text already handled
		content = model.ContentFromText(text)
	}
	if !s.tryBeginTurn() {
		return false
	}
	// A human message starts a new tool-row budget. Same-turn auto-continue
	// does not: it would otherwise reset MaxToolIters and let a poll loop
	// mint another full budget (session 0whrek7q5t). A continuation that
	// fires after the session has been idle past toolChainIdleReset is a
	// new turn (cron, scheduled continuation) and does reset.
	if shouldResetToolChain(continuation, s.lastTurnEnded(), time.Now()) {
		s.resetToolChain()
	}
	s.setTurnOpts(opts)
	if r.Reg != nil && r.Reg.OnSessionBusy != nil {
		r.Reg.OnSessionBusy(s.ID)
	}

	display := text
	if display == "" && len(uis) > 0 {
		display = uis[0].Name
		if len(uis) > 1 {
			display = fmt.Sprintf("%d attachments", len(uis))
		}
	}

	s.mu.Lock()
	// Auto-title from latest user message unless operator pinned a custom name.
	// System agents and cron-titled sessions never auto-title.
	// Wonderstand: strip visual-mode envelope and keep "ws: " prefix (client branding).
	titleUpdated := false
	if !continuation && shouldAutoTitleLocked(s) && strings.TrimSpace(display) != "" {
		nt := deriveAutoTitle(s.Title, display, s.ClientName)
		if nt != "" && nt != s.Title {
			s.Title = nt
			titleUpdated = true
		}
	}
	uid := s.nextID("m")
	titleSnap := s.Title
	customSnap := s.TitleCustom
	s.mu.Unlock()

	// Copy user uploads into the workspace before the model sees the turn.
	// Disk IO stays off s.mu. A failed copy does not fail the send.
	if len(uis) > 0 {
		note := r.copyUserUploads(s.ID, uid, uis)
		content = appendHarnessNote(content, note)
	}

	s.mu.Lock()
	um := Message{
		ID:          uid,
		Role:        "user",
		Content:     display,
		CreatedAt:   time.Now(),
		Attachments: uis,
	}
	if actor != nil {
		um.UserEmail = actor.Email
		um.UserName = actor.Name
		um.UserSub = actor.Sub
	}
	s.appendUI(um)
	// Model history: never identity (ADR-0017 Q13). Multimodal sentinels (ADR-0019).
	s.history = append(s.history, model.Message{Role: "user", Content: content})
	s.mu.Unlock()

	if titleUpdated {
		s.publish(Event{
			Type:        "session_meta",
			SessionID:   s.ID,
			Title:       titleSnap,
			TitleCustom: customSnap,
			At:          time.Now(),
		})
	}
	if r.Reg != nil && r.Reg.OnUserMessage != nil && !continuation {
		r.Reg.OnUserMessage(s.ID, display)
	}

	// Commit staged attachments
	if r.Reg != nil && r.Reg.sqldb != nil && r.Reg.sqldb.Writable() && len(attachmentIDs) > 0 {
		ids := make([]string, 0, len(uis))
		for _, u := range uis {
			ids = append(ids, u.ID)
		}
		_ = r.Reg.sqldb.CommitAttachments(s.ID, uid, ids, "user_upload")
	}

	if r.Reg != nil {
		est := estimateTokens(display)
		kind := "user_message"
		if continuation {
			kind = "continuation"
		}
		meta := ""
		if len(uis) > 0 {
			ids := make([]string, len(uis))
			for i, u := range uis {
				ids[i] = u.ID
			}
			meta = attMetaJSON(ids)
		}
		r.Reg.logEventMeta(s, kind, "user", display, "", "", "", nil, nil, intPtr(est), nil, nil, "", "", meta)
		r.Reg.syncSessionRow(s)
	}

	s.publish(Event{Type: "message", Message: &um})
	s.publish(Event{Type: "status", Status: "running"})

	go r.runTurn(s)
	return true
}

func (r *Runner) runTurn(s *Session) {
	defer func() {
		// Size guardrail at turn end, while this goroutine still holds busy.
		// The per-iteration check covers a runaway that is still going.
		if r.Reg != nil {
			if res, err := r.Reg.autoTrimInTurn(s); err != nil {
				r.advisory(s, "[harness] auto-trim failed: "+err.Error())
			} else if res.Action == "trimmed" {
				r.advisory(s, fmt.Sprintf("[harness] auto-trim: stubbed %d tool rows (%d → %d bytes)",
					res.StubbedMessages, res.BeforeBytes, res.AfterBytes))
			}
		}
		s.endTurn()
		r.submitNextQueued(s)
		// Let other harnesses use any desktop peer this turn locked.
		if r.Tools != nil && r.Tools.PeerHub != nil {
			r.Tools.PeerHub.ReleaseLocks(s.ID)
		}
		if r.Reg != nil {
			r.Reg.syncSessionRow(s)
			// ADR-0023 Clerk: enqueue idle summary after any busy→idle
			if r.Reg.OnSessionIdle != nil && !s.IsBusy() {
				r.Reg.OnSessionIdle(s)
			}
		}
	}()

	opts := s.takeTurnOpts()
	em := r.resolveEffective(s, opts)
	// Persist last effective provider string (KD12)
	s.mu.Lock()
	s.ProviderModel = em.Model
	s.mu.Unlock()
	if em.Advisory != "" {
		r.advisory(s, em.Advisory)
	}

	hard := r.Cfg.MaxToolIters
	soft := r.Cfg.ToolRoundSoft
	if soft <= 0 {
		soft = 65
	}
	if hard <= 0 {
		hard = 80
	}

	s.initTurnProgress(hard, soft)
	s.appendStep(TurnStep{Kind: "starting", Detail: fmt.Sprintf("turn started model=%s source=%s", em.Model, em.Source)})
	s.publishTurnProgress()

	hardWall := r.Cfg.HardWall
	if hardWall <= 0 {
		hardWall = 2 * time.Hour
	}
	ctx, cancel := context.WithTimeout(context.Background(), hardWall)
	defer cancel()
	s.setTurnCancel(cancel)

	userText := lastUserText(s)
	isCont := strings.HasPrefix(strings.TrimSpace(userText), "[scheduled continuation]")
	if !isCont {
		if pid, note := r.ResolveAgentPresetID(s, opts); pid != "" {
			if r.Reg != nil && r.Reg.sqldb != nil {
				if row, err := r.Reg.sqldb.GetAgentPreset(pid); err == nil && row != nil {
					r.runRoutedTurn(s, ctx, row, opts)
					return
				}
			}
			if note == "" {
				note = "[harness] agent preset unavailable; using Marble model"
			}
			r.advisory(s, note)
		} else if note != "" {
			r.advisory(s, note)
		}
	}

	client := r.clientFor(em)
	em, client, fallbackTried := r.maybeHealthFallback(s, em, client)
	s.mu.Lock()
	s.ProviderModel = em.Model
	s.mu.Unlock()
	var toolSpecs []model.ToolSpec
	if em.CapTools && r.Tools != nil {
		toolSpecs = r.Tools.Specs()
	} else if !em.CapTools {
		r.advisory(s, "[harness] model has cap_tools=false; tools omitted for this turn")
	}
	toolEst := estimateTools(toolSpecs)
	budget := em.Budget()

	readPaths := map[string]bool{}
	highUsageStreak := 0
	turnStart := time.Now()
	toolRounds := 0
	softWallLastAt := time.Time{} // throttle soft-wall advisories (was every model call)
	var lastReportedIn, lastReportedOut *int
	stopNote := ""

	tc := &tools.TurnContext{
		SessionID:   s.ID,
		SessionKind: s.Kind,
		ReadPaths:   readPaths,
		Ctx:         ctx,
		HistoryTurns: func() []agentproc.TurnText {
			return sessionTurns(s)
		},
		SubprocessContext: func() agentproc.ContextSpec {
			return s.subprocessContextSpec()
		},
		GetUsage: func() map[string]interface{} {
			return r.usageSnapshot(s, em, toolEst, lastReportedIn, lastReportedOut)
		},
		Compact: func(style string, keepLast int) (string, error) {
			return r.compactSession(ctx, s, style, keepLast, em)
		},
		OnAttachment: func(a tools.Attachment) {
			// attach_file — ephemeral SSE only (ADR-0005)
			s.publish(Event{
				Type: "attachment",
				Attachment: &AttachmentInfo{
					Path: a.Path, Name: a.Name, Inline: a.Inline,
					Mime: a.Mime, Size: a.Size, Preview: a.Preview,
				},
			})
		},
		OnChatAttachment: func(a tools.Attachment) {
			// message_attach — durable UI (ADR-0019 KD7)
			s.mu.Lock()
			uid := s.nextID("a")
			um := Message{
				ID:        uid,
				Role:      "attachment",
				Content:   a.Name,
				CreatedAt: time.Now(),
				Attachments: []UIAttachment{{
					ID: a.Path, Name: a.Name, MIME: a.Mime, Kind: "document", Size: a.Size,
					SourceURL: a.SourceURL, Alt: a.Alt, Credit: a.Credit,
				}},
			}
			// If path looks like att id, mark as image when mime says so
			if strings.HasPrefix(a.Mime, "image/") {
				um.Attachments[0].Kind = "image"
			}
			s.appendUI(um)
			s.mu.Unlock()
			s.publish(Event{Type: "message", Message: &um})
		},
		OnPeerConfirm: func(confirm map[string]interface{}) {
			// Live Accept/Deny card in harness UI (operator may not have peer access).
			s.publish(Event{Type: "confirm", Confirm: confirm})
		},
		OnPeerAction: func(summary string) {
			s.SetLastPeerAction(summary)
		},
		OnHarnessNote: func(note string) {
			r.advisory(s, note)
		},
	}

	imageTrimNoted := false // one transcript note per turn when images are trimmed
	clampNoted := false     // one note per turn when max_tokens is below max_output
	soulLogged := false     // one prompt_soul event per turn, including later model calls
	for iter := 0; iter < hard; iter++ {
		if err := ctx.Err(); err != nil {
			stopNote = stopMessage(err, s)
			// Hard wall (time): auto-continue unless operator stop.
			if r.shouldAutoContinueOnErr(err, s) {
				r.autoStopAndContinueTC(s, stopNote, "auto:hard-wall", tc)
				return
			}
			// Always leave a visible assistant end-turn so the UI does not look "stuck mid-tool".
			r.forceEndAssistant(s, stopNote, "continue")
			s.finalizeTurnProgress(phaseForErr(err, s), stopNote)
			if errors.Is(err, context.Canceled) || s.Progress().StopRequested {
				s.publish(Event{Type: "harness", Status: stopNote})
			} else {
				s.publish(Event{Type: "error", Error: stopNote})
			}
			if r.Reg != nil {
				r.Reg.logEvent(s, "error", "", stopNote, "", "", "", nil, nil, nil, nil, nil, "", stopNote)
			}
			return
		}

		s.setIter(iter)

		// Tool-row cap spans auto-continue. nearMaxToolIters would schedule
		// another full budget; once the chain is exhausted, stop instead.
		if chain := s.toolChainCount(); stopForToolChain(chain, hard) {
			reason := toolChainStopReason(chain, hard)
			r.forceEndAssistant(s, reason, "continue")
			s.finalizeTurnProgress("error", reason)
			s.publish(Event{Type: "error", Error: reason})
			if r.Reg != nil {
				r.Reg.logEvent(s, "error", "", reason, "", "", "", nil, nil, nil, nil, nil, "", reason)
			}
			return
		}

		// Near max tool iters: hard-stop + force schedule_continuation (do not die mid-work).
		if r.nearMaxToolIters(hard, iter, toolRounds) {
			reason := fmt.Sprintf(
				"Approaching hard max tool iterations (iter %d / hard %d, tool_rounds %d, soft %d, reserve %d). Stopping this turn and auto-continuing.",
				iter, hard, toolRounds, soft, r.Cfg.AutoContinueReserve,
			)
			r.autoStopAndContinueTC(s, reason, "auto:max-iters", tc)
			return
		}

		// Soft wall advisory: first time elapsed ≥ SoftWall, then at most once per SoftWall
		// period (previously every model call after 3m — noisy for long ops turns).
		if toolRounds > 0 && r.Cfg.SoftWall > 0 {
			elapsed := time.Since(turnStart)
			if elapsed >= r.Cfg.SoftWall && (softWallLastAt.IsZero() || time.Since(softWallLastAt) >= r.Cfg.SoftWall) {
				r.advisory(s, fmt.Sprintf(
					"[harness] soft wall: continuous tool work for %s (threshold %s). Still running — will auto-continue near max-tool-iters if needed.",
					elapsed.Round(time.Second), r.Cfg.SoftWall,
				))
				softWallLastAt = time.Now()
			}
		}

		// Same trigger point as auto-compact, but on transcript size rather than
		// token ratio. A session can be under the token budget and still be
		// too large to marshal for the UI.
		if r.Reg != nil {
			if res, err := r.Reg.autoTrimInTurn(s); err != nil {
				r.advisory(s, "[harness] auto-trim failed: "+err.Error())
			} else if res.Action == "trimmed" {
				r.advisory(s, fmt.Sprintf("[harness] auto-trim: stubbed %d tool rows (%d → %d bytes)",
					res.StubbedMessages, res.BeforeBytes, res.AfterBytes))
			}
		}

		s.mu.Lock()
		hist := make([]model.Message, len(s.history))
		copy(hist, s.history)
		s.mu.Unlock()

		// Ephemeral advisories injected into a copy for this call only
		prompt := trimHistory(hist, budget, toolEst)
		// ADR-0013: every-turn soul as second system message (user sessions only)
		prompt = r.injectSoul(s, prompt)
		// ADR-0025 M2: Wonderstand prompt pack when client advertises protocol≥1
		prompt = r.injectWonderstandPromptPack(s, prompt)
		var stripped bool
		prompt, stripped = ApplyCapabilityFilter(prompt, em)
		if stripped {
			r.advisory(s, "[harness] image attachments omitted: active model has no image support (will re-include if you switch to a vision model)")
		}
		estIn := estimateAll(prompt) + toolEst
		ratio := em.UsageRatio(estIn)
		s.setContextUsage(ratio)

		var advisories []string
		if ratio >= r.Cfg.ContextWarnRatio {
			advisories = append(advisories, fmt.Sprintf(
				"[harness] context_usage=%.0f%% (soft warn ≥%.0f%%). Prefer get_context_usage / session_compact if history is large.",
				ratio*100, r.Cfg.ContextWarnRatio*100,
			))
		}
		if toolRounds >= soft {
			reserve := r.Cfg.AutoContinueReserve
			if reserve <= 0 {
				advisories = append(advisories, fmt.Sprintf(
					"[harness] tool rounds=%d soft cap %d. Consider schedule_continuation, compact, or final user update.",
					toolRounds, soft,
				))
			} else {
				advisories = append(advisories, fmt.Sprintf(
					"[harness] tool rounds=%d soft cap %d (hard %d). Prefer finishing or compacting; harness will auto-continue when remaining iters ≤ %d.",
					toolRounds, soft, hard, reserve,
				))
			}
		}
		// ADR-0022: escalate lock advisory
		if tc.Thrash != nil && tc.Thrash.EscalateLock {
			advisories = append(advisories,
				"[harness] escalate lock ON (ADR-0022): desktop/browser clicks hard-blocked. Use computer_confirm, screenshot/snapshot, shell/API, or a different approach — not more identical clicks.",
			)
		}
		// Repeat awareness: the harness knows what was already asked; say so every round.
		if sum := tc.RepeatSummary(3, 4); sum != "" {
			advisories = append(advisories,
				"[harness] repeated calls this turn returned unchanged results: "+sum+
					". Repeating them yields nothing new; change the arguments or the tool, or act on what you already have.",
			)
		}
		// ADR-0041 (b): keep a live watch in view. Not Runner.advisory, which the model never sees.
		if r.Tools != nil {
			if line := r.Tools.Watch.AdvisoryLine(s.ID); line != "" {
				advisories = append(advisories, line)
			}
		}
		// ADR-0022 P3: soft checklist advisory mid long turn
		if toolRounds >= soft/2 && soft > 0 && (tc.Thrash == nil || !tc.Thrash.ChecklistHint) {
			advisories = append(advisories,
				"[harness] multi-step work: write a short checklist to memory or a workspace file (done/pending/evidence). Prefer verifying the user-stated success condition over provider-internal \"completed\".",
			)
			if tc.Thrash == nil {
				tc.Thrash = &tools.ThrashState{}
			}
			tc.Thrash.ChecklistHint = true
		}
		if len(advisories) > 0 {
			note := strings.Join(advisories, "\n")
			if toolRounds == soft || (ratio >= r.Cfg.ContextWarnRatio && toolRounds%10 == 0) ||
				(tc.Thrash != nil && tc.Thrash.EscalateLock && toolRounds%5 == 0) {
				r.advisory(s, note)
			}
			prompt = append([]model.Message{{Role: "system", Content: model.ContentFromText(note)}}, prompt...)
		}

		// Auto-compact path (uses turn em — ADR-0018 KD6)
		if ratio >= r.Cfg.ContextAutoCompactRatio {
			highUsageStreak++
		} else {
			highUsageStreak = 0
		}
		// ADR-0022 KD13: computer-heavy long turns compact earlier
		computerHeavy := toolRounds >= 40 && tc.ComputerHeavyShare(20) >= 0.5
		needCompact := highUsageStreak >= r.Cfg.ContextAutoCompactRounds ||
			(computerHeavy && ratio >= r.Cfg.ContextWarnRatio)
		if needCompact {
			why := fmt.Sprintf("usage ≥%.0f%% for %d rounds", r.Cfg.ContextAutoCompactRatio*100, highUsageStreak)
			if computerHeavy && highUsageStreak < r.Cfg.ContextAutoCompactRounds {
				why = fmt.Sprintf("computer-heavy turn (%.0f%% of last 20 tools are computer_*) at context %.0f%%", tc.ComputerHeavyShare(20)*100, ratio*100)
			}
			r.advisory(s, "[harness] auto-compact: "+why)
			keep := 12
			if computerHeavy {
				keep = 16
			}
			if _, err := r.compactSession(ctx, s, "auto", keep, em); err != nil {
				r.advisory(s, "[harness] auto-compact failed: "+err.Error())
			} else {
				highUsageStreak = 0
				s.mu.Lock()
				hist = make([]model.Message, len(s.history))
				copy(hist, s.history)
				s.mu.Unlock()
				prompt = trimHistory(hist, budget, toolEst)
				prompt = r.injectSoul(s, prompt)
				prompt = r.injectWonderstandPromptPack(s, prompt)
				prompt, _ = ApplyCapabilityFilter(prompt, em)
				estIn = estimateAll(prompt) + toolEst
				s.setContextUsage(em.UsageRatio(estIn))
			}
		}

		s.setPhase("calling_model")
		s.publish(Event{Type: "status", Status: "calling_model"})
		s.publishTurnProgress()

		// Per-request image cap (session setting × model max_images). Trims the
		// outbound copy only; history keeps every image.
		imgLimit := s.ImageLimitFor(em)
		var omittedImgs int
		prompt, omittedImgs = applyImageLimit(prompt, imgLimit.Effective)
		noteRetainedImages(tc, prompt, imgLimit.Effective)
		if omittedImgs > 0 && !imageTrimNoted {
			imageTrimNoted = true
			r.harnessNote(s, fmt.Sprintf(
				"ℹ️ Image limit %d: only the %d most recent image(s) are sent to the model per request; %d older image(s) omitted (still in the transcript). Right-click / long-press 🔧 to change.",
				imgLimit.Effective, imgLimit.Effective, omittedImgs,
			))
		}

		// Unchanged-read stubs may only point at a result the model can still see:
		// this round's prompt (trimHistory may have dropped or cut older ones), or a
		// tool result appended during this round.
		roundPrompt, histMark := prompt, len(hist)
		tc.ResultVisible = func(content string) bool {
			for _, m := range roundPrompt {
				if m.Role == "tool" && m.Content.PlainText() == content {
					return true
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if histMark > len(s.history) {
				return false // compacted mid-round
			}
			for _, m := range s.history[histMark:] {
				if m.Role == "tool" && m.Content.PlainText() == content {
					return true
				}
			}
			return false
		}

		// KD13: materialize only deep clone for Chat (history stays sentinel)
		outbound := r.buildOutbound(s, prompt)
		effort := ""
		s.mu.Lock()
		effort = s.ReasoningEffort
		s.mu.Unlock()
		// A catalog edit mid-turn can flip a selected row to kind=image. Never
		// send that to /chat/completions (it 404s on gpt-image-*).
		if em.Kind == "image" {
			r.forceEndAssistant(s, fmt.Sprintf("[harness] model_id %q is an image-generation model (kind=image) and cannot be the session model. Use the generate_image tool.", em.CatalogID), "continue")
			return
		}
		clampEst := estimateAll(outbound)
		if len(toolSpecs) > 0 {
			clampEst += toolEst
		}
		cl := ClampMaxTokens(em.ContextLimit, em.MaxOutput, clampEst, r.obsRatio(em))
		if !cl.OK {
			reason := fmt.Sprintf("estimated prompt does not fit %s (est %d, window %d, margin %d)", em.Model, clampEst, em.ContextLimit, cl.Margin)
			r.finishContextOverage(s, reason)
			return
		}
		if em.MaxOutput > 0 && cl.MaxTokens < em.MaxOutput && !clampNoted {
			clampNoted = true
			r.advisory(s, fmt.Sprintf("[harness] output budget clamped to %d", cl.MaxTokens))
		}
		if !soulLogged {
			r.notePromptSoul(s, "loop")
			soulLogged = true
		}
		chatOpts := model.ChatOpts{ReasoningEffort: effort, MaxTokens: cl.MaxTokens}
		result, err := r.chatOnceTurn(ctx, s, &em, client, prompt, outbound, toolSpecs, chatOpts, clampEst, tc, &imageTrimNoted)
		if err != nil && ctx.Err() == nil && !s.Progress().StopRequested {
			origErr := err
			for err != nil && model.LooksLikeUnavailable(err) {
				next, nextClient, ok := r.fallbackAfterError(s, em, client, fallbackTried, err)
				if !ok {
					err = origErr
					break
				}
				em = next
				client = nextClient
				s.mu.Lock()
				s.ProviderModel = em.Model
				s.mu.Unlock()
				if em.CapTools && r.Tools != nil {
					toolSpecs = r.Tools.Specs()
				} else {
					toolSpecs = nil
				}
				toolEst = estimateTools(toolSpecs)
				budget = em.Budget()
				prompt, _ = ApplyCapabilityFilter(prompt, em)
				imgLimit = s.ImageLimitFor(em)
				prompt, omittedImgs = applyImageLimit(prompt, imgLimit.Effective)
				noteRetainedImages(tc, prompt, imgLimit.Effective)
				outbound = r.buildOutbound(s, prompt)
				clampEst = estimateAll(outbound)
				if len(toolSpecs) > 0 {
					clampEst += toolEst
				}
				cl = ClampMaxTokens(em.ContextLimit, em.MaxOutput, clampEst, r.obsRatio(em))
				if !cl.OK {
					triedKey := fallbackKey(em)
					fallbackTried[triedKey] = true
					err = origErr
					continue
				}
				chatOpts = model.ChatOpts{ReasoningEffort: effort, MaxTokens: cl.MaxTokens}
				result, err = r.chatOnceTurn(ctx, s, &em, client, prompt, outbound, toolSpecs, chatOpts, clampEst, tc, &imageTrimNoted)
			}
			if err != nil {
				err = origErr
			}
		}
		if err == nil {
			if client != nil {
				client.MarkHealthy()
			}
			if r.Client != nil {
				r.Client.MarkHealthy()
			}
		}
		if err != nil {
			stopNote = stopMessage(err, s)
			lowErr := strings.ToLower(err.Error())
			if strings.Contains(lowErr, "only supported in v1/responses") {
				stopNote = fmt.Sprintf("model %q is only supported in v1/responses, not chat/completions. Register it as kind=image and call the generate_image tool (it cannot be the session model).", em.Model)
			} else if !em.CapImages && strings.Contains(lowErr, "image") {
				// Capability / provider errors surface as harness-visible errors
				stopNote = "model rejected request (images unsupported): " + err.Error()
			}
			if r.shouldAutoContinueOnErr(err, s) {
				r.autoStopAndContinueTC(s, stopNote, "auto:hard-wall", tc)
				return
			}
			kind := "continue"
			phase := phaseForErr(err, s)
			if contextOverageText(err) {
				kind = "context_overage"
				phase = "context_overage"
			} else if tokenHTTP400(err) {
				kind = "plain"
			}
			r.forceEndAssistant(s, stopNote, kind)
			s.finalizeTurnProgress(phase, stopNote)
			if phase == "stopping" || errors.Is(err, context.Canceled) {
				s.publish(Event{Type: "harness", Status: stopNote})
			} else {
				s.publish(Event{Type: "error", Error: stopNote})
			}
			if r.Reg != nil {
				r.Reg.logEvent(s, "error", "", stopNote, "", "", "", nil, nil, nil, nil, nil, "", stopNote)
			}
			return
		}
		if note := strings.TrimSpace(result.ReasoningEffortNote); note != "" {
			r.advisory(s, "[harness] "+note)
		}
		msg := result.Message
		finish := result.FinishReason
		var tin, tout *int
		if result.Usage != nil {
			tin = intPtr(result.Usage.PromptTokens)
			tout = intPtr(result.Usage.CompletionTokens)
			lastReportedIn, lastReportedOut = tin, tout
			if result.Usage.PromptTokens > 0 && clampEst > 0 {
				r.observePromptSkew(em, clampEst, result.Usage.PromptTokens)
			}
		}
		estOut := estimateTokens(msg.Content.PlainText())
		lat := result.LatencyMs
		s.setLastModelLatency(lat)
		thought := model.ThoughtText(msg)
		stepDetail := fmt.Sprintf("finish=%s model=%s", finish, em.Model)
		if thought != "" {
			stepDetail += " · thought_chars=" + itoa(len(thought))
		}
		s.appendStep(TurnStep{
			Kind:    "model_call",
			Iter:    iter,
			Detail:  stepDetail,
			Latency: &lat,
		})
		s.publishTurnProgress()

		if r.Reg != nil {
			logBody := msg.Content.PlainText()
			if thought != "" && logBody == "" {
				logBody = thought
			}
			r.Reg.logModelCall(s, em, "assistant", logBody, tin, tout, intPtr(estIn), intPtr(estOut), &lat, finish, "")
		}

		// ADR-0026: surface model reasoning / interim prose as collapsible thinking
		// rows when the provider actually returns text (many tool-only rounds do not).
		if thought != "" && len(msg.ToolCalls) > 0 {
			r.publishThinking(s, thought, fmt.Sprintf("thinking · model i%d", iter), lat)
		}

		if len(msg.ToolCalls) > 0 {
			toolRounds++
			s.setToolRounds(toolRounds)
			s.mu.Lock()
			s.history = append(s.history, model.Message{
				Role:      "assistant",
				Content:   model.ContentFromText(msg.Content.PlainText()),
				ToolCalls: msg.ToolCalls,
				// Keep reasoning out of default history echo unless we need signatures;
				// ThoughtText already published to UI.
			})
			s.mu.Unlock()

			for i, call := range msg.ToolCalls {
				if err := ctx.Err(); err != nil {
					// Close the rest of this parallel round so history never
					// carries unanswered tool_calls (session 0wjk29hb6x).
					r.completeOpenToolCalls(s, msg.ToolCalls, i,
						"[harness] not run: turn stopped before this call executed. Send a message to resume.",
						em.CapImages)
					stopNote = stopMessage(err, s)
					if r.shouldAutoContinueOnErr(err, s) {
						r.autoStopAndContinueTC(s, stopNote, "auto:hard-wall", tc)
						return
					}
					r.forceEndAssistant(s, stopNote, "continue")
					s.finalizeTurnProgress(phaseForErr(err, s), stopNote)
					s.publish(Event{Type: "harness", Status: stopNote})
					if r.Reg != nil {
						r.Reg.logEvent(s, "error", "", stopNote, "", "", "", nil, nil, nil, nil, nil, "", stopNote)
					}
					return
				}

				name := call.Function.Name
				rawArgs := call.Function.Arguments
				args := tools.RedactPasswordArgs(rawArgs)
				s.setPhase("running_tool")
				s.setCurrentTool(call.ID, name, args, "start")
				s.appendStep(TurnStep{
					Kind:   "tool_start",
					Iter:   iter,
					Tool:   name,
					Detail: truncateOneLine(args, argsPreviewMax),
				})
				s.publish(Event{
					Type: "tool",
					Tool: &ToolInfo{ID: call.ID, Name: name, Args: args, Phase: "start"},
				})
				s.publish(Event{Type: "status", Status: "running"})
				s.publishTurnProgress()

				if r.Reg != nil {
					r.Reg.logEvent(s, "tool_call", "assistant", "", name, call.ID, args, nil, nil, nil, nil, nil, "", "")
				}

				toolResult := r.observeTool(s, name, call.ID, rawArgs, tc)
				skill := loadedSkillName(name, rawArgs, toolResult)

				s.finishCurrentTool(toolResult)
				s.appendStep(TurnStep{
					Kind:   "tool_result",
					Iter:   iter,
					Tool:   name,
					Detail: truncateOneLine(toolResult, resultTailMax),
				})
				s.publish(Event{
					Type: "tool",
					Tool: &ToolInfo{ID: call.ID, Name: name, Args: args, Result: toolResult, Phase: "result", Skill: skill},
				})
				s.publishTurnProgress()

				if r.Reg != nil {
					r.Reg.logEvent(s, "tool_result", "tool", toolResult, name, call.ID, "", nil, nil, nil, nil, nil, "", "")
				}

				s.mu.Lock()
				tm, omitNote := recordToolResultLocked(s, name, call.ID, toolResult, em.CapImages)
				if skill != "" {
					tm.Skill = skill
					if n := len(s.ui); n > 0 {
						s.ui[n-1].Skill = skill
					}
				}
				s.mu.Unlock()
				if omitNote != "" {
					// Never call advisory() while holding s.mu — it re-locks via appendStep
					// (session 0wdd4vkfme: first computer_screenshot wedged the harness).
					r.advisory(s, omitNote)
				}
				s.publish(Event{Type: "message", Message: &tm})
				if stopForToolChain(s.addToolChain(1), hard) {
					// Remaining calls in this parallel round never ran. Record
					// synthetic results so the next send is a complete round
					// (session 0wjk29hb6x: cap stop after c0 left c1 open).
					r.completeOpenToolCalls(s, msg.ToolCalls, i+1,
						"[harness] not run: tool-row cap reached before this call executed. Send a message to resume.",
						em.CapImages)
					reason := toolChainStopReason(s.toolChainCount(), hard)
					r.forceEndAssistant(s, reason, "continue")
					s.finalizeTurnProgress("error", reason)
					s.publish(Event{Type: "error", Error: reason})
					if r.Reg != nil {
						r.Reg.logEvent(s, "error", "", reason, "", "", "", nil, nil, nil, nil, nil, "", reason)
					}
					return
				}
			}
			continue
		}

		content := strings.TrimSpace(msg.Content.PlainText())
		// Prefer final answer in content; if only reasoning was returned, use it as content.
		if content == "" {
			if t := strings.TrimSpace(msg.Reasoning); t != "" {
				content = t
			} else {
				content = "(empty model response)"
			}
		} else if rsn := strings.TrimSpace(msg.Reasoning); rsn != "" && rsn != content {
			// Show chain-of-thought as a thinking row above the final answer.
			r.publishThinking(s, rsn, fmt.Sprintf("thinking · model i%d", iter), lat)
		}
		// ADR-0025: optional presentation on final assistant only (Q5); clamp never fails turn (Q6).
		pres := enrichPresentationFromContent(content)
		s.setPhase("finishing")
		s.publishTurnProgress()

		s.mu.Lock()
		aid := s.nextID("m")
		s.mu.Unlock()

		// ADR-0027 M4: optional eager neural audio on Wonderstand sessions.
		if pres != nil && r.FillPresentationAudio != nil {
			name, proto := s.ClientAdvertiseSnapshot()
			if IsWonderstandProtocol(name, proto) {
				r.FillPresentationAudio(s.ID, aid, pres)
			}
		}

		s.mu.Lock()
		am := Message{
			ID:           aid,
			Role:         "assistant",
			Content:      content,
			CreatedAt:    time.Now(),
			Presentation: pres,
		}
		s.appendUI(am)
		s.history = append(s.history, model.Message{Role: "assistant", Content: model.ContentFromText(content)})
		s.mu.Unlock()
		if r.Reg != nil {
			meta := PresentationMetaJSON(pres)
			r.Reg.logEventMeta(s, "assistant_message", "assistant", content, "", "", "", tin, tout, nil, intPtr(estOut), &lat, finish, "", meta)
			r.Reg.syncSessionRow(s)
		}
		s.publish(Event{Type: "message", Message: &am})
		// ADR-0041 (c): a status note for the operator; ending with a live watch is correct.
		if r.Tools != nil {
			if note := r.Tools.Watch.TurnEndNote(s.ID); note != "" {
				r.advisory(s, note)
				if r.Reg != nil {
					r.Reg.logEvent(s, "watch_open_at_turn_end", "system", note, "", "", "", nil, nil, nil, nil, nil, "", "")
				}
			}
		}
		// endTurn defer finalizes as complete
		return
	}

	p := s.Progress()
	msg := fmt.Sprintf("exceeded hard max tool iterations (%d soft=%d) after iter %d tool_rounds %d",
		hard, soft, p.Iter, p.ToolRounds)
	// Safety net if near-max check was skipped (e.g. reserve=0 path disabled mid-turn).
	if r.Cfg.AutoContinueReserve > 0 {
		r.autoStopAndContinueTC(s, msg, "auto:max-iters-exceeded", tc)
		return
	}
	r.forceEndAssistant(s, msg+" — send another message to resume, or raise --max-tool-iters", "continue")
	s.finalizeTurnProgress("error", msg)
	s.publish(Event{Type: "error", Error: msg})
	if r.Reg != nil {
		r.Reg.logEvent(s, "error", "", msg, "", "", "", nil, nil, nil, nil, nil, "", msg)
	}
}

// nearMaxToolIters is true when the next model call would consume an iteration
// within AutoContinueReserve of the hard max (and we have done tool work).
func (r *Runner) nearMaxToolIters(hard, iter, toolRounds int) bool {
	reserve := r.Cfg.AutoContinueReserve
	if reserve <= 0 || hard <= 0 {
		return false
	}
	if toolRounds <= 0 {
		// Pure chat near the limit can still finish without tools; don't force.
		return false
	}
	if reserve >= hard {
		// Misconfigured: treat as "always near" after first tool round.
		return iter >= 1
	}
	return iter >= hard-reserve
}

// shouldAutoContinueOnErr is true for hard-wall timeouts (not operator cancel/stop).
func (r *Runner) shouldAutoContinueOnErr(err error, s *Session) bool {
	if err == nil {
		return false
	}
	if s != nil && s.Progress().StopRequested {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// autoStopAndContinue ends the turn cleanly and schedules a short-delay continuation
// so long tool work resumes without the user having to type "continue".
// ADR-0022: continuation prompt carries thrash state packet (ban list, last tools, URL).
func (r *Runner) autoStopAndContinue(s *Session, reason, label string) {
	r.autoStopAndContinueTC(s, reason, label, nil)
}

func (r *Runner) autoStopAndContinueTC(s *Session, reason, label string, tc *tools.TurnContext) {
	if s == nil {
		return
	}
	const delaySec = 2
	contID := ""
	fireAt := ""
	if r.Tools != nil && r.Tools.Cont != nil {
		prompt := reason
		if tc != nil {
			prompt = tc.ContinuePacket(reason)
		} else {
			prompt = "Continue the unfinished work from the previous turn. " +
				"Do not restart completed steps. Prefer API/script over GUI thrash. " +
				"If UI stuck → computer_confirm. When done, summarize for the user.\n\n" +
				"Why: " + reason
		}
		if j, err := r.Tools.Cont.Schedule(s.ID, prompt, delaySec, "", label); err == nil && j != nil {
			contID = j.ID
			fireAt = j.FireAt.UTC().Format(time.RFC3339)
			r.advisory(s, fmt.Sprintf("[harness] auto-continuation scheduled id=%s delay=%ds label=%s", j.ID, delaySec, label))
		} else if err != nil {
			r.advisory(s, "[harness] auto-continuation schedule failed: "+err.Error())
		}
	}

	msg := reason
	if contID != "" {
		msg += fmt.Sprintf("\n\n✅ Auto-continuation scheduled (id=%s, ~%ds, fire_at=%s). This turn is stopping cleanly; work will resume automatically.",
			contID, delaySec, fireAt)
	} else {
		msg += "\n\nCould not schedule auto-continuation — send “continue” to resume."
	}

	r.forceEndAssistant(s, msg, "auto")
	// "complete" (not error): progress kept, UI idle, continuation will re-busy the session.
	s.finalizeTurnProgress("complete", reason)
	s.publish(Event{Type: "harness", Status: msg})
	if r.Reg != nil {
		r.Reg.logEvent(s, "harness_advisory", "system", msg, "", "", "", nil, nil, nil, nil, nil, "", "auto_continue")
		r.Reg.syncSessionRow(s)
	}
}

// finishContextOverage ends the turn without a model call. The bubble offers rescue
// and does not tell the operator to send "continue".
func (r *Runner) finishContextOverage(s *Session, reason string) {
	r.forceEndAssistant(s, reason, "context_overage")
	s.finalizeTurnProgress("context_overage", reason)
	s.publish(Event{Type: "error", Error: reason})
	if r.Reg != nil {
		r.Reg.logEvent(s, "error", "", reason, "", "", "", nil, nil, nil, nil, nil, "", reason)
	}
}

// forceEndAssistant appends a short assistant message when a turn is cut off by
// hard wall / max iters / operator stop so the session does not die mid-tool with no reply.
// kind is "continue" (offer another message), "auto" (continuation already explained),
// "plain" (no resume sentence), or "context_overage" (offer rescue, not continue).
func (r *Runner) forceEndAssistant(s *Session, reason, kind string) {
	if s == nil || strings.TrimSpace(reason) == "" {
		return
	}
	content := "⚠️ **Turn interrupted** (harness limit)\n\n" + reason +
		"\n\nProgress so far is kept in this session."
	switch kind {
	case "auto", "plain":
	case "context_overage":
		// "harness limit" is the wall-clock / iter cutoff. This bubble is a
		// context-window failure, so the header must not say that.
		content = "⚠️ **Context overage**\n\n" + reason +
			"\n\nProgress so far is kept in this session. The next message cannot include this history plus the model's output reservation. Use Rescue context. Sending “continue” will fail the same way."
	default:
		content += " Send another message (e.g. “continue”) to resume."
	}
	s.mu.Lock()
	aid := s.nextID("m")
	am := Message{
		ID:        aid,
		Role:      "assistant",
		Content:   content,
		CreatedAt: time.Now(),
	}
	s.appendUI(am)
	s.history = append(s.history, model.Message{Role: "assistant", Content: model.ContentFromText(content)})
	s.mu.Unlock()
	if r.Reg != nil {
		r.Reg.logEvent(s, "assistant_message", "assistant", content, "", "", "", nil, nil, nil, nil, nil, "forced_end", "")
		r.Reg.syncSessionRow(s)
	}
	s.publish(Event{Type: "message", Message: &am})
}

// buildOutbound expands marble-att:// images to data URLs and normalizes
// system blocks for the wire (history itself stays in sentinel form).
func (r *Runner) buildOutbound(s *Session, prompt []model.Message) []model.Message {
	outbound, mErr := r.materializeImages(s.ID, prompt)
	if mErr != nil {
		r.advisory(s, "[harness] attachment materialize: "+mErr.Error())
		outbound = prompt
	}
	// Strict providers (vLLM): only one system block at the start; never mid-history.
	// Annotate after normalize: an orphan tool result is demoted to plain text
	// and loses its image parts, and a missing blob is already a text placeholder.
	// Either way the look-at-pixels line would describe an image that is not sent.
	outbound = normalizeOutboundChatMessages(outbound)
	if mErr != nil {
		return outbound
	}
	return annotateSentImages(outbound)
}

func stopMessage(err error, s *Session) string {
	if s != nil {
		p := s.Progress()
		if p.StopRequested || errors.Is(err, context.Canceled) {
			return fmt.Sprintf("Turn stopped by operator after iter %d (tool rounds %d).", p.Iter, p.ToolRounds)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		// Duration is taken from the turn progress when available (HardWall).
		if s != nil {
			p := s.Progress()
			if p.ToolRounds > 0 || p.Iter > 0 {
				return fmt.Sprintf("turn timeout (hard wall) after iter %d tool_rounds %d — raise --hard-wall or use schedule_continuation", p.Iter, p.ToolRounds)
			}
		}
		return "turn timeout (hard wall)"
	}
	if err != nil {
		return err.Error()
	}
	return "turn stopped"
}

func phaseForErr(err error, s *Session) string {
	if s != nil && s.Progress().StopRequested {
		return "stopping"
	}
	if errors.Is(err, context.Canceled) {
		return "stopping"
	}
	return "error"
}

// injectSoul inserts $MEMORY/soul.md as a second system message after the first system
// message when non-empty. Skips system-agent sessions and blank soul (ADR-0013).
func (r *Runner) injectSoul(s *Session, prompt []model.Message) []model.Message {
	if s == nil || s.Kind == "system" {
		return prompt
	}
	soul := strings.TrimSpace(r.soulOnDisk())
	if soul == "" {
		return prompt
	}
	out := make([]model.Message, 0, len(prompt)+1)
	inserted := false
	for i, m := range prompt {
		out = append(out, m)
		if !inserted && i == 0 && m.Role == "system" {
			out = append(out, model.Message{Role: "system", Content: model.ContentFromText(soul)})
			inserted = true
		}
	}
	if !inserted {
		// No leading system (unusual after trim) — still place soul at front as system
		out = append([]model.Message{{Role: "system", Content: model.ContentFromText(soul)}}, prompt...)
	}
	return out
}

// injectWonderstandPromptPack appends the ADR-0025 M2 system snippet when the sticky
// client is wonderstand with protocol ≥ 1. Skips system-agent sessions.
func (r *Runner) injectWonderstandPromptPack(s *Session, prompt []model.Message) []model.Message {
	if s == nil || s.Kind == "system" {
		return prompt
	}
	name, proto := s.ClientAdvertiseSnapshot()
	if !IsWonderstandProtocol(name, proto) {
		return prompt
	}
	pack := model.Message{Role: "system", Content: model.ContentFromText(WonderstandPromptPack)}
	// Insert after soul / leading system messages so pack is near the front but after harness system.
	out := make([]model.Message, 0, len(prompt)+1)
	inserted := false
	for _, m := range prompt {
		if !inserted && m.Role != "system" {
			out = append(out, pack)
			inserted = true
		}
		out = append(out, m)
	}
	if !inserted {
		out = append(out, pack)
	}
	return out
}

// enrichPresentationFromContent parses optional ```presentation fence and clamps (W4).
func enrichPresentationFromContent(content string) *Presentation {
	p, found := ExtractPresentationFence(content)
	if !found || p == nil {
		return nil
	}
	return ClampPresentation(p)
}

// publishThinking emits a collapsible UI thinking row (not model history).
// Used when the model returns reasoning and/or interim content before tool calls.
func (r *Runner) publishThinking(s *Session, body, summary string, latencyMs int) {
	body = strings.TrimSpace(body)
	if s == nil || body == "" {
		return
	}
	const maxThink = 12 * 1024
	if len(body) > maxThink {
		body = body[:maxThink] + "…"
	}
	if strings.TrimSpace(summary) == "" {
		summary = "thinking"
	}
	if latencyMs > 0 {
		summary = summary + " · " + fmt.Sprintf("%dms", latencyMs)
	}
	s.mu.Lock()
	tm := Message{
		ID:        s.nextID("th"),
		Role:      "thinking",
		Summary:   summary,
		Content:   body,
		CreatedAt: time.Now(),
	}
	s.appendUI(tm)
	s.mu.Unlock()
	s.publish(Event{Type: "message", Message: &tm})
	if r.Reg != nil {
		r.Reg.logEvent(s, "thinking", "thinking", body, "", "", "", nil, nil, nil, nil, &latencyMs, "", "")
	}
}

// advisory emits UI harness chip + DB event; never writes to session MD transcript body intentionally.
// Must not be called while holding s.mu — appendStep and publishTurnProgress lock again.
func (r *Runner) advisory(s *Session, note string) {
	s.publish(Event{Type: "harness", Status: note})
	s.appendStep(TurnStep{Kind: "advisory", Detail: truncateOneLine(note, 200)})
	s.publishTurnProgress()
	if r.Reg != nil {
		r.Reg.logEvent(s, "harness_advisory", "system", note, "", "", "", nil, nil, nil, nil, nil, "", "")
	}
}

func (r *Runner) usageSnapshot(s *Session, em EffectiveModel, toolEst int, tin, tout *int) map[string]interface{} {
	s.mu.Lock()
	hist := make([]model.Message, len(s.history))
	copy(hist, s.history)
	n := len(s.ui)
	s.mu.Unlock()
	est := estimateAll(hist) + toolEst
	ratio := em.UsageRatio(est)
	out := map[string]interface{}{
		"context_limit":           em.ContextLimit,
		"max_output":              em.MaxOutput,
		"context_reserve":         em.ContextReserve,
		"budget":                  em.Budget(),
		"estimated_prompt_tokens": est,
		"usage_ratio":             ratio,
		"message_count":           n,
		"soft_warn":               ratio >= r.Cfg.ContextWarnRatio,
		"recommend_compact":       ratio >= r.Cfg.ContextAutoCompactRatio,
		"model":                   em.Model,
		"model_source":            em.Source,
		"catalog_id":              em.CatalogID,
	}
	if tin != nil {
		out["reported_in"] = *tin
	}
	if tout != nil {
		out["reported_out"] = *tout
	}
	out["est_in"] = est
	return out
}

// compactSession runs LLM summary via a system agent session and replaces middle history.
// em is the current turn's EffectiveModel (including cron pin) — never re-resolved interactively.
func (r *Runner) compactSession(ctx context.Context, target *Session, style string, keepLast int, em EffectiveModel) (string, error) {
	if keepLast < 2 {
		keepLast = 2
	}
	target.mu.Lock()
	hist := make([]model.Message, len(target.history))
	copy(hist, target.history)
	targetID := target.ID
	target.mu.Unlock()

	var system []model.Message
	rest := hist
	if len(hist) > 0 && hist[0].Role == "system" {
		system = hist[:1]
		rest = hist[1:]
	}
	if len(rest) <= keepLast+2 {
		return "nothing to compact (history short)", nil
	}
	old := rest[:len(rest)-keepLast]
	keep := rest[len(rest)-keepLast:]

	var b strings.Builder
	for _, m := range old {
		fmt.Fprintf(&b, "[%s] %s\n", m.Role, truncateTitle(m.Content.PlainText(), 2000))
	}
	src := b.String()
	// Trim source to 80% of em.Budget() (ADR-0018 KD6)
	maxChars := em.Budget() * 3 * 8 / 10 // rough tokens→chars
	if maxChars < 2000 {
		maxChars = 2000
	}
	if len(src) > maxChars {
		src = "…[trimmed for compact budget]\n" + src[len(src)-maxChars:]
	}
	prompt := fmt.Sprintf(`You are a system compaction agent for Marble.
Summarize the following conversation history for style=%q.
Preserve: goals, decisions, file paths, commands, errors, open threads.
Be dense but complete. Output markdown summary only.\n\n%s`, style, src)

	var sysSess *Session
	if r.Reg != nil {
		sysSess = r.Reg.CreateSystem(fmt.Sprintf("compact · %s", targetID), targetID)
		sysSess.mu.Lock()
		sysSess.history = append(sysSess.history, model.Message{Role: "user", Content: model.ContentFromText(prompt)})
		sysSess.appendUI(Message{ID: sysSess.nextID("m"), Role: "user", Content: prompt, CreatedAt: time.Now()})
		sysSess.mu.Unlock()
	}

	summaryMsgs := []model.Message{
		{Role: "system", Content: model.ContentFromText("You compress agent transcripts into durable summaries.")},
		{Role: "user", Content: model.ContentFromText(prompt)},
	}
	client := r.clientFor(em)
	result, err := client.Chat(ctx, summaryMsgs, nil)
	if err != nil {
		return "", err
	}
	if r.Client != nil {
		r.Client.MarkHealthy()
	}
	summary := strings.TrimSpace(result.Message.Content.PlainText())
	if summary == "" {
		summary = strings.TrimSpace(result.Message.Reasoning)
	}
	if summary == "" {
		return "", fmt.Errorf("empty compaction summary")
	}

	if sysSess != nil {
		sysSess.mu.Lock()
		sysSess.history = append(sysSess.history, model.Message{Role: "assistant", Content: model.ContentFromText(summary)})
		sysSess.appendUI(Message{ID: sysSess.nextID("m"), Role: "assistant", Content: summary, CreatedAt: time.Now()})
		sysSess.mu.Unlock()
		if r.Reg != nil {
			r.Reg.syncSessionRow(sysSess)
			_ = r.Reg.PersistSession(sysSess)
		}
	}

	// Fold compact summary into the leading system message (or a single new system).
	// A second system message after the first used to break strict backends with:
	// "System message must be at the beginning" when soul/advisories also inject system
	// roles and/or when trim reordered the stream (session 0wc75qxv9y /compact).
	compactBlock := compactedHistoryPrefix + summary
	newHist := make([]model.Message, 0, 1+len(keep))
	if len(system) > 0 {
		base := system[0]
		base.Content = model.ContentFromText(strings.TrimSpace(base.Content.PlainText()) + "\n\n" + compactBlock)
		newHist = append(newHist, base)
		// Drop any extra leading systems from the pre-compact hist (shouldn't exist)
	} else {
		newHist = append(newHist, model.Message{
			Role:    "system",
			Content: model.ContentFromText(compactBlock),
		})
	}
	// Never re-inject system-role messages from the keep window (orphans break APIs).
	for _, m := range keep {
		if m.Role == "system" {
			m.Role = "user"
			m.Content = model.ContentFromText("[system note]\n" + m.Content.PlainText())
			m.ToolCalls = nil
			m.ToolCallID = ""
		}
		newHist = append(newHist, m)
	}

	target.mu.Lock()
	target.history = newHist
	target.dirty = true
	target.UpdatedAt = time.Now()
	target.mu.Unlock()

	if r.Reg != nil {
		r.Reg.logEvent(target, "compact", "system", summary, "", "", "", nil, nil, nil, nil, nil, "", "")
		r.Reg.syncSessionRow(target)
	}
	r.advisory(target, "[harness] session_compact applied via system agent")
	return fmt.Sprintf("compacted: kept last %d messages; summary_chars=%d", keepLast, len(summary)), nil
}

func truncateTitle(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	// rune-safe trim
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// stripWonderstandEnvelope removes the client PromptEnvelope preamble so auto-titles
// use the real user ask, not "[Wonderstand visual mode] Prefer answering…".
func stripWonderstandEnvelope(text string) string {
	const marker = "[Wonderstand visual mode]"
	t := strings.TrimSpace(text)
	if !strings.Contains(t, marker) {
		return t
	}
	// Envelope ends at a line that is only "---"
	lines := strings.Split(t, "\n")
	out := make([]string, 0, len(lines))
	skipping := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.Contains(line, marker) {
			skipping = true
			continue
		}
		if skipping {
			if trim == "---" {
				skipping = false
			}
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// deriveAutoTitle builds a list title from the latest user message.
// Preserves leading "ws: " when the session already has it or client is wonderstand.
func deriveAutoTitle(currentTitle, userDisplay, clientName string) string {
	body := stripWonderstandEnvelope(userDisplay)
	body = truncateTitle(body, 48)
	if body == "" {
		return ""
	}
	// Don't re-wrap if body already starts with ws:
	lowerBody := strings.ToLower(body)
	if strings.HasPrefix(lowerBody, "ws:") {
		return body
	}
	cur := strings.TrimSpace(currentTitle)
	wantWS := strings.HasPrefix(strings.ToLower(cur), "ws:") ||
		strings.EqualFold(strings.TrimSpace(clientName), "wonderstand")
	if wantWS {
		// Keep room for prefix inside ~56 chars total
		body = truncateTitle(body, 48)
		return "ws: " + body
	}
	return body
}

// shouldAutoTitleLocked reports whether this session's title may be overwritten
// from the latest user message. Caller holds s.mu.
func shouldAutoTitleLocked(s *Session) bool {
	if s == nil || s.TitleCustom {
		return false
	}
	if s.Kind == "system" {
		return false
	}
	t := strings.TrimSpace(s.Title)
	if strings.HasPrefix(strings.ToLower(t), "cron:") {
		return false
	}
	return true
}

// completeOpenToolCalls records synthetic tool results for calls that never
// ran because the turn stopped mid-round. UI, history, and events match a
// normal result so the round stays complete for strict providers.
func (r *Runner) completeOpenToolCalls(s *Session, calls []model.ToolCall, from int, result string, capImages bool) {
	if s == nil || from < 0 || from >= len(calls) {
		return
	}
	for _, call := range calls[from:] {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			name = "tool"
		}
		s.appendStep(TurnStep{
			Kind:   "tool_result",
			Tool:   name,
			Detail: truncateOneLine(result, resultTailMax),
		})
		s.publish(Event{
			Type: "tool",
			Tool: &ToolInfo{ID: call.ID, Name: name, Args: tools.RedactPasswordArgs(call.Function.Arguments), Result: result, Phase: "result"},
		})
		s.publishTurnProgress()
		if r.Reg != nil {
			r.Reg.logEvent(s, "tool_result", "tool", result, name, call.ID, "", nil, nil, nil, nil, nil, "", "")
		}
		s.mu.Lock()
		tm, omitNote := recordToolResultLocked(s, name, call.ID, result, capImages)
		s.mu.Unlock()
		if omitNote != "" {
			r.advisory(s, omitNote)
		}
		s.publish(Event{Type: "message", Message: &tm})
	}
}

// recordToolResultLocked appends the tool UI row + model history.
// Caller MUST hold s.mu. Do not call advisory/appendStep/Progress here.
// If the model cannot see images, image parts are stripped and omitNote is set
// so the caller can advisory() after unlocking.
func recordToolResultLocked(s *Session, name, callID, toolResult string, capImages bool) (tm Message, omitNote string) {
	tid := s.nextID("t")
	modelContent := toolResultContent(toolResult)
	if !capImages && modelContent.HasImages() {
		modelContent = model.ContentFromText(toolResult +
			"\n[harness] WARNING: active model CapImages=false — screenshot was stored for the UI but NOT sent to the model. Switch this session to a vision-capable model (model_list / session_set_model) to see peer screenshots.")
		omitNote = "[harness] computer screenshot omitted from model context: active model has no image support — switch to a vision model to use desktop screenshots"
	}
	tm = Message{
		ID:          tid,
		Role:        "tool",
		Content:     fmt.Sprintf("%s → %s", name, compact(toolResult, 400)),
		ToolName:    name,
		ToolCallID:  callID,
		CreatedAt:   time.Now(),
		Attachments: uiAttachmentsFromToolResult(toolResult),
		Refs:        taskRefsFromResult(name, toolResult),
	}
	s.appendUI(tm)
	s.history = append(s.history, model.Message{
		Role:       "tool",
		Content:    modelContent,
		ToolCallID: callID,
		Name:       name,
	})
	return tm, omitNote
}

// loadedSkillName returns the skill_load name when that call succeeded.
// Failed loads are prefixed with "error:" by ExecuteObserved.
func loadedSkillName(tool, argsJSON, result string) string {
	if tool != "skill_load" {
		return ""
	}
	if strings.HasPrefix(strings.TrimSpace(result), "error:") {
		return ""
	}
	var a struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(argsJSON), &a) != nil {
		return ""
	}
	return strings.TrimSpace(a.Name)
}

func compact(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
