package gateway

import (
	"encoding/json"
	"time"
)

// EgressAuditError reports a write failure that stopped the gateway.
type EgressAuditError struct {
	Err error
}

func (e *EgressAuditError) Error() string {
	return "cannot write the outbound audit event: " + e.Err.Error()
}

func (e *EgressAuditError) Unwrap() error { return e.Err }

// auditEgress records the name before the gateway attempts to reach it.
func (g *Gateway) auditEgress(host string) bool {
	if g.egressAudit == nil {
		return true
	}
	g.auditMu.Lock()
	if g.auditFailed || g.ctx.Err() != nil {
		g.auditMu.Unlock()
		return false
	}
	event := struct {
		Event string    `json:"event"`
		Host  string    `json:"host"`
		At    time.Time `json:"at"`
	}{Event: "egress", Host: host, At: time.Now().UTC()}
	err := json.NewEncoder(g.egressAudit).Encode(event)
	// A partial record must be the last write, even while fail is
	// still closing the gateway. Publish the failure under the lock.
	g.auditFailed = err != nil
	g.auditMu.Unlock()
	if err != nil {
		g.fail(&EgressAuditError{Err: err})
		return false
	}
	return true
}
