package session

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/model"
	"github.com/rendicott/marble/internal/tools"
)

// fallbackKey is the chain id for an effective model ("process" or catalog slug).
func fallbackKey(em EffectiveModel) string {
	if id := strings.TrimSpace(em.CatalogID); id != "" {
		return id
	}
	return ProcessCatalogID
}

func fallbackLabel(em EffectiveModel) string {
	if id := strings.TrimSpace(em.CatalogID); id != "" {
		return id
	}
	if m := strings.TrimSpace(em.Model); m != "" {
		return m
	}
	return ProcessCatalogID
}

// fallbackChainFor returns the ordered ids to try after the primary fails.
// A session override (FallbackChainSet) wins over the global settings chain.
func (r *Runner) fallbackChainFor(s *Session) []string {
	if s != nil {
		s.mu.Lock()
		set := s.FallbackChainSet
		chain := append([]string(nil), s.FallbackChain...)
		s.mu.Unlock()
		if set {
			return chain
		}
	}
	if r != nil && r.Reg != nil && r.Reg.sqldb != nil && r.Reg.sqldb.Writable() {
		ids, err := r.Reg.sqldb.GetModelFallbackChain()
		if err == nil {
			return ids
		}
	}
	return nil
}

func (r *Runner) resolveFallbackID(id string) (EffectiveModel, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return EffectiveModel{}, false
	}
	if id == ProcessCatalogID {
		em := r.processEffective()
		r.overlayLearnedImageLimit(&em)
		return em, true
	}
	em, ok, _ := r.resolveCatalogID(id, "catalog")
	if !ok {
		return EffectiveModel{}, false
	}
	r.overlayLearnedImageLimit(&em)
	return em, true
}

// nextFallback picks the next unused chain entry that is not skipKey.
func (r *Runner) nextFallback(s *Session, skipKey string, tried map[string]bool) (EffectiveModel, bool) {
	chain := r.fallbackChainFor(s)
	for _, id := range chain {
		id = strings.TrimSpace(id)
		if id == "" || id == skipKey || tried[id] {
			continue
		}
		em, ok := r.resolveFallbackID(id)
		if !ok {
			continue
		}
		key := fallbackKey(em)
		if key == skipKey || tried[key] {
			continue
		}
		return em, true
	}
	return EffectiveModel{}, false
}

func clientKnownUnhealthy(c *model.Client) bool {
	return c != nil && c.HealthKnown() && !c.ModelOK()
}

// maybeHealthFallback starts the turn on the next chain candidate when the
// resolved primary is known-unhealthy. Empty chain leaves the primary in place.
func (r *Runner) maybeHealthFallback(s *Session, em EffectiveModel, client *model.Client) (EffectiveModel, *model.Client, map[string]bool) {
	tried := map[string]bool{}
	if len(r.fallbackChainFor(s)) == 0 {
		return em, client, tried
	}
	if !clientKnownUnhealthy(client) {
		return em, client, tried
	}
	from := fallbackKey(em)
	tried[from] = true
	next, ok := r.nextFallback(s, from, tried)
	if !ok {
		return em, client, tried
	}
	reason := "known unhealthy"
	if err := strings.TrimSpace(client.LastHealthError()); err != "" {
		reason = err
	}
	r.noteFallback(s, em, next, reason)
	return next, r.clientFor(next), tried
}

func (r *Runner) noteFallback(s *Session, from, to EffectiveModel, reason string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "unavailable"
	}
	note := fmt.Sprintf("[harness] model fallback: %s → %s (%s). Staying on %s for the rest of this turn.",
		fallbackLabel(from), fallbackLabel(to), truncateOneLine(reason, 180), fallbackLabel(to))
	log.Printf("session %s: %s", s.ID, note)
	r.advisory(s, note)
}

// fallbackAfterError advances along the chain while err looks like model
// unavailability. Returns the original error when the chain is exhausted.
func (r *Runner) fallbackAfterError(
	s *Session,
	em EffectiveModel,
	client *model.Client,
	tried map[string]bool,
	origErr error,
) (EffectiveModel, *model.Client, bool) {
	if origErr == nil || !model.LooksLikeUnavailable(origErr) {
		return em, client, false
	}
	if tried == nil {
		tried = map[string]bool{}
	}
	tried[fallbackKey(em)] = true
	next, ok := r.nextFallback(s, fallbackKey(em), tried)
	if !ok {
		return em, client, false
	}
	r.noteFallback(s, em, next, origErr.Error())
	return next, r.clientFor(next), true
}

// chatOnceTurn issues one chat call plus the existing context-limit and
// image-cap retries. Fallback wrapping lives in the turn loop.
func (r *Runner) chatOnceTurn(
	ctx context.Context,
	s *Session,
	em *EffectiveModel,
	client *model.Client,
	prompt []model.Message,
	outbound []model.Message,
	toolSpecs []model.ToolSpec,
	chatOpts model.ChatOpts,
	clampEst int,
	tc *tools.TurnContext,
	imageTrimNoted *bool,
) (model.ChatResult, error) {
	result, err := client.ChatWithOpts(ctx, outbound, toolSpecs, chatOpts)
	cl := ClampMaxTokens(em.ContextLimit, em.MaxOutput, clampEst, r.obsRatio(*em))
	if retryMax, ok := r.contextRetry(s, *em, clampEst, cl, err); ok {
		chatOpts.MaxTokens = retryMax
		result, err = client.ChatWithOpts(ctx, outbound, toolSpecs, chatOpts)
	}
	if err != nil && em.CapImages {
		sent := countImageParts(prompt)
		if n, ok := parseImageLimitError(err.Error(), sent); ok {
			r.learnImageLimit(s, em, n, sent, err.Error())
			limit := s.ImageLimitFor(*em).Effective
			if limit <= 0 || limit > n {
				limit = n
			}
			prompt, _ = applyImageLimit(prompt, limit)
			noteRetainedImages(tc, prompt, limit)
			if imageTrimNoted != nil {
				*imageTrimNoted = true
			}
			outbound = r.buildOutbound(s, prompt)
			result, err = client.ChatWithOpts(ctx, outbound, toolSpecs, chatOpts)
		}
	}
	return result, err
}

// ValidateFallbackChainIDs checks ids against the catalog when a DB is present.
func ValidateFallbackChainIDs(d *db.DB, ids []string) ([]string, error) {
	norm, err := db.NormalizeModelFallbackChain(ids)
	if err != nil {
		return nil, err
	}
	if d == nil || !d.Writable() {
		return norm, nil
	}
	for _, id := range norm {
		if id == ProcessCatalogID {
			continue
		}
		row, err := d.GetModelCatalog(id)
		if err != nil || row == nil {
			return nil, fmt.Errorf("model %q is not in the catalog", id)
		}
		if !row.Enabled {
			return nil, fmt.Errorf("model %q is disabled", id)
		}
		if db.NormalizeModelKind(row.Kind) == "image" {
			return nil, fmt.Errorf("model %q is an image-generation model and cannot be in the fallback chain", id)
		}
	}
	return norm, nil
}
