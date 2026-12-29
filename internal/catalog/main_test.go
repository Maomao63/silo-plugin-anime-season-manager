package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

// Silo decodes the catalog with encoding/json into the same types and then
// validates the manifest.
func TestCatalogReadsBack(t *testing.T) {
	raw, err := os.ReadFile("../../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	if _, err := build(raw, dist); err == nil {
		t.Error("a missing binary must fail")
	}
	for _, name := range []string{"plugin-linux-amd64", "plugin-linux-arm64"} {
		if err := os.WriteFile(filepath.Join(dist, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := build(raw, dist)
	if err != nil {
		t.Fatal(err)
	}
	var got index
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	e := got.Plugins[0]
	if err := manifest.Validate(e.Manifest); err != nil {
		t.Error(err)
	}
	if err := manifest.ValidateCatalogPresentation(e.Manifest, e.RepoURL); err != nil {
		t.Error(err)
	}
	b := e.Binaries["linux/amd64"]
	if len(e.Binaries) != 2 || len(b.Checksum) != 64 || !strings.HasSuffix(b.URL, "/releases/download/v"+e.Manifest.GetVersion()+"/plugin-linux-amd64") {
		t.Errorf("%+v", e.Binaries)
	}
	schema := e.Manifest.GetGlobalConfigSchema()
	if len(schema) != 3 || !schema[0].GetAdminForm().GetFields()[0].GetSecret() {
		t.Errorf("settings lost: %d", len(schema))
	}
}
