// ConfigureProject implements the configure_project tool: it writes and
// commits factory/project.yaml, making the repository a factory project.
// The configuration is committed directly — it never travels through the
// change-set ledger, which only carries publishable catalog documents.
//
// The call is idempotent per request_id and refuses to overwrite an
// existing configuration unless replace is set. It works before a project
// is configured, so it takes the resolved Git environment directly instead
// of a Foreman built from a catalog; the state database is opened for the
// idempotency receipt only.
package foreman

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
)

// ConfigureProject writes and commits factory/project.yaml and reports the
// resolved factory state of the now-configured repository.
func ConfigureProject(ctx context.Context, repo *gitstore.Repo, log func(msg, detail string),
	in v1.ConfigureProjectInput) (v1.ConfigureProjectOutput, error) {
	requestID := strings.TrimSpace(in.RequestID)
	if requestID == "" {
		return v1.ConfigureProjectOutput{}, v1.NewError(v1.CodeInvalidRequest, "request_id is required")
	}
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID == "" {
		projectID = uuid.NewString()
	} else if !gitstore.ValidUUID(projectID) {
		return v1.ConfigureProjectOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q is not a UUID", in.ProjectID)
	}
	branch := strings.TrimSpace(in.CanonicalBranch)
	if branch == "" {
		branch = repo.Branch
	}
	if branch == "" {
		return v1.ConfigureProjectOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"canonical_branch is required: this repository has no current branch; "+
				"pass canonical_branch explicitly").
			WithDetails(map[string]any{"detached": repo.Detached})
	}
	cfg := &v1.ProjectConfig{
		SchemaVersion:   v1.ConfigSchemaVersion,
		ProjectID:       projectID,
		CanonicalBranch: branch,
		Remote:          strings.TrimSpace(in.Remote),
	}

	// The hash covers the request as sent, never the resolved defaults: a
	// replay that leaves project_id unset must match the request that
	// generated the UUID in the first place.
	hash := payloadHash(configurePayload{
		ProjectID:       strings.TrimSpace(in.ProjectID),
		CanonicalBranch: strings.TrimSpace(in.CanonicalBranch),
		Remote:          strings.TrimSpace(in.Remote),
		Replace:         in.Replace,
	})

	if log == nil {
		log = func(string, string) {}
	}
	f := &Foreman{repo: repo, log: log}
	defer f.Close()

	// A replay of this very request is answered from the receipt before
	// anything in Git is touched.
	var out v1.ConfigureProjectOutput
	cached := false
	store, err := f.Store()
	if err != nil {
		return v1.ConfigureProjectOutput{}, err
	}
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		receipt, rerr := tx.GetReceipt(requestID)
		if rerr == nil {
			if receipt.PayloadHash != hash {
				return v1.NewError(v1.CodeConflict,
					"request_id %q was already used with different content", requestID)
			}
			if uerr := json.Unmarshal([]byte(receipt.Result), &out); uerr != nil {
				return uerr
			}
			cached = true
			return nil
		}
		if !errors.Is(rerr, runstore.ErrNotFound) {
			return rerr
		}
		return nil
	})
	if err != nil {
		return v1.ConfigureProjectOutput{}, err
	}
	if cached {
		markReused(&out)
		return out, nil
	}

	// All Git work happens outside the database transaction.
	existing, _, lerr := repo.LoadProjectConfig(ctx)
	if lerr != nil && !in.Replace {
		return v1.ConfigureProjectOutput{}, lerr
	}
	replaced := existing != nil
	if replaced && !in.Replace {
		return v1.ConfigureProjectOutput{}, v1.NewError(v1.CodeConflict,
			"the repository is already configured for project %s; "+
				"pass replace: true to overwrite the configuration", existing.ProjectID).
			WithDetails(map[string]any{
				"project_id":       existing.ProjectID,
				"canonical_branch": existing.CanonicalBranch,
			})
	}
	commit, werr := repo.WriteProjectConfig(ctx, cfg)
	if werr != nil {
		return v1.ConfigureProjectOutput{}, werr
	}
	log("project configured", "project_id "+cfg.ProjectID+" canonical "+cfg.CanonicalBranch)

	result := v1.ConfigureProjectOutput{
		Commit:   commit,
		Replaced: replaced,
		Info:     gitstore.BuildFactoryInfo(repo, cfg, gitstore.ConfigFromWorktree),
	}
	err = mutate(f, ctx, requestID, hash, &out, func(tx *runstore.Tx) error {
		return storeResult(tx, requestID, "", hash, &out, result)
	})
	if err != nil {
		return v1.ConfigureProjectOutput{}, err
	}
	return out, nil
}

// configurePayload fixes the idempotency hash shape of configure_project.
// It covers the request as sent, so replaying a request that left the
// optional fields unset still matches the original receipt.
type configurePayload struct {
	ProjectID       string `json:"project_id"`
	CanonicalBranch string `json:"canonical_branch"`
	Remote          string `json:"remote"`
	Replace         bool   `json:"replace"`
}
