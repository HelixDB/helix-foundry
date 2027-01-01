package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Company research for a new ontology's goal
// (migrations/20261224000000_foundry_company_research.sql): a row per model
// call, started before it under the caller's hourly cap and the workspace's
// monthly budget holding the call's worst case, and finished with what it
// spent.

// ErrBudgetSpent means a call's worst case would take a workspace past its
// monthly budget.
var ErrBudgetSpent = errors.New("store: the month's budget would be spent")

// CheckFoundryCompanyResearchHour is ErrLimitExceeded when userID made
// perUserPerHour research or goal calls in the past hour (advice's never
// count): a check before a research reads a site, which
// StartFoundryCompanyResearch makes again under the workspace's lock.
func (s *mysqlDB) CheckFoundryCompanyResearchHour(ctx context.Context, userID string, perUserPerHour model.Cap) error {
	class := model.FoundryCompanyResearchOfSite.Class()
	var lastHour int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_company_research
WHERE user_id=? AND created_at >= NOW(6) - INTERVAL 1 HOUR AND kind IN (`+idPlaceholders(len(class))+`)`,
		append([]any{userID}, researchKinds(class)...)...).Scan(&lastHour); err != nil {
		return err
	}
	if !perUserPerHour.Allows(lastHour + 1) {
		return ErrLimitExceeded
	}
	return nil
}

// StartFoundryCompanyResearch records a call about to be made, its result
// none and its spend its worst case (limits.WorstUSDMicros) until it ends,
// in one transaction holding the workspace's lock, so concurrent calls
// count each other, those still running at their worst. Only the rows of
// r.Kind's class count (model.FoundryCompanyResearchKind.Class: research and
// goal together, advice alone): ErrLimitExceeded when the caller made
// limits.PerUserPerHour calls of the class in the past hour, else
// ErrBudgetSpent when the class's spend in the workspace since limits.Since
// and limits.WorstUSDMicros would pass limits.MonthlyMicros; ErrNotFound
// when the workspace is gone. Advice reads no site: its domain is "", and
// every other kind's is a domain.
func (s *mysqlDB) StartFoundryCompanyResearch(ctx context.Context, r *model.FoundryCompanyResearch, limits model.FoundryCompanyResearchLimits) error {
	advice := r.Kind == model.FoundryCompanyResearchPlanAdvice
	switch {
	case !r.Kind.Valid():
		return fmt.Errorf("unknown company research kind %q", r.Kind)
	case r.ID == "" || r.WorkspaceID == "" || r.UserID == "" || (r.Domain == "") != advice:
		return fmt.Errorf("a company research is a person's, of a workspace and, unless it is advice, a domain")
	case limits.PerUserPerHour == 0 || limits.MonthlyMicros == 0 || limits.WorstUSDMicros < 0:
		return fmt.Errorf("company research's limits must be positive")
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.workspaces.Lock(ctx, tx.db, r.WorkspaceID); err != nil {
			return err
		}
		class := r.Kind.Class()
		inClass, kinds := ` AND kind IN (`+idPlaceholders(len(class))+`)`, researchKinds(class)
		var lastHour int64
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_company_research
WHERE user_id=? AND created_at >= NOW(6) - INTERVAL 1 HOUR`+inClass, append([]any{r.UserID}, kinds...)...).Scan(&lastHour); err != nil {
			return err
		}
		if !limits.PerUserPerHour.Allows(lastHour + 1) {
			return ErrLimitExceeded
		}
		var spent int64
		if err := tx.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(usd_micros), 0) FROM foundry_company_research
WHERE workspace_id=? AND created_at >= ?`+inClass, append([]any{r.WorkspaceID, limits.Since.UTC()}, kinds...)...).Scan(&spent); err != nil {
			return err
		}
		if !limits.MonthlyMicros.Allows(spent + limits.WorstUSDMicros) {
			return ErrBudgetSpent
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_company_research (id, workspace_id, user_id, kind, domain, usd_micros)
VALUES (?, ?, ?, ?, ?, ?)`, r.ID, r.WorkspaceID, r.UserID, string(r.Kind), r.Domain, limits.WorstUSDMicros); err != nil {
			return err
		}
		r.USDMicros = limits.WorstUSDMicros
		return tx.db.QueryRowContext(ctx, `SELECT created_at FROM foundry_company_research WHERE id=?`, r.ID).Scan(&r.CreatedAt)
	})
}

// FinishFoundryCompanyResearch records what a started call spent, in place
// of its reservation, or the larger of the two for a call cut short, and,
// for a research that ended with one, its result (nil for a goal or a
// failure). ErrNotFound means no started call of the workspace has the id.
func (s *mysqlDB) FinishFoundryCompanyResearch(ctx context.Context, workspaceID, id string, result json.RawMessage, spend model.FoundryCompanyResearchSpend) error {
	if spend.USDMicros < 0 {
		return fmt.Errorf("a company research spends nothing or more")
	}
	var stored any
	if result != nil {
		stored = string(result)
	}
	charged := "?"
	if spend.CutShort {
		charged = "GREATEST(usd_micros, ?)"
	}
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_company_research SET result=CAST(? AS JSON), usd_micros=`+charged+`
WHERE workspace_id=? AND id=?`, stored, spend.USDMicros, workspaceID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		// An update that changes nothing (the same spend again) affects no
		// row: the row is there if it reads.
		var found int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_company_research WHERE workspace_id=? AND id=?`, workspaceID, id).Scan(&found); err != nil {
			return err
		}
		if found == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// GetFoundryCompanyResearch returns a workspace's research that ended with
// one; ErrNotFound for any other id, another workspace's, a goal's, or a
// research that failed or hasn't ended.
func (s *mysqlDB) GetFoundryCompanyResearch(ctx context.Context, workspaceID, id string) (*model.FoundryCompanyResearch, error) {
	var out model.FoundryCompanyResearch
	var kind string
	var result []byte
	err := s.db.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, domain, result, usd_micros, created_at FROM foundry_company_research
WHERE workspace_id=? AND id=? AND kind='research' AND result IS NOT NULL`, workspaceID, id).
		Scan(&out.ID, &out.WorkspaceID, &out.UserID, &kind, &out.Domain, &result, &out.USDMicros, &out.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out.Kind, out.Result = model.FoundryCompanyResearchKind(kind), result
	return &out, nil
}

// researchKinds are kinds as query arguments.
func researchKinds(kinds []model.FoundryCompanyResearchKind) []any {
	out := make([]any, len(kinds))
	for i, k := range kinds {
		out[i] = string(k)
	}
	return out
}
