package kube

const ProjectLabel = "factory/project"

// GateLabel marks a project's gate: its namespace and its objects. A
// namespace carrying it is no task's, whatever its name.
const GateLabel = "factory/gate"

// InspectLabel marks the inspection pods that run beside a project's gate.
const InspectLabel = "factory/inspect"

const BuildReadyMessage = "ready"
