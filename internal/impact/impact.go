// Package impact discovers the catalog features an accepted change may
// affect. Discovery combines a reference graph (shared components,
// interfaces, decisions and dependencies) with lexical matching over spec
// content. The package is pure: it reads a parsed catalog snapshot and
// never touches the run database or Git.
package impact

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strings"

	"github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
)

// Found-via values, ordered from strongest to weakest evidence.
const (
	ViaRoot    = "root"
	ViaGraph   = "graph"
	ViaLexical = "lexical"
)

// Candidate is one feature discovered for impact review.
type Candidate struct {
	FeatureID      string
	Reason         string
	FoundVia       string
	PinnedRevision int
	Status         string
	// Digest is the sha256 of the feature's current canonical content.
	Digest string
}

// Seeds bundle the discovery inputs.
type Seeds struct {
	// FeatureIDs are the root features of the search.
	FeatureIDs []string
	// Components and Interfaces extend the graph seeds directly.
	Components []string
	Interfaces []string
	// Keywords seed lexical matching; short or stop words are ignored.
	Keywords []string
}

// entry accumulates the reasons and the strongest evidence for one feature.
type entry struct {
	reasons []string
	via     int // index into viaOrder; lower is stronger
}

var viaOrder = []string{ViaRoot, ViaGraph, ViaLexical}

func viaRank(via string) int {
	return slices.Index(viaOrder, via)
}

// Discover returns the candidate features affected by the seeds, sorted by
// feature ID. A feature already known under stronger evidence keeps it;
// reasons from weaker discoveries are appended.
func Discover(snap *catalog.CatalogSnapshot, seeds Seeds) []Candidate {
	if snap == nil {
		return nil
	}
	found := map[string]*entry{}

	mark := func(id string, via, reason string) {
		if id == "" {
			return
		}
		rec := snap.FeatureByID(id)
		if rec == nil {
			return // seeds may name unknown IDs; they are simply ignored
		}
		e := found[id]
		if e == nil {
			e = &entry{via: viaRank(via)}
			found[id] = e
		} else if viaRank(via) < e.via {
			e.via = viaRank(via)
		}
		if reason != "" && !slices.Contains(e.reasons, reason) {
			e.reasons = append(e.reasons, reason)
		}
	}

	// Root features anchor the graph.
	for _, id := range dedupe(seeds.FeatureIDs) {
		mark(id, ViaRoot, "root of the accepted change")
	}

	// Shared-reference edges: any two features that mention the same
	// component, interface or decision, or that depend on each other, are
	// candidates.
	type edge struct{ target, reason string }
	outEdges := func(f *v1.FeatureRecord) []edge {
		var out []edge
		for _, other := range snap.Features {
			if other.ID == f.ID {
				continue
			}
			if comp := firstCommon(f.Components, other.Components); comp != "" {
				out = append(out, edge{other.ID, "shares component " + comp + " with " + f.ID})
				continue
			}
			if iface := firstCommon(f.Interfaces, other.Interfaces); iface != "" {
				out = append(out, edge{other.ID, "shares interface " + iface + " with " + f.ID})
				continue
			}
			if dec := firstCommon(f.Decisions, other.Decisions); dec != "" {
				out = append(out, edge{other.ID, "shares decision " + dec + " with " + f.ID})
				continue
			}
			if slices.Contains(f.DependsOn, other.ID) {
				out = append(out, edge{other.ID, "depends on " + other.ID})
				continue
			}
			if slices.Contains(other.DependsOn, f.ID) {
				out = append(out, edge{other.ID, other.ID + " depends on it"})
				continue
			}
		}
		return out
	}

	// Expand the graph from every marked feature and from the explicit
	// component/interface seeds. Artifact records that reference a seed
	// contribute their own references (one level, so cycles terminate).
	expanded := map[string]bool{}
	queue := slices.Clone(seeds.FeatureIDs)
	for _, comp := range dedupe(seeds.Components) {
		for _, f := range snap.Features {
			if slices.Contains(f.Components, comp) {
				queue = append(queue, f.ID)
				mark(f.ID, ViaGraph, "uses seed component "+comp)
			}
		}
	}
	for _, iface := range dedupe(seeds.Interfaces) {
		for _, f := range snap.Features {
			if slices.Contains(f.Interfaces, iface) {
				queue = append(queue, f.ID)
				mark(f.ID, ViaGraph, "implements seed interface "+iface)
			}
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if expanded[id] {
			continue
		}
		expanded[id] = true
		f := snap.FeatureByID(id)
		if f == nil {
			continue
		}
		for _, e := range outEdges(f) {
			mark(e.target, ViaGraph, e.reason+" (from "+f.ID+")")
			queue = append(queue, e.target)
		}
		// Artifacts referencing this feature extend the seeds by one level.
		for _, art := range snap.Artifacts {
			if !slices.Contains(art.Features, id) {
				continue
			}
			for _, comp := range art.Components {
				for _, other := range snap.Features {
					if other.ID != id && slices.Contains(other.Components, comp) {
						mark(other.ID, ViaGraph,
							art.ID+" references "+comp+" used by "+other.ID)
						queue = append(queue, other.ID)
					}
				}
			}
			for _, iface := range art.Interfaces {
				for _, other := range snap.Features {
					if other.ID != id && slices.Contains(other.Interfaces, iface) {
						mark(other.ID, ViaGraph,
							art.ID+" references interface "+iface+" used by "+other.ID)
						queue = append(queue, other.ID)
					}
				}
			}
		}
	}

	// Lexical matching over titles and bodies.
	keywords := keywords(seeds.Keywords)
	if len(keywords) > 0 {
		for _, f := range snap.Features {
			haystack := strings.ToLower(f.Title + "\n" + f.Body)
			for _, kw := range keywords {
				if strings.Contains(haystack, kw) {
					mark(f.ID, ViaLexical, "mentions \""+kw+"\" in title or body")
				}
			}
		}
	}

	out := make([]Candidate, 0, len(found))
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := found[id]
		rec := snap.FeatureByID(id)
		out = append(out, Candidate{
			FeatureID:      id,
			Reason:         strings.Join(e.reasons, "; "),
			FoundVia:       viaOrder[e.via],
			PinnedRevision: rec.SpecRevision,
			Status:         string(rec.Status),
			Digest:         snap.FileDigest(rec.Path),
		})
	}
	return out
}

// keywords filters discovery keywords to meaningful lowercase tokens,
// preserving first-seen (document) order so the most meaningful early
// tokens survive the cap.
func keywords(raw []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range raw {
		for _, tok := range strings.Fields(strings.ToLower(r)) {
			tok = strings.Trim(tok, ".,:;()[]{}\"'`!?—-")
			if len(tok) < 4 || stopwords[tok] || seen[tok] {
				continue
			}
			seen[tok] = true
			out = append(out, tok)
			if len(out) >= maxKeywords {
				return out
			}
		}
	}
	return out
}

const maxKeywords = 24

// stopwords are common words that would match almost every document.
var stopwords = map[string]bool{
	"about": true, "above": true, "after": true, "again": true, "all": true,
	"also": true, "because": true, "been": true, "before": true, "being": true,
	"below": true, "between": true, "cannot": true, "could": true, "does": true,
	"their": true, "then": true, "there": true, "these": true, "those": true,
	"through": true, "under": true, "until": true, "using": true, "very": true,
	"was": true, "were": true, "what": true, "when": true, "which": true,
	"will": true, "with": true, "would": true, "must": true, "should": true,
	"that": true, "this": true, "have": true, "has": true, "from": true,
	"into": true, "over": true,
}

func firstCommon(a, b []string) string {
	for _, x := range a {
		if slices.Contains(b, x) {
			return x
		}
	}
	return ""
}

func dedupe(ids []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// FileDigest returns the sha256 hex digest of raw content, used by callers
// that compute proposed-content digests outside a snapshot.
func FileDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
