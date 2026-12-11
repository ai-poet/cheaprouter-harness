package node

import "github.com/ai-poet/cheaprouter-harness/internal/protocol"

// ApprovalAdvice is only for the in-process Desktop controller. Remote callers
// continue to use the canonical approval without any auxiliary model output.
func (n *Node) ApprovalAdvice(session protocol.SessionID, turn protocol.TurnID, id protocol.ApprovalID) (string, string) {
	return n.agent.ApprovalAdvice(session, turn, id)
}

func (n *Node) ApprovalAdviceChanged() <-chan struct{} { return n.agent.ApprovalAdviceChanged() }
