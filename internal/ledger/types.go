// Package ledger implements Epimetheus' append-only, hash-chained, event-sourced
// ledger, the content-addressable blob store, the encrypted credential vault
// and the secret scrubber.
package ledger

import "time"

// Event kinds.
const (
	KindToolCallHeld      = "TOOL_CALL_HELD"
	KindToolCallCommitted = "TOOL_CALL_COMMITTED"
	KindToolCallRejected  = "TOOL_CALL_REJECTED"
	KindToolCallTimeout   = "TOOL_CALL_TIMEOUT"
	KindToolCallFailed    = "TOOL_CALL_FAILED"
	KindOutboxQueued      = "OUTBOX_QUEUED"
	KindOutboxDispatched  = "OUTBOX_DISPATCHED"
	KindOutboxCanceled    = "OUTBOX_CANCELED"
	KindCompExecuted      = "COMPENSATION_EXECUTED"
	KindCompFailed        = "COMPENSATION_FAILED"
	KindCompSkipped       = "COMPENSATION_SKIPPED"
)

// Effect classes.
const (
	ReadOnly         = "READ_ONLY"
	ReversibleWrite  = "REVERSIBLE_WRITE"
	DestructiveWrite = "DESTRUCTIVE_WRITE"
	Irreversible     = "IRREVERSIBLE"
)

// Run is a single end-to-end agent execution.
type Run struct {
	ID         string            `json:"run_id"`
	Name       string            `json:"name,omitempty"`
	CreatedAt  time.Time         `json:"created_at"`
	Epoch      time.Time         `json:"epoch"` // virtual clock origin
	Seed       int64             `json:"seed"`  // RNG seed re-injected on replay
	MainBranch string            `json:"main_branch"`
	Status     string            `json:"status"` // RUNNING | ROLLED_BACK | PARTIAL_ROLLBACK
	Mode       string            `json:"mode,omitempty"`
	Meta       map[string]string `json:"meta,omitempty"` // e.g. mcp_cmd
}

// Label is the status as shown to people. "RUNNING" stays in the ledger for compatibility,
// but it only means the run was not undone: a run is never marked as ended.
func (r Run) Label() string {
	if r.Status == "RUNNING" {
		return "RECORDED"
	}
	return r.Status
}

// Branch is a derivation of a run created at a precise parent event.
type Branch struct {
	ID            string            `json:"branch_id"`
	RunID         string            `json:"run_id"`
	Name          string            `json:"name"`
	ParentBranch  string            `json:"parent_branch,omitempty"`
	ForkSeq       int               `json:"fork_seq"`
	ParentEventID string            `json:"parent_event_id,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	Overrides     map[string]string `json:"overrides,omitempty"`
}

// Compensation describes the inverse action of a reversible write.
type Compensation struct {
	CompID     string `json:"comp_id"`
	RuleID     string `json:"rule_id,omitempty"`
	Strategy   string `json:"strategy"` // http_inverse | mcp_inverse | none
	Method     string `json:"method,omitempty"`
	URL        string `json:"url,omitempty"`
	Body       string `json:"body,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Args       string `json:"args,omitempty"`
	HeadersRef string `json:"headers_ref,omitempty"`
	Status     string `json:"status"` // READY | UNRESOLVED | NONE
	MaxAttempt int    `json:"max_attempts,omitempty"`
	BackoffMS  int    `json:"backoff_ms,omitempty"`
	MaxAgeSec  int    `json:"max_age_seconds,omitempty"`
	DriftURL   string `json:"drift_url,omitempty"`
	Etag       string `json:"etag,omitempty"`
	Note       string `json:"note,omitempty"`
	Seal       string `json:"seal,omitempty"` // vault entry proving the proxy recorded this undo
}

// Metadata carries observability data of an event.
type Metadata struct {
	Provider    string              `json:"provider,omitempty"`
	Method      string              `json:"method,omitempty"`
	Path        string              `json:"path,omitempty"`
	Tool        string              `json:"tool,omitempty"`
	LatencyMS   int64               `json:"latency_ms"`
	StatusCode  int                 `json:"status_code"`
	Model       *string             `json:"model"`
	TokensIn    int                 `json:"tokens_in"`
	TokensOut   int                 `json:"tokens_out"`
	Etag        string              `json:"etag,omitempty"`
	RespHeaders map[string][]string `json:"resp_headers,omitempty"`
	ApprovalID  string              `json:"approval_id,omitempty"`
	OutboxID    string              `json:"outbox_id,omitempty"`
	Reason      string              `json:"reason,omitempty"`
	Truncated   bool                `json:"truncated,omitempty"`
	Streamed    bool                `json:"streamed,omitempty"`
}

// Event is an atomic append-only record.
type Event struct {
	EventID            string        `json:"event_id"`
	RunID              string        `json:"run_id"`
	BranchID           string        `json:"branch_id"`
	ParentEventID      string        `json:"parent_event_id,omitempty"`
	Seq                int           `json:"seq"`
	TimestampVirtual   time.Time     `json:"timestamp_virtual"`
	Kind               string        `json:"kind"`
	EffectClass        string        `json:"effect_class"`
	RequestHash        string        `json:"request_hash"`
	ResponseHash       string        `json:"response_hash,omitempty"`
	RequestBlob        string        `json:"request_blob,omitempty"`
	ResponseBlob       string        `json:"response_blob,omitempty"`
	BeforeBlob         string        `json:"before_blob,omitempty"` // state read before the write
	IdempotencyKey     string        `json:"idempotency_key,omitempty"`
	Compensation       *Compensation `json:"compensation,omitempty"`
	CompensatesEventID string        `json:"compensates_event_id,omitempty"`
	Metadata           Metadata      `json:"metadata"`
}

// Approval is a pending/decided human-in-the-loop gate.
type Approval struct {
	ID           string    `json:"approval_id"`
	RunID        string    `json:"run_id"`
	BranchID     string    `json:"branch_id"`
	EventID      string    `json:"event_id"`
	Seq          int       `json:"seq"`
	Method       string    `json:"method"`
	Target       string    `json:"target"`
	Preview      string    `json:"preview,omitempty"`
	Reason       string    `json:"reason"`
	RequestHash  string    `json:"request_hash,omitempty"`
	Status       string    `json:"status"` // PENDING | APPROVED | REJECTED | TIMEOUT | ABANDONED
	DecisionMsg  string    `json:"decision_msg,omitempty"`
	ModifiedBody string    `json:"modified_body,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	DecidedAt    time.Time `json:"decided_at,omitempty"`
	GrantUntil   time.Time `json:"grant_until,omitempty"` // identical calls in the same run are auto-approved until then
	Sig          string    `json:"sig,omitempty"`         // HMAC of an APPROVED decision when EPIMETHEUS_APPROVAL_KEY is set
}

// Outbox is a delayed irreversible dispatch that can be canceled.
type Outbox struct {
	ID          string              `json:"outbox_id"`
	RunID       string              `json:"run_id"`
	BranchID    string              `json:"branch_id"`
	EventID     string              `json:"event_id"`
	Method      string              `json:"method"`
	URL         string              `json:"url"`
	HeadersRef  string              `json:"headers_ref"`
	Headers     map[string][]string `json:"headers,omitempty"` // non-sensitive headers
	BodyBlobRaw string              `json:"body_blob_raw"`
	DispatchAt  time.Time           `json:"dispatch_at"`
	Status      string              `json:"status"` // QUEUED | SENT | CANCELED | FAILED
	Result      string              `json:"result,omitempty"`
}

// Rec is the envelope written as one JSON line in ledger.jsonl.
type Rec struct {
	RID      string    `json:"rid"`
	T        string    `json:"t"` // run | branch | event | approval | outbox
	At       time.Time `json:"at"`
	Prev     string    `json:"prev,omitempty"`
	Hash     string    `json:"hash"`
	Run      *Run      `json:"run,omitempty"`
	Branch   *Branch   `json:"branch,omitempty"`
	Event    *Event    `json:"event,omitempty"`
	Approval *Approval `json:"approval,omitempty"`
	Outbox   *Outbox   `json:"outbox,omitempty"`
}
