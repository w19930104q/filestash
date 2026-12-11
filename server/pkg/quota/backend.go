package quota

import (
	"io"
	"path"
	"strings"

	"github.com/mickael-kerjean/filestash/server/pkg/core"
)

// Backend decorates an IBackend with independent per-scope quota accounting.
// It preserves the optional backend methods used elsewhere in Filestash.
type Backend struct {
	core.IBackend
	manager *Manager
	scope   Scope
}

// Wrap uses the process-wide default quota manager.
func Wrap(b core.IBackend, scope Scope, limit int64) *Backend {
	return WrapWithManager(DefaultManager(), b, scope, limit)
}

// WrapWithManager uses an explicit manager, mainly useful in tests.
func WrapWithManager(m *Manager, b core.IBackend, scope Scope, limit int64) *Backend {
	if m == nil {
		m = DefaultManager()
	}
	m.SetLimit(scope, limit)
	return &Backend{IBackend: b, manager: m, scope: scope}
}

func (b *Backend) Unwrap() core.IBackend { return b.IBackend }
func (b *Backend) Manager() *Manager     { return b.manager }
func (b *Backend) Scope() Scope          { return b.scope }
func (b *Backend) Account() *Account {
	return &Account{Manager: b.manager, Scope: b.scope}
}

// Init keeps quota decoration when a handler re-initializes the backend, as
// the TUS upload path does.
func (b *Backend) Init(params map[string]string, app *core.App) (core.IBackend, error) {
	inner, err := b.IBackend.Init(params, app)
	if err != nil {
		return nil, err
	}
	return WrapWithManager(b.manager, inner, b.scope, b.manager.Limit(b.scope)), nil
}

func (b *Backend) Meta(p string) core.Metadata {
	if meta, ok := b.IBackend.(interface {
		Meta(path string) core.Metadata
	}); ok {
		return meta.Meta(p)
	}
	return core.Metadata{}
}

func (b *Backend) OAuthToken(params *map[string]interface{}) error {
	if oauth, ok := b.IBackend.(interface {
		OAuthToken(*map[string]interface{}) error
	}); ok {
		return oauth.OAuthToken(params)
	}
	return nil
}

func (b *Backend) Close() error {
	switch c := b.IBackend.(type) {
	case interface{ Close() error }:
		return c.Close()
	case interface{ Close() }:
		c.Close()
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *countingReader) WriteTo(w io.Writer) (int64, error) {
	if writerTo, ok := c.r.(io.WriterTo); ok {
		n, err := writerTo.WriteTo(w)
		c.n += n
		return n, err
	}
	n, err := io.Copy(w, c.r)
	c.n += n
	return n, err
}

// Save counts the bytes consumed by the backend and commits the resulting
// path size. The read path itself is unchanged apart from a counter update.
func (b *Backend) Save(p string, r io.Reader) error {
	counter := &countingReader{r: r}
	if err := b.IBackend.Save(p, counter); err != nil {
		return err
	}
	b.manager.CommitFile(b.scope, p, counter.n)
	return nil
}

// Rm releases tracked quota for the deleted path. If the path was not tracked
// (for example data created before this process started), it measures the
// subtree once before deletion.
func (b *Backend) Rm(p string) error {
	fallback := int64(0)
	if b.manager.hasLedgerPath(b.scope, p) == false {
		fallback = PathSize(b.IBackend, p)
	}
	if err := b.IBackend.Rm(p); err != nil {
		return err
	}
	released := b.manager.ReleasePath(b.scope, p)
	if released == 0 && fallback > 0 {
		b.manager.Release(b.scope, fallback)
	}
	return nil
}

// Mv keeps quota accounting attached to files rather than to path names.
func (b *Backend) Mv(from, to string) error {
	if err := b.IBackend.Mv(from, to); err != nil {
		return err
	}
	b.manager.MovePath(b.scope, from, to)
	return nil
}

func (m *Manager) hasLedgerPath(scope Scope, p string) bool {
	p = NormalizePath(p)
	base := trimTrailingSlash(p)
	prefix := base + "/"
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stateLocked(scope)
	if _, ok := st.files[p]; ok {
		return true
	}
	if _, ok := st.files[base]; ok {
		return true
	}
	for name := range st.files {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func trimTrailingSlash(p string) string {
	for len(p) > 1 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	return p
}

// PathSize sums regular file sizes under p. Directory backends that report a
// meaningful size are still traversed recursively.
func PathSize(b core.IBackend, p string) int64 {
	if p == "" {
		p = "/"
	}
	if info, err := b.Stat(p); err == nil && !info.IsDir() {
		return info.Size()
	}
	entries, err := b.Ls(p)
	if err != nil {
		return 0
	}
	var total int64
	for _, entry := range entries {
		child := path.Join(p, entry.Name())
		if entry.IsDir() {
			total += PathSize(b, child)
			continue
		}
		total += entry.Size()
	}
	return total
}

// Reconcile walks the backend and replaces the ledger for one scope. It is
// safe to call from a background initialization/reconciliation goroutine.
func Reconcile(b core.IBackend, m *Manager, scope Scope, root string) error {
	if m == nil {
		m = DefaultManager()
	}
	sizes := make(map[string]int64)
	var walk func(string) error
	walk = func(p string) error {
		entries, err := b.Ls(p)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child := path.Join(p, entry.Name())
			if entry.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			sizes[NormalizePath(child)] = entry.Size()
		}
		return nil
	}
	if err := walk(root); err != nil {
		return err
	}
	m.ReplaceUsage(scope, sizes)
	return nil
}
