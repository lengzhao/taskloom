// Package claim holds the plain rules of who holds an execution and may write
// through it.
package claim

import (
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
)

// Credential is the credential an execution by p is bound to: an Agent's
// own credential, or none for a person.
func Credential(p identity.Principal) string {
	if p.Kind == "agent" {
		return p.CredentialID
	}
	return ""
}

// Owns reports whether v is p's own execution: same subject and, for an
// Agent, the same credential.
func Owns(p identity.Principal, v execution.Execution) bool {
	return v.Subject == p.ID && v.CredentialID == Credential(p)
}

// SubmitBlock returns the first reason p may not submit on execution v, or ""
// when it may. The Submit command and the task view's Blocked reason share it,
// so the flag and the conflict cannot drift apart.
func SubmitBlock(p identity.Principal, t task.Task, pos flow.Position, v execution.Execution) string {
	switch {
	case pos.Status != flow.PhaseActive:
		return fault.CodeTaskNotActive
	case !Owns(p, v):
		return fault.CodeNotYourExecution
	case !v.Writable:
		return fault.CodeExecutionFenced
	case v.RoundID != pos.RoundID:
		return fault.CodeRoundChanged
	case v.BasisVersion != t.BasisVersion:
		return fault.CodeBasisChanged
	}
	return ""
}

// HasCredential allows people and agents with their own credential.
func HasCredential(p identity.Principal) bool {
	return p.Kind == "human" || (p.Kind == "agent" && p.CredentialID != "")
}

// AlreadyOpen identifies the live claim that cannot be replaced by its holder.
func AlreadyOpen(p identity.Principal, t task.Task, pos flow.Position, v execution.Execution) bool {
	return v.Writable && v.RoundID == pos.RoundID && v.BasisVersion == t.BasisVersion && Owns(p, v)
}

// OpenBlock checks a claim against the assignment and any existing execution.
func OpenBlock(p identity.Principal, t task.Task, pos flow.Position, assigned string, v *execution.Execution) string {
	switch {
	case pos.Status != flow.PhaseActive:
		return fault.CodeTaskNotActive
	case !HasCredential(p):
		return fault.CodeCredentialRequired
	case assigned != p.ID:
		return fault.CodeNotAssigned
	case v != nil && AlreadyOpen(p, t, pos, *v):
		return fault.CodeExecutionInProgress
	}
	return ""
}
