package gateway

import "encoding/json"

// EgressAuditError reports a write failure that stopped the gateway.
type EgressAuditError struct {
	Err error
}

func (e *EgressAuditError) Error() string {
	return "cannot write the egress audit event: " + e.Err.Error()
}

func (e *EgressAuditError) Unwrap() error { return e.Err }

// auditEgress records the name before the gateway attempts to reach it.
func (g *Gateway) auditEgress(host string) bool {
	if g.egressAudit == nil {
		return true
	}
	event := struct {
		Event string `json:"event"`
		Host  string `json:"host"`
	}{Event: "egress", Host: host}
	g.auditMu.Lock()
	err := json.NewEncoder(g.egressAudit).Encode(event)
	g.auditMu.Unlock()
	if err != nil {
		g.fail(&EgressAuditError{Err: err})
		return false
	}
	return true
}
