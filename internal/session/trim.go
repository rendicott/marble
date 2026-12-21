package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/memory"
	"github.com/rendicott/marble/internal/model"
)

const (
	// trimTag marks a UI row whose body was replaced by a one-line stub.
	// The row stays in the transcript. It is not projected into model history:
	// thousands of stubs would rebuild the blow-up trim exists to remove.
	// The compact harness marker, folded into the single leading system
	// message, is the model-facing memory of those rows.
	trimTag = "trim"

	// trimKeepLastDefault is how many trailing UI messages stay verbatim.
	trimKeepLastDefault = 80
	trimKeepLastMax     = 500

	// Auto-trim fires on the same turn loop as auto-compact, plus a cold
	// open of an already-huge session. Token budget can be fine while the
	// UI slice is not (session 0whrek7q5t).
	trimMessageThreshold = 2000
	trimByteThreshold    = 2 << 20 // 2 MiB of transcript content

	// compactMarkerMax is the harness-marker cap for a "[compacted history]"
	// block. Ordinary harness notes stay at harnessMarkerMax.
	compactMarkerMax = 8000

	compactedHistoryPrefix = "[compacted history]\n"
)

// toolChainIdleReset is how long a session must sit idle before a
// machine-injected continuation (cron, scheduled continuation) starts a
// fresh tool-row budget. Same-turn auto-continue fires seconds after the
// previous turn ends and must keep the count (session 0whrek7q5t). Cron
// and scheduled continuations that fire minutes-to-hours later are new
// turns and should reset; otherwise a */15 cron session accumulates rows
// until toolChainLimit and every later fire is killed before the model.
const toolChainIdleReset = 10 * time.Minute

// toolChainLimit is the max tool results since the last human message.
// Auto-continue starts a fresh MaxToolIters budget; without this cap one
// poll loop mints another 200 rows per continuation (session 0whrek7q5t).
func toolChainLimit(hard int) int {
	if hard < 1 {
		hard = 200
	}
	n := hard * 3
	if n < 600 {
		n = 600
	}
	return n
}

func stopForToolChain(chain, hard int) bool {
	return chain > 0 && chain >= toolChainLimit(hard)
}

func toolChainStopReason(chain, hard int) string {
	return fmt.Sprintf(
		"tool-row cap reached (%d tool results since your last message; the per-turn budget is %d and auto-continue would start it over). Stopping so a poll loop cannot append thousands of rows. Send a message to resume, or /trim this session.",
		chain, hard,
	)
}

// shouldResetToolChain reports whether this post should start a fresh
// tool-row budget. Human messages always reset. Continuations reset only
// after an idle gap past toolChainIdleReset, so a same-turn auto-continue
// keeps the 0whrek7q5t cap while a later cron fire does not inherit it.
func shouldResetToolChain(continuation bool, lastEnded, now time.Time) bool {
	if !continuation {
		return true
	}
	if lastEnded.IsZero() {
		return true
	}
	return now.Sub(lastEnded) > toolChainIdleReset
}

func (s *Session) lastTurnEnded() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastTurnEndedAt
}

func (s *Session) resetToolChain() {
	s.mu.Lock()
	s.toolChain = 0
	s.mu.Unlock()
}

func (s *Session) addToolChain(n int) int {
	if n < 0 {
		n = 0
	}
	s.mu.Lock()
	s.toolChain += n
	n = s.toolChain
	s.mu.Unlock()
	return n
}

func (s *Session) toolChainCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolChain
}

// dropsFromHistory reports a transcript row that stays in the UI but is not
// copied into model history. A pure omit (flag set, no stub) is overage-rescue.
// trim rows carry a stub for the UI and are still dropped.
func dropsFromHistory(modelOmit, modelStub string) bool {
	if modelOmit == "" {
		return false
	}
	if modelStub == "" {
		return true
	}
	return modelOmit == trimTag
}

func overTrimThreshold(n, bytes int) bool {
	return n >= trimMessageThreshold || bytes >= trimByteThreshold
}

func (s *Session) transcriptSize() (n, bytes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return transcriptSizeOf(s.ui)
}

func transcriptSizeOf(msgs []Message) (n, bytes int) {
	for i := range msgs {
		bytes += len(msgs[i].Content)
	}
	return len(msgs), bytes
}

// TrimOpts controls one trim. DryRun plans only. Summarize asks compactSession
// to fold old model history into the leading system message. InTurn is set
// when the caller already holds the turn lock. Auto requires the size
// threshold; a manual /trim does not. At is the archive clock; zero means now.
type TrimOpts struct {
	DryRun    bool
	Summarize bool
	KeepLast  int
	InTurn    bool
	Auto      bool
	At        time.Time
}

// TrimResult is the HTTP body for one trim.
type TrimResult struct {
	Action          string `json:"action"` // trimmed | compacted | noop
	BeforeCount     int    `json:"before_count"`
	AfterCount      int    `json:"after_count"`
	BeforeBytes     int    `json:"before_bytes"`
	AfterBytes      int    `json:"after_bytes"`
	StubbedMessages int    `json:"stubbed_messages"`
	KeptMessages    int    `json:"kept_messages"`
	KeepLast        int    `json:"keep_last"`
	Archive         string `json:"archive,omitempty"`
	ArchiveFull     string `json:"archive_full,omitempty"`
	Summary         string `json:"summary,omitempty"`
	SummarySource   string `json:"summary_source,omitempty"` // digest | model
	EventSeq        int    `json:"event_seq,omitempty"`
	DryRun          bool   `json:"dry_run,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Trim plans or applies a UI collapse. Dry runs do not take the turn lock
// and do not call the model. Apply archives the pre-image, stubs older tool
// rows in place (ids unchanged), and is safe to repeat.
func (r *Registry) Trim(id string, opts TrimOpts) (TrimResult, error) {
	if r == nil {
		return TrimResult{}, fmt.Errorf("session not found")
	}
	s, err := r.EnsureLoadedNoTrim(id)
	if err != nil {
		return TrimResult{}, err
	}
	return r.trimLoaded(s, opts)
}

// AutoTrimIfIdle collapses a cold oversized transcript. Busy and closed
// sessions are left alone; the turn loop trims a live one.
func (r *Registry) AutoTrimIfIdle(s *Session) {
	if r == nil || s == nil || s.IsBusy() {
		return
	}
	s.mu.Lock()
	closed := s.Status == "closed"
	s.mu.Unlock()
	if closed {
		return
	}
	n, b := s.transcriptSize()
	if !overTrimThreshold(n, b) {
		return
	}
	_, _ = r.trimLoaded(s, TrimOpts{Summarize: false, Auto: true})
}

func (r *Registry) autoTrimInTurn(s *Session) (TrimResult, error) {
	if r == nil || s == nil {
		return TrimResult{Action: "noop"}, nil
	}
	n, b := s.transcriptSize()
	if !overTrimThreshold(n, b) {
		return TrimResult{Action: "noop"}, nil
	}
	return r.trimLoaded(s, TrimOpts{Summarize: false, InTurn: true, Auto: true})
}

func (r *Registry) trimLoaded(s *Session, opts TrimOpts) (TrimResult, error) {
	if s == nil {
		return TrimResult{}, fmt.Errorf("session not found")
	}
	keep := normalizeKeepLast(opts.KeepLast)
	at := opts.At
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC()

	if opts.DryRun {
		s.mu.Lock()
		closed := s.Status == "closed"
		n, b := transcriptSizeOf(s.ui)
		plan := planTrim(s.ui, keep, at)
		s.mu.Unlock()
		if closed {
			return TrimResult{}, fmt.Errorf("session is closed")
		}
		if opts.Auto && !overTrimThreshold(n, b) {
			return TrimResult{Action: "noop", BeforeCount: n, AfterCount: n, BeforeBytes: b, AfterBytes: b, KeepLast: keep}, nil
		}
		return plan.result(true), nil
	}

	if !opts.InTurn {
		if !s.BeginExclusive() {
			s.mu.Lock()
			closed := s.Status == "closed"
			s.mu.Unlock()
			if closed {
				return TrimResult{}, fmt.Errorf("session is closed")
			}
			return TrimResult{}, errBusy
		}
		defer s.EndExclusive()
	}

	s.mu.Lock()
	if s.Status == "closed" {
		s.mu.Unlock()
		return TrimResult{}, fmt.Errorf("session is closed")
	}
	n, b := transcriptSizeOf(s.ui)
	if opts.Auto && !overTrimThreshold(n, b) {
		s.mu.Unlock()
		return TrimResult{Action: "noop", BeforeCount: n, AfterCount: n, BeforeBytes: b, AfterBytes: b, KeepLast: keep}, nil
	}
	plan := planTrim(s.ui, keep, at)
	if plan.stubbed == 0 && !(opts.Summarize && !opts.InTurn) {
		s.mu.Unlock()
		return plan.result(false), nil
	}
	doc := s.snapshotDocLocked(r.workspace, r.model)
	hist := append([]model.Message(nil), s.history...)
	originals := make(map[string]Message, len(plan.edits))
	if plan.stubbed > 0 {
		for i := range s.ui {
			originals[s.ui[i].ID] = s.ui[i]
		}
	}
	s.mu.Unlock()

	var mdRel, fullRel string
	if plan.stubbed > 0 {
		var err error
		mdRel, fullRel, err = r.writeTrimArchive(s.ID, doc, hist, originals, plan.edits, at)
		if err != nil {
			return TrimResult{}, err
		}
	}

	block := ""
	source := ""
	var sumErr error
	if opts.Summarize && !opts.InTurn {
		block, source, sumErr = r.summarizeForTrim(s)
	}

	s.mu.Lock()
	// Re-check by id. The turn goroutine is the only writer in the InTurn
	// path, and an idle trim holds the exclusive lock, so the slice is stable.
	applyTrimEditsLocked(s, plan)
	if opts.InTurn {
		stubHistoryToolsLocked(s, plan)
	}
	summary := block
	summarySource := source
	if plan.stubbed > 0 && summary == "" {
		summary = plan.digest
		summarySource = "digest"
	}
	if summary != "" {
		s.appendUI(Message{
			ID:        s.nextID("m"),
			Role:      "harness",
			Content:   summary,
			CreatedAt: at,
		})
	}
	// A model compact already replaced history. Rebuilding from the UI would
	// drop that summary until the next process restart.
	if !opts.InTurn && summarySource != "model" {
		s.rebuildHistoryFromUILocked()
	}
	s.rebuildSearchLocked()
	s.dirty = true
	s.UpdatedAt = time.Now()
	s.mu.Unlock()

	res := plan.result(false)
	if plan.stubbed == 0 && summarySource == "model" {
		res.Action = "compacted"
		res.AfterCount = res.BeforeCount + 1
		res.Summary = summary
		res.SummarySource = summarySource
	}
	if summary != "" {
		res.Summary = summary
		res.SummarySource = summarySource
		if summarySource == "model" {
			// Model text can be longer than the digest the plan estimated.
			res.AfterBytes = res.BeforeBytes - plan.savedBytes + len(summary)
		}
	}
	res.Archive = mdRel
	res.ArchiveFull = fullRel
	if sumErr != nil {
		res.Error = "summary: " + sumErr.Error()
	}
	if err := r.PersistSession(s); err != nil {
		return res, fmt.Errorf("persist failed after archive %s: %w", mdRel, err)
	}
	seq, err := r.writeTrimEvent(s, res)
	if err != nil {
		res.EventSeq = 0
		return res, fmt.Errorf("event failed after archive %s; transcript was updated: %w", mdRel, err)
	}
	res.EventSeq = seq
	msgs := s.UIMessages()
	if len(msgs) > 0 {
		last := msgs[len(msgs)-1]
		s.publish(Event{Type: "message", Message: &last})
	}
	sum := s.Summary()
	s.publish(Event{Type: "session_meta", Title: sum.Title, TitleCustom: sum.TitleCustom})
	return res, nil
}

func (r *Registry) summarizeForTrim(s *Session) (block, source string, err error) {
	if r == nil || r.runner == nil || s == nil {
		return "", "", nil
	}
	em := r.runner.resolveEffective(s, TurnOpts{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	note, err := r.runner.compactSession(ctx, s, "trim", 12, em)
	if err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(note, "compacted:") {
		return "", "", nil
	}
	s.mu.Lock()
	hist := append([]model.Message(nil), s.history...)
	s.mu.Unlock()
	block = compactBlockFromHistory(hist)
	if block == "" {
		return "", "", nil
	}
	return block, "model", nil
}

func compactBlockFromHistory(hist []model.Message) string {
	if len(hist) == 0 || hist[0].Role != "system" {
		return ""
	}
	text := hist[0].Content.PlainText()
	i := strings.LastIndex(text, compactedHistoryPrefix)
	if i < 0 {
		return ""
	}
	block := strings.TrimSpace(text[i:])
	if len(block) > compactMarkerMax {
		block = trimUTF8(block, compactMarkerMax)
	}
	return block
}

func normalizeKeepLast(n int) int {
	if n < 2 {
		return trimKeepLastDefault
	}
	if n > trimKeepLastMax {
		return trimKeepLastMax
	}
	return n
}

type trimEdit struct {
	id, name, callID, stub string
}

type trimPlan struct {
	beforeCount int
	beforeBytes int
	afterBytes  int
	savedBytes  int
	stubbed     int
	kept        int
	keep        int
	digest      string
	edits       []trimEdit
}

func (p trimPlan) result(dry bool) TrimResult {
	res := TrimResult{
		Action:          "trimmed",
		BeforeCount:     p.beforeCount,
		BeforeBytes:     p.beforeBytes,
		AfterBytes:      p.afterBytes,
		StubbedMessages: p.stubbed,
		KeptMessages:    p.kept,
		KeepLast:        p.keep,
		Summary:         p.digest,
		SummarySource:   "digest",
		DryRun:          dry,
	}
	if p.stubbed == 0 {
		res.Action = "noop"
		res.AfterCount = p.beforeCount
		res.AfterBytes = p.beforeBytes
		res.Summary = ""
		res.SummarySource = ""
		return res
	}
	res.AfterCount = p.beforeCount + 1
	res.AfterBytes = p.afterBytes + len(p.digest)
	return res
}

func planTrim(msgs []Message, keepLast int, at time.Time) trimPlan {
	keepLast = normalizeKeepLast(keepLast)
	at = at.UTC()
	p := trimPlan{
		beforeCount: len(msgs),
		keep:        keepLast,
	}
	for i := range msgs {
		p.beforeBytes += len(msgs[i].Content)
	}
	// start is where the verbatim keep window begins. A trim appends one harness
	// digest row at the end, and if that row consumed a keep slot, start would
	// move forward by 1 on every pass: one more row would fall out of the window,
	// get stubbed, and earn a new digest row. Since trim keeps rows in place the
	// session never drops below the size threshold, so it would re-trim forever
	// and grow by a row on every open. Digest rows are skipped when counting.
	start := len(msgs)
	for n := 0; n < keepLast && start > 0; {
		start--
		if isTrimDigest(msgs[start]) {
			continue
		}
		n++
	}
	if start < 0 {
		start = 0
	}
	p.afterBytes = p.beforeBytes
	for i := 0; i < start; i++ {
		m := msgs[i]
		if m.Role != "tool" || alreadyTrimmed(m) {
			continue
		}
		stub := toolTrimStub(m, at)
		p.edits = append(p.edits, trimEdit{
			id: m.ID, name: m.ToolName, callID: m.ToolCallID, stub: stub,
		})
		p.afterBytes += len(stub) - len(m.Content)
	}
	p.stubbed = len(p.edits)
	p.kept = p.beforeCount - p.stubbed
	p.savedBytes = p.beforeBytes - p.afterBytes
	if p.savedBytes < 0 {
		p.savedBytes = 0
	}
	if p.stubbed > 0 {
		p.digest = buildTrimDigest(msgs, p.edits, keepLast, at)
	}
	return p
}

// isTrimDigest reports whether a row is a trim/compact summary marker rather
// than transcript content. These are appended at the end of the UI slice and
// must not consume a slot in the verbatim keep window (see planTrim).
func isTrimDigest(m Message) bool {
	if m.Role != "harness" {
		return false
	}
	return strings.HasPrefix(m.Content, compactedHistoryPrefix) ||
		strings.HasPrefix(m.Content, "[compacted history]")
}

func alreadyTrimmed(m Message) bool {
	if m.ModelOmit == trimTag {
		return true
	}
	return strings.HasPrefix(m.Content, "[") && strings.Contains(m.Content, " · trimmed ")
}

func toolTrimStub(m Message, at time.Time) string {
	name := m.ToolName
	if name == "" {
		name = "tool"
	}
	exit := "exit=?"
	if i := strings.Index(m.Content, "exit="); i >= 0 {
		rest := m.Content[i:]
		j := len("exit=")
		for j < len(rest) && (rest[j] == '-' || (rest[j] >= '0' && rest[j] <= '9')) {
			j++
		}
		if j > len("exit=") {
			exit = rest[:j]
		}
	}
	day := at.UTC().Format("2006-01-02")
	return fmt.Sprintf("[%s %s · trimmed %s]", name, exit, day)
}

func buildTrimDigest(msgs []Message, edits []trimEdit, keep int, at time.Time) string {
	counts := map[string]int{}
	var names []string
	for _, e := range edits {
		name := e.name
		if name == "" {
			name = "tool"
		}
		if counts[name] == 0 {
			names = append(names, name)
		}
		counts[name]++
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(compactedHistoryPrefix)
	fmt.Fprintf(&b, "Trimmed %d older tool rows on %s. Kept the last %d messages verbatim.\n", len(edits), at.UTC().Format("2006-01-02"), keep)
	for _, name := range names {
		fmt.Fprintf(&b, "- %s × %d\n", name, counts[name])
	}
	users := 0
	cutoff := len(msgs) - keep
	if cutoff < 0 {
		cutoff = 0
	}
	for i := 0; i < cutoff && users < 3; i++ {
		if msgs[i].Role != "user" {
			continue
		}
		line := truncateTitle(msgs[i].Content, 160)
		if line == "" {
			continue
		}
		if users == 0 {
			b.WriteString("Earlier user messages:\n")
		}
		fmt.Fprintf(&b, "- %s\n", line)
		users++
	}
	out := b.String()
	if len(out) > compactMarkerMax {
		out = trimUTF8(out, compactMarkerMax)
	}
	return out
}

func trimUTF8(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func applyTrimEditsLocked(s *Session, plan trimPlan) {
	if len(plan.edits) == 0 {
		return
	}
	byID := make(map[string]string, len(plan.edits))
	for _, e := range plan.edits {
		byID[e.id] = e.stub
	}
	for i := range s.ui {
		stub, ok := byID[s.ui[i].ID]
		if !ok {
			continue
		}
		s.ui[i].Content = stub
		s.ui[i].ModelStub = stub
		s.ui[i].ModelOmit = trimTag
	}
}

func stubHistoryToolsLocked(s *Session, plan trimPlan) {
	byCall := map[string]string{}
	for _, e := range plan.edits {
		if e.callID != "" {
			byCall[e.callID] = e.stub
		}
	}
	if len(byCall) == 0 {
		return
	}
	for i := range s.history {
		if s.history[i].Role != "tool" {
			continue
		}
		stub, ok := byCall[s.history[i].ToolCallID]
		if !ok {
			continue
		}
		s.history[i].Content = model.ContentFromText(stub)
	}
}

type trimArchivedBody struct {
	ID         string `json:"id"`
	ToolName   string `json:"tool_name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	UI         string `json:"ui"`
	History    string `json:"history,omitempty"`
}

func (r *Registry) writeTrimArchive(id string, doc *memory.SessionDoc, hist []model.Message, originals map[string]Message, edits []trimEdit, at time.Time) (mdRel, fullRel string, err error) {
	if r.store == nil {
		return "", "", fmt.Errorf("archive: no memory store")
	}
	stamp := at.UTC().Format("20060102T150405Z")
	var abs string
	for i := 0; i < 100; i++ {
		name := stamp
		if i > 0 {
			name = fmt.Sprintf("%s-%d", stamp, i)
		}
		mdRel = "backups/trim/" + id + "/" + name + ".md"
		abs, err = r.archiveAbs(id, mdRel)
		if err != nil {
			return "", "", err
		}
		if _, statErr := os.Stat(abs); os.IsNotExist(statErr) {
			fullRel = "backups/trim/" + id + "/" + name + ".full.json"
			break
		}
		abs = ""
	}
	if abs == "" {
		return "", "", fmt.Errorf("archive: too many trim snapshots in the same second")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", "", fmt.Errorf("archive: %w", err)
	}
	if err := os.WriteFile(abs, []byte(memory.EncodeSession(doc)), 0o644); err != nil {
		return "", "", fmt.Errorf("archive: %w", err)
	}
	var extra []trimArchivedBody
	for _, e := range edits {
		orig, ok := originals[e.id]
		if !ok {
			continue
		}
		body := trimArchivedBody{
			ID: e.id, ToolName: orig.ToolName, ToolCallID: orig.ToolCallID, UI: orig.Content,
		}
		if full := longestHistoryTool(hist, orig.ToolCallID); full != "" && len(full) > len(orig.Content) {
			body.History = full
		}
		if body.History != "" {
			extra = append(extra, body)
		}
	}
	if len(extra) == 0 {
		return mdRel, "", nil
	}
	raw, err := json.Marshal(extra)
	if err != nil {
		return mdRel, "", fmt.Errorf("archive: %w", err)
	}
	fullAbs, err := r.archiveAbs(id, fullRel)
	if err != nil {
		return mdRel, "", err
	}
	if err := os.WriteFile(fullAbs, raw, 0o644); err != nil {
		return mdRel, "", fmt.Errorf("archive: %w", err)
	}
	return mdRel, fullRel, nil
}

func longestHistoryTool(hist []model.Message, callID string) string {
	if callID == "" {
		return ""
	}
	best := ""
	for _, m := range hist {
		if m.Role != "tool" || m.ToolCallID != callID {
			continue
		}
		text := m.Content.PlainText()
		if len(text) > len(best) {
			best = text
		}
	}
	return best
}

func (r *Registry) writeTrimEvent(s *Session, res TrimResult) (int, error) {
	if r.sqldb == nil || !r.sqldb.Writable() {
		return 0, nil
	}
	seq, err := r.sqldb.NextEventSeq(s.ID)
	if err != nil {
		return 0, err
	}
	body := res
	body.EventSeq = seq
	// The event row is a summary. Full text lives in the archive files;
	// AppendEvent would spill a multi-megabyte summary into blobs, but the
	// digest is already capped.
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	ev := db.Event{
		SessionID: s.ID,
		Seq:       seq,
		TS:        time.Now().UTC().Format(time.RFC3339),
		Kind:      "trim",
		Role:      "system",
		Content:   string(raw),
		Model:     r.model,
		Error:     res.Error,
	}
	if err := r.sqldb.AppendEvent(ev); err != nil {
		return 0, err
	}
	return seq, nil
}
