package workflows_test

import (
	"strings"
	"testing"

	"github.com/cfagiani/personal-software-factory/workflows"
)

func TestLoadShippedDefinitions(t *testing.T) {
	names := workflows.Names()
	want := []string{"feature-implementation", "feature-revision", "project-definition"}
	if len(names) != len(want) {
		t.Fatalf("Names() = %v, want %v", names, want)
	}
	for i, n := range want {
		if names[i] != n {
			t.Errorf("Names()[%d] = %q, want %q", i, names[i], n)
		}
	}

	for _, key := range want {
		def, raw, err := workflows.Load(key, 0)
		if err != nil {
			t.Fatalf("load %s: %v", key, err)
		}
		if def.Key != key || def.Version != 1 {
			t.Errorf("%s: got %s@%d", key, def.Key, def.Version)
		}
		if len(def.Steps) == 0 {
			t.Errorf("%s: no steps", key)
		}
		digest := workflows.Digest(raw)
		if len(digest) != 64 {
			t.Errorf("%s: digest %q is not sha256 hex", key, digest)
		}
		// The digest is stable across loads.
		_, raw2, _ := workflows.Load(key, 0)
		if workflows.Digest(raw2) != digest {
			t.Errorf("%s: digest unstable", key)
		}
	}
}

func TestLoadPinsVersion(t *testing.T) {
	def, _, err := workflows.Load("feature-implementation", 1)
	if err != nil {
		t.Fatalf("load pinned version: %v", err)
	}
	if def.Version != 1 {
		t.Errorf("version = %d, want 1", def.Version)
	}
	if _, _, err := workflows.Load("feature-implementation", 99); err == nil {
		t.Error("expected error for unshipped version")
	}
	if _, _, err := workflows.Load("nope", 0); err == nil {
		t.Error("expected error for unknown key")
	}
}

func TestStepOrderAndLookup(t *testing.T) {
	def, _, err := workflows.Load("feature-revision", 0)
	if err != nil {
		t.Fatal(err)
	}
	if def.Index("select-baseline") != 0 {
		t.Errorf("select-baseline index = %d, want 0", def.Index("select-baseline"))
	}
	if def.Index("verify-closeout") != len(def.Steps)-1 {
		t.Errorf("verify-closeout is not the last step")
	}
	if def.Step("nope") != nil {
		t.Error("unknown step returned non-nil")
	}
}

func TestParseRejectsBadDefinitions(t *testing.T) {
	cases := map[string]string{
		"no key":        "version: 1\nsteps:\n  - id: a\n    title: A\n",
		"no steps":      "key: x\nversion: 1\nsteps: []\n",
		"duplicate id":  "key: x\nversion: 1\nsteps:\n  - id: a\n    title: A\n  - id: a\n    title: A2\n",
		"step no id":    "key: x\nversion: 1\nsteps:\n  - title: A\n",
		"unknown field": "key: x\nversion: 1\ncolors: [red]\nsteps:\n  - id: a\n    title: A\n",
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := workflows.Parse([]byte(doc)); err == nil {
				t.Error("expected parse error")
			}
		})
	}
}

func TestShippedInstructionsAreComplete(t *testing.T) {
	// The project-definition architecture step must demand both documents
	// and their digests (plan section 6).
	def, _, err := workflows.Load("project-definition", 0)
	if err != nil {
		t.Fatal(err)
	}
	arch := def.Step("generate-architecture")
	if arch == nil {
		t.Fatal("generate-architecture step missing")
	}
	for _, want := range []string{"overview_path", "overview_digest", "interfaces_path", "interfaces_digest"} {
		found := false
		for _, got := range arch.RequiredOutputs {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("generate-architecture missing required output %q", want)
		}
	}
	publish := def.Step("publish-baseline")
	if publish == nil || !strings.Contains(publish.Instructions, "canonical commit") {
		t.Error("publish-baseline must require reading the canonical commit")
	}
}
