package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rendicott/marble/internal/browser"
)

func (s *Server) browserManager() *browser.Manager {
	if s == nil {
		return nil
	}
	if s.Browser != nil {
		return s.Browser
	}
	if s.Tools != nil {
		return s.Tools.Browser
	}
	return nil
}

// handleBrowserSettings serves GET/PUT /api/settings/browser (config + status).
// POST runs operator actions: probe | open_login | logout.
func (s *Server) handleBrowserSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.browserSettingsGet(w, r)
	case http.MethodPut:
		s.browserSettingsPut(w, r)
	case http.MethodPost:
		s.browserSettingsAction(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) browserSettingsGet(w http.ResponseWriter, r *http.Request) {
	cfg := browser.DefaultConfig()
	path := ""
	mgr := s.browserManager()
	if mgr != nil {
		cfg = mgr.ConfigSnapshot()
		path = mgr.ConfigPath()
	} else if s.Cfg.Memory != "" {
		path = browser.ResolveConfigPath(s.Cfg.BrowserConfig, s.Cfg.Memory)
		if loaded, err := browser.Load(path); err == nil {
			cfg = loaded
		}
	}
	lookPath, stat := s.browserDiscoverFns()
	bin, _ := browser.DiscoverBinary(cfg.Binary, lookPath, stat)
	st := s.browserStatus(cfg, mgr)
	profileStatus := s.browserProfileStatus(cfg, mgr)
	if sid := strings.TrimSpace(r.URL.Query().Get("session")); sid != "" && s.Registry != nil {
		if p, err := s.Registry.GetBrowserProfile(sid); err == nil && strings.TrimSpace(p) != "" {
			st["session_profile"] = strings.TrimSpace(p)
			st["session_id"] = sid
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"config":         cfg,
		"config_path":    path,
		"forced_off":     s.Cfg.BrowserDisable,
		"discovered":     browser.DiscoverList(lookPath, stat),
		"discovery":      browser.Discover(lookPath, stat),
		"resolved_bin":   bin,
		"version":        browser.ProbeVersion(bin),
		"status":         st,
		"profile_status": profileStatus,
	})
}

func (s *Server) browserDiscoverFns() (func(string) (string, error), func(string) (os.FileInfo, error)) {
	mgr := s.browserManager()
	if mgr == nil {
		return nil, nil
	}
	return mgr.LookPath, mgr.Stat
}

func (s *Server) browserProfileStatus(cfg browser.Config, mgr *browser.Manager) map[string]browser.ProfileDiskStatus {
	if mgr != nil {
		return mgr.InspectProfiles()
	}
	mem := ""
	if s != nil {
		mem = s.Cfg.Memory
	}
	return browser.InspectProfiles(cfg, mem, "", "", "", nil, nil)
}

func (s *Server) browserStatus(cfg browser.Config, mgr *browser.Manager) map[string]interface{} {
	st := map[string]interface{}{
		"enabled":  cfg.Enabled && !s.Cfg.BrowserDisable,
		"headless": cfg.Headless,
		"mode":     cfg.Mode,
	}
	if mgr != nil {
		st["running_headless"] = mgr.RunningHeadless()
		st["profile"] = mgr.CurrentProfile()
		st["user_data_dir"] = mgr.UserDataDir()
	}
	return st
}

func (s *Server) browserSettingsPut(w http.ResponseWriter, r *http.Request) {
	if s.Cfg.BrowserDisable {
		http.Error(w, "browser disabled via --browser-disable", http.StatusBadRequest)
		return
	}
	mgr := s.browserManager()
	if mgr == nil {
		http.Error(w, "browser unavailable", http.StatusServiceUnavailable)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	_, hasProfiles := keys["profiles"]
	_, hasEnabled := keys["enabled"]
	if !hasProfiles && !hasEnabled {
		if dpRaw, ok := keys["default_profile"]; ok {
			var name string
			if err := json.Unmarshal(dpRaw, &name); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if err := mgr.SetDefaultProfile(name); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"ok":          true,
				"config":      mgr.ConfigSnapshot(),
				"config_path": mgr.ConfigPath(),
				"status":      s.browserStatus(mgr.ConfigSnapshot(), mgr),
			})
			return
		}
	}
	var body browser.Config
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := mgr.ApplyConfig(body, true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":          true,
		"config":      mgr.ConfigSnapshot(),
		"config_path": mgr.ConfigPath(),
		"status":      s.browserStatus(mgr.ConfigSnapshot(), mgr),
	})
}

func (s *Server) browserSettingsAction(w http.ResponseWriter, r *http.Request) {
	if s.Cfg.BrowserDisable {
		http.Error(w, "browser disabled via --browser-disable", http.StatusBadRequest)
		return
	}
	mgr := s.browserManager()
	if mgr == nil {
		http.Error(w, "browser unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Action  string `json:"action"`
		Profile string `json:"profile"`
		Email   string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	switch strings.ToLower(strings.TrimSpace(body.Action)) {
	case "probe":
		cfg := mgr.ConfigSnapshot()
		bin, err := browser.DiscoverBinary(cfg.Binary, mgr.LookPath, mgr.Stat)
		out := map[string]interface{}{
			"binary":  bin,
			"version": browser.ProbeVersion(bin),
		}
		if err != nil {
			out["error"] = err.Error()
		}
		ep := strings.TrimSpace(cfg.AttachEndpoint)
		if ep == "" && cfg.CDPPort > 0 {
			ep = "http://127.0.0.1:" + strconv.Itoa(cfg.CDPPort)
		}
		if ep != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ep, "/")+"/json/version", nil)
			if req != nil {
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
					out["cdp_listening"] = resp.StatusCode == 200
				} else {
					out["cdp_listening"] = false
				}
			}
		}
		writeJSON(w, http.StatusOK, out)
	case "open_login":
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		res, err := mgr.OpenForLogin(ctx, body.Profile, body.Email)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		host, _ := os.Hostname()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":           true,
			"ensure":       res.EnsureResult,
			"url":          res.URL,
			"state":        res.State,
			"email_filled": res.EmailFilled,
			"host":         host,
		})
	case "logout":
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		res, err := mgr.Logout(ctx, body.Profile)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, res)
	default:
		http.Error(w, "action must be probe, open_login, or logout", http.StatusBadRequest)
	}
}
