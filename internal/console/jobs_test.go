package console

import (
	"context"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// fakeJobs answers the cluster's jobs, or err.
type fakeJobs struct {
	rows []kube.CronJobState
	err  error
}

func (f fakeJobs) CronJobs(context.Context) ([]kube.CronJobState, error) { return f.rows, f.err }
