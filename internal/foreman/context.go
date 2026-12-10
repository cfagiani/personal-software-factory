package foreman

import (
	"context"
	"slices"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/impact"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
)

// GetContext assembles the durable context for one feature or run: pinned
// revisions, the architecture documents, component context, standards,
// decisions, accepted changes and the related candidate features with their
// match reasons. It never writes.
func (f *Foreman) GetContext(ctx context.Context, in v1.GetContextInput) (v1.GetContextOutput, error) {
	cfg := f.cat.Config()
	if cfg == nil {
		return v1.GetContextOutput{}, notConfiguredError()
	}
	if in.ProjectID != "" && in.ProjectID != cfg.ProjectID {
		return v1.GetContextOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q does not match the configured project %q", in.ProjectID, cfg.ProjectID)
	}
	view, verr := v1.ParseView(in.View)
	if verr != nil {
		return v1.GetContextOutput{}, verr
	}
	snapshot, err := f.cat.Load(ctx, view)
	if err != nil {
		return v1.GetContextOutput{}, err
	}

	out := v1.GetContextOutput{
		ProjectID: cfg.ProjectID,
		View:      string(view),
		SourceRef: snapshot.Ref,
		Commit:    snapshot.Commit,
	}

	// The requested features: explicit IDs, the run's features, or all.
	featureIDs := normalizeIDs(in.FeatureIDs)
	var run *runstore.Run
	if in.RunID != "" {
		run, err = f.readRun(ctx, in.RunID)
		if err != nil {
			return v1.GetContextOutput{}, err
		}
		out.RunID = run.ID
		if len(featureIDs) == 0 {
			feats, ferr := f.readRunFeatures(ctx, in.RunID)
			if ferr != nil {
				return v1.GetContextOutput{}, ferr
			}
			for _, feat := range feats {
				featureIDs = append(featureIDs, feat.FeatureID)
			}
		}
	}
	if len(featureIDs) == 0 {
		for _, rec := range snapshot.Features {
			featureIDs = append(featureIDs, rec.ID)
		}
		sortIDs(featureIDs)
	}

	for _, id := range featureIDs {
		rec := snapshot.FeatureByID(id)
		if rec == nil {
			continue // unknown IDs are simply absent from the context
		}
		out.Features = append(out.Features, v1.ContextFeature{
			ID:                  rec.ID,
			Title:               rec.Title,
			Status:              rec.Status,
			SpecRevision:        rec.SpecRevision,
			ImplementedRevision: derefInt(rec.ImplementedRevision),
			Components:          rec.Components,
			DependsOn:           rec.DependsOn,
			Interfaces:          rec.Interfaces,
			Decisions:           rec.Decisions,
			Path:                rec.Path,
		})
	}

	// Pinned revisions and unresolved classifications come from the run.
	if run != nil {
		out.PinnedRevisions = map[string]int{}
		feats, ferr := f.readRunFeatures(ctx, in.RunID)
		if ferr != nil {
			return v1.GetContextOutput{}, ferr
		}
		for _, feat := range feats {
			out.PinnedRevisions[feat.FeatureID] = feat.SpecRevision
		}
		store, oerr := f.Store()
		if oerr != nil {
			return v1.GetContextOutput{}, oerr
		}
		err = store.Transaction(ctx, func(tx *runstore.Tx) error {
			var uerr error
			out.UnresolvedClassifications, uerr = tx.CountUnresolvedImpact(run.ID)
			return uerr
		})
		if err != nil {
			return v1.GetContextOutput{}, err
		}
	}

	// Durable artifacts, grouped for the run's consumers.
	for _, art := range snapshot.Artifacts {
		doc := v1.ContextDocument{
			Path: art.Path, ID: art.ID, Title: art.Title, Kind: art.Kind,
			Lifecycle: art.Lifecycle, Revision: art.Revision,
			Digest:  snapshot.FileDigest(art.Path),
			Expired: art.IsExpired(v1.NowUTC()),
		}
		switch art.Kind {
		case "architecture":
			out.Architecture = append(out.Architecture, doc)
		case "component":
			out.Components = append(out.Components, doc)
		case "standard":
			out.Standards = append(out.Standards, doc)
		case "decision":
			out.Decisions = append(out.Decisions, doc)
		case "change":
			out.Changes = append(out.Changes, doc)
		}
	}

	// Candidate features with match reasons come from the impact graph.
	cands := impact.Discover(snapshot, impact.Seeds{FeatureIDs: featureIDs})
	out.Candidates = discoveryViews(cands)
	return out, nil
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func sortIDs(ids []string) {
	slices.Sort(ids)
}
