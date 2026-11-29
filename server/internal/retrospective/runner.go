// Package retrospective is the daily retrospective (RUYI-305 E3, reworked by
// RUYI-552 direction 3): a base-layer scheduled task that triggers one round
// of the configured agent's run over the issues completed inside the
// configured window. The agent reads those issues with its own tools and
// reports Prompt-improvement drafts as one JSON message; the completion side
// (task.go) distills them into the proposal pool.
//
// Hard boundaries:
//
//   - It never writes to issues — no comments, no reports, no
//     notifications. Every outcome lands in prompt_proposal (drafts) and
//     retrospective_run (records). Failures are visible only on the
//     self-evolution retrospective page.
//   - The trigger walks the platform's own task queue: one enqueued run per
//     pass, originator_source='retrospective', trigger evidence pointing at
//     the run row. It never fabricates a run source, and it creates no issue
//     to anchor on.
//   - Idempotency is per-issue (retrospective_issue_watermark): an issue
//     analyzed by any successful run is never analyzed again, so overlapping
//     windows cannot produce duplicate drafts.
//   - Draft dedup is two-layer (task.go): pool merge against a live
//     same-topic draft (evidence anchors accumulate), and a current-clause
//     pre-check against the workspace carrier's effective content.
package retrospective

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/legislation"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Per-run bounds. IssuesPerRun caps one run's scope (the watermark and the
// next run recover the remainder).
const (
	IssuesPerRun = 20
	// EnqueuePriority sits below everything a human is waiting on — the same
	// courtesy the prompt-quiz run extends: a retrospective landing a cadence
	// later is still valid; a real task waiting behind one is not.
	EnqueuePriority = 0
)

// TaskEnqueuer places the platform task for one retrospective run. The
// implementation (wired once by the API server) inserts the fenced no-issue
// row and wakes runtimes; the func type keeps this package — and its tests —
// free of the task service.
type TaskEnqueuer func(ctx context.Context, params EnqueueParams) (string, error)

// EnqueueParams is everything the fenced insert needs. AgentID/RuntimeID are
// pre-validated by RunWorkspace; OriginatorUserID may be empty for configs
// saved before migration 935 (the audit column stays NULL, nothing is
// invented).
type EnqueueParams struct {
	RunID            string
	WorkspaceID      string
	AgentID          string
	RuntimeID        string
	OriginatorUserID string
	Priority         int32
	Context          []byte
}

// Runner triggers retrospective runs for one workspace at a time. The
// scheduler drives RunWorkspace through a global-scope daily job; the
// handler's manual trigger path calls the same method with trigger=manual.
// The completion side shares this struct via ProcessTaskTerminal.
type Runner struct {
	// DB begins per-draft transactions (watermark + draft insert commit
	// together). Satisfied by *pgxpool.Pool and the handler's txStarter.
	DB interface {
		Begin(ctx context.Context) (pgx.Tx, error)
	}
	Queries *db.Queries
	// Enqueue places the platform task for the run; both trigger entry
	// points share one wired instance.
	Enqueue TaskEnqueuer
	// Now is overridable for tests.
	Now func() time.Time
}

// RunStats is one workspace pass's outcome, feeding the run record, the
// scheduler's HandlerResult and the manual trigger's response. At trigger
// time only the window/scan/task fields are known; the completion side fills
// the analyzed/proposal counts when the agent reports back.
type RunStats struct {
	WorkspaceID       string `json:"workspace_id"`
	RunID             string `json:"run_id"`
	TaskID            string `json:"task_id,omitempty"`
	WindowDays        int32  `json:"window_days"`
	IssuesScanned     int    `json:"issues_scanned"`
	IssuesAnalyzed    int    `json:"issues_analyzed"`
	ProposalsCreated  int    `json:"proposals_created"`
	ProposalsMerged   int    `json:"proposals_merged"`
	DuplicatesSkipped int    `json:"duplicates_skipped"`
	// RUYI-674 membership-filter accounting: ids auto-corrected onto the
	// scanned set and ids dropped as unattributable. Detail lists live on
	// the run row's JSONB; these are the counts for the caller.
	IDsCorrected int `json:"ids_corrected"`
	IDsIgnored   int `json:"ids_ignored"`
}

// ErrNoConfig marks "nothing to do" — no config row, or not enabled. The
// scheduler job treats it as a silent skip; the manual trigger surfaces it
// to the owner as a 400.
var ErrNoConfig = errors.New("retrospective: workspace config missing or disabled")

// ErrNoAgent marks "configured but not runnable": enabled with no agent
// selected (a pre-migration row) or the selected agent missing, archived, or
// runtime-less. The trigger records a failed run naming the reason — the
// page shows it — and the scheduler treats it as a silent skip while the
// manual trigger maps it to a 409.
var ErrNoAgent = errors.New("retrospective: no usable agent configured")

// RunWorkspace scans one workspace's completed-issue window and enqueues the
// agent's run over it. It returns ErrNoConfig when the workspace has no
// enabled config row and ErrNoAgent (after recording the failed run) when no
// usable agent is configured.
func (r *Runner) RunWorkspace(ctx context.Context, workspaceID string, trigger string) (*RunStats, error) {
	now := r.now()
	cfg, err := r.Queries.GetRetrospectiveConfig(ctx, util.MustParseUUID(workspaceID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNoConfig
		}
		return nil, fmt.Errorf("retrospective config: %w", err)
	}
	if !cfg.Enabled {
		return nil, ErrNoConfig
	}

	windowEnd := now
	windowStart := now.AddDate(0, 0, -int(cfg.WindowDays))
	run, err := r.Queries.InsertRetrospectiveRun(ctx, db.InsertRetrospectiveRunParams{
		WorkspaceID: util.MustParseUUID(workspaceID),
		Trigger:     trigger,
		WindowStart: pgtype.Timestamptz{Time: windowStart, Valid: true},
		WindowEnd:   pgtype.Timestamptz{Time: windowEnd, Valid: true},
		Detail:      []byte("{}"),
	})
	if err != nil {
		return nil, fmt.Errorf("insert retrospective run: %w", err)
	}
	runID := util.UUIDToString(run.ID)
	stats := &RunStats{WorkspaceID: workspaceID, RunID: runID, WindowDays: cfg.WindowDays}

	// Agent gate: the run is one round of the configured agent, so a config
	// without a usable agent records a failed run carrying the actionable
	// reason instead of enqueueing anything. PUT enforces enabled→agent_id
	// going forward; these paths catch rows saved before migration 935 and
	// agents that became unusable after saving.
	var agentGate *runReason
	switch {
	case !cfg.AgentID.Valid:
		agentGate = &runReason{Code: ReasonAgentNotConfigured}
	default:
		agent, agentErr := r.Queries.GetAgent(ctx, cfg.AgentID)
		switch {
		case agentErr != nil:
			agentGate = &runReason{Code: ReasonAgentMissing}
		case agent.ArchivedAt.Valid:
			agentGate = &runReason{Code: ReasonAgentArchived}
		case !agent.RuntimeID.Valid:
			agentGate = &runReason{Code: ReasonAgentRuntimeMissing}
		default:
			stats.IssuesScanned, agentGate = r.enqueueRun(ctx, cfg, agent, run, windowStart, windowEnd, stats)
			if agentGate == nil && stats.IssuesScanned == 0 {
				// Empty window: nothing to analyze, no agent spend — close
				// the run as a clean success right here.
				if err := r.finishRun(ctx, run, "succeeded", nil, runDetail{}, stats); err != nil {
					return stats, err
				}
				return stats, nil
			}
		}
	}
	if agentGate != nil {
		if err := r.finishRun(ctx, run, "failed", agentGate, runDetail{}, stats); err != nil {
			return stats, err
		}
		return stats, ErrNoAgent
	}
	return stats, nil
}

// enqueueRun scans the window (watermark-filtered, capped), enqueues the
// agent's run over the scanned issues and links the task onto the run row.
// It returns the scanned count; a non-nil reason means the enqueue itself
// failed and the run must be finished with it — the full error chain goes
// to the server log, the run row carries only the stable code (RUYI-561).
func (r *Runner) enqueueRun(ctx context.Context, cfg db.RetrospectiveConfig, agent db.Agent, run db.RetrospectiveRun, windowStart, windowEnd time.Time, stats *RunStats) (int, *runReason) {
	var scanned []TaskContextIssue
	statuses := []string{"done"}
	if cfg.IncludeInReview {
		statuses = append(statuses, "in_review")
	}
	for _, status := range statuses {
		issues, err := r.Queries.ListIssuesCompletedInWindow(ctx, db.ListIssuesCompletedInWindowParams{
			WorkspaceID: run.WorkspaceID,
			Status:      status,
			UpdatedAt:   pgtype.Timestamptz{Time: windowStart, Valid: true},
			UpdatedAt_2: pgtype.Timestamptz{Time: windowEnd, Valid: true},
		})
		if err != nil {
			slog.Warn("retrospective: window scan failed",
				"run_id", stats.RunID, "workspace_id", stats.WorkspaceID, "error", err)
			return len(scanned), &runReason{Code: ReasonWindowScanFailed}
		}
		for _, issue := range issues {
			if len(scanned) >= IssuesPerRun {
				break
			}
			issueID := util.UUIDToString(issue.ID)
			// Idempotency watermark first: already-analyzed issues are
			// invisible to this run, whatever put them in the window.
			watermarked, err := r.Queries.HasRetrospectiveWatermark(ctx, db.HasRetrospectiveWatermarkParams{
				WorkspaceID: run.WorkspaceID,
				IssueID:     issue.ID,
			})
			if err != nil {
				slog.Warn("retrospective: watermark check failed",
					"run_id", stats.RunID, "workspace_id", stats.WorkspaceID, "issue_id", issueID, "error", err)
				return len(scanned), &runReason{Code: ReasonWatermarkCheckFailed}
			}
			if watermarked == 1 {
				continue
			}
			scanned = append(scanned, TaskContextIssue{
				ID:        issueID,
				Title:     truncateRunes(issue.Title, maxTitleRunes),
				ProjectID: util.UUIDToString(issue.ProjectID),
			})
		}
		if len(scanned) >= IssuesPerRun {
			break
		}
	}
	stats.IssuesScanned = len(scanned)

	// Nothing pending: finish immediately — no task, no agent spend. The
	// watermark defines what has been analyzed, so an empty scan is a clean
	// success, not a failure.
	if len(scanned) == 0 {
		return 0, nil
	}

	// The scanned set rides on the run row from the start: the completion
	// processor validates the agent's reported ids against it.
	detail, _ := json.Marshal(runDetail{IssueIDs: taskContextIssueIDs(scanned)})
	if err := r.Queries.UpdateRetrospectiveRunDetail(ctx, db.UpdateRetrospectiveRunDetailParams{
		ID:     run.ID,
		Detail: detail,
	}); err != nil {
		slog.Warn("retrospective: recording the scanned scope failed",
			"run_id", stats.RunID, "workspace_id", stats.WorkspaceID, "error", err)
		return len(scanned), &runReason{Code: ReasonScanScopeRecordFailed}
	}

	taskCtx, _ := json.Marshal(TaskContext{
		Kind:        TaskKind,
		RunID:       stats.RunID,
		WorkspaceID: stats.WorkspaceID,
		WindowStart: windowStart.UTC().Format(time.RFC3339),
		WindowEnd:   windowEnd.UTC().Format(time.RFC3339),
		Issues:      scanned,
		Carriers:    r.collectCarriers(ctx, util.MustParseUUID(stats.WorkspaceID), scanned),
	})
	taskID, err := r.Enqueue(ctx, EnqueueParams{
		RunID:            stats.RunID,
		WorkspaceID:      stats.WorkspaceID,
		AgentID:          util.UUIDToString(agent.ID),
		RuntimeID:        util.UUIDToString(agent.RuntimeID),
		OriginatorUserID: util.UUIDToString(cfg.UpdatedBy),
		Priority:         EnqueuePriority,
		Context:          taskCtx,
	})
	if err != nil {
		slog.Warn("retrospective: enqueueing the agent task failed",
			"run_id", stats.RunID, "workspace_id", stats.WorkspaceID, "error", err)
		return len(scanned), &runReason{Code: ReasonTaskEnqueueFailed}
	}
	stats.TaskID = taskID
	if err := r.Queries.SetRetrospectiveRunTaskID(ctx, db.SetRetrospectiveRunTaskIDParams{
		ID:     run.ID,
		TaskID: util.MustParseUUID(taskID),
	}); err != nil {
		// The task is live; the run record merely lost its back-pointer and
		// the age-out reconciler will fail the row if the task dies unseen.
		slog.Warn("retrospective: run row missing task back-pointer",
			"run_id", stats.RunID, "task_id", taskID, "error", err)
	}
	return len(scanned), nil
}

// ReconcileStaleRuns is the bulk backstop the scheduler runs on every tick:
// runs whose task went terminal without the completion hook seeing it
// (offline-runtime sweeps, cancel paths, daemon crashes) and runs whose task
// never got enqueued. First terminal verdict wins — the status guards skip
// runs the completion processor already finished.
func (r *Runner) ReconcileStaleRuns(ctx context.Context) (int64, error) {
	n1, err := r.Queries.ReconcileTerminalRetrospectiveRuns(ctx)
	if err != nil {
		return 0, fmt.Errorf("retrospective: reconcile terminal: %w", err)
	}
	n2, err := r.Queries.ReconcileUnenqueuedRetrospectiveRuns(ctx)
	if err != nil {
		return n1, fmt.Errorf("retrospective: reconcile unenqueued: %w", err)
	}
	return n1 + n2, nil
}

// finishRun merges extra detail into the run row's existing detail and
// writes the terminal state. Every terminal path funnels through here, so
// the scanned set recorded at trigger survives every finish. reason (nil on
// success) is the structured failure verdict the UI localizes from; the
// legacy `error` text column stays empty on everything this writes — raw
// error chains live in the server log at the failing site, never here
// (RUYI-561).
func (r *Runner) finishRun(ctx context.Context, run db.RetrospectiveRun, status string, reason *runReason, extra runDetail, stats *RunStats) error {
	detail := parseRunDetail(run.Detail)
	if extra.IssueIDs != nil {
		detail.IssueIDs = extra.IssueIDs
	}
	detail.AnalyzedIssueIDs = extra.AnalyzedIssueIDs
	detail.CorrectedIssueIDs = extra.CorrectedIssueIDs
	detail.IgnoredIssueIDs = extra.IgnoredIssueIDs
	detail.AcceptedOutOfScopeIDs = extra.AcceptedOutOfScopeIDs
	detail.Reason = reason
	out, err := json.Marshal(detail)
	if err != nil {
		out = []byte("{}")
	}
	if _, ferr := r.Queries.FinishRetrospectiveRun(ctx, db.FinishRetrospectiveRunParams{
		ID:                run.ID,
		WorkspaceID:       run.WorkspaceID,
		Status:            status,
		IssuesScanned:     int32(stats.IssuesScanned),
		IssuesAnalyzed:    int32(stats.IssuesAnalyzed),
		ProposalsCreated:  int32(stats.ProposalsCreated),
		ProposalsMerged:   int32(stats.ProposalsMerged),
		DuplicatesSkipped: int32(stats.DuplicatesSkipped),
		Error:             "",
		Detail:            out,
	}); ferr != nil {
		return fmt.Errorf("finish retrospective run: %w", ferr)
	}
	return nil
}

func (r *Runner) watermark(ctx context.Context, workspaceID, issueID, runID string) error {
	return r.Queries.InsertRetrospectiveWatermark(ctx, db.InsertRetrospectiveWatermarkParams{
		WorkspaceID: util.MustParseUUID(workspaceID), IssueID: util.MustParseUUID(issueID), LastRunID: util.MustParseUUID(runID),
	})
}

func (r *Runner) withTx(ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(tx, r.Queries.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func taskContextIssueIDs(in []TaskContextIssue) []string {
	out := make([]string, 0, len(in))
	for _, i := range in {
		out = append(out, i.ID)
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// collectCarriers assembles the carrier section lists (RUYI-723 C) for the
// task context: the workspace carrier plus every project carrier the
// scanned issues belong to. Read failures degrade to warn-and-skip — the
// missing carrier is simply absent from the contract and those drafts fall
// back to the workspace default; a carrier read never fails the run.
func (r *Runner) collectCarriers(ctx context.Context, workspaceID pgtype.UUID, scanned []TaskContextIssue) []TaskContextCarrier {
	carriers := make([]TaskContextCarrier, 0, 2)
	// RUYI-858: the active structured clause assets, grouped by carrier —
	// the revise/remove target set and the add dedup input. A read failure
	// degrades to an empty inventory exactly like a carrier read (warn,
	// skip): the run keeps the static-text-only contract, never fails.
	clauseTitles := map[string][]string{}
	if rows, err := r.Queries.ListActiveWorkspaceClauses(ctx, workspaceID); err != nil {
		slog.Warn("retrospective: active clause inventory read failed",
			"workspace_id", util.UUIDToString(workspaceID), "error", err)
	} else {
		for _, row := range rows {
			key := row.Scope + "/" + util.UUIDToString(row.ScopeID)
			clauseTitles[key] = append(clauseTitles[key], row.Title)
		}
	}
	clausesFor := func(scope string, scopeID string) []string {
		titles := clauseTitles[scope+"/"+scopeID]
		if len(titles) > maxCarrierClauses {
			titles = titles[:maxCarrierClauses]
		}
		capped := make([]string, len(titles))
		for i, t := range titles {
			capped[i] = truncateRunes(t, maxClauseTitleRunes)
		}
		return capped
	}
	staticClausesFor := func(content string) []string {
		clauses := legislation.Clauses(content)
		if len(clauses) > maxCarrierClauses {
			clauses = clauses[:maxCarrierClauses]
		}
		capped := make([]string, len(clauses))
		for i, name := range clauses {
			capped[i] = truncateRunes(name, maxClauseTitleRunes)
		}
		return capped
	}
	if content, err := r.Queries.GetWorkspacePromptContent(ctx, workspaceID); err != nil {
		slog.Warn("retrospective: workspace carrier read failed",
			"workspace_id", util.UUIDToString(workspaceID), "error", err)
	} else {
		carriers = append(carriers, TaskContextCarrier{
			Scope:         "workspace",
			ScopeID:       util.UUIDToString(workspaceID),
			Sections:      carrierSections(content),
			StaticClauses: staticClausesFor(content),
			Clauses:       clausesFor("workspace", util.UUIDToString(workspaceID)),
		})
	}

	projectIDs := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, i := range scanned {
		if i.ProjectID == "" || seen[i.ProjectID] {
			continue
		}
		seen[i.ProjectID] = true
		projectIDs = append(projectIDs, i.ProjectID)
	}
	if len(projectIDs) > 0 {
		ids := make([]pgtype.UUID, 0, len(projectIDs))
		for _, id := range projectIDs {
			ids = append(ids, util.MustParseUUID(id))
		}
		names := map[string]string{}
		rows, err := r.Queries.ListProjectCarrierNames(ctx, db.ListProjectCarrierNamesParams{
			WorkspaceID: workspaceID,
			Column2:     ids,
		})
		if err != nil {
			slog.Warn("retrospective: project carrier name lookup failed",
				"workspace_id", util.UUIDToString(workspaceID), "error", err)
		} else {
			for _, row := range rows {
				names[util.UUIDToString(row.ID)] = row.Name
			}
		}
		for _, id := range projectIDs {
			content, err := r.Queries.GetProjectPromptContent(ctx, db.GetProjectPromptContentParams{
				ID:          util.MustParseUUID(id),
				WorkspaceID: workspaceID,
			})
			if err != nil {
				slog.Warn("retrospective: project carrier read failed",
					"project_id", id, "error", err)
				continue
			}
			carriers = append(carriers, TaskContextCarrier{
				Scope:         "project",
				ScopeID:       id,
				Name:          truncateRunes(names[id], maxSectionNameRunes),
				Sections:      carrierSections(content),
				StaticClauses: staticClausesFor(content),
				Clauses:       clausesFor("project", id),
			})
		}
	}
	if skillRows, err := r.Queries.ListSkillsByWorkspace(ctx, workspaceID); err != nil {
		slog.Warn("retrospective: skill carrier read failed",
			"workspace_id", util.UUIDToString(workspaceID), "error", err)
	} else {
		for _, s := range skillRows {
			carriers = append(carriers, TaskContextCarrier{
				Scope:         "skill",
				ScopeID:       util.UUIDToString(s.ID),
				Name:          truncateRunes(s.Name, maxSectionNameRunes),
				Sections:      carrierSections(s.Content),
				StaticClauses: staticClausesFor(s.Content),
			})
		}
	}
	return carriers
}

// carrierSections extracts the carrier's ordered `## ` titles, capped in
// count and per-title length so a pathological carrier cannot blow up the
// prompt.
func carrierSections(content string) []string {
	all := legislation.Sections(content)
	if len(all) > maxCarrierSections {
		all = all[:maxCarrierSections]
	}
	for i, s := range all {
		all[i] = truncateRunes(s, maxSectionNameRunes)
	}
	return all
}
