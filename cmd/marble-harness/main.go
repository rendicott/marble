package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rendicott/marble/internal/agentproc"
	"github.com/rendicott/marble/internal/api"
	"github.com/rendicott/marble/internal/auth"
	"github.com/rendicott/marble/internal/bgtask"
	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/clerk"
	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/continuation"
	"github.com/rendicott/marble/internal/cron"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/mcp"
	"github.com/rendicott/marble/internal/memory"
	"github.com/rendicott/marble/internal/memsearch"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/mpub"
	"github.com/rendicott/marble/internal/peerhub"
	"github.com/rendicott/marble/internal/session"
	"github.com/rendicott/marble/internal/sessionrepair"
	"github.com/rendicott/marble/internal/shellpolicy"
	"github.com/rendicott/marble/internal/sink"
	"github.com/rendicott/marble/internal/tools"
	"github.com/rendicott/marble/internal/tts"
	"github.com/rendicott/marble/internal/watch"
	"github.com/rendicott/marble/internal/workspacefs"
)

// continuationBusyRetryFor is how long a due continuation keeps retrying a busy session.
const continuationBusyRetryFor = 30 * time.Minute

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("marble ")

	// Lightweight version check before full flag parse (also works with -h flow below).
	for _, a := range os.Args[1:] {
		if a == "-version" || a == "--version" || a == "version" {
			fmt.Println("marble-harness", versionString())
			os.Exit(0)
		}
	}

	if len(os.Args) > 1 && os.Args[1] == "repair-sessions" {
		os.Exit(runRepairSessions(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "overage-rescue" {
		os.Exit(runOverageRescue(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "state" {
		os.Exit(runState(os.Args[2:]))
	}

	cfg, err := config.ParseFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(2)
	}

	if cfg.MemoryCreated {
		log.Printf("WARNING: memory directory did not exist; created %s", cfg.Memory)
		log.Printf("WARNING: sessions under %s/session/ · digests under %s/daily/ · db %s/marble.db",
			cfg.Memory, cfg.Memory, cfg.Memory)
	}

	// Catalog api_key_env re-reads $MEMORY/env without restart (process env still wins).
	config.SetMemoryDirForEnv(cfg.Memory)

	// Ensure knowledge/skills/mpub dirs exist
	_ = os.MkdirAll(cfg.Memory+"/knowledge", 0o755)
	_ = os.MkdirAll(cfg.Memory+"/skills", 0o755)
	_ = os.MkdirAll(cfg.Memory+"/mpub", 0o755)

	store, err := memory.New(cfg.Memory)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: memory: %v\n", err)
		os.Exit(2)
	}

	sqldb, err := db.Open(cfg.Memory)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: database: %v\n", err)
		os.Exit(2)
	}
	defer sqldb.Close()

	if sqldb.Mode == db.ModeLimp {
		log.Printf("WARNING: LIMP MODE — %s", sqldb.Reason)
		log.Printf("WARNING: chat and Markdown still work; database writes disabled")
	} else {
		log.Printf("database ok: %s (schema v%d)", sqldb.Path, db.CurrentSchemaVersion)
	}

	policy := shellpolicy.New(cfg.Workspace, cfg.Memory, cfg.DisableShell, cfg.ShellDefaultTimeout, cfg.ShellMaxTimeout)
	if sqldb.Writable() {
		policy.BindSettings(sqldb)
	}
	bg := bgtask.New(policy)

	// MCP client (ADR-0006) — process-global; degrade on failure
	mcpMgr := mcp.NewManager(cfg.MCPTimeout, cfg.MCPDisable)
	mcpPath := mcp.ResolveConfigPath(cfg.MCPConfig, cfg.Memory)
	if !cfg.MCPDisable {
		fc, err := mcp.LoadFile(mcpPath)
		if err != nil {
			log.Printf("WARNING: mcp config %s: %v", mcpPath, err)
		} else if len(fc.MCPServers) == 0 {
			log.Printf("mcp: no servers in %s (optional)", mcpPath)
		} else {
			ctxMCP, cancelMCP := context.WithTimeout(context.Background(), 30*time.Second)
			mcpMgr.Start(ctxMCP, fc)
			cancelMCP()
		}
	} else {
		log.Printf("mcp: DISABLED (--mcp-disable)")
	}
	defer mcpMgr.Close()

	// TTS (ADR-0027) — optional; off by default when tts.json missing
	ttsPath := tts.ResolveConfigPath(cfg.TTSConfig, cfg.Memory)
	ttsCfg, err := tts.Load(ttsPath)
	if err != nil {
		log.Printf("WARNING: tts config %s: %v (TTS disabled)", ttsPath, err)
		ttsCfg = tts.DefaultConfig()
	}
	if cfg.TTSDisable {
		log.Printf("tts: DISABLED (--tts-disable)")
	} else if ttsCfg.Enabled {
		log.Printf("tts: enabled provider=%s config=%s", ttsCfg.Provider, ttsPath)
	} else {
		log.Printf("tts: off (enable via %s)", ttsPath)
	}
	ttsMgr := tts.NewManager(ttsCfg, sqldb, cfg.Memory, cfg.TTSDisable)
	ttsMgr.SetConfigPath(ttsPath)

	// Turn sinks (ADR-0028) — optional; no-op when sinks.json missing/empty
	sinksPath := sink.ResolveConfigPath(cfg.SinksConfig, cfg.Memory)
	sinksCfg, err := sink.Load(sinksPath)
	if err != nil {
		log.Printf("WARNING: sinks config %s: %v (sinks disabled)", sinksPath, err)
		sinksCfg = sink.DefaultConfig()
	}
	nEnabled := 0
	for _, sp := range sinksCfg.Sinks {
		if sp.EffectiveEnabled() {
			nEnabled++
		}
	}
	if nEnabled > 0 {
		log.Printf("sinks: %d enabled (%d configured) config=%s", nEnabled, len(sinksCfg.Sinks), sinksPath)
	} else if len(sinksCfg.Sinks) > 0 {
		log.Printf("sinks: none enabled (%d configured) config=%s", len(sinksCfg.Sinks), sinksPath)
	} else {
		log.Printf("sinks: off (enable via %s)", sinksPath)
	}
	sinkMgr := sink.NewManager(sinksCfg, sinksPath, cfg.Workspace)

	// Local browser (ADR-0044) — optional; off when browser.json missing
	browserPath := browser.ResolveConfigPath(cfg.BrowserConfig, cfg.Memory)
	browserCfg, err := browser.Load(browserPath)
	if err != nil {
		log.Printf("WARNING: browser config %s: %v (browser disabled)", browserPath, err)
		browserCfg = browser.DefaultConfig()
	}
	browserCfg = browser.ApplyDisable(browserCfg, cfg.BrowserDisable)
	if cfg.BrowserDisable {
		log.Printf("browser: DISABLED (--browser-disable)")
	} else if browserCfg.Enabled {
		log.Printf("browser: enabled mode=%s config=%s", browserCfg.Mode, browserPath)
	} else {
		log.Printf("browser: off (enable via %s)", browserPath)
	}
	browserMgr := browser.NewManager(cfg.Memory, browserCfg)
	browserMgr.Disabled = cfg.BrowserDisable
	browserMgr.SetConfigPath(browserPath)

	mpubStore, err := mpub.New(cfg.Memory)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: mpub: %v\n", err)
		os.Exit(2)
	}

	agents, err := agentproc.New(cfg.Memory, cfg.Workspace)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: agent_process: %v\n", err)
		os.Exit(2)
	}
	if sqldb.Writable() {
		acfg := agents.Config()
		var seed []db.AgentPresetRow
		order := 0
		seen := map[string]bool{}
		for _, name := range db.KnownAgentDrivers {
			dc, ok := acfg.Drivers[name]
			if !ok {
				continue
			}
			cmd := strings.TrimSpace(dc.Command)
			if cmd == "" {
				cmd = name
			}
			seed = append(seed, db.AgentPresetRow{
				ID: name, Driver: name, DisplayName: name, Command: cmd,
				DefaultArgs: dc.DefaultArgs, Enabled: dc.Enabled, SortOrder: order,
			})
			seen[name] = true
			order++
		}
		for name, dc := range acfg.Drivers {
			if seen[name] {
				continue
			}
			cmd := strings.TrimSpace(dc.Command)
			if cmd == "" {
				cmd = name
			}
			seed = append(seed, db.AgentPresetRow{
				ID: name, Driver: name, DisplayName: name, Command: cmd,
				DefaultArgs: dc.DefaultArgs, Enabled: dc.Enabled, SortOrder: order,
			})
			order++
		}
		if n, err := sqldb.SeedAgentPresetsIfEmpty(seed); err != nil {
			log.Printf("WARNING: agent presets seed: %v", err)
		} else if n > 0 {
			log.Printf("agent presets: seeded %d from agent_process.json", n)
		}
		if rows, err := sqldb.ListAgentPresets(); err == nil {
			found := 0
			for _, row := range rows {
				p := agentproc.ProbeCommand(row.Command)
				_ = sqldb.UpdateAgentPresetDetection(row.ID, p.Detected, p.Path, p.Version)
				if p.Detected {
					found++
					log.Printf("agent preset %s: detected %s (%s)", row.ID, p.Path, p.Version)
				} else {
					log.Printf("agent preset %s: not found (%s)", row.ID, row.Command)
				}
			}
			log.Printf("agent presets: %d/%d detected", found, len(rows))
		}
	}

	client := model.New(cfg.BaseURL, cfg.Model, cfg.MaxOutput, cfg.APIKey, cfg.ModelTimeout)
	if strings.TrimSpace(cfg.APIKeyEnv) == "" {
		log.Printf("model auth: none")
	} else if cfg.APIKeyEnvConfigured {
		log.Printf("model auth: bearer from env %s (set)", cfg.APIKeyEnvUsed)
	} else {
		log.Printf("WARNING: model auth: --api-key-env=%s but no non-empty value found (running without Authorization)", cfg.APIKeyEnv)
	}
	toolReg := &tools.Registry{
		Workspace:      cfg.Workspace,
		Memory:         cfg.Memory,
		Addr:           cfg.Addr,
		MaxResultChars: cfg.MaxToolResult,
		Policy:         policy,
		BG:             bg,
		MCP:            mcpMgr,
		Agents:         agents,
		ShellDefault:   cfg.ShellDefaultTimeout,
		ShellMax:       cfg.ShellMaxTimeout,
		// ADR-0022 thrash rails (explicit so 0 disables anti-repeat intentionally)
		Thrash: tools.ThrashPolicy{
			AntiRepeatN:     cfg.AntiRepeatN,
			StuckEscalateK:  cfg.StuckEscalateK,
			BlockSleepShell: cfg.BlockSleepShell,
			EvalMutateMax:   cfg.EvalMutateMax,
		},
		ThrashSet:      true,
		MemIndexMaxAge: cfg.MemoryReindexAge,
	}
	// memory_search index: open after the marble.db migrations, then one full
	// reindex in the background. Searches before it finishes run their own
	// budgeted incremental pass. A failed open leaves MemIndex nil; searches
	// then retry the open and fall back to the linear scan, marked degraded.
	if ix, err := memsearch.Open(cfg.Memory); err != nil {
		log.Printf("memory_search_degraded reason=%q", "open memory index: "+err.Error())
	} else {
		ix.MaxAge = cfg.MemoryReindexAge
		toolReg.MemIndex = ix
		go func() {
			rep, err := ix.ReindexFull()
			if err != nil {
				log.Printf("memory index: startup reindex: %v", err)
				return
			}
			log.Printf("memory index: startup reindex %s", rep)
		}()
	}
	// ADR-0040 D1: age/size sweep for .tool-results/ so spills cannot accumulate.
	go tools.SweepSpills(cfg.Workspace)
	runner := &session.Runner{
		Cfg:    cfg,
		Client: client,
		Tools:  toolReg,
	}
	reg := session.NewRegistry(runner, store, sqldb, cfg.Workspace, cfg.Model)
	runner.Reg = reg
	runner.BindEagerTTS(ttsMgr)
	toolReg.ProcessContextReserve = cfg.ContextReserve
	toolReg.ListModels = func() ([]map[string]interface{}, error) {
		out := []map[string]interface{}{runner.ProcessPublic()}
		if sqldb != nil && sqldb.Writable() {
			rows, err := sqldb.ListModelCatalog()
			if err != nil {
				return out, err
			}
			for i := range rows {
				if !rows[i].Enabled {
					continue
				}
				out = append(out, runner.CatalogRowPublic(&rows[i]))
			}
		}
		return out, nil
	}
	toolReg.GetModel = func(id string) (map[string]interface{}, error) {
		id = strings.TrimSpace(id)
		if id == "" || id == session.ProcessCatalogID {
			return runner.ProcessPublic(), nil
		}
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("database not writable")
		}
		row, err := sqldb.GetModelCatalog(id)
		if err != nil {
			return nil, err
		}
		return runner.CatalogRowPublic(row), nil
	}
	toolReg.CreateModel = func(row db.ModelCatalogRow) (map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("database not writable")
		}
		if err := db.ValidateModelCatalog(&row, cfg.ContextReserve); err != nil {
			return nil, err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		row.CreatedAt = now
		row.UpdatedAt = now
		if err := sqldb.InsertModelCatalog(row); err != nil {
			return nil, err
		}
		runner.InvalidateClientCache()
		config.InvalidateEnvOverlay()
		return runner.CatalogRowPublic(&row), nil
	}
	toolReg.UpdateModel = func(row db.ModelCatalogRow) (map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("database not writable")
		}
		existing, err := sqldb.GetModelCatalog(row.ID)
		if err != nil {
			return nil, err
		}
		// Merge omitted fields from existing (partial agent updates).
		if strings.TrimSpace(row.DisplayName) == "" {
			row.DisplayName = existing.DisplayName
		}
		if strings.TrimSpace(row.Model) == "" {
			row.Model = existing.Model
		}
		// Empty base_url / api_key_env mean inherit/none — apply as given.
		if row.ContextLimit <= 0 {
			row.ContextLimit = existing.ContextLimit
		}
		if row.MaxOutput <= 0 {
			row.MaxOutput = existing.MaxOutput
		}
		// Preserve caps/enabled when agent only touched identity/endpoint fields:
		// detect default-create cap pattern with no model/display change intent.
		if row.CapTools && !row.CapReasoning && !row.CapImages && !row.CapVoice &&
			(existing.CapReasoning || existing.CapImages || existing.CapVoice || !existing.CapTools) {
			row.CapTools = existing.CapTools
			row.CapReasoning = existing.CapReasoning
			row.CapImages = existing.CapImages
			row.CapVoice = existing.CapVoice
		}
		if row.Enabled && !existing.Enabled {
			// keep disabled unless explicitly re-enabled via true when existing false —
			// can't distinguish; leave agent-provided Enabled
		}
		if strings.TrimSpace(row.Kind) == "" {
			row.Kind = existing.Kind
		}
		if strings.TrimSpace(row.Notes) == "" {
			row.Notes = existing.Notes
		}
		if strings.TrimSpace(row.CostNotes) == "" {
			row.CostNotes = existing.CostNotes
		}
		if row.CostInputPer1M == nil {
			row.CostInputPer1M = existing.CostInputPer1M
		}
		if row.CostOutputPer1M == nil {
			row.CostOutputPer1M = existing.CostOutputPer1M
		}
		if row.SortOrder == 0 && existing.SortOrder != 0 {
			row.SortOrder = existing.SortOrder
		}
		if row.MaxImages < 0 {
			row.MaxImages = existing.MaxImages
		}
		// context_reserve 0 inherits process — only keep prior non-zero if agent sent 0 and
		// existing had non-zero and they didn't pass context_reserve in a full rewrite.
		// Prefer agent 0 as inherit.
		row.CreatedAt = existing.CreatedAt
		row.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if err := db.ValidateModelCatalog(&row, cfg.ContextReserve); err != nil {
			return nil, err
		}
		if err := sqldb.UpdateModelCatalog(row); err != nil {
			return nil, err
		}
		runner.InvalidateClientCache()
		config.InvalidateEnvOverlay()
		return runner.CatalogRowPublic(&row), nil
	}
	toolReg.ImageTimeout = 300 * time.Second
	toolReg.ImageModelDefault = func() (map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("image models not configured")
		}
		rows, err := sqldb.ListModelCatalog()
		if err != nil {
			return nil, err
		}
		for i := range rows {
			if rows[i].Enabled && db.NormalizeModelKind(rows[i].Kind) == "image" {
				return runner.CatalogRowPublic(&rows[i]), nil
			}
		}
		return nil, nil
	}
	toolReg.ImageModelGet = func(id string) (map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("image models not configured")
		}
		row, err := sqldb.GetModelCatalog(id)
		if err != nil {
			return nil, err
		}
		return runner.CatalogRowPublic(row), nil
	}
	toolReg.ImageClientFor = func(id string) (*model.Client, string, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, "", fmt.Errorf("image models not configured")
		}
		row, err := sqldb.GetModelCatalog(id)
		if err != nil {
			return nil, "", err
		}
		if db.NormalizeModelKind(row.Kind) != "image" {
			return nil, "", fmt.Errorf("model_id %q is kind %q; kind must be image", id, row.Kind)
		}
		em := runner.EffectiveFromRow(row)
		return runner.ClientFor(em), em.Model, nil
	}
	toolReg.SetSessionModel = func(sessionID, modelID string) (map[string]interface{}, error) {
		_, em, err := reg.SetSessionModel(sessionID, modelID) // allows busy → next turn
		if err != nil {
			return nil, err
		}
		// em.CatalogID is set when resolved from catalog; empty means process default.
		mid := strings.TrimSpace(modelID)
		if mid == "process" {
			mid = ""
		}
		return map[string]interface{}{
			"model_id":        mid,
			"model_effective": em.Public(),
			"applies":         "next_turn",
		}, nil
	}
	toolReg.GetFallbackChain = func() ([]string, error) {
		if sqldb == nil || !sqldb.Writable() {
			return []string{}, nil
		}
		return sqldb.GetModelFallbackChain()
	}
	toolReg.SetFallbackChain = func(chain []string) ([]string, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("database not writable")
		}
		if err := sqldb.SetModelFallbackChain(chain); err != nil {
			return nil, err
		}
		return sqldb.GetModelFallbackChain()
	}
	toolReg.GetSessionFallbackChain = func(sessionID string) ([]string, bool, error) {
		return reg.SessionFallbackChain(sessionID)
	}
	toolReg.SetSessionFallbackChain = func(sessionID string, chain []string, inherit bool) error {
		_, err := reg.SetSessionFallbackChain(sessionID, chain, inherit)
		return err
	}
	toolReg.ListAgentPresets = func() ([]map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return []map[string]interface{}{}, nil
		}
		rows, err := sqldb.ListAgentPresets()
		if err != nil {
			return nil, err
		}
		out := make([]map[string]interface{}, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.Public())
		}
		return out, nil
	}
	toolReg.GetAgentPreset = func(id string) (map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, fmt.Errorf("agent presets unavailable")
		}
		row, err := sqldb.GetAgentPreset(id)
		if err != nil {
			return nil, err
		}
		return row.Public(), nil
	}
	toolReg.SetSessionSubprocessContext = func(sessionID string, spec agentproc.ContextSpec, clear bool) (map[string]interface{}, error) {
		s, err := reg.SetSessionSubprocessContext(sessionID, spec, clear)
		if err != nil {
			return nil, err
		}
		sum := s.Summary()
		fb := agentproc.DefaultContextSpec()
		if agents != nil {
			fb = agents.Config().GlobalContextSpec()
		}
		sessSpec := agentproc.ContextSpec{}
		if sum.SubprocessContext != nil {
			sessSpec = *sum.SubprocessContext
		}
		eff := agentproc.ResolveContextSpecWithPrompt(agentproc.ContextSpec{}, sessSpec, fb, "")
		return map[string]interface{}{
			"ok":        true,
			"session":   sum.ID,
			"override":  sum.SubprocessContext,
			"effective": map[string]interface{}{"context": eff.Sources, "max_chars": eff.MaxChars},
			"note":      "[] or clear=true inherits preset/global default (full+memory). Throwaway runs: context=none.",
		}, nil
	}
	toolReg.SetSessionAgentPreset = func(sessionID, presetID string) (map[string]interface{}, error) {
		s, err := reg.SetSessionAgentPreset(sessionID, presetID)
		if err != nil {
			return nil, err
		}
		sum := s.Summary()
		return map[string]interface{}{
			"agent_preset_id": sum.AgentPresetID,
			"model_id":        sum.ModelID,
			"applies":         "next_turn",
			"note":            "Selecting a preset locks this session to subprocess-only; empty clears.",
		}, nil
	}
	toolReg.StageChatAttachment = func(sessionID, name string, data []byte, metaJSON string) (id, mime, kind string, err error) {
		row, err := runner.StageAttachmentMeta(sessionID, name, data, metaJSON)
		if err != nil {
			return "", "", "", err
		}
		// agent attach: commit immediately to a synthetic message id later; mark agent source
		if sqldb != nil && sqldb.Writable() {
			_ = sqldb.CommitAttachments(sessionID, "agent-pending", []string{row.ID}, "agent_attach")
		}
		return row.ID, row.MIME, row.Kind, nil
	}

	// Live UI chips: tell a session's connected clients that its continuations or
	// background tasks changed (they refetch /api/sessions/{id}/pending).
	notifyPending := func(sessionID string) {
		if s, ok := reg.Get(sessionID); ok {
			s.NotifyPending()
		}
	}
	bg.Notify = notifyPending
	if agents != nil {
		agents.Notify = notifyPending
	}

	var cont *continuation.Manager
	var watchMgr *watch.Manager
	cont = continuation.New(func(j continuation.Job) {
		// ADR-0041: watch wakes render a verdict at fire time and never drop on busy.
		if j.Source == continuation.SourceWatch || j.Source == continuation.SourceWatchBoot {
			watchMgr.OnFire(j)
			return
		}
		s, err := reg.EnsureLoaded(j.SessionID)
		if err != nil {
			log.Printf("continuation: session %s: %v", j.SessionID, err)
			cont.SetOutcome(j.ID, "dropped: "+err.Error())
			return
		}
		if s.Status == "closed" {
			cont.SetOutcome(j.ID, "dropped: session closed")
			return
		}
		if runner.PostContinuation(s, j.Prompt) {
			cont.SetOutcome(j.ID, "started")
			return
		}
		// Busy (e.g. a long routed subprocess turn): keep retrying instead of
		// dropping after one attempt, and say so on the chip.
		cont.SetOutcome(j.ID, "waiting: session busy")
		go func() {
			deadline := time.Now().Add(continuationBusyRetryFor)
			for time.Now().Before(deadline) {
				time.Sleep(10 * time.Second)
				if s.Status == "closed" {
					cont.SetOutcome(j.ID, "dropped: session closed")
					return
				}
				if runner.PostContinuation(s, j.Prompt) {
					cont.SetOutcome(j.ID, "started")
					return
				}
			}
			log.Printf("continuation: session %s busy for %s; dropped", j.SessionID, continuationBusyRetryFor)
			cont.SetOutcome(j.ID, "dropped: session busy for "+continuationBusyRetryFor.String())
		}()
	}, func(taskID string) bool {
		// wait_for_task accepts shell background tasks and call_agent_process tasks.
		if running, ok := bg.IsRunning(taskID); ok {
			return !running
		}
		if agents != nil {
			if st, ok := agents.Status(taskID); ok {
				return st != agentproc.StatusRunning
			}
		}
		return false
	})
	cont.Notify = notifyPending
	cont.SetStore(sqldb)
	toolReg.Cont = cont
	defer cont.Stop()

	if agents != nil {
		agents.OnFinish = func(sessionID, taskID string) {
			if toolReg.IsAgentAwaited(taskID) {
				return
			}
			if cont != nil {
				for _, j := range cont.List(sessionID) {
					if j != nil && !j.Cancelled && j.WaitTask == taskID {
						return
					}
				}
			}
			s, err := reg.EnsureLoaded(sessionID)
			if err != nil || s.Status == "closed" {
				return
			}
			t, ok := agents.Get(taskID)
			if !ok || t == nil {
				return
			}
			text := formatAgentFinishContinuation(t)
			_ = runner.PostContinuation(s, text)
		}
	}

	// ADR-0041 watch obligations: durable bgtask + continuation joins.
	watchMgr = watch.New(sqldb, bg, cont, func(sessionID, text string) watch.WakeResult {
		s, err := reg.EnsureLoaded(sessionID)
		if err != nil {
			return watch.WakeResult{Status: watch.WakeError, Detail: err.Error()}
		}
		if s.Status == "closed" {
			return watch.WakeResult{Status: watch.WakeClosed}
		}
		if runner.PostContinuation(s, text) {
			return watch.WakeResult{Status: watch.WakeStarted}
		}
		return watch.WakeResult{Status: watch.WakeBusy}
	})
	watchMgr.SessionClosed = func(sessionID string) bool {
		s, err := reg.EnsureLoaded(sessionID)
		return err == nil && s.Status == "closed"
	}
	watchMgr.Notify = notifyPending
	toolReg.Watch = watchMgr
	toolReg.Browser = browserMgr
	toolReg.PaymentDB = sqldb

	// ADR-0015 cron: durable schedules → inject prompt + start turn
	cronMgr := cron.New(sqldb, func(jobID, jobName, sessionID, prompt, modelID string) cron.FireResult {
		var s *session.Session
		created := false
		if strings.TrimSpace(sessionID) != "" {
			if loaded, err := reg.EnsureLoaded(sessionID); err == nil {
				s = loaded
			}
		}
		if s == nil {
			title := "cron: " + jobName
			if len(title) > 48 {
				title = title[:48]
			}
			s = reg.Create(title)
			created = true
			log.Printf("cron: job %s created session %s", jobID, s.ID)
		}
		if s.Status == "closed" {
			s.Reopen()
			_ = reg.PersistSession(s)
		}
		if s.IsBusy() {
			return cron.FireResult{SessionID: s.ID, CreatedSession: created, Status: "skipped_busy"}
		}
		// modelID is requested catalog pin for this fire only (ADR-0018)
		if !runner.PostCron(s, prompt, modelID) {
			return cron.FireResult{SessionID: s.ID, CreatedSession: created, Status: "skipped_busy"}
		}
		st := "ok"
		if created {
			st = "created_session"
		}
		return cron.FireResult{SessionID: s.ID, CreatedSession: created, Status: st}
	}, func() bool {
		if sqldb != nil && sqldb.Mode == db.ModeLimp {
			return false
		}
		return client.ModelOK()
	})
	cronMgr.SkipReason = func() string {
		if sqldb != nil && sqldb.Mode == db.ModeLimp {
			if sqldb.Reason != "" {
				return "database limp: " + sqldb.Reason
			}
			return "database limp"
		}
		if err := client.LastHealthError(); err != "" {
			return "model unavailable: " + err
		}
		return "model unavailable"
	}
	toolReg.Cron = cronMgr
	defer cronMgr.Stop()
	if sqldb.Writable() {
		log.Printf("cron: scheduler enabled (max %d jobs)", cron.MaxJobs)
	} else {
		log.Printf("cron: scheduler idle (database not writable)")
	}

	reg.OnSessionClose = func(sessionID string) {
		watchMgr.OnSessionClose(sessionID) // rows go terminal before the kill signal
		bg.KillSession(sessionID)
		agents.KillSession(sessionID)
		cont.CancelSession(sessionID)
	}

	// ADR-0023 Clerk — session attention dashboard
	clerkMgr := clerk.New(sqldb, reg, func() *model.Client {
		return runner.ClientFor(runner.ProcessPublicAsEM())
	}, func() string {
		return cfg.Model
	})
	reg.OnSessionIdle = clerkMgr.OnSessionIdle
	reg.OnSessionBusy = clerkMgr.OnSessionBusy
	reg.OnUserMessage = clerkMgr.OnUserMessage
	clerkMgr.Start()
	defer clerkMgr.Stop()

	sinkMgr.Start()
	reg.OnSessionOpen = sinkMgr.AttachSession
	sinkMgr.AttachAll(reg)
	defer sinkMgr.Stop()
	watchMgr.OnUndelivered = func(row db.WatchJobRow, why string) {
		s, _ := reg.EnsureLoaded(row.SessionID) // nil when the session is gone; still report it
		sinkMgr.DispatchWatchUndelivered(s, row.SessionID, row.ID, watch.UndeliveredMessage(row, why))
	}
	watchMgr.OnEvent = reg.LogHarnessEvent

	daemon := session.NewDaemon(reg, cfg.PersistEvery)
	daemon.Start()

	wsfs, err := workspacefs.New(cfg.Workspace)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: workspace: %v\n", err)
		os.Exit(2)
	}

	// ADR-0017 auth
	var authMgr *auth.Manager
	if cfg.AuthMode == "google" {
		allow := make(map[string]struct{}, len(cfg.AuthAllowlist))
		for _, e := range cfg.AuthAllowlist {
			allow[e] = struct{}{}
		}
		authMgr = &auth.Manager{
			Mode:   "google",
			Secure: cfg.CookieSecure(),
			Google: &auth.Google{
				ClientID:     cfg.OAuthClientID,
				ClientSecret: cfg.OAuthClientSecret,
				RedirectURL:  cfg.OAuthRedirectURL,
				Allowlist:    allow,
			},
			Store: auth.NewSessionStore(),
		}
		log.Printf("auth: mode=google allowlist=%d accounts redirect=%s", len(cfg.AuthAllowlist), cfg.OAuthRedirectURL)
		if strings.HasPrefix(strings.ToLower(cfg.OAuthRedirectURL), "https://") && !cfg.TLSEnabled() {
			log.Printf("WARNING: oauth redirect is https but --tls-cert-file/--tls-key-file not set — ensure a reverse proxy (Caddy/ALB/Tailscale Serve) terminates TLS")
		}
	} else {
		log.Printf("auth: mode=open")
	}

	peerHub := peerhub.NewHub()
	toolReg.PeerHub = peerHub
	toolReg.ListComputers = func() ([]map[string]interface{}, error) {
		if sqldb == nil || !sqldb.Writable() {
			return nil, nil
		}
		rows, err := sqldb.ListComputers()
		if err != nil {
			return nil, err
		}
		online := peerHub.ListOnline()
		out := make([]map[string]interface{}, 0, len(rows))
		for _, c := range rows {
			m := map[string]interface{}{
				"id": c.ID, "display_name": c.DisplayName, "os": c.OS,
				"enabled": c.Enabled, "online": false, "device_id": c.DeviceID,
			}
			if _, ok := online[c.ID]; ok {
				m["online"] = true
				m["live"] = online[c.ID]
			}
			out = append(out, m)
		}
		return out, nil
	}
	toolReg.GetSessionComputerID = func(sessionID string) (string, error) {
		return reg.GetComputerID(sessionID)
	}
	toolReg.SetSessionComputerID = func(sessionID, computerID string) error {
		return reg.SetComputerID(sessionID, computerID)
	}
	toolReg.GetSessionBrowserProfile = func(sessionID string) (string, error) {
		return reg.GetBrowserProfile(sessionID)
	}
	toolReg.SetSessionBrowserProfile = func(sessionID, profile string) error {
		if profile != "" && browserMgr != nil && !browserMgr.HasProfile(profile) {
			return fmt.Errorf("unknown browser profile %q", profile)
		}
		return reg.SetBrowserProfile(sessionID, profile)
	}
	toolReg.Confirms = tools.NewConfirmStore()
	toolReg.SetLastPeerAction = func(sessionID, summary string) {
		reg.SetLastPeerAction(sessionID, summary)
	}
	sinkMgr.SetSessionHooks(
		func(sessionID string) map[string]string {
			s, err := reg.EnsureLoaded(sessionID)
			if err != nil {
				return nil
			}
			return s.SinkOverridesCopy()
		},
		func(sessionID string, ov map[string]string) error {
			_, err := reg.SetSessionSinkOverrides(sessionID, ov)
			return err
		},
	)
	toolReg.SinksExec = func(ctx context.Context, argsJSON, sessionID string) (string, error) {
		return sinkMgr.ManageTool(ctx, argsJSON, sessionID)
	}

	srv := api.New(cfg, client, reg, daemon, wsfs)
	srv.MCP = mcpMgr
	srv.TTS = ttsMgr
	srv.Browser = browserMgr
	srv.Sinks = sinkMgr
	srv.Policy = policy
	srv.Tools = toolReg
	srv.Mpub = mpubStore
	srv.PeerHub = peerHub
	srv.Cron = cronMgr
	srv.Watch = watchMgr
	srv.Auth = authMgr
	srv.Clerk = clerkMgr
	if authMgr != nil {
		authMgr.RegisterRoutes(srv.Mux)
	}
	sinkMgr.SetFallbackBase(func() string {
		return srv.PublicOrigin(nil)
	})
	// Tailscale-reachable confirm links for peer notifications + tool payloads.
	toolReg.PublicBaseURL = func() string {
		return srv.PublicOrigin(nil)
	}
	toolReg.ListPendingConfirms = func(sessionID string) []map[string]interface{} {
		out := make([]map[string]interface{}, 0)
		if peerHub != nil {
			for _, p := range peerHub.ListConfirms(sessionID) {
				out = append(out, map[string]interface{}{
					"id": p.ID, "session_id": p.SessionID, "computer_id": p.ComputerID,
					"prompt": p.Prompt, "risk": p.Risk, "url": p.URL, "expired": p.Expired,
				})
			}
		}
		if toolReg.Confirms != nil {
			out = append(out, toolReg.Confirms.ListPendingMaps(sessionID)...)
		}
		return out
	}

	// ADR-0041: tell sessions about watches the last process left unfinished or unwoken.
	if n, err := watchMgr.Reconcile(); err != nil {
		log.Printf("WARNING: watch reconcile: %v", err)
	} else if n > 0 {
		log.Printf("watch: reconcile scheduled %d wake(s)", n)
	}
	if late, lost, err := cont.Reconcile(); err != nil {
		log.Printf("WARNING: continuation reconcile: %v", err)
	} else if late > 0 || lost > 0 {
		log.Printf("continuation: reconcile fired %d late, marked %d lost", late, lost)
	}

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if err := client.Probe(context.Background()); err != nil {
			log.Printf("model health: %v (cron paused until a probe or turn succeeds)", err)
		} else {
			log.Printf("model ok: %s", cfg.Model)
		}
		// periodic model health for cron pause (ADR-0015 Q14)
		t := time.NewTicker(60 * time.Second)
		defer t.Stop()
		for range t.C {
			_ = client.Probe(context.Background())
		}
	}()

	go func() {
		log.Printf("version %s", versionString())
		scheme := "http"
		if cfg.TLSEnabled() {
			scheme = "https"
			log.Printf("tls: cert=%s", cfg.TLSCertFile)
		}
		log.Printf("listening on %s://%s", scheme, displayAddr(cfg.Addr))
		log.Printf("workspace=%s", cfg.Workspace)
		log.Printf("memory=%s mode=%s", cfg.Memory, sqldb.Mode)
		log.Printf("persist every %s", cfg.PersistEvery)
		log.Printf("model=%s base=%s ctx=%d max_out=%d budget=%d max_tool_iters=%d model_timeout=%s",
			cfg.Model, cfg.BaseURL, cfg.ContextLimit, cfg.MaxOutput, cfg.Budget(), cfg.MaxToolIters, cfg.ModelTimeout)
		if cfg.DisableShell {
			log.Printf("shell: DISABLED (--disable-shell)")
		} else {
			log.Printf("shell: enabled mode=%s", "deny_list")
		}
		log.Printf("mcp: config=%s servers_ok=%d tools=%d", mcpPath, mcpMgr.ServerOKCount(), mcpMgr.ToolCount())
		log.Printf("mpub: /mpub · %d published · %s", mpubStore.Count(), mpubStore.Root)
		var err error
		if cfg.TLSEnabled() {
			err = httpSrv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
		} else {
			err = httpSrv.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Printf("shutting down…")
	// Before any kill: a killed task must not be reported as a failed watch.
	if n := watchMgr.OnSIGTERM(); n > 0 {
		log.Printf("watch: %d running watch(es) marked lost for redelivery on boot", n)
	}
	// Lazy kill of session children (shell BG + call_agent_process): signal now,
	// do not wait — escalate to SIGKILL in background so restart is not blocked.
	nBG := bg.KillAllRunning()
	nAg := agents.KillAllRunning()
	if nBG+nAg > 0 {
		log.Printf("signaled children to exit: background_tasks=%d agent_processes=%d (async)", nBG, nAg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	daemon.Stop()
	cont.Stop()
	mcpMgr.Close()
}

func displayAddr(addr string) string {
	if len(addr) > 0 && addr[0] == ':' {
		return "127.0.0.1" + addr
	}
	return addr
}

// runRepairSessions: marble-harness repair-sessions [-memory DIR] [-apply]
// Fixes session Markdown damaged by the pre-v0.4.11 loader (see sessionrepair).
// runOverageRescue: marble-harness overage-rescue [-memory DIR] [-session ID] [-apply] [ID]
// Dry run is the default. -apply copies the markdown aside, then rewrites it.
// No session_events row: this process has no live DB session to append to.
func runOverageRescue(args []string) int {
	fs := flag.NewFlagSet("overage-rescue", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	home, _ := os.UserHomeDir()
	mem := fs.String("memory", filepath.Join(home, ".marble"), "Marble data home")
	sessionID := fs.String("session", "", "Session id (or pass the id as the only positional argument)")
	apply := fs.Bool("apply", false, "write the rescue (default: dry run). Refuses while a live harness holds marble.lock")
	contextLimit := fs.Int("context-limit", 0, "Context window when the session model is not in the catalog")
	maxOutput := fs.Int("max-output", 0, "Max completion tokens; required with -context-limit when the catalog has no row")
	contextReserve := fs.Int("context-reserve", 0, "Context reserve paired with -context-limit (0 is legal; the planner uses the same margin as the HTTP rescue)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: marble-harness overage-rescue [-memory DIR] [-session ID] [-apply] [ID]\n")
		fs.PrintDefaults()
	}
	flagArgs, pos, err := splitOverageArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if extra := fs.Args(); len(extra) > 0 {
		pos = append(pos, extra...)
	}
	id := strings.TrimSpace(*sessionID)
	if len(pos) > 1 {
		fmt.Fprintf(os.Stderr, "error: one session id only (got %q)\n", pos)
		return 2
	}
	if len(pos) == 1 {
		if id != "" && id != strings.TrimSpace(pos[0]) {
			fmt.Fprintf(os.Stderr, "error: -session %q and positional %q disagree\n", id, pos[0])
			return 2
		}
		id = strings.TrimSpace(pos[0])
	}
	if id == "" {
		fmt.Fprintf(os.Stderr, "error: session id required (-session ID or overage-rescue ID); refusing to scan every session\n")
		return 2
	}
	var sawLimit, sawMax, sawReserve bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "context-limit":
			sawLimit = true
		case "max-output":
			sawMax = true
		case "context-reserve":
			sawReserve = true
		}
	})
	req := session.FileRescueRequest{
		MemoryDir: *mem,
		ID:        id,
		Apply:     *apply,
	}
	if sawLimit || sawMax || sawReserve {
		if !sawLimit || !sawMax || !sawReserve || *contextLimit <= 0 || *maxOutput <= 0 || *contextReserve < 0 {
			fmt.Fprintf(os.Stderr, "error: -context-limit, -max-output, and -context-reserve must be set together (positive limit and max-output; reserve >= 0)\n")
			return 2
		}
		req.Explicit = true
		req.ContextLimit = *contextLimit
		req.MaxOutput = *maxOutput
		req.ContextReserve = *contextReserve
	}
	res, err := session.RescueFile(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		if strings.Contains(err.Error(), "session id required") {
			return 2
		}
		return 1
	}
	enc, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	fmt.Println(string(enc))
	// Dry run reports the plan and exits 0, including action=unrecoverable.
	// -apply exits 1 when nothing could be made to fit.
	if *apply && res.Action == "unrecoverable" {
		return 1
	}
	return 0
}

// splitOverageArgs lets the session id sit before or after flags.
// The standard flag parser would otherwise treat later flags as positionals.
func splitOverageArgs(args []string) (flags, pos []string, err error) {
	takesValue := map[string]bool{
		"-memory": true, "--memory": true,
		"-session": true, "--session": true,
		"-context-limit": true, "--context-limit": true,
		"-max-output": true, "--max-output": true,
		"-context-reserve": true, "--context-reserve": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := a
		if eq := strings.IndexByte(a, '='); eq >= 0 {
			name = a[:eq]
		}
		if takesValue[name] && !strings.Contains(a, "=") {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("flag needs an argument: %s", name)
			}
			i++
			flags = append(flags, args[i])
		}
	}
	return flags, pos, nil
}

func runRepairSessions(args []string) int {
	fs := flag.NewFlagSet("repair-sessions", flag.ContinueOnError)
	home, _ := os.UserHomeDir()
	mem := fs.String("memory", filepath.Join(home, ".marble"), "Marble data home")
	apply := fs.Bool("apply", false, "write repairs (default: dry run). Requires the harness to be stopped")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := sessionrepair.Run(*mem, *apply, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func formatAgentFinishContinuation(t *agentproc.Task) string {
	if t == nil {
		return "Background agent task finished. Verify the result before trusting it."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Background agent task %s (%s) finished with status %s.", t.ID, t.Format, t.Status)
	if t.ExitCode != nil {
		fmt.Fprintf(&b, " exit=%d.", *t.ExitCode)
	}
	if t.Error != "" {
		fmt.Fprintf(&b, "\nError: %s", t.Error)
	}
	if t.Result != nil {
		if t.Result.Summary != "" {
			fmt.Fprintf(&b, "\nSummary:\n%s", t.Result.Summary)
		} else if t.Result.Error != "" {
			fmt.Fprintf(&b, "\nResult error: %s", t.Result.Error)
		}
		if t.Result.StderrTail != "" {
			fmt.Fprintf(&b, "\nStderr tail:\n%s", t.Result.StderrTail)
		}
	}
	b.WriteString("\nVerify the result and the workspace; do not trust the summary blindly.")
	return b.String()
}
