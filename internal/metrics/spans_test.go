package metrics_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func spanTracer() (*factoryd.ActivitySpans, *tracetest.InMemoryExporter) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	return &factoryd.ActivitySpans{Tracer: tp.Tracer("test")}, exp
}

func attrOf(attrs []attribute.KeyValue, key string) (attribute.Value, bool) {
	i := slices.IndexFunc(attrs, func(kv attribute.KeyValue) bool { return string(kv.Key) == key })
	if i < 0 {
		return attribute.Value{}, false
	}
	return attrs[i].Value, true
}

func TestAnActivityRunsInASpanNamedAfterIt(t *testing.T) {
	a, exp := spanTracer()
	env := activityEnv(a)
	env.RegisterActivityWithOptions(func(context.Context) error { return nil }, activity.RegisterOptions{Name: "Probe"})
	if _, err := env.ExecuteActivity("Probe"); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 || spans[0].Name != "Probe" {
		t.Fatalf("spans %v, want one named Probe", spans)
	}
	if spans[0].Status.Code == codes.Error {
		t.Fatalf("status %v for a successful activity", spans[0].Status)
	}
	if v, ok := attrOf(spans[0].Attributes, "temporal.workflow_id"); !ok || v.AsString() == "" {
		t.Fatalf("attributes %v, want temporal.workflow_id", spans[0].Attributes)
	}
	if v, ok := attrOf(spans[0].Attributes, "temporal.attempt"); !ok || v.AsInt64() < 1 {
		t.Fatalf("attributes %v, want temporal.attempt", spans[0].Attributes)
	}
	if _, ok := attrOf(spans[0].Attributes, "task.id"); ok {
		t.Fatalf("attributes %v: a workflow outside the task prefix carries no task.id", spans[0].Attributes)
	}
}

// A failed activity's span is in error, described by its name only, never by the error's text.
func TestAFailedActivitysSpanIsInErrorWithItsNameOnly(t *testing.T) {
	a, exp := spanTracer()
	env := activityEnv(a)
	env.RegisterActivityWithOptions(func(context.Context) error { return errors.New("forgejo said: secret detail") }, activity.RegisterOptions{Name: "Probe"})
	if _, err := env.ExecuteActivity("Probe"); err == nil {
		t.Fatal("the activity did not fail")
	}
	spans := exp.GetSpans()
	if len(spans) != 1 || spans[0].Status.Code != codes.Error || spans[0].Status.Description != "Probe failed" {
		t.Fatalf("spans %+v, want one in error described as \"Probe failed\"", spans)
	}
}

// An activity of a task's workflow carries the task's id as task.id.
func TestAnActivityOfATasksWorkflowCarriesTheTaskID(t *testing.T) {
	a, exp := spanTracer()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: factoryd.WorkflowID("t-42")})
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{a}})
	env.RegisterActivityWithOptions(func(context.Context) error { return nil }, activity.RegisterOptions{Name: "Probe"})
	env.ExecuteWorkflow(func(ctx workflow.Context) error {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
		return workflow.ExecuteActivity(ctx, "Probe").Get(ctx, nil)
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans %v, want one", spans)
	}
	if v, ok := attrOf(spans[0].Attributes, "task.id"); !ok || v.AsString() != "t-42" {
		t.Fatalf("attributes %v, want task.id t-42", spans[0].Attributes)
	}
}
