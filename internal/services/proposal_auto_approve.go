package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

// maxAutoApprovalsPerRun caps the auto-approve attempts after one evaluator
// run; the rest stays pending for an operator.
const maxAutoApprovalsPerRun = 5

// AutoApproveRun applies the pending proposals of one improvement-evaluator
// run whose kind the operator opted in to, oldest first, at most
// maxAutoApprovalsPerRun. The caller (CronRunner) checks that the run is the
// evaluator's and succeeded.
//
// Each proposal goes through the same steps as Approve and can end as
// superseded or apply_failed; neither is tried again here. A proposal that
// needs a human look (autoApproveBlocker) stays pending. The error is about
// the settings or the query only; per-proposal outcomes are logged.
func (s *ProposalService) AutoApproveRun(ctx context.Context, evaluationRunUUID string) error {
	if evaluationRunUUID == "" {
		return nil
	}
	// Fails closed: without the settings nothing is approved.
	settings, err := database.GetOrCreateGeneralSettings()
	if err != nil {
		return fmt.Errorf("read auto-approve policy: %w", err)
	}
	kinds := settings.GetProposalAutoApproveKinds()
	if len(kinds) == 0 {
		return nil
	}

	var uuids []string
	if err := s.db.WithContext(ctx).Model(&database.Proposal{}).
		Where("evaluation_run_uuid = ? AND status = ? AND created_by = ? AND kind IN ?",
			evaluationRunUUID, database.ProposalStatusPending, database.ProposalCreatedByEvaluator, kinds).
		Order("created_at ASC, id ASC").Pluck("uuid", &uuids).Error; err != nil {
		return fmt.Errorf("list proposals of run %s: %w", evaluationRunUUID, err)
	}

	attempts := 0
	for _, uuid := range uuids {
		if attempts == maxAutoApprovalsPerRun {
			slog.Info("proposal auto-approve: cap reached, the rest stays pending", "run", evaluationRunUUID, "cap", maxAutoApprovalsPerRun)
			break
		}
		if s.autoApprove(ctx, uuid) {
			attempts++
		}
	}
	// FinishRun refreshed the SKILL.md manifests before these writes. Also
	// after a failed attempt: the row can be written and only the sync failed.
	// Without a memory change the refresh does nothing.
	if attempts > 0 && s.manifests != nil {
		s.manifests.RefreshAfterMemoryChange("auto-approve:" + evaluationRunUUID)
	}
	return nil
}

// autoApprove approves one proposal unless something blocks it. It reports
// whether an approve was attempted. The settings are read again for each
// proposal: the operator can change them while the run's proposals are applied.
func (s *ProposalService) autoApprove(ctx context.Context, uuid string) bool {
	s.decideMu.Lock()
	defer s.decideMu.Unlock()

	settings, err := database.GetOrCreateGeneralSettings()
	if err != nil {
		slog.Warn("proposal auto-approve: read policy, left for an operator", "proposal", uuid, "err", err)
		return false
	}
	p, err := s.GetProposal(uuid)
	if err != nil {
		slog.Warn("proposal auto-approve: read proposal", "proposal", uuid, "err", err)
		return false
	}
	if reason := s.autoApproveBlocker(p, settings); reason != "" {
		slog.Info("proposal auto-approve: left for an operator", "proposal", uuid, "kind", p.Kind, "reason", reason)
		return false
	}
	p, err = s.approveLocked(ctx, p, database.ProposalApprovedByAuto)
	switch {
	case err == nil:
		slog.Info("proposal auto-approved", "proposal", uuid, "kind", p.Kind)
	case errors.Is(err, ErrProposalStale):
		slog.Info("proposal auto-approve: superseded", "proposal", uuid, "err", err)
	default:
		slog.Warn("proposal auto-approve: not applied", "proposal", uuid, "err", err)
	}
	return true
}

// autoApproveBlocker returns why a proposal must wait for an operator, or ""
// when it may be applied. Checked on the row as it is now, under decideMu.
func (s *ProposalService) autoApproveBlocker(p *database.Proposal, settings *database.GeneralSettings) string {
	// Only pending: Approve also accepts apply_failed, as an operator's retry.
	if p.Status != database.ProposalStatusPending {
		return fmt.Sprintf("status is %s", p.Status)
	}
	// GetProposalAutoApproveKinds intersects with the hard-coded kinds.
	if !slices.Contains(settings.GetProposalAutoApproveKinds(), p.Kind) {
		return "kind is not in the auto-approve policy"
	}
	if !hasSourceIncidents(p) {
		return "no source incidents"
	}
	if p.ChatIncidentUUID != "" || p.UpdatedAt.After(p.CreatedAt) {
		return "the draft was edited or discussed"
	}
	var messages int64
	if err := s.db.Model(&database.ProposalChatMessage{}).Where("proposal_uuid = ?", p.UUID).Count(&messages).Error; err != nil {
		return fmt.Sprintf("check chat: %v", err)
	}
	if messages > 0 {
		return "the draft was discussed"
	}

	switch p.Kind {
	case database.ProposalKindRunbookNew, database.ProposalKindRunbookUpdate:
		return s.autoApproveRunbookBlocker(p)
	case database.ProposalKindMemoryNew, database.ProposalKindMemoryUpdate:
		if !settings.GetMemoryGenerationEnabled() {
			return "agent memory generation is off"
		}
		return s.autoApproveMemoryBlocker(p)
	}
	return ""
}

// autoApproveRunbookBlocker leaves a title that another runbook has to the
// operator: the database has no unique title. Titles are compared as
// RunbookService stores them (trimmed), in any case.
func (s *ProposalService) autoApproveRunbookBlocker(p *database.Proposal) string {
	var content proposalRunbookContent
	if json.Unmarshal([]byte(p.ProposedContent), &content) != nil {
		return "unreadable proposed content"
	}
	others := s.db.Model(&database.Runbook{})
	if p.Kind == database.ProposalKindRunbookUpdate {
		if !snapshotHasFields(p.CurrentSnapshot, "title", "content") {
			return "unreadable or incomplete snapshot"
		}
		id, err := strconv.ParseUint(p.TargetRef, 10, 64)
		if err != nil {
			return fmt.Sprintf("invalid runbook target_ref %q", p.TargetRef)
		}
		others = others.Where("id <> ?", id)
	}
	var titles []string
	if err := others.Pluck("title", &titles).Error; err != nil {
		return fmt.Sprintf("check runbook titles: %v", err)
	}
	title := strings.TrimSpace(content.Title)
	if slices.ContainsFunc(titles, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), title) }) {
		return "another runbook has this title"
	}
	return ""
}

// snapshotHasFields reports whether a snapshot is a JSON object with a string
// in each of the fields. Without them checkStale would compare empty values
// and supersede the proposal.
func snapshotHasFields(snapshot string, fields ...string) bool {
	var snap map[string]*string
	if json.Unmarshal([]byte(snapshot), &snap) != nil {
		return false
	}
	return !slices.ContainsFunc(fields, func(f string) bool { return snap[f] == nil })
}

// autoApproveMemoryBlocker applies the limits of the gateway's memory.write,
// plus: a memory_new never replaces an existing memory.
func (s *ProposalService) autoApproveMemoryBlocker(p *database.Proposal) string {
	var content proposalMemoryContent
	if json.Unmarshal([]byte(p.ProposedContent), &content) != nil {
		return "unreadable proposed content"
	}
	scope, name := strings.TrimSpace(content.Scope), strings.TrimSpace(content.Name)
	if p.Kind == database.ProposalKindMemoryUpdate {
		// The evidence fields are optional: older snapshots have none.
		if !snapshotHasFields(p.CurrentSnapshot, "scope", "type", "name", "description", "body") {
			return "unreadable or incomplete snapshot"
		}
		scope, name, _ = strings.Cut(p.TargetRef, "/")
	}
	if strings.HasPrefix(name, memoryReservedNamePrefix) {
		return "the name is reserved for context file summaries"
	}
	if scope != MemoryScopeGlobal {
		var n int64
		if err := s.db.Model(&database.Skill{}).Where("name = ? AND is_system = ?", scope, false).Count(&n).Error; err != nil {
			return fmt.Sprintf("check scope: %v", err)
		}
		if n == 0 {
			return fmt.Sprintf("scope %q is not global or a skill", scope)
		}
	}

	var stored database.Memory
	err := s.db.Where("scope = ? AND name = ?", scope, name).Take(&stored).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "" // an update without its target is superseded by checkStale
	}
	if err != nil {
		return fmt.Sprintf("read memory: %v", err)
	}
	if p.Kind == database.ProposalKindMemoryNew {
		return "a memory with this name already exists"
	}
	if stored.CreatedBy == MemoryCreatedByOperator || stored.SourceFileID != nil {
		return "the memory is protected from agent writes"
	}
	return ""
}

// hasSourceIncidents reports whether the proposal cites at least one incident.
func hasSourceIncidents(p *database.Proposal) bool {
	uuids, _ := p.SourceIncidentUUIDs["uuids"].([]interface{})
	for _, u := range uuids {
		if s, ok := u.(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}
