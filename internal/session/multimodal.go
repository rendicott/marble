package session

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/model"
)

const marbleAttScheme = "marble-att://"

// attachmentIDRe finds "attachment_id":"<hex>" in (possibly truncated) tool text.
var attachmentIDRe = regexp.MustCompile(`"attachment_id"\s*:\s*"([0-9a-f]{16,64})"`)

// UIAttachment is a durable chip on a UI message (ADR-0019).
type UIAttachment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MIME      string `json:"mime"`
	Kind      string `json:"kind"` // image | document
	Size      int64  `json:"size,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
	Alt       string `json:"alt,omitempty"`
	Credit    string `json:"credit,omitempty"`
	// WorkspacePath is the workspace-relative copy of a user upload
	// (.attachments/<session>/<message>-N.ext). Empty for screenshots
	// and files the agent attached itself.
	WorkspacePath string `json:"workspace_path,omitempty"`
}

// Message with attachments (extend existing Message in session.go)
// We'll add Attachments field via patching session.Message

// materializeImages deep-clones msgs and expands marble-att:// to data: URLs.
func (r *Runner) materializeImages(sessionID string, msgs []model.Message) ([]model.Message, error) {
	out := cloneMessages(msgs)
	for i := range out {
		if len(out[i].Content.Parts) == 0 {
			continue
		}
		parts := make([]model.ContentPart, 0, len(out[i].Content.Parts))
		for _, p := range out[i].Content.Parts {
			if p.Type != "image_url" || p.ImageURL == nil {
				parts = append(parts, p)
				continue
			}
			url := p.ImageURL.URL
			if strings.HasPrefix(url, "data:") {
				parts = append(parts, p)
				continue
			}
			if !strings.HasPrefix(url, marbleAttScheme) {
				return nil, fmt.Errorf("unsupported image url scheme")
			}
			attID := strings.TrimPrefix(url, marbleAttScheme)
			data, mime, err := r.readAttachment(sessionID, attID)
			if err != nil {
				// placeholder text instead of failing whole turn
				parts = append(parts, model.ContentPart{
					Type: "text",
					Text: fmt.Sprintf("[missing attachment %s]", attID),
				})
				continue
			}
			b64 := base64.StdEncoding.EncodeToString(data)
			detail := p.ImageURL.Detail
			if detail == "" {
				detail = "auto"
			}
			parts = append(parts, model.ContentPart{
				Type: "image_url",
				ImageURL: &model.ImageURL{
					URL:    fmt.Sprintf("data:%s;base64,%s", mime, b64),
					Detail: detail,
				},
			})
		}
		out[i].Content = model.ContentFromParts(parts)
	}
	return out, nil
}

func (r *Runner) readAttachment(sessionID, attID string) ([]byte, string, error) {
	if r.Reg == nil || r.Reg.sqldb == nil {
		return nil, "", fmt.Errorf("no store")
	}
	d := r.Reg.sqldb
	// Prefer SQL meta for MIME
	mime := "image/png"
	if d.Writable() {
		if row, err := d.GetAttachment(attID); err == nil && row != nil {
			if row.SessionID != sessionID {
				return nil, "", fmt.Errorf("attachment not found")
			}
			mime = row.MIME
		}
	}
	data, err := d.ReadAttachmentBytes(sessionID, attID)
	if err != nil {
		return nil, "", err
	}
	return data, mime, nil
}

// buildUserContent builds model Content from text + attachment ids (sentinel form).
// Attachments that fit AttMaxPerMessage / AttMaxMessageBytes are inlined as today.
// Overflow is written under the workspace and listed in a text part so the turn
// can proceed; the model reads those files with tools (view_image for images).
func (r *Runner) buildUserContent(sessionID, text string, attIDs []string) (model.Content, []UIAttachment, error) {
	var parts []model.ContentPart
	var uis []UIAttachment
	text = strings.TrimSpace(text)
	if text != "" {
		parts = append(parts, model.ContentPart{Type: "text", Text: text})
	}
	var total int64
	var included int
	var overflow []chatFile
	seen := map[string]bool{}
	for _, id := range attIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		row, data, err := r.loadStagedOrFile(sessionID, id)
		if err != nil {
			return model.Content{}, nil, err
		}
		overCount := included >= db.AttMaxPerMessage
		overSize := total+row.ByteSize > db.AttMaxMessageBytes
		if overCount || overSize {
			overflow = append(overflow, chatFile{
				ID: row.ID, Name: row.Name, MIME: row.MIME, Size: row.ByteSize, Data: data,
			})
			uis = append(uis, UIAttachment{
				ID: row.ID, Name: row.Name, MIME: row.MIME, Kind: row.Kind, Size: row.ByteSize,
			})
			continue
		}
		total += row.ByteSize
		included++
		uis = append(uis, UIAttachment{
			ID: row.ID, Name: row.Name, MIME: row.MIME, Kind: row.Kind, Size: row.ByteSize,
		})
		if row.Kind == "image" {
			parts = append(parts, model.ContentPart{
				Type: "image_url",
				ImageURL: &model.ImageURL{
					URL:    marbleAttScheme + row.ID,
					Detail: "auto",
				},
			})
		} else {
			// document as text inject (capped)
			inject := string(data)
			if len(inject) > db.AttDocInjectMax {
				inject = inject[:db.AttDocInjectMax] + "\n…[truncated for model inject]"
			}
			parts = append(parts, model.ContentPart{
				Type: "text",
				Text: fmt.Sprintf("[attachment %s (%s)]\n%s", row.Name, row.MIME, inject),
			})
		}
	}
	if len(overflow) > 0 {
		parts = append(parts, model.ContentPart{Type: "text", Text: r.spillOverflowAttachments(sessionID, overflow)})
	}
	if len(parts) == 0 {
		return model.Content{}, nil, fmt.Errorf("content or attachment_ids required")
	}
	if len(parts) == 1 && parts[0].Type == "text" && len(uis) == 0 {
		return model.ContentFromText(parts[0].Text), uis, nil
	}
	return model.ContentFromParts(parts), uis, nil
}

func (r *Runner) loadStagedOrFile(sessionID, attID string) (*db.AttachmentRow, []byte, error) {
	if r.Reg == nil || r.Reg.sqldb == nil {
		return nil, nil, fmt.Errorf("no store")
	}
	d := r.Reg.sqldb
	data, err := d.ReadAttachmentBytes(sessionID, attID)
	if err != nil {
		return nil, nil, fmt.Errorf("attachment not found: %s", attID)
	}
	row := &db.AttachmentRow{
		ID: attID, SessionID: sessionID, ByteSize: int64(len(data)),
		Name: attID, MIME: "application/octet-stream", Kind: "document", Source: "staged",
		Path: db.AttachmentRelPath(sessionID, attID),
	}
	if d.Writable() {
		if got, err := d.GetAttachment(attID); err == nil && got != nil {
			if got.SessionID != sessionID {
				return nil, nil, fmt.Errorf("attachment not found: %s", attID)
			}
			if got.MessageID != "" {
				return nil, nil, fmt.Errorf("attachment already committed: %s", attID)
			}
			row = got
		} else if err != nil {
			// limp-style: file exists but no row — sniff from bytes
			mime, kind, err2 := db.SniffAttachment(attID, data)
			if err2 != nil {
				return nil, nil, err2
			}
			row.MIME, row.Kind = mime, kind
		}
	} else {
		mime, kind, err2 := db.SniffAttachment(filepath.Base(attID), data)
		if err2 != nil {
			return nil, nil, err2
		}
		row.MIME, row.Kind = mime, kind
	}
	return row, data, nil
}

// StageAttachment writes bytes and optional SQL row.
func (r *Runner) StageAttachment(sessionID, name string, data []byte) (*db.AttachmentRow, error) {
	return r.StageAttachmentMeta(sessionID, name, data, "")
}

// StageAttachmentMeta is StageAttachment plus provenance meta_json (ADR-0029).
func (r *Runner) StageAttachmentMeta(sessionID, name string, data []byte, metaJSON string) (*db.AttachmentRow, error) {
	if r.Reg == nil || r.Reg.sqldb == nil {
		return nil, fmt.Errorf("no store")
	}
	d := r.Reg.sqldb
	mime, kind, err := db.SniffAttachment(name, data)
	if err != nil {
		return nil, err
	}
	if len(data) > db.AttMaxFileBytes {
		return nil, fmt.Errorf("file too large (max %d bytes)", db.AttMaxFileBytes)
	}
	id := db.NewAttachmentID()
	rel, sum, err := d.WriteAttachmentFile(sessionID, id, data)
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = id
	}
	row := &db.AttachmentRow{
		ID: id, SessionID: sessionID, CreatedAt: db.UTCNow(),
		Name: name, MIME: mime, Kind: kind, ByteSize: int64(len(data)),
		SHA256: sum, Source: "staged", Path: rel, MetaJSON: strings.TrimSpace(metaJSON),
	}
	if d.Writable() {
		if err := d.InsertAttachment(*row); err != nil {
			return nil, err
		}
	}
	return row, nil
}

// metaJSON helper for events
func attMetaJSON(ids []string) string {
	b, _ := json.Marshal(map[string]interface{}{"attachment_ids": ids})
	return string(b)
}

// peerScreenshotNote is appended at outbound assembly, and only onto a tool
// message that still has an image part after the per-request cap and after
// marble-att:// blobs have loaded. Storing it here would survive a dropped
// image and a missing blob, and tell the model to look at pixels it was not sent.
const peerScreenshotNote = "[harness] The image part(s) above ARE the peer screenshot. Look at them: identify lock screen, OTP, dialogs, buttons. Do not claim you cannot see the image if image parts are present. If you see a lock/login screen, say so and stop automating until unlocked."

// toolResultContent builds model content for a tool result. When the result JSON
// includes attachment_id / attachment_ids for staged images (e.g. computer_screenshot),
// those are included as marble-att:// image parts so the next model call can *see* them
// via materializeImages. Previously only a text JSON blob was stored — vision models
// never received the pixels (UI showed the chip; model said it "couldn't see" the image).
// The look-at-pixels order is not stored: history and reload both come through
// here, and the cap may drop the image before send.
func toolResultContent(toolResult string) model.Content {
	text := toolResult
	ids := extractAttachmentIDs(toolResult)
	if len(ids) == 0 {
		return model.ContentFromText(text)
	}
	detail := toolResultImageDetail(toolResult)
	parts := []model.ContentPart{
		{Type: "text", Text: text},
	}
	for _, id := range ids {
		parts = append(parts, model.ContentPart{
			Type: "image_url",
			ImageURL: &model.ImageURL{
				URL:    marbleAttScheme + id,
				Detail: detail, // screenshots need readable UI chrome / lock screens
			},
		})
	}
	return model.ContentFromParts(parts)
}

// toolResultImageDetail honors an optional "detail" field (view_image);
// screenshots and other attaches keep the default "high".
func toolResultImageDetail(toolResult string) string {
	var obj map[string]interface{}
	if json.Unmarshal([]byte(toolResult), &obj) == nil {
		if s, ok := obj["detail"].(string); ok {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "low", "high", "auto":
				return strings.ToLower(strings.TrimSpace(s))
			}
		}
	}
	return "high"
}

// annotateSentImages appends peerScreenshotNote to tool messages that still
// carry an image part. Call it on the outbound copy after applyImageLimit and
// after materializeImages: a capped-off image or a blob that failed to load
// is text by then, and must not be described as present. msgs is not mutated.
func annotateSentImages(msgs []model.Message) []model.Message {
	out := msgs
	copied := false
	for i, m := range msgs {
		if m.Role != "tool" || !m.Content.HasImages() || strings.Contains(m.Content.PlainText(), peerScreenshotNote) {
			continue
		}
		if !copied {
			out = append([]model.Message(nil), msgs...)
			copied = true
		}
		parts := make([]model.ContentPart, len(m.Content.Parts), len(m.Content.Parts)+1)
		copy(parts, m.Content.Parts)
		parts = append(parts, model.ContentPart{Type: "text", Text: peerScreenshotNote})
		out[i].Content = model.ContentFromParts(parts)
	}
	return out
}

// extractAttachmentIDs pulls staged attachment ids from tool result JSON text.
func extractAttachmentIDs(toolResult string) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	// Whole result may be JSON object
	var obj map[string]interface{}
	if json.Unmarshal([]byte(toolResult), &obj) == nil {
		if s, ok := obj["attachment_id"].(string); ok {
			add(s)
		}
		if arr, ok := obj["attachment_ids"].([]interface{}); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					add(s)
				}
			}
		}
		return ids
	}
	// Or "tool → {json…}" UI style, possibly truncated (compact 400 chars) —
	// pull the ids straight from the text.
	for _, m := range attachmentIDRe.FindAllStringSubmatch(toolResult, -1) {
		add(m[1])
	}
	return ids
}

// uiAttachmentsFromToolResult builds UI chips for tool messages that include images.
func uiAttachmentsFromToolResult(toolResult string) []UIAttachment {
	ids := extractAttachmentIDs(toolResult)
	if len(ids) == 0 {
		return nil
	}
	var out []UIAttachment
	for _, id := range ids {
		out = append(out, UIAttachment{
			ID: id, Name: "screenshot.jpg", MIME: "image/jpeg", Kind: "image",
		})
	}
	return out
}
