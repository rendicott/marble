package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rendicott/marble/internal/db"
)

// viewImage reads a workspace image, stages it as a chat attachment, and
// returns JSON with attachment_id so toolResultContent can inject the pixels.
func (r *Registry) viewImage(argsJSON string, tc *TurnContext) (string, error) {
	var a struct {
		Path   string `json:"path"`
		Detail string `json:"detail"`
	}
	if err := parseArgs(argsJSON, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Path) == "" {
		return "", fmt.Errorf("path is required")
	}
	if tc == nil || strings.TrimSpace(tc.SessionID) == "" {
		return "", fmt.Errorf("no current session")
	}
	abs, err := r.resolve(a.Path)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return "", fmt.Errorf("cannot view a directory")
	}
	if fi.Size() > db.AttMaxFileBytes {
		return "", fmt.Errorf("file too large (max %d bytes)", db.AttMaxFileBytes)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	mime, kind, err := db.SniffAttachment(filepath.Base(a.Path), data)
	if err != nil {
		return "", err
	}
	if kind != "image" || !strings.HasPrefix(strings.ToLower(mime), "image/") {
		return "", fmt.Errorf("not an image")
	}
	if r.StageChatAttachment == nil {
		return "", fmt.Errorf("attachment store not configured")
	}
	name := filepath.Base(a.Path)
	id, gotMIME, gotKind, err := r.StageChatAttachment(tc.SessionID, name, data, "")
	if err != nil {
		return "", err
	}
	detail := strings.ToLower(strings.TrimSpace(a.Detail))
	switch detail {
	case "low", "high", "auto":
	default:
		detail = "auto"
	}
	return mustJSON(map[string]interface{}{
		"ok":            true,
		"attachment_id": id,
		"path":          a.Path,
		"name":          name,
		"mime":          gotMIME,
		"kind":          gotKind,
		"size":          fi.Size(),
		"detail":        detail,
		"note":          "image staged; pixels are in the following image part",
	}), nil
}
