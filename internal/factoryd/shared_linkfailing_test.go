package factoryd

import (
	"context"
	"errors"
)

// linkFailing is a store whose SetQueuePauseRevert fails its first fails
// calls.
type linkFailing struct {
	*fakeStore
	fails int
}

func (s *linkFailing) SetQueuePauseRevert(ctx context.Context, project, taskID string) error {
	if s.fails > 0 {
		s.fails--
		return errors.New("the database is gone")
	}
	return s.fakeStore.SetQueuePauseRevert(ctx, project, taskID)
}
