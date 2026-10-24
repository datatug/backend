package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func (s *PostmortemService) retainedEvidence(ctx context.Context, tx dal.ReadTransaction, actor string, source m.WorkItem) ([]m.PostmortemEvidence, error) {
	out := []m.PostmortemEvidence{}
	runs := []string{}
	if source.Case != nil && source.Case.LegacyCaseID != "" {
		c, e := postmortemRead[detective.Case](ctx, tx, source.SpaceID, source.ProjectID, m.DetectiveCasesCollection, source.Case.LegacyCaseID)
		if e != nil {
			return out, e
		}
		runs = append(runs, c.RunRefs...)
	}
	if source.Incident != nil && source.Incident.LegacyRef != nil {
		incident, e := postmortemRead[incidents.Incident](ctx, tx, source.SpaceID, source.ProjectID, m.DetectiveIncidentRecordsCollection, source.Incident.LegacyRef.IncidentID)
		if e != nil {
			return out, e
		}
		for _, ref := range incident.AssetRefs {
			if ref.CheckRun != nil && ref.CheckRun.StoreID == "firestore" && ref.CheckRun.ProjectID == source.ProjectID {
				runs = append(runs, ref.CheckRun.RunID)
			}
		}
	}
	native := s.nativeDetective()
	if native == nil {
		return out, nil
	}
	access, e := native.detectiveExecutionAccess(ctx, tx, actor, source.SpaceID, source.ProjectID)
	if e != nil {
		return out, e
	}
	seen := map[string]bool{}
	for _, id := range runs {
		if seen[id] {
			continue
		}
		seen[id] = true
		if len(out) >= 30 {
			out = append(out, m.PostmortemEvidence{ID: "run-limit-" + source.ID, Kind: "limitation", SourceID: source.ID, Digest: workHash(runs), CapturedAt: source.UpdatedAt, Summary: "Only 30 referenced Check runs are included for this source. Earlier or omitted evidence may exist; absence is not proof of absence.", Availability: "partial"})
			return out, nil
		}
		run, e := postmortemRead[detective.CheckRun](ctx, tx, source.SpaceID, source.ProjectID, m.DetectiveRunsCollection, id)
		if e != nil {
			out = append(out, m.PostmortemEvidence{ID: "run-" + id, Kind: "check-run", SourceID: id, Summary: "Referenced Check run is unavailable", Availability: "unavailable"})
			continue
		}
		if !shippingEnvironment(access, run.Environment) || !postmortemRunSourceAllowed(ctx, tx, native, access, source, run) {
			out = append(out, m.PostmortemEvidence{ID: "run-" + id, Kind: "check-run", SourceID: id, Summary: "Referenced Check run is unavailable under current source policy", Availability: "unavailable"})
			continue
		}
		summary := fmt.Sprintf("Check %s in environment %s recorded execution=%s, outcome=%s at %s", run.CheckID, run.Environment, run.ExecutionStatus, run.Outcome, run.StartedAt.UTC().Format("2006-01-02T15:04:05Z"))
		raw, _ := json.Marshal(run)
		out = append(out, m.PostmortemEvidence{ID: "run-" + id, Kind: "check-run", SourceID: id, SourceVersion: run.Definition.Version, Digest: workHash(raw), CapturedAt: run.StartedAt, Summary: summary, Availability: "available"})
	}
	return out, nil
}

func postmortemRunSourceAllowed(ctx context.Context, tx dal.ReadTransaction, native *DetectiveService, access sharedProjectQueryAccess, source m.WorkItem, run detective.CheckRun) bool {
	if run.Definition.ID != run.CheckID || run.Definition.Version < 1 {
		return false
	}
	base := detectiveCatalogReader{tx: tx, space: source.SpaceID, project: source.ProjectID}
	if _, e := base.GetCheck(ctx, run.CheckID); e != nil {
		return false
	}
	checks := map[string]detective.Check{run.CheckID: run.Definition}
	for _, dependency := range run.Dependencies {
		checks[dependency.ID] = dependency
	}
	resolver := postmortemOverlay{detectiveCatalogReader: base, checks: checks, access: access, environment: run.Environment, detective: native}
	_, e := detective.LoadCatalog(ctx, run.CheckID, "", resolver)
	return e == nil
}
