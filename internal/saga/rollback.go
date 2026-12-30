// Package saga executes compensation stacks (LIFO) to roll back the external
// side effects of a run or of a segment after a branch point.
package saga

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
)

// Actions / statuses of a rollback plan item.
const (
	ActCompensate  = "COMPENSATE"
	ActCancelOB    = "CANCEL_OUTBOX"
	ActUncomp      = "UNCOMPENSABLE"
	ActAlready     = "ALREADY_COMPENSATED"
	StPlanned      = "PLANNED"
	StExecuted     = "EXECUTED"
	StFailed       = "FAILED"
	StSkippedDrift = "SKIPPED_DRIFT"
	StSkippedAge   = "SKIPPED_EXPIRED"
)

// Options configures a rollback.
type Options struct {
	// AllowUnsealed runs undos recorded before they were sealed. Only the operator sets it.
	AllowUnsealed bool
	Last          int  // undo only the N most recent undoable actions
	OnlySeq       int  // undo only the action at this seq
	FromSeq       int  // compensate events with seq >= FromSeq (0 = whole branch)
	Apply         bool // false = dry-run (default in the CLI)
	Client        *http.Client
	Logf          func(string, ...any)
}

// Item is one line of the rollback plan/result.
type Item struct {
	Body     string `json:"body,omitempty"` // what the undo would send
	Seq      int    `json:"seq"`
	EventID  string `json:"event_id"`
	Action   string `json:"action"`
	Status   string `json:"status"`
	Method   string `json:"method,omitempty"`
	Target   string `json:"target,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Original string `json:"original,omitempty"`
}

// Report is the outcome of a rollback.
type Report struct {
	RunID    string `json:"run_id"`
	BranchID string `json:"branch_id"`
	Apply    bool   `json:"apply"`
	Items    []Item `json:"items"`
	Status   string `json:"status"` // DRY_RUN | ROLLED_BACK | PARTIAL_ROLLBACK | NOTHING_TO_ROLLBACK
}

func isComp(k string) bool {
	return k == ledger.KindCompExecuted || k == ledger.KindCompFailed || k == ledger.KindCompSkipped
}

// Rollback plans (and optionally executes) the LIFO compensation of a branch.
func Rollback(ctx context.Context, st *ledger.Store, run *ledger.Run, br *ledger.Branch, o Options) (*Report, error) {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 60 * time.Second, Transport: proxy.KeyTransport(http.DefaultTransport)}
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	_ = st.Refresh()
	evs := st.Events(br.ID)
	done := map[string]bool{}
	for _, ev := range evs {
		if ev.Kind == ledger.KindCompExecuted {
			done[ev.CompensatesEventID] = true
		}
	}
	rep := &Report{RunID: run.ID, BranchID: br.ID, Apply: o.Apply}
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if isComp(ev.Kind) || ev.Seq < o.FromSeq {
			continue
		}
		it := Item{Seq: ev.Seq, EventID: ev.EventID, Status: StPlanned, Original: ev.Metadata.Method + " " + ev.Metadata.Path}
		c := ev.Compensation
		switch {
		case ev.Kind == ledger.KindOutboxQueued && st.Outbox(ev.Metadata.OutboxID) != nil && st.Outbox(ev.Metadata.OutboxID).Status == "QUEUED":
			it.Action, it.Detail = ActCancelOB, "cancel pending dispatch "+ev.Metadata.OutboxID
		case c != nil && c.Status == "READY":
			if done[ev.EventID] {
				it.Action, it.Status = ActAlready, StExecuted
			} else {
				it.Action, it.Method, it.Target = ActCompensate, c.Method, redact(c.URL)
				if c.Strategy == "mcp_inverse" {
					it.Method, it.Target = "MCP", c.Tool
				}
			}
		case c != nil && c.Status == "UNRESOLVED":
			it.Action, it.Detail = ActUncomp, "compensation could not be derived: "+c.Note
		case (ev.EffectClass == ledger.DestructiveWrite || ev.EffectClass == ledger.Irreversible) &&
			(ev.Kind == ledger.KindToolCallCommitted || ev.Kind == ledger.KindOutboxDispatched) && ev.Metadata.StatusCode/100 == 2:
			it.Action, it.Detail = ActUncomp, "effect already applied and no compensation is defined ("+ev.EffectClass+")"
		default:
			continue
		}
		if it.Action == ActCompensate {
			it.Body = c.Body
			if c.Strategy == "mcp_inverse" {
				it.Body = c.Args
			}
		}
		rep.Items = append(rep.Items, it)
	}
	if o.OnlySeq > 0 {
		var keep []Item
		for _, it := range rep.Items {
			if it.Seq == o.OnlySeq {
				keep = append(keep, it)
			}
		}
		rep.Items = keep
	}
	if o.Last > 0 {
		var keep []Item
		n := 0
		for _, it := range rep.Items {
			if it.Action == ActAlready {
				continue // already undone: not part of "the last N"
			}
			keep = append(keep, it)
			if it.Action == ActCompensate || it.Action == ActCancelOB {
				if n++; n >= o.Last {
					break
				}
			}
		}
		rep.Items = keep
	}
	partial := o.OnlySeq > 0 || o.Last > 0 || o.FromSeq > 0
	if !o.Apply {
		rep.Status = "DRY_RUN"
		if len(rep.Items) == 0 {
			rep.Status = "NOTHING_TO_ROLLBACK"
		}
		return rep, nil
	}
	clean := true
	for i := range rep.Items {
		it := &rep.Items[i]
		ev := st.Event(it.EventID)
		switch it.Action {
		case ActCancelOB:
			if err := proxy.CancelOutbox(st, ev.Metadata.OutboxID); err != nil {
				it.Status, it.Detail, clean = StFailed, err.Error(), false
			} else {
				it.Status = StExecuted
			}
		case ActCompensate:
			status, detail := execute(ctx, st, run, ev, o)
			it.Status, it.Detail = status, detail
			kind := ledger.KindCompExecuted
			switch status {
			case StFailed:
				kind, clean = ledger.KindCompFailed, false
			case StSkippedDrift, StSkippedAge:
				kind, clean = ledger.KindCompSkipped, false
			}
			ce := &ledger.Event{EventID: ledger.NewID("evt"), RunID: run.ID, BranchID: br.ID, ParentEventID: ev.EventID,
				Seq: st.ReserveSeq(br.ID), TimestampVirtual: time.Now().UTC(), Kind: kind, EffectClass: ev.EffectClass,
				CompensatesEventID: ev.EventID, IdempotencyKey: "idem_comp_" + ev.Compensation.CompID, Compensation: ev.Compensation}
			ce.Metadata = ledger.Metadata{Provider: ev.Metadata.Provider, Method: it.Method, Path: it.Target, Reason: detail}
			st.PutEvent(ce)
			o.Logf("%s seq=%d %s %s -> %s %s", it.Action, it.Seq, it.Method, it.Target, status, detail)
		case ActUncomp:
			if !partial { // for `undo --last/--seq` newer non-undoable actions are reported, not failures
				clean = false
			}
		}
	}
	rep.Status = "ROLLED_BACK"
	if partial {
		rep.Status = "UNDONE"
	}
	if len(rep.Items) == 0 {
		rep.Status = "NOTHING_TO_ROLLBACK"
	} else if !clean {
		rep.Status = "PARTIAL_ROLLBACK"
	}
	if len(rep.Items) > 0 && !partial {
		r := *run
		r.Status = rep.Status
		st.PutRun(&r)
	}
	st.Flush()
	return rep, nil
}

func redact(u string) string {
	if i := strings.Index(u, "?"); i >= 0 {
		return u[:i] + "?…"
	}
	return u
}

// execute performs one compensation with preconditions, drift check and retry.
func execute(ctx context.Context, st *ledger.Store, run *ledger.Run, ev *ledger.Event, o Options) (status, detail string) {
	c := ev.Compensation
	command := ""
	if c.Strategy == "mcp_inverse" {
		command = run.Meta["mcp_cmd"]
	}
	if !st.Vault.Sealed(ev.EventID, command, c) && !(o.AllowUnsealed && c.Seal == "") {
		return StFailed, "not run: this undo is not what the proxy recorded (for actions recorded before this version, add --allow-unsealed)"
	}
	if c.MaxAgeSec > 0 && time.Since(ev.TimestampVirtual) > time.Duration(c.MaxAgeSec)*time.Second {
		return StSkippedAge, fmt.Sprintf("older than precondition max_age_seconds=%d", c.MaxAgeSec)
	}
	if c.Strategy == "mcp_inverse" {
		return execMCP(ctx, run, c)
	}
	hdr := http.Header{}
	if c.HeadersRef != "" {
		h, err := st.Vault.Get(c.HeadersRef)
		if err != nil {
			return StFailed, err.Error()
		}
		for k, v := range h {
			hdr.Set(k, v)
		}
	}
	if c.DriftURL != "" && c.Etag != "" {
		req, _ := http.NewRequestWithContext(ctx, "GET", c.DriftURL, nil)
		req.Header = hdr.Clone()
		if resp, err := o.Client.Do(req); err == nil {
			resp.Body.Close()
			switch {
			case resp.StatusCode == 404 || resp.StatusCode == 410:
				return StExecuted, "resource already absent"
			case resp.StatusCode/100 == 2 && resp.Header.Get("ETag") != "" && resp.Header.Get("ETag") != c.Etag:
				return StSkippedDrift, "resource modified since the agent wrote it (ETag changed); refusing to overwrite a human change"
			}
		}
	}
	hdr.Set("Idempotency-Key", "idem_comp_"+c.CompID)
	if c.Body != "" {
		hdr.Set("Content-Type", "application/json")
	}
	attempts := c.MaxAttempt
	if attempts < 1 {
		attempts = 1
	}
	var last string
	for n := 1; n <= attempts; n++ {
		var rd io.Reader
		if c.Body != "" {
			rd = bytes.NewReader([]byte(c.Body))
		}
		req, err := http.NewRequestWithContext(ctx, c.Method, c.URL, rd)
		if err != nil {
			return StFailed, err.Error()
		}
		req.Header = hdr.Clone()
		resp, err := o.Client.Do(req)
		if err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode/100 == 2 {
				return StExecuted, fmt.Sprintf("HTTP %d (attempt %d)", resp.StatusCode, n)
			}
			if (resp.StatusCode == 404 || resp.StatusCode == 410) && c.Method == "DELETE" {
				return StExecuted, fmt.Sprintf("HTTP %d: resource already absent", resp.StatusCode)
			}
			last = fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
			if advice := proxy.RejectedKey(resp); advice != "" {
				last = advice + " — " + last
			}
			if resp.StatusCode/100 == 4 && resp.StatusCode != 429 && resp.StatusCode != 408 {
				break // not retryable
			}
		} else {
			last = err.Error()
		}
		if n < attempts {
			select {
			case <-ctx.Done():
				return StFailed, ctx.Err().Error()
			case <-time.After(time.Duration(c.BackoffMS*n) * time.Millisecond):
			}
		}
	}
	return StFailed, last
}

// ---- MCP inverse ----

func execMCP(ctx context.Context, run *ledger.Run, c *ledger.Compensation) (string, string) {
	var argv []string
	if json.Unmarshal([]byte(run.Meta["mcp_cmd"]), &argv) != nil || len(argv) == 0 {
		return StFailed, "run has no recorded MCP server command (meta.mcp_cmd)"
	}
	var args any
	if err := json.Unmarshal([]byte(c.Args), &args); err != nil {
		return StFailed, "invalid compensation args: " + err.Error()
	}
	res, err := proxy.MCPOneShot(ctx, argv, c.Tool, args, 60*time.Second)
	if err != nil {
		return StFailed, err.Error()
	}
	return StExecuted, "MCP tool " + c.Tool + " ok: " + truncate(res, 120)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
