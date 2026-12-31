package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"
)

// Silo's settings form cannot offer lists that come from Sonarr. The quality
// profile and root folder of directly added series are therefore chosen on the
// plugin's page and kept in the host's instance state.

const addTargetKey = "sonarr_add_target"

type addTarget struct {
	Profile string `json:"profile"`
	Folder  string `json:"folder"`
}

// withTarget fills in what was chosen on the page. Without a choice the values
// typed into the settings of 0.9.0 stay.
func (s *server) withTarget(ctx context.Context, cfg sonarrAddConfig) (sonarrAddConfig, error) {
	st := s.state()
	if st == nil {
		return cfg, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, found, err := st.ReadInstanceState(ctx, addTargetKey)
	if err != nil {
		return cfg, err
	}
	if !found || len(raw) == 0 {
		return cfg, nil
	}
	var t addTarget
	if err := json.Unmarshal(raw, &t); err != nil {
		return cfg, err
	}
	cfg.profile, cfg.folder = t.Profile, t.Folder
	return cfg, nil
}

func pickProfile(list []sonarr.Profile, name string) (sonarr.Profile, bool) {
	return choose(list, func(p sonarr.Profile) bool { return strings.EqualFold(p.Name, name) }, name == "")
}

func pickFolder(list []string, path string) (string, bool) {
	return choose(list, func(f string) bool { return strings.TrimRight(f, "/") == strings.TrimRight(path, "/") }, path == "")
}

// sonarrChoices reads the lists to choose from.
func sonarrChoices(ctx context.Context, sc *sonarr.Client) ([]sonarr.Profile, []string, error) {
	profiles, err := sc.QualityProfiles(ctx)
	if err != nil {
		return nil, nil, err
	}
	folders, err := sc.RootFolders(ctx)
	return profiles, folders, err
}

func settingsUnreadable(err error) *refusal {
	slog.Warn("anime-season: sonarr add settings", "error", err)
	return refuse(http.StatusBadGateway, "The Sonarr settings cannot be read or saved right now. Please try again later.")
}

// handleSonarrOptions offers the lists (GET) and keeps the choice (POST).
func (s *server) handleSonarrOptions(ctx context.Context, viewer httproute.Viewer, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if !viewer.Admin {
		return jsonError(http.StatusForbidden, "Only an admin may change this."), nil
	}
	cfg, sc := s.addSettings()
	if !cfg.enabled || !sc.Configured() {
		return jsonError(http.StatusConflict, "Adding series to Sonarr is switched off in the plugin settings."), nil
	}
	save := req.GetMethod() == http.MethodPost
	var want addTarget
	if save {
		// As for requests: no cross-site form can send this content type.
		if !strings.HasPrefix(strings.ToLower(httproute.Header(req, "Content-Type")), "application/json") {
			return jsonError(http.StatusUnsupportedMediaType, "JSON expected."), nil
		}
		if err := json.Unmarshal(req.GetBody(), &want); err != nil {
			return jsonError(http.StatusBadRequest, "Invalid request."), nil
		}
	}
	// The host cuts a route off after 10 s.
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	profiles, folders, err := sonarrChoices(ctx, sc)
	if err != nil {
		slog.Warn("anime-season: sonarr choices", "error", err)
		return jsonError(http.StatusBadGateway, "Sonarr cannot be reached right now."), nil
	}
	if save {
		_, okProfile := pickProfile(profiles, want.Profile)
		_, okFolder := pickFolder(folders, want.Folder)
		if want.Profile == "" || want.Folder == "" || !okProfile || !okFolder {
			return jsonError(http.StatusBadRequest, "Please pick a quality profile and a root folder."), nil
		}
		raw, _ := json.Marshal(want)
		st := s.state()
		if st == nil {
			return settingsUnreadable(errors.New("no instance state")).response(), nil
		}
		if err := st.WriteInstanceState(ctx, addTargetKey, raw); err != nil {
			return settingsUnreadable(err).response(), nil
		}
		slog.Info("anime-season: sonarr target chosen", "profile", want.Profile, "folder", want.Folder)
		return jsonOK(want)
	}
	if cfg, err = s.withTarget(ctx, cfg); err != nil {
		return settingsUnreadable(err).response(), nil
	}
	out := struct {
		addTarget
		Profiles []string `json:"profiles"`
		Folders  []string `json:"folders"`
	}{Profiles: []string{}, Folders: append([]string{}, folders...)}
	for _, p := range profiles {
		out.Profiles = append(out.Profiles, p.Name)
	}
	// A choice that no longer exists in Sonarr is shown as none.
	if p, ok := pickProfile(profiles, cfg.profile); ok {
		out.Profile = p.Name
	}
	out.Folder, _ = pickFolder(folders, cfg.folder)
	return jsonOK(out)
}
