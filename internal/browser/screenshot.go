package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/png"
	"time"
)

// CaptureScreenshot takes a viewport PNG of the active tab via CDP
// Page.captureScreenshot (captureBeyondViewport=false).
func (m *Manager) CaptureScreenshot(ctx context.Context) (png []byte, w, h int, err error) {
	if _, err := m.requireReady(ctx); err != nil {
		return nil, 0, 0, err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	sctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	err = m.withPage(sctx, func(s *cdpSession) error {
		_, _ = s.call(sctx, "Page.enable", nil)
		raw, err := s.call(sctx, "Page.captureScreenshot", map[string]interface{}{
			"format":                "png",
			"captureBeyondViewport": false,
		})
		if err != nil {
			return err
		}
		var res struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		if res.Data == "" {
			return fmt.Errorf("empty screenshot")
		}
		decoded, err := base64.StdEncoding.DecodeString(res.Data)
		if err != nil {
			return fmt.Errorf("screenshot decode: %w", err)
		}
		png = decoded
		cfg, _, err := image.DecodeConfig(bytes.NewReader(png))
		if err != nil {
			return fmt.Errorf("screenshot dimensions: %w", err)
		}
		w, h = cfg.Width, cfg.Height
		return nil
	})
	if err != nil {
		return nil, 0, 0, err
	}
	return png, w, h, nil
}
