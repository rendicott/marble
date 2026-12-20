package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestViewImageStagesAttachmentID(t *testing.T) {
	dir := t.TempDir()
	png := tinyPNG(t)
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	var staged bool
	r := &Registry{
		Workspace:      dir,
		MaxResultChars: 10000,
		StageChatAttachment: func(sessionID, name string, data []byte, metaJSON string) (string, string, string, error) {
			staged = true
			if sessionID != "sess1" || name != "shot.png" {
				t.Errorf("stage %s %s", sessionID, name)
			}
			if len(data) != len(png) {
				t.Errorf("staged %d bytes", len(data))
			}
			return "aabbccddeeff00112233445566778899", "image/png", "image", nil
		},
	}
	out := r.Execute("view_image", `{"path":"shot.png","detail":"low"}`, &TurnContext{SessionID: "sess1"})
	if strings.HasPrefix(out, "error:") {
		t.Fatal(out)
	}
	if !staged {
		t.Fatal("expected StageChatAttachment")
	}
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		t.Fatal(err)
	}
	if obj["attachment_id"] != "aabbccddeeff00112233445566778899" {
		t.Fatalf("attachment_id %v", obj["attachment_id"])
	}
	if obj["detail"] != "low" {
		t.Fatalf("detail %v", obj["detail"])
	}
}

func TestViewImageRejectsNonImageAndEscape(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &Registry{Workspace: dir, MaxResultChars: 10000}
	out := r.Execute("view_image", `{"path":"notes.txt"}`, &TurnContext{SessionID: "sess1"})
	if !strings.HasPrefix(out, "error:") {
		t.Fatalf("expected reject, got %s", out)
	}
	out = r.Execute("view_image", `{"path":"/etc/passwd"}`, &TurnContext{SessionID: "sess1"})
	if !strings.HasPrefix(out, "error:") {
		t.Fatalf("expected escape reject, got %s", out)
	}
}

func TestViewImageIsRegistered(t *testing.T) {
	for _, s := range allSpecs() {
		if s.Function.Name == "view_image" {
			return
		}
	}
	t.Fatal("view_image missing from allSpecs")
}
