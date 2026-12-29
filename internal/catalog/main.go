// Command catalog writes catalog.json, the file Silo reads when this
// repository is added under Admin → Plugins → Repositories.
//
//	go run ./internal/catalog -dist dist -out catalog.json
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

// The types follow Silo's internal/plugins/catalog_service.go.
type binary struct {
	URL      string `json:"url"`
	Checksum string `json:"checksum"`
}

type entry struct {
	Manifest     *pluginv1.PluginManifest `json:"manifest"`
	RepoURL      string                   `json:"repo_url"`
	ChecksumsURL string                   `json:"checksums_url"`
	BundleURL    string                   `json:"bundle_url"`
	Binaries     map[string]binary        `json:"binaries"`
	Tag          string                   `json:"tag"`
}

type index struct {
	Plugins []entry `json:"plugins"`
}

// build describes the release of the manifest's version, whose binaries
// plugin-<os>-<arch> lie in dist.
func build(manifestJSON []byte, dist string) ([]byte, error) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		return nil, err
	}
	m.Checksum = "" // differs per platform
	repo := m.GetPresentation().GetSourceUrl()
	tag := "v" + m.GetVersion()
	release := repo + "/releases/download/" + tag + "/"
	e := entry{
		Manifest:     m,
		RepoURL:      repo,
		ChecksumsURL: release + "checksums.txt",
		BundleURL:    release + "plugin.sigstore.json",
		Binaries:     map[string]binary{},
		Tag:          tag,
	}
	for _, p := range m.GetSupportedPlatforms() {
		name := "plugin-" + p.GetOs() + "-" + p.GetArch()
		raw, err := os.ReadFile(filepath.Join(dist, name))
		if err != nil {
			return nil, fmt.Errorf("binary of a supported platform: %w", err)
		}
		sum := sha256.Sum256(raw)
		e.Binaries[p.GetOs()+"/"+p.GetArch()] = binary{URL: release + name, Checksum: hex.EncodeToString(sum[:])}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err = enc.Encode(index{Plugins: []entry{e}})
	return out.Bytes(), err
}

func main() {
	dist := flag.String("dist", "dist", "directory with the release binaries")
	out := flag.String("out", "catalog.json", "file to write")
	flag.Parse()
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		log.Fatal(err)
	}
	data, err := build(raw, *dist)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		log.Fatal(err)
	}
}
