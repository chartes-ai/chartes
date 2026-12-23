package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"chartes/internal/store"
)

// StartRefreshLoop runs the lightweight background scheduler for living artifacts:
//   - Checks due periodic refreshes (hourly / daily / weekly) every 60 seconds
//   - Drains event-driven on_source_change refreshes asynchronously
func (s *Server) StartRefreshLoop(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case id := <-s.refreshCh:
				rctx, cancel := context.WithTimeout(ctx, 180*time.Second)
				if _, err := s.RefreshArtifact(rctx, id, "source changed"); err != nil {
					log.Printf("auto-refresh %s failed: %v", id, err)
				}
				cancel()
			case now := <-ticker.C:
				for _, id := range s.store.DueForRefresh(now.UTC()) {
					rctx, cancel := context.WithTimeout(ctx, 180*time.Second)
					if _, err := s.RefreshArtifact(rctx, id, "scheduled refresh"); err != nil {
						log.Printf("scheduled refresh %s failed: %v", id, err)
					}
					cancel()
				}
			}
		}
	}()
}

// notifySourceUpdated marks every downstream artifact referencing sourceID as stale
// and queues any configured with mode="on_source_change" for background refresh.
func (s *Server) notifySourceUpdated(sourceID, sourceTitle string) {
	autoIDs := s.store.MarkStaleDependents(sourceID, sourceTitle)
	for _, depID := range autoIDs {
		select {
		case s.refreshCh <- depID:
		default:
		}
	}
}

// RefreshArtifact pulls the latest state of linked workspace sources, optionally regenerates
// the deliverable with the configured AI provider (preserving properties & lineage), clears
// staleness, advances NextRefreshAt, and auto-publishes to configured storage if enabled.
func (s *Server) RefreshArtifact(ctx context.Context, id, reason string) (*store.Artifact, error) {
	a, v, err := s.store.GetVersion(id, 0)
	if err != nil {
		return nil, err
	}

	// Gather latest content from any linked Workspace source artifacts
	var srcContext strings.Builder
	var refreshedSources []store.DataSource
	var refreshedCalcs []store.Calculation
	hasLinkedSources := false
	for _, src := range a.Sources {
		if src.ArtifactID != "" {
			if sa, sv, err := s.store.GetVersion(src.ArtifactID, 0); err == nil {
				hasLinkedSources = true
				src.UpdatedAt = sa.UpdatedAt
				fmt.Fprintf(&srcContext, "\n--- SOURCE FILE: %s (%s, v%d) ---\n%s\n", sa.Title, sa.Type, sv.Number, truncateStr(sv.Content, 8000))
				_, calcs := extractLineageFromArtifact(sa, sv)
				refreshedCalcs = append(refreshedCalcs, calcs...)
			}
		}
		refreshedSources = append(refreshedSources, src)
	}

	// If AI is configured and there are linked sources or a refresh prompt, regenerate vN+1
	prompt := ""
	if a.Refresh != nil {
		prompt = strings.TrimSpace(a.Refresh.Prompt)
	}
	if s.ai != nil && s.ai.Enabled() && (hasLinkedSources || prompt != "") {
		msg := "Refresh this deliverable in place with the latest source data below. Keep the same structure, design quality, and modality, updating all numbers, charts, tables, and takeaways accurately."
		if prompt != "" {
			msg += "\nRefresh instructions: " + prompt
		}
		if srcContext.Len() > 0 {
			msg += "\n" + srcContext.String()
		}
		cr, err := s.ai.Converse(ctx, "", a.Title, string(a.Type), v.Content, nil, msg)
		if err == nil && cr.HasArtifact && strings.TrimSpace(cr.Artifact.Content) != "" {
			summary := fmt.Sprintf("Auto-refreshed (%s)", reason)
			if cr.Artifact.Summary != "" {
				summary = cr.Artifact.Summary
			}
			updated, uerr := s.store.Update(a.ID, store.UpdateInput{
				Title:   a.Title,
				Content: cr.Artifact.Content,
				Author:  "refresh-scheduler",
				Summary: summary,
			})
			if uerr == nil {
				a = s.maybeCompileReact(ctx, updated)
			}
		}
	}

	if len(refreshedSources) > 0 {
		calcs := a.Calculations
		if len(refreshedCalcs) > 0 {
			calcs = refreshedCalcs
		}
		if updatedLin, err := s.store.SetLineage(a.ID, refreshedSources, calcs); err == nil {
			a = updatedLin
		}
	}

	a, err = s.store.MarkRefreshed(a.ID)
	if err != nil {
		return nil, err
	}

	// Optional auto-publish to local mirror or cloud storage
	if a.Refresh != nil && a.Refresh.AutoPublish != "" {
		_, latestV, gerr := s.store.GetVersion(a.ID, a.CurrentVersion)
		if gerr == nil {
			ext := defaultExt(a.Type)
			if data, ct, fname, cerr := s.compileExport(ctx, a, latestV, ext); cerr == nil {
				folder := a.Refresh.AutoFolder
				switch a.Refresh.AutoPublish {
				case "local_mirror":
					_, _ = s.exporter.PushLocalMirror(folder, fname, data)
				case "onedrive":
					_, _ = s.exporter.PushOneDrive(ctx, "", folder, fname, ct, data)
				case "sharepoint":
					_, _ = s.exporter.PushSharePoint(ctx, "", "", folder, fname, ct, data)
				case "gdrive":
					_, _ = s.exporter.PushGDrive(ctx, "", folder, fname, ct, data, true)
				case "dropbox":
					_, _ = s.exporter.PushDropbox(ctx, "", folder, fname, data)
				case "s3":
					_, _ = s.exporter.PushS3(ctx, folder, fname, ct, data)
				case "gcs":
					_, _ = s.exporter.PushGCS(ctx, "", folder, fname, ct, data)
				}
			}
		}
	}
	return a, nil
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n...[truncated]"
}
