package orchestrator

import (
	"encoding/json"
	"fmt"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/runner"
	"github.com/google/uuid"
)

// maxFactCheckWarnings bounds how many findings become manifest warnings.
//
// A fabricated article can trip every check at once, and a manifest with three
// hundred warnings is unreadable — the operator stops reading warnings, which
// is worse than having fewer. The full list is in the report artifact, which
// is where a review surface reads it from; the warnings are the alert, not the
// record.
const maxFactCheckWarnings = 12

// runFactCheck runs the deterministic checks over the artifact and reports
// what the sources do not back.
//
// # Why it runs before the model check
//
// The final check asks a model whether the artifact follows from the sources.
// A model judging a model agrees far too readily, and a fabricated «trailing
// by 14 points» went through that way against a source that only said «2 of 14
// on third downs». A number is either in the sources or it is not, so the
// cheap question is asked first — and its answer is on disk before the
// expensive one is even requested.
//
// # What a finding does
//
// Nothing to the text. The checker never edits the artifact, because a checker
// that rewrites what it audits has stopped being evidence and become another
// author. The findings are persisted as the final-check stage's own report and
// surfaced as manifest warnings; the run fails only when the recipe says so.
func (o *Orchestrator) runFactCheck(in *runner.StageInput, artifact *contracts.EditorialArtifact) (factcheck.Report, []runner.Warning, error) {
	checker := factcheck.New(o.factCheckSources(in), *o.cfg.FactCheck)

	units := factcheck.Parts(artifact)
	var findings factcheck.Findings
	for _, u := range units {
		findings = append(findings, checker.CheckUnit(u)...)
		findings = append(findings, checker.CheckLengthOver(u)...)
	}
	report := factcheck.NewReport(findings, len(units), o.cfg.Clock())
	if !checker.Usable() {
		report.Degraded = true
		report.DegradedReason = factcheck.DegradedReasonNoSources
	}

	// The citation check runs alongside the prose checks and over the same
	// dossier (issue #249). It answers a prior question: is there a source to
	// be backed by at all?
	dossier, dossierErr := loadStageJSON[researcher.ResearchDossier](in, dossierPath)
	if dossierErr != nil {
		dossier = nil
	}
	gave := o.runSourceIDs(in)
	report.Citations = factcheck.CheckCitations(dossier, gave)
	report.CitationsChecked = len(gave) > 0

	// The report is written directly rather than returned as a stage file:
	// the runner does not persist the output of a stage that failed, and this
	// report is exactly the evidence a failed run needs.
	data, err := json.Marshal(report)
	if err != nil {
		return factcheck.Report{}, nil, fmt.Errorf("fact_check: marshaling report: %w", err)
	}
	ref := run.ArtifactRef{
		Kind:       run.ArtifactKindFactualCheck,
		ID:         uuid.NewString(),
		Stage:      run.StageFinalCheck,
		Path:       factCheckPath,
		ProducedAt: run.NewTimestamp(o.cfg.Clock()),
	}
	if _, err := in.Store.SaveArtifact(in.RunID, ref, data); err != nil {
		return factcheck.Report{}, nil, fmt.Errorf("fact_check: persisting report: %w", err)
	}

	// A gate that could not run says so, once. Staying silent would let a run
	// with no sources at all look exactly like a run that passed.
	if report.Degraded {
		return report, []runner.Warning{{
			Code:    "factcheck.degraded",
			Message: fmt.Sprintf("the deterministic fact check did not run: %s; the artifact was not checked", report.DegradedReason),
		}}, nil
	}

	// Uncited claims are surfaced even when the prose is clean: an article
	// whose claims cite something that does not exist has not passed, however
	// well its sentences happen to match the sources.
	warnings := make([]runner.Warning, 0, len(report.Findings)+len(report.Citations))
	if !report.Citations.IsEmpty() {
		for i, c := range report.Citations {
			if i >= maxFactCheckWarnings {
				warnings = append(warnings, runner.Warning{
					Code: "factcheck.truncated",
					Message: fmt.Sprintf("%d more uncited claim(s) are in %s and are not repeated here",
						len(report.Citations)-maxFactCheckWarnings, factCheckPath),
				})
				break
			}
			warnings = append(warnings, runner.Warning{Code: "factcheck.citations", Message: c.String()})
		}
	}

	if report.Findings.IsEmpty() && report.Citations.IsEmpty() {
		return report, warnings, nil
	}

	for i, f := range report.Findings {
		if i >= maxFactCheckWarnings {
			warnings = append(warnings, runner.Warning{
				Code: "factcheck.truncated",
				Message: fmt.Sprintf("%d more finding(s) are in %s and are not repeated here",
					len(report.Findings)-maxFactCheckWarnings, factCheckPath),
			})
			break
		}
		warnings = append(warnings, runner.Warning{
			Code:    "factcheck." + f.Check.String(),
			Message: f.String(),
		})
	}
	return report, warnings, nil
}

// factCheckGate applies the deterministic checks, warns, and fails the run
// when the recipe's blueprint policy says a finding is fatal.
func (o *Orchestrator) factCheckGate(in *runner.StageInput, artifact *contracts.EditorialArtifact) ([]runner.Warning, error) {
	report, warnings, err := o.runFactCheck(in, artifact)
	if err != nil {
		return nil, err
	}
	if report.Findings.IsEmpty() && report.Citations.IsEmpty() || !o.factCheckFailsRun() {
		return warnings, nil
	}
	// The report is already on disk: a run that fails here is inspectable.
	uncited := len(report.Citations.IDs())
	return nil, fmt.Errorf("deterministic fact check found %d statement(s) the sources do not back and %d claim(s) citing a source the run was not given, and the recipe's blueprint policy is %q; the run fails and nothing is rendered — the findings are in %s, fix the text and resume with `newsroom run --resume %s`",
		len(report.Findings), uncited, recipes.MissingFail, factCheckPath, in.RunID)
}

// runSourceIDs returns the source identifiers the run actually had.
//
// They come from the documents index the research stage wrote: every document
// fetched live and every passage retrieved from the archive is in it, and
// nothing else is. Reading it back from the artifact rather than from memory is
// what makes the citation check mean anything for a resumed run — the check has
// to be answered from the record of what happened, not from whatever the
// current process happens to remember.
func (o *Orchestrator) runSourceIDs(in *runner.StageInput) map[string]bool {
	idx, err := loadStageJSON[documentsIndex](in, documentsIndexPath)
	if err != nil || idx == nil {
		return nil
	}
	out := make(map[string]bool, len(idx.SourceIDs))
	for _, id := range idx.SourceIDs {
		if id != "" {
			out[id] = true
		}
	}
	return out
}

// factCheckSources builds the source material from the run's dossier.
//
// A dossier that cannot be read degrades the gate rather than failing the
// run: the checks would have nothing to check against, and a missing artifact
// is a data problem, not a factual one.
func (o *Orchestrator) factCheckSources(in *runner.StageInput) factcheck.Sources {
	dossier, err := loadStageJSON[researcher.ResearchDossier](in, dossierPath)
	if err != nil {
		return factcheck.Sources{}
	}
	return factcheck.SourcesFromDossier(dossier)
}

// factCheckFailsRun reports whether the recipe's blueprint policy turns a
// finding into a failed run.
//
// The policy is the content plan's, because it already answers the same
// question for the plan: what should the engine do when the artifact does not
// match what the recipe demanded — warn, or fail? A newsroom that chose "fail"
// for its blueprint means it for its facts too, and making it say the same
// thing twice would only give the two policies a chance to disagree.
//
// Everything else reports. These checks are string matching over prose, so a
// name a source spelled differently is a false positive; a gate that failed
// every run on a heuristic would be switched off by the second week, and a
// switched-off gate catches nothing.
func (o *Orchestrator) factCheckFailsRun() bool {
	if !o.hasRecipe() {
		return false
	}
	bp := o.cfg.Recipe.Recipe.Blueprint
	return bp != nil && bp.MissingPolicy == recipes.MissingFail
}
