// Package workflows ships the versioned workflow definitions with the
// factory package. They are embedded in the binary, so a run always pins
// the definition that shipped with the server that started it.
package workflows

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

//go:embed *.yaml
var FS embed.FS

// Definition is one versioned assembly line.
type Definition struct {
	Key         string `yaml:"key"`
	Version     int    `yaml:"version"`
	Title       string `yaml:"title"`
	Description string `yaml:"description"`
	Steps       []Step `yaml:"steps"`
}

// Step is one ordered stage of a workflow.
type Step struct {
	ID              string   `yaml:"id"`
	Title           string   `yaml:"title"`
	Instructions    string   `yaml:"instructions"`
	RequiredOutputs []string `yaml:"required_outputs"`
}

// Step returns the step with the given ID.
func (d *Definition) Step(id string) *Step {
	for i := range d.Steps {
		if d.Steps[i].ID == id {
			return &d.Steps[i]
		}
	}
	return nil
}

// Index returns the position of the step with the given ID.
func (d *Definition) Index(id string) int {
	for i := range d.Steps {
		if d.Steps[i].ID == id {
			return i
		}
	}
	return -1
}

// Parse decodes one workflow definition from YAML bytes.
func Parse(data []byte) (*Definition, error) {
	var def Definition
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&def); err != nil {
		return nil, fmt.Errorf("parse workflow: %w", err)
	}
	if def.Key == "" || def.Version < 1 {
		return nil, fmt.Errorf("workflow definition needs a key and version >= 1")
	}
	seen := map[string]bool{}
	for i, step := range def.Steps {
		if step.ID == "" {
			return nil, fmt.Errorf("workflow %s@%d step %d has no id", def.Key, def.Version, i)
		}
		if seen[step.ID] {
			return nil, fmt.Errorf("workflow %s@%d has duplicate step id %q", def.Key, def.Version, step.ID)
		}
		seen[step.ID] = true
	}
	if len(def.Steps) == 0 {
		return nil, fmt.Errorf("workflow %s@%d has no steps", def.Key, def.Version)
	}
	return &def, nil
}

// Names lists the available workflow keys, once per key.
func Names() []string {
	entries, err := FS.ReadDir(".")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".yaml") {
			continue
		}
		base := strings.TrimSuffix(name, ".yaml")
		key, _, ok := strings.Cut(base, "@")
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		names = append(names, key)
	}
	sort.Strings(names)
	return names
}

// Load resolves a workflow by key and version. A version of 0 selects the
// highest version shipped with the package. It returns the parsed
// definition and the raw bytes used to compute the pinned digest.
func Load(key string, version int) (*Definition, []byte, error) {
	entries, err := FS.ReadDir(".")
	if err != nil {
		return nil, nil, err
	}
	var (
		best    *Definition
		bestRaw []byte
		bestVer int
	)
	for _, e := range entries {
		name := e.Name()
		base := strings.TrimSuffix(name, ".yaml")
		k, vStr, ok := strings.Cut(base, "@")
		if !ok || k != key {
			continue
		}
		var v int
		if _, err := fmt.Sscanf(vStr, "%d", &v); err != nil {
			continue
		}
		if version > 0 && v != version {
			continue
		}
		data, err := FS.ReadFile(name)
		if err != nil {
			return nil, nil, err
		}
		def, err := Parse(data)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		if version > 0 {
			return def, data, nil
		}
		if best == nil || v > bestVer {
			best, bestRaw, bestVer = def, data, v
		}
	}
	if best == nil {
		if version > 0 {
			return nil, nil, fmt.Errorf("workflow %s version %d is not shipped with this package", key, version)
		}
		return nil, nil, fmt.Errorf("workflow %s is not shipped with this package", key)
	}
	return best, bestRaw, nil
}

// Digest returns the hex SHA-256 of a definition's raw bytes. Runs pin this
// digest so the recorded workflow can be audited later.
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
