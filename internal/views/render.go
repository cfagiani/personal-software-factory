package views

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
)

// These renderers are the single Markdown source for the show_* tool
// responses and the structuredContent summary. Tests assert on the same
// functions, so the text a text-only client reads is the text under test.

// RenderBoard renders the board view as concise Markdown for a chat
// transcript.
func RenderBoard(b v1.Board) string {
	var out strings.Builder
	name := filepath.Base(b.Repo)
	if b.Repo == "" {
		name = "repository"
	}
	fmt.Fprintf(&out, "# Factory board — %s", name)
	if b.Branch != "" {
		fmt.Fprintf(&out, " (branch %s)", b.Branch)
	}
	out.WriteString("\n\n")
	fmt.Fprintf(&out, "%d blocked · %d active · %d recent (finished within %d days)\n",
		b.Counts.Blocked, b.Counts.Active, b.Counts.Recent, int(RecentWindow.Hours()/24))

	renderBoardGroup(&out, "Blocked", b.Groups.Blocked, true)
	renderBoardGroup(&out, "Active", b.Groups.Active, true)
	renderBoardGroup(&out, "Recent", b.Groups.Recent, false)
	return out.String()
}

func renderBoardGroup(out *strings.Builder, title string, rows []v1.BoardRun, detailed bool) {
	fmt.Fprintf(out, "\n## %s (%d)\n", title, len(rows))
	if len(rows) == 0 {
		switch title {
		case "Blocked":
			out.WriteString("Nothing needs attention.\n")
		case "Active":
			out.WriteString("No runs are in flight.\n")
		default:
			out.WriteString("No recent runs.\n")
		}
		return
	}
	for _, r := range rows {
		fmt.Fprintf(out, "- run %s · %s@%d", shortID(r.RunID), r.WorkflowKey, r.WorkflowVersion)
		if len(r.Features) > 0 {
			parts := make([]string, 0, len(r.Features))
			for _, f := range r.Features {
				label := f.ID
				if f.Title != "" {
					label += " “" + f.Title + "”"
				}
				parts = append(parts, label)
			}
			fmt.Fprintf(out, " · %s", strings.Join(parts, ", "))
		}
		out.WriteString("\n")
		if detailed {
			if r.StepCount > 0 && r.StepPosition > 0 {
				step := r.CurrentStep
				if r.StepTitle != "" {
					step += " (“" + r.StepTitle + "”)"
				}
				fmt.Fprintf(out, "  step %s (%d/%d)", step, r.StepPosition, r.StepCount)
			} else if r.CurrentStep != "" {
				fmt.Fprintf(out, "  step %s", r.CurrentStep)
			}
			if r.Blocker != nil {
				fmt.Fprintf(out, " · blocker [%s]: %s", r.Blocker.Kind, truncateText(r.Blocker.Message, 120))
				if r.BlockerCount > 1 {
					fmt.Fprintf(out, " (+%d more)", r.BlockerCount-1)
				}
			}
			if r.NextAction != "" {
				fmt.Fprintf(out, " · next: %s", truncateText(r.NextAction, 120))
			}
			fmt.Fprintf(out, " · last activity %s ago", humanAge(r.AgeSeconds))
			if r.Worktree != "" {
				fmt.Fprintf(out, "\n  worktree %s", r.Worktree)
			}
			out.WriteString("\n")
		} else {
			fmt.Fprintf(out, "  %s · last activity %s ago\n",
				runOutcome(r.Status), humanAge(r.AgeSeconds))
		}
	}
}

// SummaryBoard renders the one-paragraph fallback summary for the board.
func SummaryBoard(b v1.Board) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("Board for %s: %d blocked, %d active, %d recent.",
		b.Repo, b.Counts.Blocked, b.Counts.Active, b.Counts.Recent))
	for _, r := range b.Groups.Blocked {
		line := fmt.Sprintf("Blocked: run %s (%s@%d", shortID(r.RunID), r.WorkflowKey, r.WorkflowVersion)
		if len(r.Features) > 0 {
			line += ", " + r.Features[0].ID
		}
		line += ")"
		if r.Blocker != nil {
			line += fmt.Sprintf(" — Blocker [%s]: %s", r.Blocker.Kind, truncateText(r.Blocker.Message, 80))
		}
		parts = append(parts, line)
	}
	for _, r := range b.Groups.Active {
		line := fmt.Sprintf("Active: run %s (%s@%d", shortID(r.RunID), r.WorkflowKey, r.WorkflowVersion)
		if r.StepCount > 0 && r.StepPosition > 0 {
			line += fmt.Sprintf(", step %d/%d", r.StepPosition, r.StepCount)
		}
		if len(r.Features) > 0 {
			line += ", " + r.Features[0].ID
		}
		line += ")"
		parts = append(parts, line)
	}
	for _, r := range b.Groups.Recent {
		parts = append(parts, fmt.Sprintf("Recent: run %s %s %s ago.",
			shortID(r.RunID), runOutcome(r.Status), humanAge(r.AgeSeconds)))
	}
	if b.Counts.Blocked == 0 && b.Counts.Active == 0 && b.Counts.Recent == 0 {
		parts = append(parts, "No runs to show.")
	}
	return strings.Join(parts, " ")
}

// RenderRun renders one run's detail view as concise Markdown.
func RenderRun(d v1.RunDetail) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Run %s — %s@%d\n\n", shortID(d.RunID), d.WorkflowKey, d.WorkflowVersion)

	status := string(d.Status)
	if d.CurrentStep != "" {
		step := d.CurrentStep
		if d.CurrentStepTitle != "" {
			step += " (“" + d.CurrentStepTitle + "”)"
		}
		if pos := stepPosition(d); pos > 0 {
			fmt.Fprintf(&out, "Status: %s · step %s (%d/%d)\n", status, step, pos, len(d.Steps))
		} else {
			fmt.Fprintf(&out, "Status: %s · step %s\n", status, step)
		}
	} else {
		fmt.Fprintf(&out, "Status: %s\n", status)
	}
	if len(d.Features) > 0 {
		parts := make([]string, 0, len(d.Features))
		for _, f := range d.Features {
			label := f.ID + " (spec r" + fmt.Sprint(f.SpecRevision) + ")"
			if f.Title != "" {
				label = f.ID + " “" + f.Title + "” (spec r" + fmt.Sprint(f.SpecRevision) + ")"
			}
			parts = append(parts, label)
		}
		fmt.Fprintf(&out, "Features: %s\n", strings.Join(parts, ", "))
	}
	if d.NextAction != "" {
		fmt.Fprintf(&out, "Next action: %s\n", truncateText(d.NextAction, 200))
	}
	var where []string
	if d.Branch != "" {
		where = append(where, "branch "+d.Branch)
	}
	if d.Worktree != "" {
		where = append(where, "worktree "+d.Worktree)
	}
	if d.WorkingSHA != "" {
		where = append(where, "working SHA "+shortSHA(d.WorkingSHA))
	}
	if d.BaseSHA != "" {
		where = append(where, "base SHA "+shortSHA(d.BaseSHA))
	}
	if len(where) > 0 {
		fmt.Fprintf(&out, "%s\n", strings.Join(where, " · "))
	}
	fmt.Fprintf(&out, "Last activity: %s (%s ago)\n", d.UpdatedAt, humanAge(ageOf(d.UpdatedAt, d.GeneratedAt)))

	if open := openBlockers(d.Blockers); len(open) > 0 {
		out.WriteString("\n## Blockers\n")
		for _, b := range open {
			fmt.Fprintf(&out, "- [%s] %s (opened %s)\n", b.Kind, truncateText(b.Message, 200), b.CreatedAt)
		}
	}
	if resolved := resolvedBlockers(d.Blockers); len(resolved) > 0 {
		out.WriteString("\n## Resolved blockers\n")
		for _, b := range resolved {
			fmt.Fprintf(&out, "- [%s] %s — %s\n", b.Kind, truncateText(b.Message, 120), truncateText(b.Resolution, 120))
		}
	}

	if len(d.Steps) > 0 {
		out.WriteString("\n## Steps\n")
		for i, s := range d.Steps {
			marker := " "
			switch s.Status {
			case "done":
				marker = "x"
			case "current":
				marker = ">"
			}
			line := fmt.Sprintf("%d. [%s] %s — %s", i+1, marker, s.StepID, s.Title)
			if s.Status == "done" && s.CompletedAt != "" {
				line += " (" + s.CompletedAt + ")"
			}
			if s.Status == "current" && s.Generation > 0 {
				line += fmt.Sprintf(" (generation %d)", s.Generation)
			}
			out.WriteString(line + "\n")
		}
	}

	if len(d.Verification) > 0 {
		out.WriteString("\n## Verification\n")
		for _, v := range d.Verification {
			line := fmt.Sprintf("- %s: %s", v.Criterion, v.Outcome)
			if v.Evidence != "" {
				line += " — " + truncateText(v.Evidence, 120)
			}
			out.WriteString(line + "\n")
		}
	}

	if pending := pendingWrites(d.PendingWrites); len(pending) > 0 {
		out.WriteString("\n## Pending writes\n")
		for _, w := range pending {
			line := fmt.Sprintf("- %s %s (%s)", shortID(w.OperationID), w.Kind, w.Status)
			if w.ChangeDigest != "" {
				line += " · digest " + shortDigest(w.ChangeDigest)
			}
			if len(w.Paths) > 0 {
				line += " · " + strings.Join(w.Paths, ", ")
			}
			out.WriteString(line + "\n")
		}
	}

	if len(d.Attempts) > 0 {
		out.WriteString("\n## Attempts\n")
		for _, a := range d.Attempts {
			line := fmt.Sprintf("- %s gen %d: %s", a.StepID, a.Generation, a.State)
			if a.Summary != "" {
				line += " — " + a.Summary
			}
			out.WriteString(line + "\n")
		}
	}

	if len(d.Events) > 0 {
		out.WriteString("\n## Events (newest first)\n")
		for _, e := range d.Events {
			line := fmt.Sprintf("- %s %s", e.At, e.Kind)
			if e.Summary != "" {
				line += ": " + e.Summary
			}
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

// SummaryRun renders the one-paragraph fallback summary for a run detail.
func SummaryRun(d v1.RunDetail) string {
	var parts []string
	head := fmt.Sprintf("Run %s (%s@%d) is %s", shortID(d.RunID), d.WorkflowKey, d.WorkflowVersion, d.Status)
	if d.CurrentStep != "" {
		if pos := stepPosition(d); pos > 0 {
			head += fmt.Sprintf(" at step %s (%d/%d)", d.CurrentStep, pos, len(d.Steps))
		} else {
			head += " at step " + d.CurrentStep
		}
	}
	if len(d.Features) > 0 {
		head += ", feature " + d.Features[0].ID
	}
	parts = append(parts, head+".")
	for _, b := range openBlockers(d.Blockers) {
		parts = append(parts, fmt.Sprintf("Blocker [%s]: %s.", b.Kind, truncateText(b.Message, 100)))
	}
	if d.NextAction != "" {
		parts = append(parts, "Next action: "+truncateText(d.NextAction, 100)+".")
	}
	if len(d.Verification) > 0 {
		pass, fail := 0, 0
		for _, v := range d.Verification {
			switch v.Outcome {
			case "pass":
				pass++
			case "fail":
				fail++
			}
		}
		parts = append(parts, fmt.Sprintf("Verification: %d pass, %d fail, %d recorded.",
			pass, fail, len(d.Verification)))
	}
	if pending := pendingWrites(d.PendingWrites); len(pending) > 0 {
		parts = append(parts, fmt.Sprintf("%d pending write(s) awaiting publication.", len(pending)))
	}
	parts = append(parts, "Last activity "+d.UpdatedAt+" ("+humanAge(ageOf(d.UpdatedAt, d.GeneratedAt))+" ago).")
	return strings.Join(parts, " ")
}

// RenderCatalog renders the catalog overview as concise Markdown.
func RenderCatalog(c v1.Catalog) string {
	var out strings.Builder
	name := filepath.Base(c.Repo)
	if c.Repo == "" {
		name = "repository"
	}
	fmt.Fprintf(&out, "# Catalog — %s", name)
	if c.SourceRef != "" {
		fmt.Fprintf(&out, " (%s", c.SourceRef)
		if c.SourceCommit != "" {
			fmt.Fprintf(&out, " @ %s", shortSHA(c.SourceCommit))
		}
		out.WriteString(")")
	}
	out.WriteString("\n\n")

	if len(c.Features) == 0 {
		out.WriteString("The catalog has no features yet.\n")
	} else {
		fmt.Fprintf(&out, "%d feature(s) — %s. %d buildable now.\n",
			len(c.Features), statusLine(c), c.BuildableCount)

		var buildable []v1.CatalogFeature
		for _, f := range c.Features {
			if f.Buildable {
				buildable = append(buildable, f)
			}
		}
		if len(buildable) > 0 {
			out.WriteString("\n## Buildable now\n")
			for _, f := range buildable {
				fmt.Fprintf(&out, "- %s “%s” — %s, spec r%d\n", f.ID, f.Title, f.Status, f.SpecRevision)
			}
		}

		out.WriteString("\n## Features\n")
		byStatus := map[string][]v1.CatalogFeature{}
		for _, f := range c.Features {
			byStatus[string(f.Status)] = append(byStatus[string(f.Status)], f)
		}
		statuses := make([]string, 0, len(byStatus))
		for status := range byStatus {
			statuses = append(statuses, status)
		}
		sort.Strings(statuses)
		for _, status := range statuses {
			fmt.Fprintf(&out, "\n### %s (%d)\n", status, len(byStatus[status]))
			for _, f := range byStatus[status] {
				line := fmt.Sprintf("- %s “%s” — spec r%d", f.ID, f.Title, f.SpecRevision)
				if f.ImplementedRevision != nil {
					line += fmt.Sprintf(", implemented r%d", *f.ImplementedRevision)
				}
				if f.Buildable {
					line += " [buildable]"
				}
				out.WriteString(line + "\n")
				var notes []string
				if len(f.UnmetDependencies) > 0 {
					notes = append(notes, "unmet deps: "+strings.Join(f.UnmetDependencies, ", "))
				}
				if f.Claim != nil {
					claim := fmt.Sprintf("claim: run %s (%s)", shortID(f.Claim.RunID), f.Claim.RunStatus)
					if f.Claim.LeaseExpired {
						claim += ", lease expired"
					} else {
						claim += ", lease until " + f.Claim.LeaseExpires
					}
					notes = append(notes, claim)
				}
				if len(notes) > 0 {
					out.WriteString("  " + strings.Join(notes, " · ") + "\n")
				}
			}
		}
	}

	if len(c.DocumentErrors) > 0 {
		fmt.Fprintf(&out, "\n## Invalid documents (%d)\n", len(c.DocumentErrors))
		for _, e := range c.DocumentErrors {
			out.WriteString("- " + truncateText(e, 200) + "\n")
		}
	}
	return out.String()
}

// SummaryCatalog renders the one-paragraph fallback summary for the
// catalog view.
func SummaryCatalog(c v1.Catalog) string {
	if len(c.Features) == 0 {
		return fmt.Sprintf("Catalog for %s: no features yet.", c.Repo)
	}
	var buildable []string
	for _, f := range c.Features {
		if f.Buildable {
			buildable = append(buildable, f.ID)
		}
	}
	head := fmt.Sprintf("Catalog for %s: %d features — %s.", c.Repo, len(c.Features), statusLine(c))
	if len(buildable) > 0 {
		list := buildable
		if len(list) > SummaryListLimit {
			list = list[:SummaryListLimit]
		}
		head += fmt.Sprintf(" Buildable now: %s.", strings.Join(list, ", "))
		if len(buildable) > SummaryListLimit {
			head += fmt.Sprintf(" (+%d more)", len(buildable)-SummaryListLimit)
		}
	} else {
		head += " Nothing is buildable right now."
	}
	if len(c.DocumentErrors) > 0 {
		head += fmt.Sprintf(" %d invalid document(s) were skipped.", len(c.DocumentErrors))
	}
	return head
}

// --- render helpers ---------------------------------------------------------

func openBlockers(blockers []v1.Blocker) []v1.Blocker {
	var out []v1.Blocker
	for _, b := range blockers {
		if b.Status == "open" {
			out = append(out, b)
		}
	}
	return out
}

func resolvedBlockers(blockers []v1.Blocker) []v1.Blocker {
	var out []v1.Blocker
	for _, b := range blockers {
		if b.Status != "open" {
			out = append(out, b)
		}
	}
	return out
}

func pendingWrites(writes []v1.PendingWrite) []v1.PendingWrite {
	var out []v1.PendingWrite
	for _, w := range writes {
		if w.Status == "pending" {
			out = append(out, w)
		}
	}
	return out
}

func statusLine(c v1.Catalog) string {
	order := []v1.FeatureStatus{
		v1.FeatureDraft, v1.FeatureFullySpecified, v1.FeatureRevised, v1.FeatureImplemented,
	}
	var parts []string
	for _, status := range order {
		if n := c.Counts[string(status)]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, status))
		}
	}
	for status, n := range c.Counts {
		if !knownStatus(status) {
			parts = append(parts, fmt.Sprintf("%d %s", n, status))
		}
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return "0 features"
	}
	return strings.Join(parts, ", ")
}

func knownStatus(s string) bool {
	return v1.ValidFeatureStatus(v1.FeatureStatus(s))
}

// stepPosition is the 1-based position of the run's current step in its
// step track, or 0 when unknown.
func stepPosition(d v1.RunDetail) int {
	for i, s := range d.Steps {
		if s.StepID == d.CurrentStep {
			return i + 1
		}
	}
	return 0
}

func runOutcome(status v1.RunStatus) string {
	switch status {
	case v1.RunCompleted:
		return "completed"
	case v1.RunCancelled:
		return "cancelled"
	default:
		return string(status)
	}
}

// humanAge renders a duration in whole seconds with one unit.
func humanAge(seconds int64) string {
	switch {
	case seconds < 0:
		return "unknown"
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm", seconds/60)
	case seconds < 48*3600:
		return fmt.Sprintf("%dh", seconds/3600)
	default:
		return fmt.Sprintf("%dd", seconds/86400)
	}
}

// ageOf is the age of timestamp at the RFC 3339 reference time, in whole
// seconds; 0 when either timestamp is unparseable.
func ageOf(timestamp, reference string) int64 {
	ref, err := v1.ParseTimestamp(reference)
	if err != nil {
		return 0
	}
	return ageSeconds(timestamp, ref)
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func shortDigest(digest string) string {
	d := strings.TrimPrefix(digest, "sha256:")
	if len(d) > 12 {
		return "sha256:" + d[:12]
	}
	return digest
}
