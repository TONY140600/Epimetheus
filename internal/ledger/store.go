package ledger

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewID returns a time-sortable ULID-style identifier with the given prefix.
func NewID(prefix string) string {
	var b [26]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 9; i >= 0; i-- {
		b[i] = crockford[ms&31]
		ms >>= 5
	}
	var r [16]byte
	_, _ = rand.Read(r[:])
	for i := 0; i < 16; i++ {
		b[10+i] = crockford[int(r[i])&31]
	}
	return prefix + "_" + string(b[:])
}

// SHA256Hex returns the hex sha256 of data.
func SHA256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

type job struct {
	rec   *Rec
	blob  []byte
	bpath string
	flush chan struct{}
}

// Store is the event-sourced ledger. Writes are buffered in memory and flushed
// asynchronously in batches (WAL); readers see them immediately.
type Store struct {
	dir string
	f   *os.File

	mu        sync.RWMutex
	off       int64
	seen      map[string]struct{}
	runs      map[string]*Run
	branches  map[string]*Branch
	events    map[string][]*Event
	byID      map[string]*Event
	approvals map[string]*Approval
	outbox    map[string]*Outbox
	lastHash  map[string]string
	nextSeq   map[string]int
	pending   map[string][]byte

	ch     chan job
	wg     sync.WaitGroup
	closed bool
	Vault  *Vault
}

// Open opens (or creates) a ledger directory.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "ledger.jsonl"), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	v, err := OpenVault(dir)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, f: f, Vault: v,
		seen: map[string]struct{}{}, runs: map[string]*Run{}, branches: map[string]*Branch{},
		events: map[string][]*Event{}, byID: map[string]*Event{}, approvals: map[string]*Approval{},
		outbox: map[string]*Outbox{}, lastHash: map[string]string{}, nextSeq: map[string]int{},
		pending: map[string][]byte{}, ch: make(chan job, 8192)}
	if err := s.Refresh(); err != nil {
		return nil, err
	}
	s.wg.Add(1)
	go s.writer()
	return s, nil
}

// Dir returns the data directory.
func (s *Store) Dir() string { return s.dir }

// Close flushes pending writes and closes the ledger.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.ch)
	s.mu.Unlock()
	s.wg.Wait()
	return s.f.Close()
}

// Flush blocks until everything appended so far is durable on disk.
func (s *Store) Flush() {
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return
	}
	done := make(chan struct{})
	s.ch <- job{flush: done}
	<-done
}

func (s *Store) writer() {
	defer s.wg.Done()
	for j := range s.ch {
		batch := []job{j}
		timer := time.NewTimer(5 * time.Millisecond)
	collect:
		for len(batch) < 512 {
			select {
			case j2, ok := <-s.ch:
				if !ok {
					break collect
				}
				batch = append(batch, j2)
			case <-timer.C:
				break collect
			}
		}
		timer.Stop()
		s.writeBatch(batch)
	}
}

func (s *Store) writeBatch(batch []job) {
	var recs []*Rec
	for _, j := range batch {
		if j.blob != nil {
			if _, err := os.Stat(j.bpath); err != nil {
				_ = os.MkdirAll(filepath.Dir(j.bpath), 0o700)
				tmp := j.bpath + ".tmp" + NewID("")
				if os.WriteFile(tmp, j.blob, 0o600) == nil {
					_ = os.Rename(tmp, j.bpath)
				}
			}
			s.mu.Lock()
			delete(s.pending, filepath.Base(j.bpath))
			s.mu.Unlock()
		}
		if j.rec != nil {
			recs = append(recs, j.rec)
		}
	}
	if len(recs) > 0 {
		_ = lockFile(s.f)
		_ = s.refreshLocked() // learn about records appended by other processes
		var buf bytes.Buffer
		for _, r := range recs {
			run := recRun(r)
			r.Prev = s.lastHash[run]
			r.Hash = ""
			body, _ := json.Marshal(r)
			r.Hash = SHA256Hex(append([]byte(r.Prev), body...))
			line, _ := json.Marshal(r)
			buf.Write(line)
			buf.WriteByte('\n')
			s.lastHash[run] = r.Hash
		}
		if n, err := s.f.Write(buf.Bytes()); err == nil {
			s.mu.Lock()
			s.off += int64(n)
			s.mu.Unlock()
			_ = s.f.Sync()
		}
		_ = unlockFile(s.f)
	}
	for _, j := range batch {
		if j.flush != nil {
			close(j.flush)
		}
	}
}

func recRun(r *Rec) string {
	switch {
	case r.Run != nil:
		return r.Run.ID
	case r.Branch != nil:
		return r.Branch.RunID
	case r.Event != nil:
		return r.Event.RunID
	case r.Approval != nil:
		return r.Approval.RunID
	case r.Outbox != nil:
		return r.Outbox.RunID
	}
	return ""
}

// Refresh loads records appended to the ledger file by other processes.
func (s *Store) Refresh() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked()
}

func (s *Store) refreshLocked() error {
	st, err := s.f.Stat()
	if err != nil {
		return err
	}
	if st.Size() <= s.off {
		return nil
	}
	rf, err := os.Open(s.f.Name())
	if err != nil {
		return err
	}
	defer rf.Close()
	if _, err := rf.Seek(s.off, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(rf)
	if err != nil {
		return err
	}
	last := bytes.LastIndexByte(data, '\n')
	if last < 0 {
		return nil
	}
	for _, line := range bytes.Split(data[:last], []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r Rec
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if run := recRun(&r); run != "" && r.Hash != "" {
			s.lastHash[run] = r.Hash
		}
		if _, dup := s.seen[r.RID]; dup {
			continue
		}
		s.apply(&r)
	}
	s.off += int64(last + 1)
	return nil
}

func (s *Store) apply(r *Rec) {
	s.seen[r.RID] = struct{}{}
	switch r.T {
	case "run":
		s.runs[r.Run.ID] = r.Run
	case "branch":
		s.branches[r.Branch.ID] = r.Branch
	case "event":
		// Keep a copy of our own: a later update rewrites it in place, while the record
		// may still be waiting for the writer.
		c := *r.Event
		e := &c
		if old, ok := s.byID[e.EventID]; ok {
			*old = *e
			return
		}
		s.byID[e.EventID] = e
		evs := append(s.events[e.BranchID], e)
		sort.SliceStable(evs, func(i, j int) bool { return evs[i].Seq < evs[j].Seq })
		s.events[e.BranchID] = evs
	case "approval":
		s.approvals[r.Approval.ID] = r.Approval
	case "outbox":
		s.outbox[r.Outbox.ID] = r.Outbox
	}
}

func (s *Store) append(r *Rec) {
	r.RID = NewID("rec")
	r.At = time.Now().UTC()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.apply(r)
	s.ch <- job{rec: r}
	s.mu.Unlock()
}

// ---- writers ----

// CreateRun creates a run with its main branch.
func (s *Store) CreateRun(name, mode string, meta map[string]string) (*Run, *Branch) {
	now := time.Now().UTC()
	var seed [8]byte
	_, _ = rand.Read(seed[:])
	sd := int64(0)
	for _, b := range seed[:7] {
		sd = sd<<8 | int64(b)
	}
	r := &Run{ID: NewID("run"), Name: name, CreatedAt: now, Epoch: now, Seed: sd, Status: "RUNNING", Mode: mode, Meta: meta}
	b := &Branch{ID: NewID("br"), RunID: r.ID, Name: "main", CreatedAt: now}
	r.MainBranch = b.ID
	s.append(&Rec{T: "run", Run: r})
	s.append(&Rec{T: "branch", Branch: b})
	return r, b
}

// PutRun upserts a run (status changes).
func (s *Store) PutRun(r *Run) { c := *r; s.append(&Rec{T: "run", Run: &c}) }

// PutEvent appends (or upserts by event_id) an event.
func (s *Store) PutEvent(e *Event) { c := *e; s.append(&Rec{T: "event", Event: &c}) }

// PutApproval upserts an approval.
func (s *Store) PutApproval(a *Approval) { c := *a; s.append(&Rec{T: "approval", Approval: &c}) }

// PutOutbox upserts an outbox entry.
func (s *Store) PutOutbox(o *Outbox) { c := *o; s.append(&Rec{T: "outbox", Outbox: &c}) }

// Fork derives a new branch from srcBranch at seq atSeq.
func (s *Store) Fork(runID, srcBranch string, atSeq int, name string) (*Branch, error) {
	s.mu.RLock()
	src := s.branches[srcBranch]
	var hist []*Event
	if src != nil {
		hist = s.history(src)
	}
	s.mu.RUnlock()
	if src == nil || src.RunID != runID {
		return nil, errors.New("source branch not found in run")
	}
	maxSeq := src.ForkSeq
	parent := ""
	for _, e := range hist {
		if e.Seq > maxSeq {
			maxSeq = e.Seq
		}
		if e.Seq == atSeq {
			parent = e.EventID
		}
	}
	if atSeq < 0 || atSeq > maxSeq {
		return nil, fmt.Errorf("seq %d out of range (0..%d)", atSeq, maxSeq)
	}
	if name == "" {
		name = fmt.Sprintf("fork-%d", atSeq)
	}
	if b := s.BranchByName(runID, name); b != nil {
		return nil, fmt.Errorf("branch name %q already exists in run", name)
	}
	b := &Branch{ID: NewID("br"), RunID: runID, Name: name, ParentBranch: srcBranch, ForkSeq: atSeq, ParentEventID: parent, CreatedAt: time.Now().UTC()}
	s.append(&Rec{T: "branch", Branch: b})
	return b, nil
}

// ReserveSeq atomically reserves the next sequence number of a branch.
func (s *Store) ReserveSeq(branchID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	base := 0
	if b := s.branches[branchID]; b != nil {
		base = b.ForkSeq
	}
	if evs := s.events[branchID]; len(evs) > 0 && evs[len(evs)-1].Seq > base {
		base = evs[len(evs)-1].Seq
	}
	n := base + 1
	if s.nextSeq[branchID] > n {
		n = s.nextSeq[branchID]
	}
	s.nextSeq[branchID] = n + 1
	return n
}

// ---- blobs ----

func (s *Store) blobPath(ref string) string { return filepath.Join(s.dir, "blobs", ref[:2], ref) }

// PutBlob stores data content-addressed (asynchronously) and returns its ref.
func (s *Store) PutBlob(data []byte) string {
	if data == nil {
		data = []byte{}
	}
	ref := SHA256Hex(data)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ref
	}
	s.pending[ref] = data
	s.ch <- job{blob: data, bpath: s.blobPath(ref)}
	s.mu.Unlock()
	return ref
}

// GetBlob loads a blob by ref.
func (s *Store) GetBlob(ref string) ([]byte, error) {
	if len(ref) < 8 || strings.ContainsAny(ref, "/\\.") {
		return nil, errors.New("invalid blob ref")
	}
	s.mu.RLock()
	d, ok := s.pending[ref]
	s.mu.RUnlock()
	if ok {
		return d, nil
	}
	return os.ReadFile(s.blobPath(ref))
}

// ---- readers ----

func (s *Store) Run(id string) *Run {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.runs[id]
}

func (s *Store) Runs() []*Run {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Run, 0, len(s.runs))
	for _, r := range s.runs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (s *Store) Branch(id string) *Branch {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.branches[id]
}

func (s *Store) Branches(runID string) []*Branch {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Branch
	for _, b := range s.branches {
		if b.RunID == runID {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *Store) BranchByName(runID, name string) *Branch {
	for _, b := range s.Branches(runID) {
		if b.Name == name || b.ID == name {
			return b
		}
	}
	return nil
}

// ResolveRef resolves a run id, run name, branch id or branch name to a (run, branch).
func (s *Store) ResolveRef(ref string) (*Run, *Branch, error) {
	if b := s.Branch(ref); b != nil {
		return s.Run(b.RunID), b, nil
	}
	if r := s.Run(ref); r != nil {
		return r, s.Branch(r.MainBranch), nil
	}
	for _, r := range s.Runs() {
		if r.Name == ref {
			return r, s.Branch(r.MainBranch), nil
		}
	}
	for _, r := range s.Runs() {
		if b := s.BranchByName(r.ID, ref); b != nil && b.Name == ref {
			return r, b, nil
		}
	}
	return nil, nil, fmt.Errorf("no run or branch matches %q", ref)
}

func (s *Store) Event(id string) *Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byID[id]
}

// Events returns the branch's own events ordered by seq.
func (s *Store) Events(branchID string) []*Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]*Event(nil), s.events[branchID]...)
}

// History returns the effective history of a branch (inherited + own).
func (s *Store) History(branchID string) []*Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b := s.branches[branchID]
	if b == nil {
		return nil
	}
	return s.history(b)
}

func (s *Store) history(b *Branch) []*Event {
	var out []*Event
	if b.ParentBranch != "" {
		if pb := s.branches[b.ParentBranch]; pb != nil {
			for _, e := range s.history(pb) {
				if e.Seq <= b.ForkSeq {
					out = append(out, e)
				}
			}
		}
	}
	return append(out, s.events[b.ID]...)
}

func (s *Store) Approval(id string) *Approval {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.approvals[id]
}

func (s *Store) Approvals() []*Approval {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Approval
	for _, a := range s.approvals {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *Store) Outboxes() []*Outbox {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Outbox
	for _, o := range s.outbox {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DispatchAt.Before(out[j].DispatchAt) })
	return out
}

func (s *Store) Outbox(id string) *Outbox {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.outbox[id]
}

// Verify walks the hash chain of a run in file order.
func (s *Store) Verify(runID string) (int, error) {
	s.Flush()
	data, err := os.ReadFile(s.f.Name())
	if err != nil {
		return 0, err
	}
	prev, n := "", 0
	for ln, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r Rec
		if err := json.Unmarshal(line, &r); err != nil {
			return n, fmt.Errorf("line %d: corrupt record: %v", ln+1, err)
		}
		if recRun(&r) != runID {
			continue
		}
		want := r.Hash
		if r.Prev != prev {
			return n, fmt.Errorf("line %d: broken chain (prev mismatch)", ln+1)
		}
		r.Hash = ""
		body, _ := json.Marshal(&r)
		if SHA256Hex(append([]byte(r.Prev), body...)) != want {
			return n, fmt.Errorf("line %d: record hash mismatch (tampered)", ln+1)
		}
		prev, n = want, n+1
	}
	return n, nil
}
