// Package facts names what a change does to the cluster: one typed fact for
// each difference between the objects before and after it that no entry of the
// policy's list of harmless changes covers.
package facts

import (
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Type is what one fact says. Types is the closed list.
type Type string

const (
	AddsObject         Type = "adds-object"
	RemovesObject      Type = "removes-object"
	RemovesData        Type = "removes-data"
	ChangesRight       Type = "changes-right"
	ChangesBinding     Type = "changes-binding"
	ChangesAccount     Type = "changes-account"
	ChangesSecret      Type = "changes-secret"
	ChangesHostAccess  Type = "changes-host-access"
	ChangesConfinement Type = "changes-confinement"
	ChangesImage       Type = "changes-image"
	ChangesCommand     Type = "changes-command"
	ChangesAddress     Type = "changes-address"
	ChangesSetting     Type = "changes-setting"
	ChangesConfig      Type = "changes-config"
	ChangesStorage     Type = "changes-storage"
	ChangesNetworkRule Type = "changes-network-rule"
	ChangesOpening     Type = "changes-opening"
	ChangesGuard       Type = "changes-guard"
	ChangesLabel       Type = "changes-label"
	AddsAlert          Type = "adds-alert"
	ChangesAlert       Type = "changes-alert"
	RemovesAlert       Type = "removes-alert"
	ChangesResources   Type = "changes-resources"
	ChangesCopies      Type = "changes-copies"
	ChangesHealthCheck Type = "changes-health-check"
	ChangesRun         Type = "changes-run"
	ChangesDelivery    Type = "changes-delivery"
	ChangesField       Type = "changes-field"
	ChangesUnseen      Type = "changes-unseen"
	ChangesFile        Type = "changes-file"
	AndMore            Type = "and-more"
)

// Types are the types of a fact and what each one says.
var Types = []struct {
	Type Type
	Says string
}{
	{AddsObject, "the cluster gets an object that it did not have"},
	{RemovesObject, "the cluster loses an object"},
	{RemovesData, "the cluster loses an object that holds data, or that other data needs. That holds too when another Flux part takes the object over, since the old part can delete it first"},
	{ChangesRight, "a role gives a right that it did not give, or no longer gives one"},
	{ChangesBinding, "an account gets a role or loses it"},
	{ChangesAccount, "a program runs under another account, or gets that account's token"},
	{ChangesSecret, "a program or an object names another Secret"},
	{ChangesHostAccess, "a program gets or loses access to its node: the node's network, processes, folders or ports, a privileged container, a capability"},
	{ChangesConfinement, "another setting that confines a program changes: its user, its file system, its sandbox"},
	{ChangesImage, "a program runs another image"},
	{ChangesCommand, "a program starts with another command or argument"},
	{ChangesAddress, "a setting holds another network address"},
	{ChangesSetting, "another environment variable of a program changes"},
	{ChangesConfig, "a file or a value that a program reads from a ConfigMap changes"},
	{ChangesStorage, "a program's volumes or the size or class of a disk change"},
	{ChangesNetworkRule, "a rule on which program may reach which changes"},
	{ChangesOpening, "a way into the cluster or to a program changes: a gateway, a route, a service, a certificate"},
	{ChangesGuard, "a rule that the cluster holds every object to changes: an admission policy, a webhook, a namespace's or a runtime's setting"},
	{ChangesLabel, "a label, an annotation or a selector changes, by which other objects find this one"},
	{AddsAlert, "a new alert rule or dashboard"},
	{ChangesAlert, "an alert rule or a dashboard that existed changes"},
	{RemovesAlert, "an alert rule or a dashboard goes"},
	{ChangesResources, "a program's memory, CPU or scratch disk changes"},
	{ChangesCopies, "the number of a program's copies changes"},
	{ChangesHealthCheck, "a program's health check or its stop time changes"},
	{ChangesRun, "a job's schedule, retries, time limit or kept runs change"},
	{ChangesDelivery, "how Flux or Helm applies a part changes: its source, version, interval, retries or order"},
	{ChangesField, "another field of an object changes"},
	{ChangesUnseen, "the place of a value changes that code may not see: Helm takes it from a Secret or a ConfigMap, or Flux fills it in later"},
	{ChangesFile, "a file changes that builds no object, such as a runbook"},
	{AndMore, "the change has more facts than this list holds"},
}

// Refused is why the objects of a tree could not be built, for its writer.
type Refused string

func (r Refused) Error() string { return string(r) }

// Fact is one difference that is not harmless.
type Fact struct {
	Type Type `json:"type"`
	// Object is <namespace>/<kind>/<name>, or the file of ChangesFile.
	Object string `json:"object"`
	// Base: the object belongs to the base layer. Human: a human approves its
	// change.
	Base  bool `json:"base,omitempty"`
	Human bool `json:"human,omitempty"`
	// Field is the path of the field, "" for the object as a whole. Before and
	// After are its values, "" for one that is absent.
	Field  string `json:"field,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// String is the fact on one line.
func (f Fact) String() string {
	s := string(f.Type) + ": " + f.Object
	if f.Base {
		s += " (base layer)"
	}
	if f.Field != "" {
		s += ", " + f.Field
	}
	switch {
	case f.Before != "" && f.After != "":
		s += ": " + f.Before + " -> " + f.After
	case f.After != "":
		s += ": new: " + f.After
	case f.Before != "":
		s += ": gone: " + f.Before
	}
	return s
}

// Classify is c, the class by paths, raised by what the built objects show:
// one fact makes the change the second audit's, and one on an object of
// objects.human makes it a human's.
func Classify(r policy.Risk, c policy.Classification, fs []Fact) policy.Classification {
	if len(fs) > 0 {
		c = r.Raise(c, r.SecondAuditClass())
	}
	if slices.ContainsFunc(fs, func(f Fact) bool { return f.Human }) {
		c = r.Raise(c, policy.ClassPolicy)
	}
	return c
}
