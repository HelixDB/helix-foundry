package syncer

import (
	"context"
	"errors"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// AudienceEvery is how often a connector's syncs read its source's
// permissions again: a sync within it of the last read that worked, with no
// read failed since, reads none. Slack's users, channels and members lists
// are paged at Tier 2 (a page every 3 s), so a large workspace's read takes
// minutes, and a pushed connector syncs whenever rows arrive.
const AudienceEvery = time.Hour

// audienceTimeout bounds one read of a source's permissions and its write.
const audienceTimeout = 10 * time.Minute

// storeAudiences reads who the connector's source shares each item with
// (connector.Audienced), in full, and stores it in place of what was, at the
// time the read began, once AudienceEvery has passed since the last read
// that worked, a read since failed, or the source's audiences changed since
// (connector.AudiencesStamped: a gateway's new snapshot, which may narrow
// them, is read at the sync its arrival schedules). It runs after everything the sync
// owes, bounded by audienceTimeout. A read or a write that fails keeps what
// was stored, records why for owners and admins, and fails nothing: the sync
// has published, and a connector whose audiences are stale shows its content
// to full readers only (plans/SOURCE_ACLS.md). A sync whose context ended
// records nothing: the next one reads them again.
func (s *Syncer) storeAudiences(ctx context.Context, c *model.Connector, kind connector.Audienced, src connector.Source) {
	ctx, cancel := context.WithTimeout(ctx, audienceTimeout)
	defer cancel()
	at := s.now()
	last, err := s.DB.SourceAudienceRead(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		log.From(ctx).Warn("a connector's audiences were not read", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind, "err", err)
		return
	}
	if last.ReadAt != nil && at.Sub(*last.ReadAt) < AudienceEvery && (last.ProblemAt == nil || !last.ProblemAt.After(*last.ReadAt)) {
		stamped, ok := kind.(connector.AudiencesStamped)
		if !ok {
			return
		}
		changed, ok, err := stamped.AudiencesChangedAt(ctx, src)
		if err != nil {
			log.From(ctx).Warn("when a connector's audiences changed was not read", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind, "err", err)
		}
		if err != nil || !ok || !changed.After(*last.ReadAt) {
			return
		}
	}
	audiences, err := kind.Audiences(ctx, src)
	var problem string
	if err != nil {
		var failure *Failure
		_ = errors.As(classify(err), &failure) // classify's errors are all Failures
		problem = failure.Message
	} else if err = s.DB.ReplaceSourceAudiences(ctx, c.WorkspaceID, c.ID, at, audiences); err != nil {
		problem = "Helix could not store who the source shares what with; it will try again at the next sync"
	}
	if err == nil {
		return
	}
	log.From(ctx).Warn("a connector's audiences were not stored", "workspace", c.WorkspaceID, "connector", c.ID, "kind", c.Kind, "err", err)
	if ctx.Err() != nil {
		return
	}
	if err := s.DB.RecordSourceAudienceProblem(ctx, c.WorkspaceID, c.ID, at, problem); err != nil {
		log.From(ctx).Warn("a connector's audience problem was not recorded", "workspace", c.WorkspaceID, "connector", c.ID, "err", err)
	}
}
