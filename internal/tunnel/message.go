// Package tunnel defines the control protocol between the gateway and a remote
// worker agent. Binary WebSocket messages carry the engine's framed bytes;
// text messages carry these control messages.
package tunnel

const (
	OpRegister     = "register"
	OpRegistered   = "registered"
	OpStart        = "start"
	OpStarted      = "started"
	OpStartFailed  = "start_failed"
	OpStop         = "stop"
	OpStopped      = "stopped"
	OpEngineExit   = "engine_exit"
	OpSnapshot     = "snapshot"
	OpSnapshotDone = "snapshot_done"
	OpRestore      = "restore"
	OpRestoreDone  = "restore_done"
	OpEvict        = "evict"
	OpHibernate    = "hibernate"
	OpError        = "error"
)

// Message is the JSON control message exchanged over a worker tunnel.
type Message struct {
	Op       string `json:"op"`
	Session  string `json:"session,omitempty"`
	Worker   string `json:"worker,omitempty"`
	Lease    string `json:"lease,omitempty"`
	Instance string `json:"instance,omitempty"`
	Zone     string `json:"zone,omitempty"`
	Version  string `json:"version,omitempty"`
	Catalog  string `json:"catalog,omitempty"`
	Data     []byte `json:"data,omitempty"`
	Error    string `json:"error,omitempty"`
}
