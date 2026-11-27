package domain

// Standard CLI exit codes used across Beetle Box commands (BB-08, BB-10).
const (
	ExitOK                = 0
	ExitError             = 1
	ExitUsage             = 2
	ExitApprovalRequired  = 3
	ExitPolicyDenied      = 4
	ExitPrerequisiteError = 5
	ExitRuntimeExecError  = 125
	ExitCommandNotFound   = 127
)

// SandboxPhase represents the lifecycle state of a sandbox.
type SandboxPhase string

// Known sandbox lifecycle phases.
const (
	PhasePreparing SandboxPhase = "preparing"
	PhaseRunning   SandboxPhase = "running"
	PhaseExited    SandboxPhase = "agent_exited"
	PhaseStopped   SandboxPhase = "stopped"
	PhaseFailed    SandboxPhase = "failed"
	PhaseUnknown   SandboxPhase = "unknown"
)

// RevisionHash identifies a content-addressed, pinned configuration or policy revision.
type RevisionHash string
