package ops

import (
	"context"

	"gotobot/internal/server/mcpaction"
)

type instagramRecoveryState interface {
	InstagramRecoveryState(context.Context) (generation, configured int64, status string, err error)
}

func (s *MCPReadService) previewInstagramRecovery(ctx context.Context, r mcpaction.Request, p mcpaction.Plan) (mcpaction.Plan, error) {
	if r.Object != "instagram_shared" || r.PreviousGeneration == nil || r.NextGeneration == nil ||
		*r.PreviousGeneration < 0 || *r.NextGeneration <= *r.PreviousGeneration ||
		*r.NextGeneration > maxInstagramRecoveryGeneration || r.NoOrphanVerified == nil || !*r.NoOrphanVerified {
		return p, mcpaction.ErrInvalid
	}
	state, ok := s.d.instagramPoolRecovery.(instagramRecoveryState)
	if !ok {
		return p, mcpaction.ErrUnavailable
	}
	generation, configured, status, err := state.InstagramRecoveryState(ctx)
	if err != nil {
		return p, mcpaction.ErrUnavailable
	}
	if generation != *r.PreviousGeneration || configured != *r.NextGeneration {
		return p, mcpaction.ErrConflict
	}
	p.Revision = s.configRevision(generation, configured, status)
	p.Changes = append(p.Changes, cfgChange("generation", generation, configured))
	p.Effect = "resume the Instagram pool after independent orphan verification and owner approval"
	return p, nil
}
