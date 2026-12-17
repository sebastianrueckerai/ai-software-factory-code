package factoryd

import (
	"context"
	"log"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// WorkflowConfig is what TaskWorkflow captures at its start: the limits of
// the version in force and the version itself, which the task keeps.
func (r *session) WorkflowConfig() activityio.WorkflowConfig {
	v := r.cfg.Policy()
	l := v.Document.Limits
	return activityio.WorkflowConfig{
		Models:        r.cfg.Models,
		MaxSessions:   l.Sessions,
		WallClockCap:  l.AgentTime,
		StrongerAfter: l.StrongerAfter,
		PolicyVersion: v.ID,
	}
}

// BootSweep deletes agent namespaces no session can still be using: those of
// tasks that are neither queued nor running, and of unknown tasks. A running
// task's namespace belongs to a RunSession attempt Temporal will retry, and
// the retry replaces it itself. CI namespaces (label factory.ai/task
// ci-<job>, see jobLabel) belong to the CI spawner: their PR check jobs run
// on across a factoryd restart.
func (r *session) BootSweep(ctx context.Context) {
	live, err := r.kube.NamespacesByLabel(ctx, "factory.ai/task", "")
	if err != nil {
		log.Printf("boot sweep: list agent namespaces: %v", err)
		return
	}
	for _, ns := range live {
		id := strings.TrimPrefix(ns, r.cfg.AgentNamespacePrefix)
		if strings.HasPrefix(id, "ci-") {
			continue
		}
		t, ok, err := r.store.Task(ctx, id)
		if err != nil {
			log.Printf("boot sweep: task %s: %v", id, err)
			continue
		}
		if ok && (t.Status == "queued" || t.Status == "running") {
			continue
		}
		r.forgetNamespace(ctx, id)
	}
}
