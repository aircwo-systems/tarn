package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
)

const (
	activityPersistInterval = time.Hour
	accountMetaFile         = "account.json"
)

var (
	// ErrAccountNotFound reports an account with no data and no live services.
	ErrAccountNotFound = errors.New("account not found")
	// ErrDefaultAccount reports an attempt to archive or delete the default account.
	ErrDefaultAccount = errors.New("the default account cannot be archived or deleted")
	// ErrInvalidAccountID reports an ID that is not twelve digits.
	ErrInvalidAccountID = errors.New("account ID must be exactly 12 digits")
)

type accountMeta struct {
	LastActivityAt *time.Time     `json:"lastActivityAt,omitempty"`
	Archived       bool           `json:"archived,omitempty"`
	ArchivedAt     *time.Time     `json:"archivedAt,omitempty"`
	Resources      map[string]int `json:"resources,omitempty"`

	persistedAt time.Time
}

// AccountInfo describes one account for the dashboard's accounts view.
type AccountInfo struct {
	ID             string         `json:"id"`
	Default        bool           `json:"default"`
	Loaded         bool           `json:"loaded"`
	Archived       bool           `json:"archived"`
	ArchivedAt     *time.Time     `json:"archivedAt,omitempty"`
	LastActivityAt *time.Time     `json:"lastActivityAt,omitempty"`
	Resources      map[string]int `json:"resources"`
	ResourceTotal  int            `json:"resourceTotal"`
}

// ConfigureAccounts enables account lifecycle tracking.
func (r *HandlerRegistry) ConfigureAccounts(baseDir, defaultID string, onRelease func(accountID string)) {
	r.metaMu.Lock()
	defer r.metaMu.Unlock()
	r.baseDir, r.defaultID, r.onRelease = baseDir, defaultID, onRelease
	r.metas = map[string]*accountMeta{}
	for _, id := range diskAccountIDs(baseDir) {
		if m := readAccountMeta(r.metaPath(id)); m != nil {
			r.metas[id] = m
		}
	}
	if m := readAccountMeta(r.metaPath(defaultID)); m != nil {
		r.metas[defaultID] = m
	}
}

func diskAccountIDs(baseDir string) []string {
	entries, err := os.ReadDir(filepath.Join(baseDir, "accounts"))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && validAccountID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// IsArchived reports whether accountID has been archived.
func (r *HandlerRegistry) IsArchived(accountID string) bool {
	r.metaMu.RLock()
	defer r.metaMu.RUnlock()
	m := r.metas[accountID]
	return m != nil && m.Archived
}

// Touch records AWS API activity for accountID.
func (r *HandlerRegistry) Touch(accountID string) {
	if r.baseDir == "" {
		return
	}
	now := time.Now().UTC()
	r.metaMu.Lock()
	m := r.metaLocked(accountID)
	m.LastActivityAt = &now
	persist := now.Sub(m.persistedAt) >= activityPersistInterval
	if persist {
		m.persistedAt = now
	}
	r.metaMu.Unlock()
	if persist {
		r.writes.Add(1)
		go func() {
			defer r.writes.Done()
			_ = r.writeMeta(accountID)
		}()
	}
}

// Archive stops an account's services and marks it inactive.
func (r *HandlerRegistry) Archive(accountID string) error {
	if err := r.checkMutable(accountID); err != nil {
		return err
	}
	if r.IsArchived(accountID) {
		return nil
	}
	now := time.Now().UTC()
	counts := r.unload(accountID, func(m *accountMeta) {
		m.Archived = true
		m.ArchivedAt = &now
	})
	if counts != nil {
		r.metaMu.Lock()
		r.metaLocked(accountID).Resources = counts
		r.metaMu.Unlock()
	}
	return r.writeMeta(accountID)
}

// Restore reactivates an archived account.
func (r *HandlerRegistry) Restore(accountID string) error {
	if err := r.checkMutable(accountID); err != nil {
		return err
	}
	now := time.Now().UTC()
	r.metaMu.Lock()
	m := r.metaLocked(accountID)
	m.Archived, m.ArchivedAt, m.LastActivityAt = false, nil, &now
	r.metaMu.Unlock()
	return r.writeMeta(accountID)
}

// Delete stops an account's services and removes all of its data from disk.
func (r *HandlerRegistry) Delete(accountID string) error {
	if err := r.checkMutable(accountID); err != nil {
		return err
	}
	r.unload(accountID, func(m *accountMeta) { m.Archived = true })
	r.writeMu.Lock()
	r.metaMu.Lock()
	delete(r.metas, accountID)
	r.metaMu.Unlock()
	err := os.RemoveAll(filepath.Join(r.baseDir, "accounts", accountID))
	r.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("remove account data: %w", err)
	}
	return nil
}

// Accounts lists every account the instance knows about.
func (r *HandlerRegistry) Accounts() []AccountInfo {
	ids := map[string]bool{}
	r.metaMu.RLock()
	defaultID, baseDir := r.defaultID, r.baseDir
	for id := range r.metas {
		ids[id] = true
	}
	r.metaMu.RUnlock()
	if defaultID != "" {
		ids[defaultID] = true
	}
	for _, id := range diskAccountIDs(baseDir) {
		ids[id] = true
	}

	r.mu.RLock()
	loaded := make(map[string]*AccountBundle, len(r.bundles))
	for id, b := range r.bundles {
		loaded[id] = b
		ids[id] = true
	}
	r.mu.RUnlock()

	out := make([]AccountInfo, 0, len(ids))
	for id := range ids {
		info := AccountInfo{ID: id, Default: id == defaultID}
		r.metaMu.RLock()
		if m := r.metas[id]; m != nil {
			info.Archived, info.ArchivedAt, info.LastActivityAt = m.Archived, m.ArchivedAt, m.LastActivityAt
			info.Resources = maps.Clone(m.Resources)
		}
		r.metaMu.RUnlock()
		if b, ok := loaded[id]; ok {
			info.Loaded = true
			if b.handlers != nil && b.handlers.Admin != nil {
				info.Resources = b.handlers.Admin.ResourceCounts()
			}
		}
		if info.Resources == nil {
			info.Resources = map[string]int{}
		}
		for _, n := range info.Resources {
			info.ResourceTotal += n
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Default != out[j].Default {
			return out[i].Default
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *HandlerRegistry) persistActivity() {
	r.writes.Wait()
	r.metaMu.Lock()
	var pending []string
	for id, m := range r.metas {
		if m.LastActivityAt != nil && m.LastActivityAt.After(m.persistedAt) {
			m.persistedAt = *m.LastActivityAt
			pending = append(pending, id)
		}
	}
	r.metaMu.Unlock()
	for _, id := range pending {
		_ = r.writeMeta(id)
	}
}

func (r *HandlerRegistry) unload(accountID string, mark func(*accountMeta)) map[string]int {
	r.mu.Lock()
	r.metaMu.Lock()
	mark(r.metaLocked(accountID))
	r.metaMu.Unlock()
	b := r.bundles[accountID]
	delete(r.bundles, accountID)
	r.mu.Unlock()

	var counts map[string]int
	if b != nil {
		if b.handlers != nil && b.handlers.Admin != nil {
			counts = b.handlers.Admin.ResourceCounts()
		}
		if b.stop != nil {
			b.stop()
		}
	}
	if r.onRelease != nil {
		r.onRelease(accountID)
	}
	return counts
}

func (r *HandlerRegistry) checkMutable(accountID string) error {
	if !validAccountID(accountID) {
		return ErrInvalidAccountID
	}
	r.metaMu.RLock()
	defaultID, baseDir := r.defaultID, r.baseDir
	_, known := r.metas[accountID]
	r.metaMu.RUnlock()
	if accountID == defaultID {
		return ErrDefaultAccount
	}
	r.mu.RLock()
	_, loaded := r.bundles[accountID]
	r.mu.RUnlock()
	if !known && !loaded {
		if _, err := os.Stat(filepath.Join(baseDir, "accounts", accountID)); err != nil {
			return ErrAccountNotFound
		}
	}
	return nil
}

func (r *HandlerRegistry) metaLocked(accountID string) *accountMeta {
	if r.metas == nil {
		r.metas = map[string]*accountMeta{}
	}
	m := r.metas[accountID]
	if m == nil {
		m = &accountMeta{}
		r.metas[accountID] = m
	}
	return m
}

func (r *HandlerRegistry) metaPath(accountID string) string {
	if accountID == r.defaultID {
		return filepath.Join(r.baseDir, accountMetaFile)
	}
	return filepath.Join(r.baseDir, "accounts", accountID, accountMetaFile)
}

func (r *HandlerRegistry) writeMeta(accountID string) error {
	if r.baseDir == "" {
		return nil
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.metaMu.RLock()
	m, exists := r.metas[accountID]
	var snapshot accountMeta
	if exists {
		snapshot = *m
	}
	r.metaMu.RUnlock()
	if !exists {
		return nil
	}
	path := r.metaPath(accountID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("[account] failed to save %s metadata: %v", accountID, err)
		return err
	}
	return nil
}

func readAccountMeta(path string) *accountMeta {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m accountMeta
	if err := json.Unmarshal(data, &m); err != nil {
		log.Printf("[account] ignoring unreadable %s: %v", path, err)
		return nil
	}
	if m.LastActivityAt != nil {
		m.persistedAt = *m.LastActivityAt
	}
	return &m
}

func validAccountID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func writeAccountArchived(w http.ResponseWriter, accountID string) {
	awsproto.WriteAMZError(w, awsproto.ContentJSON, http.StatusForbidden, "AccountArchived",
		fmt.Sprintf("account %s is archived in Tarn; restore it from the dashboard's Settings to use it again", accountID))
}

func (s *Server) listAccountsHandler(w http.ResponseWriter, _ *http.Request) {
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{
		"defaultAccountId": s.cfg.AccountID,
		"accounts":         s.registry.Accounts(),
	})
}

func (s *Server) accountActionHandler(action func(string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := action(r.PathValue("id")); err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, ErrAccountNotFound):
				status = http.StatusNotFound
			case errors.Is(err, ErrDefaultAccount), errors.Is(err, ErrInvalidAccountID):
				status = http.StatusBadRequest
			}
			awsproto.WriteJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		s.listAccountsHandler(w, r)
	}
}
