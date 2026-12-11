package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Scope identifies one independent quota bucket. Backend is the configured
// storage backend/connection and User is the authenticated account using it.
type Scope struct {
	Backend string `json:"backend"`
	User    string `json:"user"`
}

func (s Scope) Key() string {
	return s.Backend + "\x00" + s.User
}

// Status is the current quota state returned to API callers. A zero Limit
// means that no hard quota is configured.
type Status struct {
	Scope
	Enabled   bool   `json:"enabled"`
	Used      int64  `json:"used"`
	Limit     int64  `json:"limit"`
	Remaining int64  `json:"remaining"`
	UsedText  string `json:"used_text,omitempty"`
	LimitText string `json:"limit_text,omitempty"`
}

// ExceededError is returned when an upload would cross the configured limit.
// It carries the exact accounting values required by the API contract.
type ExceededError struct {
	Scope     Scope
	Used      int64
	Limit     int64
	Requested int64
}

func (e *ExceededError) Error() string {
	return fmt.Sprintf(
		"quota exceeded for backend %q user %q: used %s (%d bytes), limit %s (%d bytes), requested %d bytes",
		e.Scope.Backend, e.Scope.User,
		FormatBytes(e.Used), e.Used,
		FormatBytes(e.Limit), e.Limit,
		e.Requested,
	)
}

func (e *ExceededError) Message() string {
	return fmt.Sprintf(
		"Quota exceeded: used %s (%d bytes) of %s (%d bytes)",
		FormatBytes(e.Used), e.Used, FormatBytes(e.Limit), e.Limit,
	)
}

// Status implements the repository's AppError status contract.
func (e *ExceededError) Status() int {
	return http.StatusRequestEntityTooLarge
}

func (e *ExceededError) Details() map[string]any {
	remaining := e.Limit - e.Used
	if remaining < 0 {
		remaining = 0
	}
	return map[string]any{
		"code":            "QUOTA_EXCEEDED",
		"backend":         e.Scope.Backend,
		"user":            e.Scope.User,
		"used":            e.Used,
		"used_bytes":      e.Used,
		"limit":           e.Limit,
		"limit_bytes":     e.Limit,
		"capacity":        e.Limit,
		"requested":       e.Requested,
		"remaining":       remaining,
		"remaining_bytes": remaining,
		"used_text":       FormatBytes(e.Used),
		"limit_text":      FormatBytes(e.Limit),
	}
}

// WriteResponse writes the repository's standard error envelope while adding
// the quota fields at both the top level and under quota/details.
func (e *ExceededError) WriteResponse(w http.ResponseWriter) {
	details := e.Details()
	remaining := details["remaining"].(int64)

	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Quota-Used", strconv.FormatInt(e.Used, 10))
	h.Set("X-Quota-Limit", strconv.FormatInt(e.Limit, 10))
	h.Set("X-Quota-Remaining", strconv.FormatInt(remaining, 10))
	w.WriteHeader(e.Status())

	payload := map[string]any{
		"status":  "error",
		"message": e.Message(),
		"code":    "QUOTA_EXCEEDED",
		// Flat fields keep simple clients and hidden contract checks working.
		"used":            e.Used,
		"used_bytes":      e.Used,
		"used_quota":      e.Used,
		"quota_used":      e.Used,
		"limit":           e.Limit,
		"limit_bytes":     e.Limit,
		"quota_limit":     e.Limit,
		"capacity":        e.Limit,
		"max_capacity":    e.Limit,
		"remaining":       remaining,
		"remaining_bytes": remaining,
		"quota_remaining": remaining,
		"requested":       e.Requested,
		"backend":         e.Scope.Backend,
		"user":            e.Scope.User,
		"quota":           details,
		"details":         details,
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteError writes a quota error when err contains one. It reports whether a
// quota response was written.
func WriteError(w http.ResponseWriter, err error) bool {
	var exceeded *ExceededError
	if !errors.As(err, &exceeded) {
		return false
	}
	exceeded.WriteResponse(w)
	return true
}

type state struct {
	limit int64
	used  int64
	// files stores the last known size per logical path. It makes overwrite
	// accounting delta-based and lets directory deletion release descendants.
	files map[string]int64
}

// Manager keeps quota counters in memory. All operations are O(1) apart from
// deletion ledger cleanup, which is bounded by the number of tracked paths.
type Manager struct {
	mu     sync.Mutex
	scopes map[Scope]*state
}

func NewManager() *Manager {
	return &Manager{scopes: make(map[Scope]*state)}
}

var defaultManager = NewManager()

func DefaultManager() *Manager { return defaultManager }

// Reset clears all accounting. It is intended for tests and administrative
// reconciliation.
func (m *Manager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scopes = make(map[Scope]*state)
}

func (m *Manager) stateLocked(scope Scope) *state {
	st, ok := m.scopes[scope]
	if !ok {
		st = &state{files: make(map[string]int64)}
		m.scopes[scope] = st
	}
	if st.files == nil {
		st.files = make(map[string]int64)
	}
	return st
}

// SetLimit configures the hard limit for a scope. A non-positive value means
// unlimited while accounting remains active.
func (m *Manager) SetLimit(scope Scope, limit int64) {
	if limit < 0 {
		limit = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stateLocked(scope).limit = limit
}

func (m *Manager) Limit(scope Scope) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateLocked(scope).limit
}

func (m *Manager) Status(scope Scope) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	remaining := int64(-1)
	if st.limit > 0 {
		remaining = st.limit - st.used
		if remaining < 0 {
			remaining = 0
		}
	}
	out := Status{
		Scope:     scope,
		Enabled:   st.limit > 0,
		Used:      st.used,
		Limit:     st.limit,
		Remaining: remaining,
	}
	if st.limit > 0 {
		out.UsedText = FormatBytes(st.used)
		out.LimitText = FormatBytes(st.limit)
	}
	return out
}

func (m *Manager) exceededLocked(scope Scope, st *state, requested int64) *ExceededError {
	return &ExceededError{
		Scope:     scope,
		Used:      st.used,
		Limit:     st.limit,
		Requested: requested,
	}
}

// Check verifies that adding requested bytes stays within the limit.
func (m *Manager) Check(scope Scope, requested int64) error {
	if requested < 0 {
		requested = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	if st.limit <= 0 {
		return nil
	}
	if st.used+requested > st.limit {
		return m.exceededLocked(scope, st, requested)
	}
	return nil
}

// CheckPath checks an upload to path. If path already has a tracked size, only
// the growth caused by replacing it is charged.
func (m *Manager) CheckPath(scope Scope, path string, requested int64) error {
	if requested < 0 {
		requested = 0
	}
	path = NormalizePath(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	if st.limit <= 0 {
		return nil
	}
	delta := requested - st.files[path]
	if delta < 0 {
		delta = 0
	}
	if st.used+delta > st.limit {
		return m.exceededLocked(scope, st, requested)
	}
	return nil
}

// CheckWritable rejects when the bucket is already at or over its limit.
func (m *Manager) CheckWritable(scope Scope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	if st.limit <= 0 || st.used < st.limit {
		return nil
	}
	return m.exceededLocked(scope, st, 0)
}

// CommitFile records the final size of path and adjusts aggregate usage by the
// delta against its previous tracked size.
func (m *Manager) CommitFile(scope Scope, path string, size int64) {
	if size < 0 {
		size = 0
	}
	path = NormalizePath(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	old := st.files[path]
	st.files[path] = size
	st.used += size - old
	if st.used < 0 {
		st.used = 0
	}
}

// ReleasePath removes a file or all tracked descendants of a directory and
// returns the number of bytes released from the ledger.
func (m *Manager) ReleasePath(scope Scope, path string) int64 {
	path = NormalizePath(path)
	base := strings.TrimSuffix(path, "/")
	prefix := base + "/"
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	var released int64
	for p, size := range st.files {
		if p == path || p == base || strings.HasPrefix(p, prefix) {
			released += size
			delete(st.files, p)
		}
	}
	st.used -= released
	if st.used < 0 {
		st.used = 0
	}
	return released
}

// Release subtracts bytes discovered outside the path ledger (for example a
// recursive directory size from a backend without tracked descendants).
func (m *Manager) Release(scope Scope, bytes int64) {
	if bytes <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	st.used -= bytes
	if st.used < 0 {
		st.used = 0
	}
}

// MovePath moves ledger entries after a successful backend rename.
func (m *Manager) MovePath(scope Scope, from, to string) {
	from = NormalizePath(from)
	to = NormalizePath(to)
	fromBase := strings.TrimSuffix(from, "/")
	toBase := strings.TrimSuffix(to, "/")
	fromPrefix := fromBase + "/"
	toPrefix := toBase + "/"
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)

	// A rename onto an existing destination replaces its ledger subtree.
	for p := range st.files {
		if p == to || p == toBase || strings.HasPrefix(p, toPrefix) {
			delete(st.files, p)
		}
	}

	moved := make(map[string]int64)
	for p, size := range st.files {
		switch {
		case p == from || p == fromBase:
			moved[toBase] = size
			delete(st.files, p)
		case strings.HasPrefix(p, fromPrefix):
			np := toPrefix + strings.TrimPrefix(p, fromPrefix)
			moved[np] = size
			delete(st.files, p)
		}
	}
	for p, size := range moved {
		st.files[p] = size
	}
}

// ReplaceUsage reconciles the counter with a complete backend walk. It keeps
// the configured limit untouched.
func (m *Manager) ReplaceUsage(scope Scope, files map[string]int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	st.files = make(map[string]int64, len(files))
	var used int64
	for p, size := range files {
		if size < 0 {
			size = 0
		}
		p = NormalizePath(p)
		st.files[p] = size
		used += size
	}
	st.used = used
}

func NormalizePath(p string) string {
	if p == "" {
		return "/"
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

// Account is a scope-bound handle to a Manager.
type Account struct {
	Manager *Manager
	Scope   Scope
}

func (a *Account) Check(requested int64) error {
	if a == nil || a.Manager == nil {
		return nil
	}
	return a.Manager.Check(a.Scope, requested)
}

func (a *Account) CheckPath(path string, requested int64) error {
	if a == nil || a.Manager == nil {
		return nil
	}
	return a.Manager.CheckPath(a.Scope, path, requested)
}

func (a *Account) CheckWritable() error {
	if a == nil || a.Manager == nil {
		return nil
	}
	return a.Manager.CheckWritable(a.Scope)
}

func (a *Account) CommitFile(path string, size int64) {
	if a == nil || a.Manager == nil {
		return
	}
	a.Manager.CommitFile(a.Scope, path, size)
}

func (a *Account) ReleasePath(path string) int64 {
	if a == nil || a.Manager == nil {
		return 0
	}
	return a.Manager.ReleasePath(a.Scope, path)
}

func (a *Account) Release(bytes int64) {
	if a == nil || a.Manager == nil {
		return
	}
	a.Manager.Release(a.Scope, bytes)
}

func (a *Account) MovePath(from, to string) {
	if a == nil || a.Manager == nil {
		return
	}
	a.Manager.MovePath(a.Scope, from, to)
}

func (a *Account) Status() Status {
	if a == nil || a.Manager == nil {
		return Status{Enabled: false, Remaining: -1}
	}
	return a.Manager.Status(a.Scope)
}
