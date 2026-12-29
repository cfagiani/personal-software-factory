package workflows_test

import (
	"strings"
	"testing"

	"github.com/cfagiani/personal-software-factory/workflows"
)

// latestShippedVersions is the version workflows.Load(key, 0) resolves for
// every shipped key. project-definition ships v1 and v2: new runs pin the
// highest version while active v1 runs keep their pinned definition.
var latestShippedVersions = map[string]int{
	"feature-implementation": 1,
	"feature-revision":       1,
	"project-definition":     2,
}

func TestLoadShippedDefinitions(t *testing.T) {
	names := workflows.Names()
	if len(names) != len(latestShippedVersions) {
		t.Fatalf("Names() = %v, want %d keys", names, len(latestShippedVersions))
	}
	for i, n := range names {
		if _, ok := latestShippedVersions[n]; !ok {
			t.Errorf("Names()[%d] = %q is not a shipped workflow key", i, n)
		}
	}

	for key, wantVersion := range latestShippedVersions {
		def, raw, err := workflows.Load(key, 0)
		if err != nil {
			t.Fatalf("load %s: %v", key, err)
		}
		if def.Key != key || def.Version != wantVersion {
			t.Errorf("%s: got %s@%d, want %s@%d", key, def.Key, def.Version, key, wantVersion)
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

func TestProjectDefinitionVersionsCoexist(t *testing.T) {
	// Version 1 stays shipped so active runs keep loading the definition
	// they pinned; version 2 is the interview-driven line new runs pin.
	v1, raw1, err := workflows.Load("project-definition", 1)
	if err != nil {
		t.Fatalf("load project-definition@1: %v", err)
	}
	if v1.Version != 1 || len(v1.Steps) != 5 {
		t.Errorf("project-definition@1 = %d version, %d steps", v1.Version, len(v1.Steps))
	}
	if v1.Step("interview-brief") != nil {
		t.Error("project-definition@1 must not carry the interview steps")
	}

	v2, raw2, err := workflows.Load("project-definition", 2)
	if err != nil {
		t.Fatalf("load project-definition@2: %v", err)
	}
	if v2.Version != 2 {
		t.Errorf("version = %d, want 2", v2.Version)
	}
	if workflows.Digest(raw1) == workflows.Digest(raw2) {
		t.Error("project-definition@1 and @2 must have distinct digests")
	}

	wantOrder := []string{
		"interview-brief", "review-brief",
		"interview-architecture", "review-architecture",
		"write-brief", "generate-architecture", "reconcile-components",
		"enumerate-features", "publish-baseline",
	}
	if len(v2.Steps) != len(wantOrder) {
		t.Fatalf("project-definition@2 has %d steps, want %d", len(v2.Steps), len(wantOrder))
	}
	for i, id := range wantOrder {
		if v2.Steps[i].ID != id {
			t.Errorf("step %d = %q, want %q", i, v2.Steps[i].ID, id)
		}
	}

	// The interview steps register their discovery material; the review
	// steps advance only on the recorded approval blocker.
	for _, tc := range []struct{ step, pathKey, digestKey string }{
		{"interview-brief", "brief_discovery_path", "brief_discovery_digest"},
		{"interview-architecture", "architecture_discovery_path", "architecture_discovery_digest"},
	} {
		step := v2.Step(tc.step)
		if step == nil {
			t.Fatalf("%s step missing", tc.step)
		}
		for _, want := range []string{tc.pathKey, tc.digestKey} {
			if !hasOutput(step, want) {
				t.Errorf("%s missing required output %q", tc.step, want)
			}
		}
	}
	for _, id := range []string{"review-brief", "review-architecture"} {
		step := v2.Step(id)
		if step == nil {
			t.Fatalf("%s step missing", id)
		}
		if !hasOutput(step, "approval_blocker_id") {
			t.Errorf("%s missing required output approval_blocker_id", id)
		}
		if !strings.Contains(step.Instructions, "question blocker") {
			t.Errorf("%s must pause with a question blocker", id)
		}
	}
}

func hasOutput(step *workflows.Step, name string) bool {
	for _, got := range step.RequiredOutputs {
		if got == name {
			return true
		}
	}
	return false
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

func TestCodeChangeWorkflowsUseBranchesAndPullRequests(t *testing.T) {
	// The code-changing workflows must keep changes on a branch that is
	// not the canonical branch and integrate through a pull request when
	// the repository has a GitHub-based remote.
	for _, tc := range []struct {
		key            string
		branchFragment string
	}{
		{"feature-implementation", "feature/<feature-id>"},
		{"feature-revision", "feature/<root-feature-id>"},
	} {
		def, _, err := workflows.Load(tc.key, 0)
		if err != nil {
			t.Fatal(err)
		}
		impl := def.Step("implement")
		if impl == nil {
			t.Fatalf("%s: implement step missing", tc.key)
		}
		for _, want := range []string{"not the canonical branch", tc.branchFragment} {
			if !strings.Contains(impl.Instructions, want) {
				t.Errorf("%s implement must mention %q", tc.key, want)
			}
		}
		closeout := def.Step("close")
		if closeout == nil {
			closeout = def.Step("verify-closeout")
		}
		if closeout == nil {
			t.Fatalf("%s: close step missing", tc.key)
		}
		for _, want := range []string{"remote pointing at GitHub", "pull request", "fast-forward merge"} {
			if !strings.Contains(closeout.Instructions, want) {
				t.Errorf("%s %s must mention %q", tc.key, closeout.ID, want)
			}
		}
	}
}

func TestShippedInstructionsAreComplete(t *testing.T) {
	// The project-definition architecture step must demand both documents
	// and their digests (plan section 6), in every shipped version.
	for _, version := range []int{1, 2} {
		def, _, err := workflows.Load("project-definition", version)
		if err != nil {
			t.Fatal(err)
		}
		arch := def.Step("generate-architecture")
		if arch == nil {
			t.Fatalf("project-definition@%d: generate-architecture step missing", version)
		}
		for _, want := range []string{"overview_path", "overview_digest", "interfaces_path", "interfaces_digest"} {
			if !hasOutput(arch, want) {
				t.Errorf("project-definition@%d: generate-architecture missing required output %q", version, want)
			}
		}
		publish := def.Step("publish-baseline")
		if publish == nil || !strings.Contains(publish.Instructions, "canonical commit") {
			t.Errorf("project-definition@%d: publish-baseline must require reading the canonical commit", version)
		}
	}
}
